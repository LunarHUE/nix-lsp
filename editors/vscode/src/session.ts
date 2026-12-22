import { ChildProcess, spawn } from "child_process";
import * as fs from "fs";
import * as vscode from "vscode";
import {
  CloseAction,
  DocumentSelector,
  DynamicFeature,
  ErrorCodes,
  ErrorHandler,
  ExecuteCommandRequest,
  LanguageClient,
  LanguageClientOptions,
  MessageSignature,
  ResponseError,
  ServerCapabilities,
  State,
  StaticFeature,
} from "vscode-languageclient/node";

// Shorter than the 5 seconds that VS Code gives deactivate.
const stopTimeoutMs = 4000;

// What the owner of a session hears about it.
export interface SessionEvents {
  // The server runs, or starts, also again after a crash.
  onState(state: "starting" | "ready"): void;
  // The server does not run and will not start by itself. This comes once.
  onFailure(reason: string): void;
  // The server has these commands.
  onCommands(names: string[]): void;
}

// Client is the library's client, made fit to run next to others of its kind.
class Client extends LanguageClient {
  onCommands: (names: string[]) => void = () => undefined;
  // No initializer, because the library calls registerFeature in its constructor.
  private declare features: (StaticFeature | DynamicFeature<unknown>)[] | undefined;
  private readonly added: DocumentSelector[] = [];
  private capabilities: ServerCapabilities | undefined; // while the server runs

  constructor(name: string, server: () => Promise<ChildProcess>, options: LanguageClientOptions) {
    super(name, name, server, options);
    // The last feature, so it starts after the library's own. It also starts again
    // with a server that crashed.
    super.registerFeature({
      fillClientCapabilities: () => undefined,
      initialize: (capabilities) => {
        this.capabilities = capabilities;
        this.added.forEach((selector) => this.apply(selector));
      },
      getState: () => ({ kind: "static" }),
      clear: () => (this.capabilities = undefined),
    });
  }

  registerFeature(feature: StaticFeature | DynamicFeature<unknown>): void {
    if ("registrationType" in feature && feature.registrationType.method === ExecuteCommandRequest.method) {
      // The library would add the server's commands to VS Code, which fails for the
      // second server because the names are taken.
      feature.register = ({ registerOptions }) =>
        this.onCommands((registerOptions as { commands?: string[] }).commands ?? []);
    }
    (this.features ??= []).push(feature);
    super.registerFeature(feature);
  }

  // serve has the server also read the files that match selector.
  serve(selector: DocumentSelector): void {
    this.added.push(selector);
    this.apply(selector);
  }

  private apply(selector: DocumentSelector): void {
    for (const feature of this.features ?? []) {
      if (this.capabilities && feature.getState().kind === "document") {
        feature.initialize(this.capabilities, selector);
      }
    }
  }

  // A server that is told to stop refuses the requests that arrive after that. The
  // library would show each as an error, though it says nothing if the connection is
  // gone a moment later.
  handleFailedRequest<T>(
    type: MessageSignature,
    token: vscode.CancellationToken | undefined,
    error: unknown,
    defaultValue: T,
    showNotification?: boolean
  ): T {
    if (this.state === State.Stopped) {
      return defaultValue;
    }
    return super.handleFailedRequest(type, token, error, defaultValue, showNotification);
  }

  // The library's own messages about a server that does not start stay in the
  // output channel. They come several at a time and say nothing to do about it.
  error(message: string, data?: unknown, showNotification?: boolean | "force"): void {
    super.error(message, data, showNotification === "force" ? false : showNotification);
  }
}

// Session owns one client and the server process it runs. The client does not
// expose its process, and it refuses to stop while it starts, so the session
// starts the process itself and can always kill it.
export class Session {
  // Settles when the first start succeeds or fails, or when stop is called.
  readonly started: Promise<void>;

  private readonly client: Client;
  private process: ChildProcess | undefined;
  private stopping: Promise<void> | undefined;
  private failed = false;
  private abandonStart: (reason: Error) => void = () => undefined;

  // folder is the working directory of the server.
  constructor(
    command: string,
    private readonly folder: vscode.Uri | undefined,
    options: LanguageClientOptions,
    private readonly events: SessionEvents
  ) {
    this.client = new Client("nixls", () => this.spawn(command), {
      ...options,
      errorHandler: this.errorHandler(),
      initializationFailedHandler: (error) => {
        // Without a code the server died instead of answering, and closed decides.
        if (error instanceof ResponseError && error.code !== ErrorCodes.PendingResponseRejected) {
          this.fail(`the server refused to start: ${error.message}`);
        }
        return false;
      },
    });
    this.client.onCommands = (names) => events.onCommands(names);
    this.client.onDidChangeState(({ newState }) => {
      if (!this.stopping && !this.failed && newState !== State.Stopped) {
        events.onState(newState === State.Running ? "ready" : "starting");
      }
    });
    const abandoned = new Promise<never>((_, reject) => {
      this.abandonStart = reject;
    });
    // If the server dies before it answers initialize, the first call resolves
    // as if it had started. The second returns the promise that is rejected.
    this.client.start().catch(() => undefined);
    this.started = Promise.race([this.client.start(), abandoned]);
    // A caller that does not wait must not cause an unhandled rejection.
    // onFailure reports it.
    this.started.catch(() => undefined);
  }

  // execute runs a command of the server and returns its result.
  async execute<T>(command: string, args: unknown[], token?: vscode.CancellationToken): Promise<T> {
    await this.started;
    // An undefined token would count as a second parameter and turn both into a list.
    const params: [object, vscode.CancellationToken?] = [{ command, arguments: args }];
    if (token) {
      params.push(token);
    }
    return this.client.sendRequest<T>("workspace/executeCommand", ...params);
  }

  // executeShown is execute for a command of the editor, such as a code lens. The
  // library shows a failure, as it does for a command that it added itself.
  async executeShown(command: string, args: unknown[]): Promise<unknown> {
    try {
      return await this.execute(command, args);
    } catch (error) {
      return this.client.handleFailedRequest(ExecuteCommandRequest.type, undefined, error, undefined);
    }
  }

  // serve has the server also read the files that match selector.
  serve(selector: DocumentSelector): void {
    this.client.serve(selector);
  }

  // onNotification calls handler for a notification of the server's own.
  onNotification<T>(method: string, handler: (params: T) => unknown): void {
    this.client.onNotification(method, handler);
  }

  // stop asks the server to exit and kills it if it has not done so in time. It
  // never rejects, and the process is gone or killed when it resolves.
  stop(): Promise<void> {
    this.stopping ??= this.stopOrKill();
    return this.stopping;
  }

  private async stopOrKill(): Promise<void> {
    let timer: NodeJS.Timeout | undefined;
    const timeout = new Promise<void>((resolve) => {
      timer = setTimeout(resolve, stopTimeoutMs);
    });
    await Promise.race([this.stopGracefully().catch(() => undefined), timeout]);
    clearTimeout(timer);
    this.process?.kill("SIGKILL");
    this.abandonStart(new Error("the server was stopped"));
  }

  private async stopGracefully(): Promise<void> {
    // The client throws if it is asked to stop before it has started.
    await this.started;
    await this.client.stop(stopTimeoutMs);
    const server = this.process;
    if (server && server.exitCode === null && server.signalCode === null) {
      await new Promise((resolve) => server.once("exit", resolve));
    }
  }

  private fail(reason: string): void {
    if (!this.stopping && !this.failed) {
      this.failed = true;
      this.events.onFailure(reason);
    }
  }

  // spawn also runs when the client restarts a server that crashed.
  private async spawn(command: string): Promise<ChildProcess> {
    if (this.stopping) {
      throw new Error("the server was stopped");
    }
    try {
      return await this.run(command);
    } catch (error) {
      this.fail(startProblem(command, error));
      throw error;
    }
  }

  private run(command: string): Promise<ChildProcess> {
    const cwd = this.folder && fs.existsSync(this.folder.fsPath) ? this.folder.fsPath : undefined;
    const server = spawn(command, { cwd });
    this.process = server;
    return new Promise((resolve, reject) => {
      server.once("spawn", () => resolve(server));
      // Keep listening after the start: an error without a listener is thrown.
      server.on("error", reject);
    });
  }

  // errorHandler is the client's own handler, except that a server we stopped
  // stays stopped.
  private errorHandler(): ErrorHandler {
    let fallback: ErrorHandler | undefined;
    const handler = () => (fallback ??= this.client.createDefaultErrorHandler());
    return {
      error: (error, message, count) => handler().error(error, message, count),
      closed: async () => {
        if (this.stopping || this.failed) {
          return { action: CloseAction.DoNotRestart, handled: true };
        }
        const result = await handler().closed();
        if (result.action === CloseAction.DoNotRestart) {
          this.fail("the server stopped again and again, so it stays off");
        }
        return { ...result, handled: true };
      },
    };
  }
}

// startProblem says why command did not start, in words the user can act on.
function startProblem(command: string, error: unknown): string {
  if ((error as NodeJS.ErrnoException).code === "ENOENT") {
    if (!/[\\/]/.test(command)) {
      return `there is no program "${command}" on the PATH`;
    }
    if (!fs.existsSync(command)) {
      return `there is no file ${command}`;
    }
  }
  return `${command} does not start: ${error instanceof Error ? error.message : error}`;
}
