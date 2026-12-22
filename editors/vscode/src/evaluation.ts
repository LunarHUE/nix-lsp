import * as vscode from "vscode";
import { Session } from "./session";
import { Host, Status } from "./status";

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

// turnOn asks where evaluation should be on and writes the setting. It returns
// whether the user agreed.
async function turnOn(context: vscode.ExtensionContext): Promise<boolean> {
  const config = vscode.workspace.getConfiguration("nixls");
  const here = "This Workspace";
  const everywhere = "All Trusted Workspaces";
  const choices = vscode.workspace.workspaceFolders?.length ? [here] : [];
  // The value of a workspace wins over the user's own.
  if (config.inspect<boolean>("eval.enable")?.workspaceValue !== false) {
    choices.push(everywhere);
  }
  const answer = await vscode.window.showWarningMessage(
    "Let nixls evaluate your Nix configuration?",
    {
      modal: true,
      detail:
        "nixls then runs Nix on the flake you have open, now and after you save. " +
        "That runs the Nix code of the repository, so turn it on only for code you trust. " +
        "Hovers then show the value of an option, and evaluation errors appear on your line. " +
        "It does not build your system.",
    },
    ...choices
  );
  if (answer === here) {
    // The setting is now in the workspace, and this was the answer about it.
    await context.workspaceState.update(allowedKey, true);
    try {
      await config.update("eval.enable", true, vscode.ConfigurationTarget.Workspace);
    } catch (err) {
      // Without the setting, the yes must not wait for one from the repository.
      await context.workspaceState.update(allowedKey, undefined);
      throw err;
    }
  } else if (answer === everywhere) {
    await config.update("eval.enable", true, vscode.ConfigurationTarget.Global);
  }
  return answer !== undefined;
}

// registerEvaluation adds the commands and passes on changed settings. current
// returns the running session, which a restart replaces. The function it returns
// must run each time a server is ready.
export function registerEvaluation(
  context: vscode.ExtensionContext,
  status: Status,
  current: () => Session | undefined,
  command: (name: string, work: () => Promise<void>) => vscode.Disposable
): () => void {
  const run = <T>(command: string, args: unknown[] = [], token?: vscode.CancellationToken) => {
    const session = current();
    if (!session) {
      throw new Error("the server is not running");
    }
    return session.execute<T>(`nix-lsp.${command}`, args, token);
  };
  const hosts = () => run<{ hosts: Host[]; selected: Host }>("evalHosts");
  const showMachine = () => {
    if (evalSettings(context).enable) {
      void status.evaluationOn(async () => (await hosts()).selected);
    } else {
      status.evaluationOff();
    }
  };
  const configure = async () => {
    await run("evalConfigure", [evalSettings(context)]);
    showMachine();
  };
  let asking = false;
  const ask = async () => {
    if (asking) {
      return;
    }
    asking = true;
    try {
      if (await askToEvaluate(context)) {
        await configure();
      }
    } finally {
      asking = false;
    }
  };
  // A failure to reach the server is already in the nixls output channel.
  const quietly = (work: () => Promise<unknown>) => void work().catch(() => undefined);

  const pages = new Pages();
  context.subscriptions.push(
    pages,
    vscode.workspace.registerTextDocumentContentProvider(Pages.scheme, pages),
    vscode.workspace.onDidChangeConfiguration((event) => {
      if (event.affectsConfiguration("nixls.eval")) {
        quietly(configure);
        quietly(ask);
      }
    }),
    command("turnOnEvaluation", async () => {
      if (evalSettings(context).enable) {
        vscode.window.showInformationMessage("nixls: evaluation is already on.");
      } else if (await turnOn(context)) {
        // Writing a value that was there already is no change of the settings.
        await configure();
      }
    }),
    command("selectConfiguration", async () => {
      // The first list can take a while, so the picker opens before it is there.
      const items = hosts().then(({ hosts, selected }) =>
        hosts.map((host) => ({
          label: host.name,
          description: host.kind,
          detail: host.name === selected.name && host.kind === selected.kind ? "In use" : undefined,
          host,
        }))
      );
      const picked = await vscode.window.showQuickPick(items, {
        title: "Configuration that nixls evaluates in this workspace",
      });
      if (picked) {
        await run("evalSelectHost", [picked.host]);
        showMachine();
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
  return () => {
    showMachine();
    quietly(ask);
  };
}

// Pages are read-only documents that hold a command's result.
class Pages implements vscode.TextDocumentContentProvider, vscode.Disposable {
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

  dispose(): void {
    this.changed.dispose();
  }

  provideTextDocumentContent(uri: vscode.Uri): string {
    return this.texts.get(uri.toString()) ?? "";
  }
}
