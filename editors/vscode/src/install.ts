import * as fs from "fs";
import * as os from "os";
import * as vscode from "vscode";

const dismissedKey = "nixls.installNixDismissed";
const installLabel = "Install Nix";

// installCommand returns the command that installs Nix on this machine, from
// https://nixos.org/download and https://github.com/NixOS/nix-installer. It is
// undefined where Nix does not run.
export function installCommand(
  platform: string,
  arch: string,
  systemd: boolean
): string | undefined {
  const known = arch === "x64" || arch === "arm64";
  if ((platform === "linux" && systemd && known) || (platform === "darwin" && arch === "arm64")) {
    return "curl --proto '=https' --tlsv1.2 -sSfL https://channels.nixos.org/nix-latest/nix-installer | sh -s -- install --enable-flakes";
  }
  const script = "curl --proto '=https' --tlsv1.2 -sSfL https://nixos.org/nix/install | sh -s --";
  switch (platform) {
    case "linux":
      // Without systemd nothing starts the Nix daemon.
      return `${script} --no-daemon`;
    case "darwin":
      return `${script} --daemon`;
  }
  return undefined;
}

function commandHere(): string | undefined {
  // This directory exists exactly when systemd runs the machine.
  return installCommand(process.platform, process.arch, fs.existsSync("/run/systemd/system"));
}

// canInstall says whether Nix runs on this kind of machine.
export function canInstall(): boolean {
  return commandHere() !== undefined;
}

// NixInstaller offers to install Nix. The user sees the command and agrees to it
// before anything runs, and it runs in a terminal, where it asks for a password.
export class NixInstaller {
  private offered = false;
  private terminal: vscode.Terminal | undefined;

  // restart starts a new server, which looks for Nix again.
  constructor(
    private readonly context: vscode.ExtensionContext,
    private readonly restart: () => Promise<void>
  ) {
    context.subscriptions.push(
      vscode.window.onDidCloseTerminal((closed) => {
        if (closed === this.terminal) {
          this.terminal = undefined;
          void this.restart();
        }
      })
    );
  }

  // missing tells the user that there is no Nix. message is what failed without
  // it, or empty at the start of the server. That one shows once per window.
  async missing(message: string): Promise<void> {
    if (message) {
      if ((await vscode.window.showErrorMessage(message, installLabel)) === installLabel) {
        await this.install();
      }
      return;
    }
    if (this.offered || this.context.globalState.get<boolean>(dismissedKey)) {
      return;
    }
    this.offered = true;
    const never = "Don't Show Again";
    const answer = await vscode.window.showInformationMessage(
      "Nix is not installed. nixls checks your files without it, but needs it to update flake inputs and hashes.",
      installLabel,
      never
    );
    if (answer === installLabel) {
      await this.install();
    } else if (answer === never) {
      await this.context.globalState.update(dismissedKey, true);
    }
  }

  async install(): Promise<void> {
    if (this.terminal) {
      this.terminal.show();
      return;
    }
    const command = commandHere();
    if (!command) {
      void vscode.window.showErrorMessage(
        "Nix does not run on Windows itself. Open your folder in WSL and install Nix there."
      );
      return;
    }
    const run = "Install";
    const answer = await vscode.window.showInformationMessage(
      "Install Nix on this machine?",
      {
        modal: true,
        detail: `This runs the official installer from nixos.org in a terminal. It may ask for your password.\n\n${command}`,
      },
      run
    );
    if (answer !== run || this.terminal) {
      return;
    }
    this.terminal = vscode.window.createTerminal({
      name: installLabel,
      cwd: os.homedir(),
      // Not the user's shell, which may read the command differently.
      shellPath: "/bin/sh",
      shellArgs: ["-c", `${command}; printf '\\nPress Enter to close this terminal. '; read -r _`],
    });
    this.terminal.show();
  }
}
