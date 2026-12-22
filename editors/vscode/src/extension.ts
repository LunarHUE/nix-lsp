import * as fs from "fs";
import * as vscode from "vscode";
import { evalSettings, registerEvaluation } from "./evaluation";
import { NixInstaller, canInstall } from "./install";
import { Session } from "./session";
import { Status } from "./status";

let session: Session | undefined;
// stopping guards against overlapping restarts: a second invocation while the
// old server is still stopping just returns. It does not cover the start of the
// new server, so a server that hangs there can be restarted too.
let stopping = false;
// closed keeps a restart that is still stopping the old server from starting a
// new one after deactivate, which nothing would stop.
let closed = false;

// The server reads these only when it starts.
const startSettings = ["nixls.serverPath", "nixls.optionsPath", "nixls.packagesPath"];

// bundledServerPath returns the platform binary shipped inside the extension
// (bin/nixls[.exe] in platform-specific VSIX packages), or undefined in a dev
// checkout where no binary is bundled.
function bundledServerPath(context: vscode.ExtensionContext): string | undefined {
  const exe = process.platform === "win32" ? "nixls.exe" : "nixls";
  const p = vscode.Uri.joinPath(context.extensionUri, "bin", exe).fsPath;
  return fs.existsSync(p) ? p : undefined;
}

// serverCommand returns the program to run: an explicit nixls.serverPath (anything
// but the default "nixls"), then the binary bundled in the VSIX, then PATH lookup.
function serverCommand(context: vscode.ExtensionContext): { command: string; configured: boolean } {
  const path = vscode.workspace.getConfiguration("nixls").get<string>("serverPath")?.trim();
  if (path && path !== "nixls") {
    return { command: path, configured: true };
  }
  return { command: bundledServerPath(context) ?? "nixls", configured: false };
}

// initializationOptions gives the server its settings. The paths name a local
// dataset for options or packages, "off", or nothing to download the one for the
// locked nixpkgs channel.
function initializationOptions(context: vscode.ExtensionContext): object {
  const config = vscode.workspace.getConfiguration("nixls");
  return {
    optionsPath: config.get<string>("optionsPath") ?? "",
    packagesPath: config.get<string>("packagesPath") ?? "",
    installNix: canInstall(),
    eval: evalSettings(context),
  };
}

const trust: vscode.Command = { command: "workbench.trust.manage", title: "Manage Trust" };

// blocked says why no server may run in this window, if that is so. The server
// runs git in the workspace, whose .git/config can name programs to run. So
// nothing starts before the user trusts the workspace.
function blocked(): { reason: string; command?: vscode.Command } | undefined {
  if (!vscode.workspace.isTrusted) {
    return { reason: "it starts when you trust this workspace", command: trust };
  }
  const folders = vscode.workspace.workspaceFolders ?? [];
  if (folders.length > 0 && folders.every(({ uri }) => uri.scheme !== "file")) {
    return { reason: "it needs a folder on disk, and this one is virtual" };
  }
  return undefined;
}

export function activate(context: vscode.ExtensionContext): void {
  closed = false;
  const status = new Status(context);
  // One channel for all servers, so a restart keeps what the last one said.
  const output = vscode.window.createOutputChannel("nixls");

  // The palette and the walkthrough offer commands before the server may run, so
  // every command exists from the start and says what is missing.
  const command = (name: string, work: () => Promise<void>) =>
    vscode.commands.registerCommand(`nixls.${name}`, async () => {
      const problem = blocked();
      if (problem) {
        const buttons = problem.command ? [problem.command.title] : [];
        const answer = await vscode.window.showWarningMessage(`nixls is off: ${problem.reason}.`, ...buttons);
        if (answer && problem.command) {
          await vscode.commands.executeCommand(problem.command.command);
        }
        return;
      }
      try {
        await work();
      } catch (err) {
        vscode.window.showErrorMessage(`nixls: ${err instanceof Error ? err.message : err}`);
      }
    });

  let watchers: vscode.FileSystemWatcher[] = [];

  // launch starts a fresh server. It reads nixls.serverPath anew, so a rebuilt
  // server or a changed path takes effect without a reload of the window.
  const launch = (): Session => {
    status.starting();
    const { command: program, configured } = serverCommand(context);
    const created = new Session(
      program,
      {
        documentSelector: [
          { scheme: "file", language: "nix" },
          { scheme: "untitled", language: "nix" },
        ],
        // The client puts its own listeners on the watchers and never disposes
        // them, so they serve every server.
        synchronize: { fileEvents: watchers },
        outputChannel: output,
        // A function, because the client asks again when it restarts a server that
        // crashed. The user may have turned evaluation off since the first start.
        initializationOptions: () => initializationOptions(context),
        middleware: { handleWorkDoneProgress: status.progress },
      },
      {
        onState: (state) => {
          if (state === "starting") {
            status.starting();
          } else {
            status.ready();
            evaluationReady();
          }
        },
        onFailure: (reason) => {
          status.stopped(reason);
          void reportFailure(reason, configured);
        },
      }
    );
    created.onNotification("nixls/nixMissing", ({ message }: { message: string }) =>
      installer.missing(message)
    );
    return created;
  };

  const restart = async () => {
    if (stopping || blocked()) {
      return;
    }
    stopping = true;
    try {
      await session?.stop();
    } finally {
      stopping = false;
    }
    if (closed) {
      return;
    }
    const next = launch();
    session = next;
    try {
      await next.started;
      vscode.window.setStatusBarMessage("nixls: server restarted", 3000);
    } catch {
      // onFailure reports it, unless a later restart replaced this one.
    }
  };

  const reportFailure = async (reason: string, configured: boolean) => {
    const again = "Restart Server";
    const settings = "Open Settings";
    const log = "Show Output";
    const answer = await vscode.window.showErrorMessage(
      `nixls: ${reason}.${configured ? " The setting nixls.serverPath names this server." : ""}`,
      again,
      configured ? settings : log
    );
    if (answer === again) {
      await restart();
    } else if (answer === settings) {
      await vscode.commands.executeCommand("workbench.action.openSettings", "nixls.serverPath");
    } else if (answer === log) {
      output.show();
    }
  };

  const installer = new NixInstaller(context, restart);
  const evaluationReady = registerEvaluation(context, status, () => session, command);

  let offered = false;
  context.subscriptions.push(
    output,
    command("restart", restart),
    command("installNix", () => installer.install()),
    vscode.commands.registerCommand("nixls.showOutput", () => output.show()),
    vscode.workspace.onDidChangeConfiguration(async (event) => {
      if (offered || !session || !startSettings.some((name) => event.affectsConfiguration(name))) {
        return;
      }
      // Asked, not done: a changed file of the repository may name a new program.
      offered = true;
      const now = "Restart Server";
      const answer = await vscode.window.showInformationMessage(
        "nixls uses the changed settings after a restart of its server.",
        now
      );
      offered = false;
      if (answer === now) {
        await restart();
      }
    })
  );

  const start = () => {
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
    watchers = ["**/*.nix", "**/flake.lock", "**/.git/index"].map((glob) =>
      vscode.workspace.createFileSystemWatcher(glob)
    );
    context.subscriptions.push(...watchers);
    session = launch();
  };

  const problem = blocked();
  if (!problem) {
    start();
    return;
  }
  status.off(problem.reason, problem.command);
  context.subscriptions.push(
    vscode.workspace.onDidGrantWorkspaceTrust(() => {
      const left = blocked();
      if (left) {
        status.off(left.reason, left.command);
      } else {
        start();
      }
    })
  );
}

export function deactivate(): Thenable<void> | undefined {
  closed = true;
  return session?.stop();
}
