// A stand-in for the vscode module, which only exists inside the editor. It has
// what the extension and vscode-languageclient use to start and stop a server.
// Any other name is an empty class, so the client's feature modules load.
const Module = require("module");
const path = require("path");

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
    this.authority = "";
    this.path = path;
    this.fsPath = path;
  }
  toString() {
    return `${this.scheme}://${this.path}`;
  }
  static file(path) {
    return new Uri(path);
  }
  static from({ scheme, path }) {
    return Object.assign(new Uri(path), { scheme });
  }
  static joinPath(uri, ...parts) {
    return Uri.from({ scheme: uri.scheme, path: path.posix.join(uri.path, ...parts) });
  }
  static parse(text) {
    const [, scheme, rest] = /^(\w+):\/\/(.*)$/.exec(text);
    return Uri.from({ scheme, path: rest });
  }
}

class RelativePattern {
  constructor(base, pattern) {
    this.base = base.uri ?? base;
    this.pattern = pattern;
  }
}

const inside = (dir, file) => file === dir || file.startsWith(dir === "/" ? dir : `${dir}/`);

// match knows the two patterns that the extension uses, ** and *.
function match(selector, { languageId, uri }) {
  return [selector].flat().some(({ language, scheme, pattern }) => {
    if ((language && language !== languageId) || (scheme && scheme !== uri.scheme)) {
      return false;
    }
    if (!pattern) {
      return true;
    }
    const base = pattern.base.path;
    return pattern.pattern === "**" ? inside(base, uri.path) : path.posix.dirname(uri.path) === base;
  })
    ? 10
    : 0;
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
// that are open. ui may hold what else the user does: trusted, folders, answer (a
// button, or a function that gets the message) and pick, and collects what the evaluation shows. ui.folderSettings has the settings
// of a folder by its path. open, focus, setFolders and fileChanged do what a user or
// another program does.
function install({ config, folder, ui = {} }) {
  const commands = {};
  const errors = [];
  const messages = [];
  const terminals = [];
  const status = {};
  const channels = [];
  const terminalClosed = new EventEmitter();
  const opened = new EventEmitter();
  const focused = new EventEmitter();
  const foldersChanged = new EventEmitter();
  const fileChanges = new EventEmitter();
  const folders = () => ui.folders ?? [{ uri: Uri.file(folder), name: "test", index: 0 }];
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
    RelativePattern,
    LanguageStatusSeverity: { Information: 0, Warning: 1, Error: 2 },
    ConfigurationTarget: { Global: 1, Workspace: 2, WorkspaceFolder: 3 },
    version: "1.90.0",
    env: { appName: "test", language: "en" },
    extensions: { all: [] },
    commands: {
      registerCommand(name, run) {
        // Only the server's commands, as many tests never end the extension.
        if (name.startsWith("nix-lsp.") && commands[name]) {
          throw new Error(`command '${name}' already exists`);
        }
        commands[name] = run;
        return { dispose: () => name.startsWith("nix-lsp.") && delete commands[name] };
      },
      executeCommand: async (...args) => void (ui.executed ??= []).push(args),
    },
    languages: withDefaults({
      createDiagnosticCollection: () => collection,
      createLanguageStatusItem: statusItem,
      match,
      registerDocumentFormattingEditProvider: (selector, provider) => {
        const formatters = (ui.formatters ??= new Set());
        const formatter = { selector, provider };
        formatters.add(formatter);
        return { dispose: () => formatters.delete(formatter) };
      },
    }),
    window: withDefaults({
      createOutputChannel: openChannel,
      visibleTextEditors: [],
      get activeTextEditor() {
        return ui.editor;
      },
      onDidChangeActiveTextEditor: focused.event,
      tabGroups: { all: [], onDidChangeTabs: event },
      showErrorMessage: (message, ...rest) => {
        errors.push(message);
        return show(message, ...rest);
      },
      showInformationMessage: show,
      showWarningMessage: async (message, ...rest) => {
        (ui.asked ??= []).push(message);
        const answer = await (typeof ui.answer === "function" ? ui.answer(message) : ui.answer);
        return rest.includes(answer) ? answer : undefined;
      },
      showQuickPick: async (items, { title }) => {
        (ui.picks ??= []).push({ title, labels: (await items).map(({ label }) => label) });
        return (await items).find((item) => [ui.pick].flat().includes(item.label));
      },
      withProgress: (_, work) => work({}, { isCancellationRequested: false, onCancellationRequested: event }),
      onDidCloseTerminal: terminalClosed.event,
      createTerminal(options) {
        terminals.push({ options, show() {} });
        return terminals.at(-1);
      },
    }),
    workspace: withDefaults({
      get workspaceFolders() {
        return folders();
      },
      getWorkspaceFolder: (uri) =>
        folders()
          .filter((one) => one.uri.scheme === uri.scheme && inside(one.uri.path, uri.path))
          .sort((a, b) => b.uri.path.length - a.uri.path.length)[0],
      onDidChangeWorkspaceFolders: foldersChanged.event,
      get textDocuments() {
        return ui.documents ?? [];
      },
      onDidOpenTextDocument: opened.event,
      notebookDocuments: [],
      getConfiguration: (_, resource) => ({
        get: (name) => ui.folderSettings?.[resource?.path]?.[name] ?? config[name],
        inspect: (name) => ({
          globalValue: ui.userSettings?.[name],
          workspaceValue: ui.workspaceSettings?.[name],
          workspaceFolderValue: ui.folderSettings?.[resource?.path]?.[name],
        }),
        update: async (name, value, target) => {
          if (ui.readOnly) {
            throw new Error("the settings are read-only");
          }
          if (target === 3) {
            ((ui.folderSettings ??= {})[resource.path] ??= {})[name] = value;
          } else {
            const settings = target === 1 ? "userSettings" : "workspaceSettings";
            (ui[settings] ??= {})[name] = value;
            config[name] = value;
          }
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
      // The patterns are all **/ and the end of a path.
      createFileSystemWatcher: (glob) => {
        const end = glob.replace(/^\*\*\/\*?/, "");
        const onDidChange = (listener) => fileChanges.event((uri) => uri.path.endsWith(end) && listener(uri));
        return withDefaults({ onDidCreate: event, onDidChange, onDidDelete: event, dispose() {} });
      },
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
    // open returns the document and has it in the active editor.
    open(uri, languageId = "nix") {
      const text = "{ }\n";
      const document = { uri, languageId, version: 1, getText: () => text };
      ui.documents = [...(ui.documents ?? []), document];
      opened.fire(document);
      this.focus(document);
      return document;
    },
    focus(document) {
      ui.editor = document && { document };
      focused.fire(ui.editor);
    },
    setFolders(now) {
      ui.folders = now;
      foldersChanged.fire({});
    },
    fileChanged: (uri) => fileChanges.fire(uri),
    match,
    Uri,
  };
}

module.exports = { install };
