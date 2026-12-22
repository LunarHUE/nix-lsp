import { ChildProcess, spawn } from "child_process";
import * as fs from "fs";
import * as vscode from "vscode";
import {
  CloseAction,
  ErrorHandler,
  LanguageClient,
  LanguageClientOptions,
} from "vscode-languageclient/node";

// Shorter than the 5 seconds that VS Code gives deactivate.
const stopTimeoutMs = 4000;

// Session owns one client and the server process it runs. The client does not
// expose its process, and it refuses to stop while it starts, so the session
// starts the process itself and can always kill it.
export class Session {
  // Settles when the first start succeeds or fails, or when stop is called.
  readonly started: Promise<void>;

  private readonly client: LanguageClient;
  private process: ChildProcess | undefined;
  private stopping: Promise<void> | undefined;
  private abandonStart: (reason: Error) => void = () => undefined;

  constructor(command: string, options: LanguageClientOptions) {
    this.client = new LanguageClient("nixls", "nixls", () => this.spawn(command), {
      ...options,
      errorHandler: this.errorHandler(),
    });
    const abandoned = new Promise<never>((_, reject) => {
      this.abandonStart = reject;
    });
    // If the server dies before it answers initialize, the first call resolves
    // as if it had started. The second returns the promise that is rejected.
    this.client.start().catch(() => undefined);
    this.started = Promise.race([this.client.start(), abandoned]);
    // A caller that does not wait must not cause an unhandled rejection. The
    // client already reports the failure in the nixls output channel.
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

  // spawn also runs when the client restarts a server that crashed.
  private spawn(command: string): Promise<ChildProcess> {
    if (this.stopping) {
      return Promise.reject(new Error("the server was stopped"));
    }
    // The working directory is the first folder, as it is for a client that
    // starts its own process.
    const folder = vscode.workspace.workspaceFolders?.[0]?.uri;
    const cwd = folder?.scheme === "file" && fs.existsSync(folder.fsPath) ? folder.fsPath : undefined;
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
      closed: () =>
        this.stopping ? { action: CloseAction.DoNotRestart, handled: true } : handler().closed(),
    };
  }
}
