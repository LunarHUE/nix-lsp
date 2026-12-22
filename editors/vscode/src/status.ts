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

// EvalState is what the server sends in nixls/evalState. Until the first one,
// evaluation is off.
export interface EvalState {
  enabled: boolean;
  selected: Host | null;
  running: boolean;
  error: string | null;
}

interface Line {
  text: string;
  detail?: string;
  busy?: boolean;
  command?: vscode.Command;
  warn?: boolean;
}

// Status has the two lines on the screen. They are those of one server.
export class Status {
  private readonly server: vscode.LanguageStatusItem;
  private readonly evaluation: vscode.LanguageStatusItem;
  private shown: ServerStatus | undefined;

  constructor(context: vscode.ExtensionContext) {
    this.server = vscode.languages.createLanguageStatusItem("nixls.server", { language: "nix" });
    this.server.name = "nixls server";
    this.evaluation = vscode.languages.createLanguageStatusItem("nixls.evaluation", { language: "nix" });
    this.evaluation.name = "nixls evaluation";
    context.subscriptions.push(this.server, this.evaluation);
  }

  show(status: ServerStatus): void {
    if (this.shown !== status) {
      this.shown = status;
      this.changed(status, "server");
      this.changed(status, "evaluation");
    }
  }

  // off is for a file or a window where no server runs.
  off(reason: string, command?: vscode.Command): void {
    const status = new ServerStatus(this);
    status.off(reason, command);
    this.show(status);
  }

  // changed shows a new line, if it is one of the server on the screen.
  changed(status: ServerStatus, name: "server" | "evaluation"): void {
    if (this.shown !== status) {
      return;
    }
    const [item, line] = [this[name], status.lines[name]];
    item.text = line.text;
    item.detail = line.detail;
    item.busy = line.busy === true;
    item.command = line.command;
    item.severity = line.warn
      ? vscode.LanguageStatusSeverity.Warning
      : vscode.LanguageStatusSeverity.Information;
  }
}

const output: vscode.Command = { command: "nixls.showOutput", title: "Show Output" };
const evaluationOff: Line = {
  text: "Evaluation is off",
  command: { command: "nixls.turnOnEvaluation", title: "Turn On" },
};

// ServerStatus keeps the lines of one server, also while another one is shown.
export class ServerStatus {
  readonly lines = {
    server: { text: "nixls is starting", busy: true, command: output } as Line,
    evaluation: evaluationOff,
  };
  // What the running server said last.
  evalState: EvalState | undefined;

  constructor(private readonly status: Status) {}

  starting(): void {
    this.evalState = undefined;
    this.set("server", { text: "nixls is starting", busy: true, command: output });
  }

  ready(): void {
    this.set("server", { text: "nixls is ready", command: output });
    if (!this.evalState) {
      // The state of a server that crashed may still show.
      this.set("evaluation", evaluationOff);
    }
  }

  off(reason: string, command?: vscode.Command): void {
    this.set("server", { text: "nixls is off", detail: reason, command, warn: true });
    this.set("evaluation", evaluationOff);
  }

  stopped(reason: string): void {
    this.evalState = undefined;
    this.set("server", {
      text: "nixls stopped",
      detail: reason,
      command: { command: "nixls.restart", title: "Restart Server" },
      warn: true,
    });
    this.set("evaluation", evaluationOff);
  }

  // progress reads the server's own report about indexing. The editor shows it too.
  readonly progress: Middleware["handleWorkDoneProgress"] = (token, params, next) => {
    if (String(token).startsWith(indexing)) {
      if (params.kind === "end") {
        this.ready();
      } else {
        this.set("server", { text: "nixls is indexing", detail: params.message, busy: true, command: output });
      }
    }
    next(token, params);
  };

  evaluation(state: EvalState): void {
    this.evalState = state;
    this.set("evaluation", evaluationLine(state));
  }

  private set(name: "server" | "evaluation", line: Line): void {
    this.lines[name] = line;
    this.status.changed(this, name);
  }
}

function evaluationLine({ enabled, selected, running, error }: EvalState): Line {
  if (!enabled) {
    return evaluationOff;
  }
  const machine = selected && {
    detail: kinds[selected.kind] ?? selected.kind,
    command: { command: "nixls.selectConfiguration", title: "Change" },
  };
  if (running) {
    return machine
      ? { ...machine, text: `Evaluating ${selected.name}`, busy: true }
      : { text: "Evaluating", detail: "looking for configurations", busy: true };
  }
  if (error !== null) {
    return {
      text: selected ? `Evaluation of ${selected.name} failed` : "Evaluation failed",
      detail: error,
      command: { command: "nixls.showEvaluationTrace", title: "Show Error" },
      warn: true,
    };
  }
  return machine
    ? { ...machine, text: `Values from ${selected.name}` }
    : { text: "Evaluation is on", detail: "there is no configuration here" };
}
