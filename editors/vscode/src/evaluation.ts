import * as vscode from "vscode";
import { Root, several } from "./folders";
import type { Server } from "./servers";
import { Host } from "./status";

// evaluation.ts is the client's part of evaluating the user's configuration. It
// tells the server whether that is allowed, and has the commands for it.
//
// Evaluation runs code of the workspace, so it needs a trusted workspace and the
// setting nixls.eval.enable. A repository can bring its own settings, so when only
// those turn it on, the user is asked once.

const allowedKey = "nixls.eval.allowed";

// allowedKeyFor returns where the answer for a root is kept. A folder that brings
// the setting itself needs its own answer, so that a yes to one repository does not
// count for the next. A worktree always needs its own, because it has other code than
// the folder whose settings it uses.
function allowedKeyFor(config: vscode.WorkspaceConfiguration, { folder, worktree }: Root): string {
  const own = worktree || (several() && config.inspect<boolean>("eval.enable")?.workspaceFolderValue === true);
  return own && folder ? folderKey(folder) : allowedKey;
}

function folderKey(folder: vscode.WorkspaceFolder): string {
  return `${allowedKey}:${folder.uri.toString()}`;
}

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
export function evalSettings(context: vscode.ExtensionContext, root: Root): EvalSettings {
  const config = vscode.workspace.getConfiguration("nixls", root.folder?.uri);
  return {
    enable:
      config.get<boolean>("eval.enable") === true &&
      (!onlyWorkspace(config) || context.workspaceState.get<boolean>(allowedKeyFor(config, root)) === true),
    workspaceTrusted: vscode.workspace.isTrusted === true,
    memoryLimitMB: config.get<number>("eval.memoryLimitMB") ?? 0,
    timeoutSeconds: config.get<number>("eval.timeoutSeconds") ?? 0,
  };
}

// Questions that are open, by the key of their answer.
const asking = new Set<string>();

// askToEvaluate asks about a setting that came with the workspace, and returns
// whether the answer was yes. It does not ask again until the setting has gone.
async function askToEvaluate(context: vscode.ExtensionContext, root: Root): Promise<boolean> {
  const { folder, worktree } = root;
  const config = vscode.workspace.getConfiguration("nixls", folder?.uri);
  await forget(context, config, root);
  const key = allowedKeyFor(config, root);
  if (
    !onlyWorkspace(config) ||
    !vscode.workspace.isTrusted ||
    asking.has(key) ||
    context.workspaceState.get<boolean>(key) !== undefined
  ) {
    return false;
  }
  const yes = "Evaluate";
  const source = key === allowedKey || worktree ? "this workspace" : `the folder ${folder?.name}`;
  const what = worktree ? `the Nix configuration of the worktree ${folder?.name}` : "its Nix configuration";
  asking.add(key);
  try {
    const answer = await vscode.window.showWarningMessage(
      `The settings of ${source} ask nixls to evaluate ${what}. That runs code from this repository.`,
      yes,
      "Don't Evaluate"
    );
    if (answer === undefined) {
      return false;
    }
    await context.workspaceState.update(key, answer === yes);
    return answer === yes;
  } finally {
    asking.delete(key);
  }
}

// forget drops an answer once the setting that it was about has gone.
async function forget(
  context: vscode.ExtensionContext,
  config: vscode.WorkspaceConfiguration,
  { folder, worktree }: Root
): Promise<void> {
  const found = config.inspect<boolean>("eval.enable");
  if (folder && worktree) {
    if (found?.workspaceFolderValue !== true && found?.workspaceValue !== true) {
      await context.workspaceState.update(folderKey(folder), undefined);
    }
  } else if (folder && several()) {
    if (found?.workspaceFolderValue !== true) {
      await context.workspaceState.update(folderKey(folder), undefined);
    }
    // The answer for the window also counts for other folders, so a folder that
    // turns evaluation off for itself does not end it.
    if (found?.workspaceValue !== true) {
      await context.workspaceState.update(allowedKey, undefined);
    }
  } else if (config.get<boolean>("eval.enable") !== true) {
    await context.workspaceState.update(allowedKey, undefined);
  }
}

// turnOn asks where evaluation should be on and writes the setting. It returns
// whether the user agreed.
async function turnOn(context: vscode.ExtensionContext, { folder, worktree }: Root): Promise<boolean> {
  const config = vscode.workspace.getConfiguration("nixls", folder?.uri);
  const one = worktree || several() ? folder : undefined;
  const here = worktree ? "This Worktree" : one ? "This Folder" : "This Workspace";
  const everywhere = "All Trusted Workspaces";
  const choices = vscode.workspace.workspaceFolders?.length ? [here] : [];
  // The value of a workspace or a folder wins over the user's own.
  const found = config.inspect<boolean>("eval.enable");
  if (found?.workspaceValue !== false && found?.workspaceFolderValue !== false) {
    choices.push(everywhere);
  }
  const answer = await vscode.window.showWarningMessage(
    `Let nixls evaluate ${one ? `the Nix configuration in ${one.name}` : "your Nix configuration"}?`,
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
    const key = one ? folderKey(one) : allowedKey;
    const { Workspace, WorkspaceFolder } = vscode.ConfigurationTarget;
    await context.workspaceState.update(key, true);
    try {
      // A worktree has no settings of its own. The setting goes to its folder, whose
      // server still needs a yes for itself.
      await config.update("eval.enable", true, several() ? WorkspaceFolder : Workspace);
    } catch (err) {
      // Without the setting, the yes must not wait for one from the repository.
      await context.workspaceState.update(key, undefined);
      throw err;
    }
  } else if (answer === everywhere) {
    await config.update("eval.enable", true, vscode.ConfigurationTarget.Global);
  }
  return answer !== undefined;
}

// registerEvaluation adds the commands and passes on changed settings. command gives
// each command the server it is for. The function that registerEvaluation returns
// must run each time a server is ready.
export function registerEvaluation(
  context: vscode.ExtensionContext,
  running: () => Server[],
  command: (name: string, work: (server: Server) => Promise<void>) => vscode.Disposable
): (server: Server) => void {
  const run = <T>(server: Server, command: string, args: unknown[] = [], token?: vscode.CancellationToken) => {
    if (!server.session) {
      throw new Error("the server is not running");
    }
    return server.session.execute<T>(`nix-lsp.${command}`, args, token);
  };
  const configure = (server: Server) =>
    run(server, "evalConfigure", [evalSettings(context, server.root)]);
  // A failure to reach the server is already in the nixls output channel.
  const quietly = (work: () => Promise<unknown>) => void work().catch(() => undefined);
  const ask = (server: Server) =>
    quietly(async () => {
      if (await askToEvaluate(context, server.root)) {
        // The answer may be about the settings of the window, which are for all.
        running().forEach((one) => quietly(() => configure(one)));
      }
    });

  const pages = new Pages();
  context.subscriptions.push(
    pages,
    vscode.workspace.registerTextDocumentContentProvider(Pages.scheme, pages),
    vscode.workspace.onDidChangeConfiguration((event) => {
      for (const server of running()) {
        if (event.affectsConfiguration("nixls.eval", server.root.folder?.uri)) {
          quietly(() => configure(server));
          ask(server);
        }
      }
    }),
    command("turnOnEvaluation", async (server) => {
      if (evalSettings(context, server.root).enable) {
        vscode.window.showInformationMessage(server.says("nixls: evaluation is already on."));
      } else if (await turnOn(context, server.root)) {
        // Writing a value that was there already is no change of the settings.
        await configure(server);
      }
    }),
    command("selectConfiguration", async (server) => {
      // The first list can take a while, so the picker opens before it is there.
      const items = run<{ hosts: Host[]; selected: Host }>(server, "evalHosts").then(({ hosts, selected }) =>
        hosts.map((host) => ({
          label: host.name,
          description: host.kind,
          detail: host.name === selected.name && host.kind === selected.kind ? "In use" : undefined,
          host,
        }))
      );
      const picked = await vscode.window.showQuickPick(items, {
        title: `Configuration that nixls evaluates in ${server.name ?? "this workspace"}`,
      });
      if (picked) {
        await run(server, "evalSelectHost", [picked.host]);
      }
    }),
    command("previewRebuild", async (server) => {
      const result = await vscode.window.withProgress(
        {
          location: vscode.ProgressLocation.Notification,
          title: server.says("nixls: evaluating the package list"),
          cancellable: true,
        },
        async (_, token) => {
          try {
            return await run<{ markdown: string }>(server, "evalPreview", [], token);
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
          pages.set(server, "Rebuild preview.md", result.markdown)
        );
      }
    }),
    command("showEvaluationTrace", async (server) => {
      const { trace } = await run<{ trace: string }>(server, "evalTrace");
      if (!trace) {
        // Some failures have no trace, such as a limit that was reached.
        const error = server.status.evalState?.error;
        vscode.window.showInformationMessage(
          server.says(`nixls: ${error ?? "there is no evaluation error"}.`)
        );
        return;
      }
      const page = pages.set(server, "Evaluation error.txt", trace);
      await vscode.window.showTextDocument(await vscode.workspace.openTextDocument(page));
    })
  );
  return ask;
}

// Pages are read-only documents that hold a command's result.
class Pages implements vscode.TextDocumentContentProvider, vscode.Disposable {
  static readonly scheme = "nixls";
  private readonly texts = new Map<string, string>();
  private readonly changed = new vscode.EventEmitter<vscode.Uri>();
  readonly onDidChange = this.changed.event;

  set(server: Server, name: string, text: string): vscode.Uri {
    // The tab shows the last part, so the folder goes before it.
    const folder = server.name ? `/${server.name.replace(/^[\\/]+/, "")}` : "";
    const uri = vscode.Uri.from({ scheme: Pages.scheme, path: `${folder}/${name}` });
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
