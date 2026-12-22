import * as vscode from "vscode";
import { Session } from "./session";

// evaluation.ts is the client's part of evaluating the user's configuration. It
// tells the server whether that is allowed, and has the commands for it.
//
// Evaluation runs code of the workspace, so it needs a trusted workspace and the
// setting nixls.eval.enable. A repository can bring its own settings, so when only
// those turn it on, the user is asked once.

const allowedKey = "nixls.eval.allowed";

// What the server reads from initializationOptions.eval and evalConfigure.
export interface EvalSettings {
  enable: boolean;
  workspaceTrusted: boolean;
  memoryLimitMB: number;
  timeoutSeconds: number;
}

interface Host {
  kind: string;
  name: string;
}

// onlyWorkspace reports that the setting is on because of a file in the
// workspace, not because of the user's own settings.
function onlyWorkspace(config: vscode.WorkspaceConfiguration): boolean {
  const found = config.inspect<boolean>("eval.enable");
  return config.get<boolean>("eval.enable") === true && found?.globalValue !== true;
}

// evalSettings returns the settings for the server. Evaluation stays off while
// the user has not answered a question that is due.
export function evalSettings(context: vscode.ExtensionContext): EvalSettings {
  const config = vscode.workspace.getConfiguration("nixls");
  return {
    enable:
      config.get<boolean>("eval.enable") === true &&
      (!onlyWorkspace(config) || context.workspaceState.get<boolean>(allowedKey) === true),
    workspaceTrusted: vscode.workspace.isTrusted === true,
    memoryLimitMB: config.get<number>("eval.memoryLimitMB") ?? 0,
    timeoutSeconds: config.get<number>("eval.timeoutSeconds") ?? 0,
  };
}

// askToEvaluate asks about a setting that came with the workspace, and returns
// whether the answer was yes. It does not ask again until the setting has gone.
async function askToEvaluate(context: vscode.ExtensionContext): Promise<boolean> {
  const config = vscode.workspace.getConfiguration("nixls");
  if (!onlyWorkspace(config)) {
    if (config.get<boolean>("eval.enable") !== true) {
      await context.workspaceState.update(allowedKey, undefined);
    }
    return false;
  }
  if (!vscode.workspace.isTrusted || context.workspaceState.get<boolean>(allowedKey) !== undefined) {
    return false;
  }
  const yes = "Evaluate";
  const answer = await vscode.window.showWarningMessage(
    "The settings of this workspace ask nixls to evaluate its Nix configuration. That runs code from this repository.",
    yes,
    "Don't Evaluate"
  );
  if (answer === undefined) {
    return false;
  }
  await context.workspaceState.update(allowedKey, answer === yes);
  return answer === yes;
}

// registerEvaluation adds the commands and passes on changed settings. current
// returns the running session, which a restart replaces.
export function registerEvaluation(
  context: vscode.ExtensionContext,
  current: () => Session | undefined
): void {
  const run = <T>(command: string, args: unknown[] = [], token?: vscode.CancellationToken) => {
    const session = current();
    if (!session) {
      throw new Error("the server is not running");
    }
    return session.execute<T>(`nix-lsp.${command}`, args, token);
  };
  const configure = () => run("evalConfigure", [evalSettings(context)]);
  const ask = async () => {
    if (await askToEvaluate(context)) {
      await configure();
    }
  };
  // A failure to reach the server is already in the nixls output channel.
  const quietly = (work: () => Promise<unknown>) => void work().catch(() => undefined);

  const pages = new Pages();
  const command = (name: string, work: () => Promise<void>) =>
    vscode.commands.registerCommand(`nixls.${name}`, async () => {
      try {
        await work();
      } catch (err) {
        vscode.window.showErrorMessage(`nixls: ${err instanceof Error ? err.message : err}`);
      }
    });

  context.subscriptions.push(
    vscode.workspace.registerTextDocumentContentProvider(Pages.scheme, pages),
    vscode.workspace.onDidChangeConfiguration((event) => {
      if (event.affectsConfiguration("nixls.eval")) {
        quietly(async () => {
          await configure();
          await ask();
        });
      }
    }),
    command("selectConfiguration", async () => {
      const { hosts, selected } = await run<{ hosts: Host[]; selected: Host }>("evalHosts");
      const items = hosts.map((host) => ({
        label: host.name,
        description: host.kind,
        detail: host.name === selected.name && host.kind === selected.kind ? "In use" : undefined,
        host,
      }));
      const picked = await vscode.window.showQuickPick(items, {
        title: "Configuration that nixls evaluates in this workspace",
      });
      if (picked) {
        await run("evalSelectHost", [picked.host]);
      }
    }),
    command("previewRebuild", async () => {
      const result = await vscode.window.withProgress(
        {
          location: vscode.ProgressLocation.Notification,
          title: "nixls: evaluating the package list",
          cancellable: true,
        },
        async (_, token) => {
          try {
            return await run<{ markdown: string }>("evalPreview", [], token);
          } catch (err) {
            if (token.isCancellationRequested) {
              return undefined;
            }
            throw err;
          }
        }
      );
      if (result) {
        await vscode.commands.executeCommand(
          "markdown.showPreview",
          pages.set("Rebuild preview.md", result.markdown)
        );
      }
    }),
    command("showEvaluationTrace", async () => {
      const { trace } = await run<{ trace: string }>("evalTrace");
      if (!trace) {
        vscode.window.showInformationMessage("nixls: there is no evaluation error.");
        return;
      }
      const page = pages.set("Evaluation error.txt", trace);
      await vscode.window.showTextDocument(await vscode.workspace.openTextDocument(page));
    })
  );
  quietly(ask);
}

// Pages are read-only documents that hold a command's result.
class Pages implements vscode.TextDocumentContentProvider {
  static readonly scheme = "nixls";
  private readonly texts = new Map<string, string>();
  private readonly changed = new vscode.EventEmitter<vscode.Uri>();
  readonly onDidChange = this.changed.event;

  set(name: string, text: string): vscode.Uri {
    const uri = vscode.Uri.from({ scheme: Pages.scheme, path: `/${name}` });
    this.texts.set(uri.toString(), text);
    this.changed.fire(uri);
    return uri;
  }

  provideTextDocumentContent(uri: vscode.Uri): string {
    return this.texts.get(uri.toString()) ?? "";
  }
}
