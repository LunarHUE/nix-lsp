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
// of a folder by its path. open, edit, close, focus, setFolders, fileCreated,
// fileChanged and fileDeleted do what a user or another program does.
function install({ config, folder, ui = {} }) {
  const commands = {};
  const errors = [];
  const messages = [];
  const terminals = [];
  const status = {};
  const channels = [];
  const terminalClosed = new EventEmitter();
  const opened = new EventEmitter();
  const closed = new EventEmitter();
  const edited = new EventEmitter();
  const focused = new EventEmitter();
  const foldersChanged = new EventEmitter();
  const fileEvents = new EventEmitter();
  const folders = () => ui.folders ?? [{ uri: Uri.file(folder), name: "test", index: 0 }];
  const folderOf = (uri) =>
    folders()
      .filter((one) => one.uri.scheme === uri.scheme && inside(one.uri.path, uri.path))
      .sort((a, b) => b.uri.path.length - a.uri.path.length)[0];
  // The settings of the folder that holds a file or directory.
  const settingsAt = (resource) => resource && (folderOf(resource)?.uri ?? resource).path;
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
  const collect = (name) => (selector, provider) => {
    const all = (ui[name] ??= new Set());
    const one = { selector, provider };
    all.add(one);
    return { dispose: () => all.delete(one) };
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
      registerDocumentFormattingEditProvider: collect("formatters"),
      registerHoverProvider: collect("hovers"),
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
      getWorkspaceFolder: folderOf,
      onDidChangeWorkspaceFolders: foldersChanged.event,
      get textDocuments() {
        return ui.documents ?? [];
      },
      onDidOpenTextDocument: opened.event,
      onDidCloseTextDocument: closed.event,
      onDidChangeTextDocument: edited.event,
      notebookDocuments: [],
      getConfiguration: (_, resource) => ({
        get: (name) => ui.folderSettings?.[settingsAt(resource)]?.[name] ?? config[name],
        inspect: (name) => ({
          globalValue: ui.userSettings?.[name],
          workspaceValue: ui.workspaceSettings?.[name],
          workspaceFolderValue: ui.folderSettings?.[settingsAt(resource)]?.[name],
        }),
        update: async (name, value, target) => {
          if (ui.readOnly) {
            throw new Error("the settings are read-only");
          }
          if (target === 3) {
            ((ui.folderSettings ??= {})[settingsAt(resource)] ??= {})[name] = value;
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
      // A pattern is **, or **/ and the end of a path, for files in the folders. Or it
      // is the name of one file with its directory, which may be anywhere.
      createFileSystemWatcher: (glob, noCreate, noChange, noDelete) => {
        const end = typeof glob === "string" && glob.replace(/^\*\*\/?\*?/, glob.includes("*.") ? "" : "/");
        const matches = (uri) =>
          glob === "**"
            ? folderOf(uri) !== undefined
            : typeof glob === "string"
              ? folderOf(uri) !== undefined && uri.path.endsWith(end)
              : uri.path === `${glob.base.path}/${glob.pattern}`;
        const listeners = [];
        const on = (type, ignored) => (listener, self) => {
          const one = fileEvents.event((event) => {
            if (!ignored && event.type === type && matches(event.uri)) {
              listener.call(self, event.uri);
            }
          });
          listeners.push(one);
          return one;
        };
        const watcher = {
          glob,
          onDidCreate: on("create", noCreate),
          onDidChange: on("change", noChange),
          onDidDelete: on("delete", noDelete),
          dispose() {
            listeners.forEach((one) => one.dispose());
            ui.watchers?.delete(watcher);
          },
        };
        (ui.watchers ??= new Set()).add(watcher);
        return watcher;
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
    edit(document) {
      document.version++;
      edited.fire({ document, contentChanges: [{}] });
    },
    close(document) {
      ui.documents = ui.documents.filter((one) => one !== document);
      closed.fire(document);
      if (ui.editor?.document === document) {
        this.focus(undefined);
      }
    },
    focus(document) {
      ui.editor = document && { document };
      focused.fire(ui.editor);
    },
    setFolders(now) {
      ui.folders = now;
      foldersChanged.fire({});
    },
    fileCreated: (uri) => fileEvents.fire({ type: "create", uri }),
    fileChanged: (uri) => fileEvents.fire({ type: "change", uri }),
    fileDeleted: (uri) => fileEvents.fire({ type: "delete", uri }),
    match,
    Uri,
  };
}

module.exports = { install };
