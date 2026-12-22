// A stand-in for the vscode module, which only exists inside the editor. It has
// what the extension and vscode-languageclient use to start and stop a server.
// Any other name is an empty class, so the client's feature modules load.
const Module = require("module");

const disposable = () => ({ dispose() {} });
const event = () => disposable();

class EventEmitter {
  constructor() {
    this.listeners = new Set();
    this.event = (listener, self) => {
      const bound = self ? listener.bind(self) : listener;
      this.listeners.add(bound);
      return { dispose: () => this.listeners.delete(bound) };
    };
  }
  fire(value) {
    for (const listener of [...this.listeners]) {
      listener(value);
    }
  }
  dispose() {
    this.listeners.clear();
  }
}

class Uri {
  constructor(path) {
    this.scheme = "file";
    this.path = path;
    this.fsPath = path;
  }
  toString() {
    return `file://${this.path}`;
  }
  static file(path) {
    return new Uri(path);
  }
  static from({ scheme, path }) {
    return Object.assign(new Uri(path), { scheme });
  }
  static joinPath(uri, ...parts) {
    return new Uri([uri.path, ...parts].join("/"));
  }
}

// withDefaults answers unknown names: onX is an event, anything else a function
// that returns a disposable.
function withDefaults(known) {
  return new Proxy(known, {
    get: (target, name) =>
      name in target ? target[name] : String(name).startsWith("on") ? event : disposable,
  });
}

// install makes require("vscode") return the stand-in. It returns the commands
// that the extension registered, the error messages that it showed, all messages
// with their buttons, and the terminals that it opened. answer picks the button
// that is clicked, and closeTerminal closes a terminal. status holds the language
// status items by id, each with every text it had, and channels the output channels
// that are open. ui may hold what else the user does: trusted, folders, answer and
// pick, and collects what the evaluation shows.
function install({ config, folder, ui = {} }) {
  const commands = {};
  const errors = [];
  const messages = [];
  const terminals = [];
  const status = {};
  const channels = [];
  const terminalClosed = new EventEmitter();
  const user = { answer: () => undefined };
  const show = async (message, ...rest) => {
    const buttons = rest.filter((item) => typeof item === "string");
    const { detail = "" } = rest.find((item) => typeof item === "object") ?? {};
    messages.push({ message, detail, buttons });
    return user.answer(message, buttons);
  };
  const openChannel = () => {
    const channel = {
      append() {},
      appendLine() {},
      show: () => void (channel.shown = true),
      clear() {},
      dispose: () => void channels.splice(channels.indexOf(channel), 1),
    };
    channels.push(channel);
    return channel;
  };
  const statusItem = (id) => {
    const texts = [];
    status[id] = {
      texts,
      get text() {
        return texts.at(-1);
      },
      set text(text) {
        texts.push(text);
      },
      dispose() {},
    };
    return status[id];
  };
  const collection = { set() {}, delete() {}, clear() {}, dispose() {} };
  const api = {
    EventEmitter,
    Uri,
    LanguageStatusSeverity: { Information: 0, Warning: 1, Error: 2 },
    ConfigurationTarget: { Global: 1, Workspace: 2, WorkspaceFolder: 3 },
    version: "1.90.0",
    env: { appName: "test", language: "en" },
    extensions: { all: [] },
    commands: {
      registerCommand(name, run) {
        commands[name] = run;
        return disposable();
      },
      executeCommand: async (...args) => void (ui.executed ??= []).push(args),
    },
    languages: withDefaults({
      createDiagnosticCollection: () => collection,
      createLanguageStatusItem: statusItem,
      match: () => 1,
    }),
    window: withDefaults({
      createOutputChannel: openChannel,
      visibleTextEditors: [],
      tabGroups: { all: [], onDidChangeTabs: event },
      showErrorMessage: (message, ...rest) => {
        errors.push(message);
        return show(message, ...rest);
      },
      showInformationMessage: show,
      showWarningMessage: async (message, ...rest) => {
        (ui.asked ??= []).push(message);
        const answer = await ui.answer;
        return rest.includes(answer) ? answer : undefined;
      },
      showQuickPick: async (items) => (await items).find((item) => item.label === ui.pick),
      withProgress: (_, work) => work({}, { isCancellationRequested: false, onCancellationRequested: event }),
      onDidCloseTerminal: terminalClosed.event,
      createTerminal(options) {
        terminals.push({ options, show() {} });
        return terminals.at(-1);
      },
    }),
    workspace: withDefaults({
      get workspaceFolders() {
        return ui.folders ?? [{ uri: Uri.file(folder), name: "test", index: 0 }];
      },
      textDocuments: [],
      notebookDocuments: [],
      getConfiguration: () => ({
        get: (name) => config[name],
        inspect: (name) => ({
          globalValue: ui.userSettings?.[name],
          workspaceValue: ui.workspaceSettings?.[name],
        }),
        update: async (name, value, target) => {
          if (ui.readOnly) {
            throw new Error("the settings are read-only");
          }
          const settings = target === 1 ? "userSettings" : "workspaceSettings";
          (ui[settings] ??= {})[name] = value;
          config[name] = value;
          for (const listener of ui.configListeners ?? []) {
            listener({ affectsConfiguration: (section) => `nixls.${name}`.startsWith(section) });
          }
        },
      }),
      get isTrusted() {
        return ui.trusted ?? true;
      },
      onDidGrantWorkspaceTrust: (listener) => {
        ui.grantTrust = listener;
        return disposable();
      },
      onDidChangeConfiguration: (listener) => {
        (ui.configListeners ??= []).push(listener);
        return disposable();
      },
      registerTextDocumentContentProvider: (_, provider) => {
        ui.pages = provider;
        return disposable();
      },
      createFileSystemWatcher: () =>
        withDefaults({ onDidCreate: event, onDidChange: event, onDidDelete: event, dispose() {} }),
    }),
  };
  const vscode = new Proxy(api, {
    get(target, name) {
      if (!(name in target)) {
        // Enum members read as numbers.
        target[name] = new Proxy(class {}, {
          get: (cls, member) => (member in cls || typeof member !== "string" ? cls[member] : 1),
        });
      }
      return target[name];
    },
  });
  const load = Module._load;
  Module._load = function (request, ...rest) {
    return request === "vscode" ? vscode : load.call(this, request, ...rest);
  };
  return {
    commands,
    errors,
    messages,
    terminals,
    status,
    channels,
    user,
    closeTerminal: (t) => terminalClosed.fire(t),
    Uri,
  };
}

module.exports = { install };
