import * as fs from "fs";
import * as vscode from "vscode";
import { evalSettings, registerEvaluation } from "./evaluation";
import { NixInstaller, canInstall } from "./install";
import { Server, Servers } from "./servers";
import { Status } from "./status";

let servers: Servers | undefined;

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
function initializationOptions(
  context: vscode.ExtensionContext,
  folder: vscode.WorkspaceFolder | undefined
): object {
  const config = vscode.workspace.getConfiguration("nixls");
  return {
    optionsPath: config.get<string>("optionsPath") ?? "",
    packagesPath: config.get<string>("packagesPath") ?? "",
    installNix: canInstall(),
    evalState: true,
    eval: evalSettings(context, folder),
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
      await work();
    });
  const folderCommand = (name: string, work: (server: Server) => Promise<void>) =>
    command(name, async () => {
      const server = await all.pick();
      try {
        if (server) {
          await work(server);
        }
      } catch (err) {
        vscode.window.showErrorMessage(server!.says(`nixls: ${err instanceof Error ? err.message : err}`));
      }
    });

  const all: Servers = new Servers({
    status,
    output,
    blocked,
    program: () => serverCommand(context),
    initializationOptions: (folder) => initializationOptions(context, folder),
    nixMissing: (message) => installer.missing(message),
    onReady: (server) => evaluationReady(server),
  });
  servers = all;
  const installer: NixInstaller = new NixInstaller(context, () => all.restartAll());
  const evaluationReady = registerEvaluation(context, () => all.running(), folderCommand);

  let offered = false;
  context.subscriptions.push(
    output,
    all,
    command("restart", async () => {
      const before = all.running();
      const server = await all.pick();
      // The pick itself starts a server that did not run yet.
      if (server && before.includes(server)) {
        await all.restart(server);
      }
    }),
    command("installNix", () => installer.install()),
    vscode.commands.registerCommand("nixls.showOutput", () => output.show()),
    vscode.workspace.onDidChangeConfiguration(async (event) => {
      if (
        offered ||
        all.running().length === 0 ||
        !startSettings.some((name) => event.affectsConfiguration(name))
      ) {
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
        await all.restartAll();
      }
    }),
    vscode.workspace.onDidGrantWorkspaceTrust(() => all.start())
  );
  all.start();
}

export function deactivate(): Thenable<void> | undefined {
  return servers?.stop();
}
