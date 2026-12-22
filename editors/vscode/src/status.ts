import * as vscode from "vscode";
import { Middleware } from "vscode-languageclient/node";

// status.ts shows what nixls does in the language status of a Nix file, the {}
// button in the status bar. One line is about the server, one about evaluation.

// The server's tokens for the progress of its first pass over the workspace.
const indexing = "nix-lsp/indexing/";

const kinds: Record<string, string> = {
  nixosConfigurations: "NixOS",
  darwinConfigurations: "nix-darwin",
  homeConfigurations: "Home Manager",
};

export interface Host {
  kind: string;
  name: string;
}

export class Status {
  private readonly server: vscode.LanguageStatusItem;
  private readonly evaluation: vscode.LanguageStatusItem;
  private asked = 0;

  constructor(context: vscode.ExtensionContext) {
    this.server = vscode.languages.createLanguageStatusItem("nixls.server", { language: "nix" });
    this.server.name = "nixls server";
    this.evaluation = vscode.languages.createLanguageStatusItem("nixls.evaluation", { language: "nix" });
    this.evaluation.name = "nixls evaluation";
    context.subscriptions.push(this.server, this.evaluation);
  }

  starting(): void {
    this.show(this.server, "nixls is starting", { busy: true, command: output });
  }

  ready(): void {
    this.show(this.server, "nixls is ready", { command: output });
  }

  // off is for a window where the server must not or cannot run.
  off(reason: string, command?: vscode.Command): void {
    this.show(this.server, "nixls is off", { detail: reason, command, warn: true });
    this.evaluationOff();
  }

  stopped(reason: string): void {
    this.show(this.server, "nixls stopped", {
      detail: reason,
      command: { command: "nixls.restart", title: "Restart Server" },
      warn: true,
    });
    this.evaluationOff();
  }

  // progress reads the server's own report about indexing. The editor shows it too.
  readonly progress: Middleware["handleWorkDoneProgress"] = (token, params, next) => {
    if (String(token).startsWith(indexing)) {
      if (params.kind === "end") {
        this.ready();
      } else {
        this.show(this.server, "nixls is indexing", { detail: params.message, busy: true, command: output });
      }
    }
    next(token, params);
  };

  // evaluationOff also ends the wait for a machine.
  evaluationOff(): void {
    this.asked++;
    this.show(this.evaluation, "Evaluation is off", {
      command: { command: "nixls.turnOnEvaluation", title: "Turn On" },
    });
  }

  // evaluationOn shows the machine that selected finds.
  async evaluationOn(selected: () => Promise<Host>): Promise<void> {
    const asked = ++this.asked;
    this.show(this.evaluation, "Evaluation is on", { detail: "looking for configurations", busy: true });
    let text = "Evaluation is on";
    let detail: string;
    let command: vscode.Command | undefined;
    try {
      const host = await selected();
      text = `Evaluating ${host.name}`;
      detail = kinds[host.kind] ?? host.kind;
      command = { command: "nixls.selectConfiguration", title: "Change" };
    } catch (err) {
      detail = err instanceof Error ? err.message : String(err);
    }
    // A later question or a stop has replaced this one.
    if (asked === this.asked) {
      this.show(this.evaluation, text, { detail, command });
    }
  }

  private show(
    item: vscode.LanguageStatusItem,
    text: string,
    more: { detail?: string; busy?: boolean; command?: vscode.Command; warn?: boolean }
  ): void {
    item.text = text;
    item.detail = more.detail;
    item.busy = more.busy === true;
    item.command = more.command;
    item.severity = more.warn
      ? vscode.LanguageStatusSeverity.Warning
      : vscode.LanguageStatusSeverity.Information;
  }
}

const output: vscode.Command = { command: "nixls.showOutput", title: "Show Output" };
