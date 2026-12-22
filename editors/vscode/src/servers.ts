import * as path from "path";
import * as vscode from "vscode";
import { DocumentSelector, LanguageClientOptions, Middleware } from "vscode-languageclient/node";
import { Area, Root, areaOf, covers, overlaps, rootFor, roots, several } from "./folders";
import { Merger, named } from "./messages";
import { Session } from "./session";
import { EvalState, ServerStatus, Status } from "./status";

// servers.ts runs one server for each folder of the window. With one folder the
// server starts with the extension and reads every Nix file. With several, each
// starts when the first Nix file of its folder opens, to save memory. The server of
// the first folder also gets the files that are in no folder.

export class Server {
  session: Session | undefined;
  // Guards against overlapping restarts: a second one while the old server is
  // still stopping just returns. It does not cover the start of the new server, so
  // a server that hangs there can be restarted too.
  stopping = false;
  // The directories outside of every folder that it reads too.
  readonly areas: Area[] = [];

  constructor(
    readonly root: Root,
    // Whether it reads every Nix file, as the only server.
    readonly alone: boolean,
    readonly first: boolean,
    readonly status: ServerStatus
  ) {}

  // name returns the name of the folder, or nothing if there is no other one.
  get name(): string | undefined {
    const { folder } = this.root;
    if (!folder || !several()) {
      return undefined;
    }
    const alike = roots().filter((root) => root.folder?.name === folder.name);
    return alike.length > 1 ? folder.uri.fsPath : folder.name;
  }

  // says adds the name of the folder to a message.
  says(message: string): string {
    return named(message, this.name ? [this.name] : []);
  }
}

// What the servers need from the rest of the extension.
export interface Setup {
  status: Status;
  output: vscode.OutputChannel;
  // blocked says why no server may run in this window, if that is so.
  blocked(): { reason: string; command?: vscode.Command } | undefined;
  program(): { command: string; configured: boolean };
  initializationOptions(folder: vscode.WorkspaceFolder | undefined): object;
  nixMissing(message: string): Promise<void>;
  onReady(server: Server): void;
}

export class Servers implements vscode.Disposable {
  private readonly all = new Map<string, Server>();
  private readonly leaving = new Set<Promise<void>>();
  private readonly commands = new Map<string, vscode.Disposable>();
  private readonly listeners: vscode.Disposable[];
  private readonly merger = new Merger();
  private watchers: vscode.FileSystemWatcher[] = [];
  private started = false;
  private syncing = 0;
  // Keeps a restart that is still stopping the old server from starting a new one
  // after the end, which nothing would stop.
  private closed = false;

  constructor(private readonly setup: Setup) {
    this.listeners = [
      vscode.workspace.onDidOpenTextDocument((document) => this.opened(document)),
      vscode.workspace.onDidChangeWorkspaceFolders(() => void this.sync()),
      vscode.window.onDidChangeActiveTextEditor(() => this.follow()),
    ];
  }

  // start starts what the open files need, or shows why nothing may run.
  start(): void {
    const problem = this.setup.blocked();
    if (problem) {
      this.setup.status.off(problem.reason, problem.command);
      return;
    }
    if (!this.started) {
      this.started = true;
      // Watch every .nix file plus flake.lock so external changes (branch switches,
      // git operations, out-of-editor edits, `nix flake lock`) reach the server as
      // workspace/didChangeWatchedFiles and refresh diagnostics.
      //
      // The **/.git/index watcher is load-bearing: a terminal `git add`/commit
      // mutates .git/index (not any .nix file), so without this watcher the server
      // never learns the tracked set changed and an untracked-import warning would
      // linger until an edit or restart. VS Code's default files.watcherExclude does
      // NOT exclude .git/index, so this watcher does fire; the server maps the event
      // to a git-state refresh rather than to a workspace .nix file.
      this.watchers = ["**/*.nix", "**/flake.lock", "**/.git/index"].map((glob) =>
        vscode.workspace.createFileSystemWatcher(glob)
      );
    }
    if (!several()) {
      this.ensure(roots()[0]);
    }
    vscode.workspace.textDocuments.forEach((document) => this.opened(document));
    this.follow();
  }

  // running returns the servers that were started, also those that failed since.
  running(): Server[] {
    return [...this.all.values()];
  }

  // pick returns the server for a command: the one of the active editor, or else the
  // one that the user chooses. It returns nothing if the user chooses none.
  async pick(): Promise<Server | undefined> {
    let root = several() ? this.activeRoot() : roots()[0];
    if (!root) {
      const items = roots().map((root) => ({
        label: root.folder?.name ?? "",
        description: root.folder?.uri.fsPath,
        root,
      }));
      root = (await vscode.window.showQuickPick(items, { title: "Folder for this nixls command" }))?.root;
    }
    return root && this.ensure(root);
  }

  async restart(server: Server): Promise<void> {
    if (server.stopping || this.setup.blocked()) {
      return;
    }
    server.stopping = true;
    try {
      await server.session?.stop();
    } finally {
      server.stopping = false;
    }
    if (this.closed || this.all.get(server.root.key) !== server) {
      return;
    }
    const session = this.launch(server);
    try {
      await session.started;
      vscode.window.setStatusBarMessage(server.says("nixls: server restarted"), 3000);
    } catch {
      // onFailure reports it, unless a later restart replaced this one.
    }
  }

  async restartAll(): Promise<void> {
    await Promise.all(this.running().map((server) => this.restart(server)));
  }

  async stop(): Promise<void> {
    this.closed = true;
    this.running().forEach((server) => this.leave(server));
    await Promise.all(this.leaving);
  }

  dispose(): void {
    for (const item of [...this.listeners, ...this.commands.values(), ...this.watchers]) {
      item.dispose();
    }
  }

  // sync follows the folders of the window.
  private async sync(): Promise<void> {
    const blocked = this.setup.blocked() !== undefined;
    const wanted = roots();
    this.syncing++;
    for (const server of this.running()) {
      if (blocked || !fits(server, wanted)) {
        this.leave(server);
      }
    }
    // Two servers for one file would show everything twice.
    await Promise.all(this.leaving);
    this.syncing--;
    if (!this.closed && this.syncing === 0) {
      this.start();
    }
  }

  private leave(server: Server): void {
    this.all.delete(server.root.key);
    const stopped = server.session?.stop() ?? Promise.resolve();
    this.leaving.add(stopped);
    void stopped.then(() => this.leaving.delete(stopped));
  }

  private opened(document: vscode.TextDocument): void {
    if (!this.started || document.languageId !== "nix") {
      return;
    }
    const { uri } = document;
    const root = rootFor(uri);
    const server = root && this.ensure(root);
    // Only the first server gets files that are in no folder.
    if (!server || server.alone || uri.scheme !== "file" || vscode.workspace.getWorkspaceFolder(uri)) {
      return;
    }
    if (!server.areas.some((area) => covers(area, uri))) {
      const area = areaOf(uri);
      server.areas.push(area);
      // Not during the event that the file was opened, because the client hears of
      // it too and would then open the file twice.
      const { session } = server;
      queueMicrotask(() => session?.serve(areaSelector(area)));
    }
  }

  // ensure returns the server of root, and starts it if there is none.
  private ensure(root: Root): Server | undefined {
    const known = this.all.get(root.key);
    if (known || !this.started || this.closed || this.syncing > 0 || this.setup.blocked()) {
      return known;
    }
    const first = roots()[0].key === root.key;
    const server = new Server(root, !several(), first, new ServerStatus(this.setup.status));
    this.all.set(root.key, server);
    this.launch(server);
    this.follow();
    return server;
  }

  // launch starts a fresh server. It reads nixls.serverPath anew, so a rebuilt
  // server or a changed path takes effect without a reload of the window.
  private launch(server: Server): Session {
    const { status, root } = server;
    const { command, configured } = this.setup.program();
    status.starting();
    const options: LanguageClientOptions = {
      documentSelector: selector(server),
      workspaceFolder: root.folder,
      // The client puts its own listeners on the watchers and never disposes them,
      // so they serve every server.
      synchronize: { fileEvents: this.watchers },
      outputChannel: this.setup.output,
      // A function, because the client asks again when it restarts a server that
      // crashed. The user may have turned evaluation off since the first start.
      initializationOptions: () => this.setup.initializationOptions(root.folder),
      middleware: this.middleware(server),
    };
    const session = new Session(command, root.folder?.uri, options, {
      onState: (state) => {
        if (state === "starting") {
          status.starting();
        } else {
          status.ready();
          this.setup.onReady(server);
        }
      },
      onFailure: (reason) => {
        status.stopped(reason);
        void this.reportFailure(server, reason, configured);
      },
      onCommands: (names) => this.addCommands(names),
    });
    server.session = session;
    server.areas.forEach((area) => session.serve(areaSelector(area)));
    session.onNotification("nixls/evalState", (state: EvalState) => status.evaluation(state));
    session.onNotification("nixls/nixMissing", ({ message }: { message: string }) =>
      message
        ? this.merger.show(message, server, (text) => this.setup.nixMissing(text))
        : this.setup.nixMissing("")
    );
    if (!server.alone) {
      session.onNotification("window/showMessage", ({ type, message }: { type: number; message: string }) =>
        this.merger.show(message, server, (text) => void showFor(type)(text))
      );
    }
    return session;
  }

  private middleware(server: Server): Middleware {
    const { root, status } = server;
    return {
      handleWorkDoneProgress: status.progress,
      workspace: {
        // The settings of the folder, where they differ from those of the window.
        configuration: (params, token, next) =>
          next(
            { items: params.items.map((item) => ({ scopeUri: root.folder?.uri.toString(), ...item })) },
            token
          ),
        // Every server hears of every file, and evaluates again after a change. So
        // each gets only its own.
        didChangeWatchedFile: async (event, next) => {
          if (rootFor(vscode.Uri.parse(event.uri))?.key === root.key) {
            await next(event);
          }
        },
      },
    };
  }

  private async reportFailure(server: Server, reason: string, configured: boolean): Promise<void> {
    const again = "Restart Server";
    const settings = "Open Settings";
    const log = "Show Output";
    let answer: string | undefined;
    const message = `nixls: ${reason}.${configured ? " The setting nixls.serverPath names this server." : ""}`;
    const failed = await this.merger.show(message, server, async (text) => {
      answer = await vscode.window.showErrorMessage(text, again, configured ? settings : log);
    });
    if (answer === again) {
      await Promise.all(
        failed.filter((one) => this.all.get(one.root.key) === one).map((one) => this.restart(one))
      );
    } else if (answer === settings) {
      await vscode.commands.executeCommand("workbench.action.openSettings", "nixls.serverPath");
    } else if (answer === log) {
      this.setup.output.show();
    }
  }

  // addCommands adds the commands of the server to VS Code, once for all servers.
  private addCommands(names: string[]): void {
    for (const name of names) {
      if (!this.closed && !this.commands.has(name)) {
        this.commands.set(
          name,
          vscode.commands.registerCommand(name, async (...args) => {
            const uri = subject(args[0]);
            const root = uri && rootFor(uri);
            const server = root ? this.ensure(root) : await this.pick();
            return server?.session?.executeShown(name, args);
          })
        );
      }
    }
  }

  private activeRoot(): Root | undefined {
    const document = vscode.window.activeTextEditor?.document;
    if (!document) {
      return undefined;
    }
    // A file such as the user's settings.json says nothing about a folder.
    const telling = document.languageId === "nix" || vscode.workspace.getWorkspaceFolder(document.uri);
    return telling ? rootFor(document.uri) : undefined;
  }

  // follow shows the status of the server that reads the active editor.
  private follow(): void {
    if (!this.started || this.setup.blocked()) {
      return;
    }
    const document = vscode.window.activeTextEditor?.document;
    let root: Root | undefined;
    if (!several()) {
      root = roots()[0];
    } else if (document?.languageId === "nix") {
      root = rootFor(document.uri);
      if (!root) {
        this.setup.status.off("it reads only files on disk");
      }
    }
    const server = root && this.all.get(root.key);
    if (server) {
      this.setup.status.show(server.status);
    }
  }
}

// fits reports whether a running server can stay when the folders are now wanted.
function fits(server: Server, wanted: Root[]): boolean {
  if (!wanted.some(({ key }) => key === server.root.key)) {
    return false;
  }
  if (wanted.length === 1 && server.alone) {
    return true;
  }
  return (
    !server.alone &&
    server.first === (wanted[0].key === server.root.key) &&
    !server.areas.some((area) => wanted.some(({ folder }) => folder && overlaps(area, folder.uri)))
  );
}

// selector leaves out files that were never saved, because the server refuses every
// request about a file that is not on disk.
function selector({ root, alone }: Server): DocumentSelector {
  if (alone || !root.folder) {
    return [{ scheme: "file", language: "nix" }];
  }
  return within(root.folder.uri, "**");
}

function areaSelector({ dir, deep }: Area): DocumentSelector {
  return within(dir, deep ? "**" : "*");
}

// within does not write the directory into the pattern, where the characters [ and {
// would mean something else. The client passes the pattern on to VS Code, though its
// types only know text.
function within(dir: vscode.Uri, glob: string): DocumentSelector {
  const filter: vscode.DocumentFilter = {
    scheme: "file",
    language: "nix",
    pattern: new vscode.RelativePattern(dir, glob),
  };
  return [filter as { scheme: string; language: string }];
}

// subject returns the file that a command of the server is about, if its first
// argument says so.
function subject(argument: unknown): vscode.Uri | undefined {
  if (typeof argument === "string") {
    return path.isAbsolute(argument) ? vscode.Uri.file(argument) : undefined;
  }
  const uri = (argument as { uri?: unknown } | undefined | null)?.uri;
  return typeof uri === "string" ? vscode.Uri.parse(uri) : undefined;
}

function showFor(type: number): (message: string) => Thenable<unknown> {
  const { showErrorMessage, showWarningMessage, showInformationMessage } = vscode.window;
  return type === 1 ? showErrorMessage : type === 2 ? showWarningMessage : showInformationMessage;
}
