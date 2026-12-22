import * as fs from "fs";
import * as vscode from "vscode";
import { LanguageClientOptions } from "vscode-languageclient/node";
import { evalSettings, registerEvaluation } from "./evaluation";
import { NixInstaller, canInstall } from "./install";
import { Session } from "./session";

let session: Session | undefined;
// stopping guards against overlapping restarts: a second invocation while the
// old server is still stopping just returns. It does not cover the start of the
// new server, so a server that hangs there can be restarted too.
let stopping = false;

// bundledServerPath returns the platform binary shipped inside the extension
// (bin/nixls[.exe] in platform-specific VSIX packages), or undefined in a dev
// checkout where no binary is bundled.
function bundledServerPath(context: vscode.ExtensionContext): string | undefined {
  const exe = process.platform === "win32" ? "nixls.exe" : "nixls";
  const p = vscode.Uri.joinPath(context.extensionUri, "bin", exe).fsPath;
  return fs.existsSync(p) ? p : undefined;
}

// createSession starts a fresh server, reading nixls.serverPath anew on every
// call so a rebuilt ./nixls or a changed serverPath is picked up on restart
// without a window reload. watchers are created once in activate and passed in
// so they survive a stop: the client hooks fresh change listeners onto them on
// each start and disposes only those listeners on stop, never the watchers
// themselves.
function createSession(
  context: vscode.ExtensionContext,
  watchers: vscode.FileSystemWatcher[],
  installer: NixInstaller
): Session {
  const nixlsConfig = vscode.workspace.getConfiguration("nixls");
  const configured = nixlsConfig.get<string>("serverPath");
  // Resolution order: an explicit nixls.serverPath (anything but the default
  // "nixls") wins, then the binary bundled in the VSIX, then PATH lookup.
  let command = "nixls";
  if (configured && configured.trim().length > 0 && configured !== "nixls") {
    command = configured;
  } else {
    command = bundledServerPath(context) ?? "nixls";
  }

  // nixls.optionsPath / nixls.packagesPath forward to the server as
  // initializationOptions: a local dataset file for NixOS option / package
  // hover, "off" to disable, or empty to auto-download and cache for the
  // locked nixpkgs channel.
  const optionsPath = nixlsConfig.get<string>("optionsPath") ?? "";
  const packagesPath = nixlsConfig.get<string>("packagesPath") ?? "";

  const clientOptions: LanguageClientOptions = {
    documentSelector: [
      { scheme: "file", language: "nix" },
      { scheme: "untitled", language: "nix" },
    ],
    synchronize: {
      fileEvents: watchers,
    },
    initializationOptions: {
      optionsPath,
      packagesPath,
      installNix: canInstall(),
      eval: evalSettings(context),
    },
  };

  // The server speaks LSP/JSON-RPC over stdio; no arguments are required to
  // start it. Point nixls.serverPath at your built ./nixls binary.
  const created = new Session(command, clientOptions);
  created.onNotification("nixls/nixMissing", ({ message }: { message: string }) =>
    installer.missing(message)
  );
  return created;
}

// The server runs git in the workspace, whose .git/config can name programs to
// run. So nothing starts before the user trusts the workspace.
export function activate(context: vscode.ExtensionContext): void {
  if (vscode.workspace.isTrusted) {
    start(context);
    return;
  }
  context.subscriptions.push(vscode.workspace.onDidGrantWorkspaceTrust(() => start(context)));
}

function start(context: vscode.ExtensionContext): void {
  // Watch every .nix file plus flake.lock so external changes (branch switches,
  // git operations, out-of-editor edits, `nix flake lock`) reach the server as
  // workspace/didChangeWatchedFiles and refresh diagnostics. Created once and
  // reused across restarts; the client never disposes caller-provided watchers.
  //
  // The **/.git/index watcher is load-bearing: a terminal `git add`/commit
  // mutates .git/index (not any .nix file), so without this watcher the server
  // never learns the tracked set changed and an untracked-import warning would
  // linger until an edit or restart. VS Code's default files.watcherExclude does
  // NOT exclude .git/index, so this watcher does fire; the server maps the event
  // to a git-state refresh rather than to a workspace .nix file.
  const watchers = [
    vscode.workspace.createFileSystemWatcher("**/*.nix"),
    vscode.workspace.createFileSystemWatcher("**/flake.lock"),
    vscode.workspace.createFileSystemWatcher("**/.git/index"),
  ];
  context.subscriptions.push(...watchers);

  // A failed start (e.g. binary not found) surfaces in the "nixls" output
  // channel. deactivate stops the server.
  const installer = new NixInstaller(context, () => restart());
  session = createSession(context, watchers, installer);
  registerEvaluation(context, () => session);

  // restart re-reads configuration and swaps in a fresh server, so a
  // rebuilt binary or a changed nixls.serverPath takes effect without reloading
  // the window.
  const restart = async () => {
    if (stopping) {
      return;
    }
    stopping = true;
    try {
      await session?.stop();
    } finally {
      stopping = false;
    }
    const next = createSession(context, watchers, installer);
    session = next;
    try {
      await next.started;
      vscode.window.setStatusBarMessage("nixls: server restarted", 3000);
    } catch (err) {
      // A later restart replaced this one, which is not a failure.
      if (session === next) {
        vscode.window.showErrorMessage(
          `nixls: failed to restart server: ${err}`
        );
      }
    }
  };
  context.subscriptions.push(
    vscode.commands.registerCommand("nixls.restart", restart),
    vscode.commands.registerCommand("nixls.installNix", () => installer.install())
  );
}

export function deactivate(): Thenable<void> | undefined {
  return session?.stop();
}
