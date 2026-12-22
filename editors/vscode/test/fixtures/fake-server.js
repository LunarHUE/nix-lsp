// A small language server. NIXLS_FAKE picks how it behaves:
//   ok              answers everything
//   no-nix          as ok, and says that Nix is missing, at first without a reason
//   indexing        as ok, and reports the progress of indexing for a moment
//   crash           exits when the client is ready
//   refuse          answers initialize with an error
//   overtaken       as ok, but answers a formatting request only after shutdown, as the
//                   real server does with a request that shutdown overtook
//   hang-initialize never answers initialize
//   hang-shutdown   never answers shutdown
// It ignores SIGTERM and closed input, so only a forced kill stops a hung one.
// It answers workspace/executeCommand from the JSON in NIXLS_FAKE_ANSWERS, and
// logs what it receives to the file NIXLS_FAKE_MESSAGES, with its own pid and
// directory. NIXLS_FAKE_CAPABILITIES is the JSON of its capabilities, and
// NIXLS_FAKE_SAYS a message that it shows. It announces the state of an evaluation
// that has ended, with the machine that it was told to select. That fails if the
// answer to nix-lsp.evalTrace has a trace.
// Every start appends its pid to the file NIXLS_FAKE_LOG.
const fs = require("fs");

fs.appendFileSync(process.env.NIXLS_FAKE_LOG, `${process.pid}\n`);
const mode = fs.readFileSync(process.env.NIXLS_FAKE, "utf8").trim();
const answers = !mode.startsWith("hang");
if (!answers) {
  process.on("SIGTERM", () => undefined);
  setInterval(() => undefined, 1000);
}

const results = JSON.parse(process.env.NIXLS_FAKE_ANSWERS ?? "{}");
let selected = results["nix-lsp.evalHosts"]?.selected ?? null;
let enabled = false;
const overtaken = [];

function announce() {
  const error = results["nix-lsp.evalTrace"]?.trace ?? null;
  const state = enabled ? { enabled, selected, error } : { enabled, selected: null, error: null };
  for (const running of enabled ? [true, false] : [false]) {
    send({ method: "nixls/evalState", params: { ...state, running } });
  }
}

const reply = (id, result) => send({ id, result });

function send(message) {
  const body = JSON.stringify({ jsonrpc: "2.0", ...message });
  process.stdout.write(`Content-Length: ${Buffer.byteLength(body)}\r\n\r\n${body}`);
}

let input = Buffer.alloc(0);
process.stdin.on("data", (chunk) => {
  input = Buffer.concat([input, chunk]);
  for (;;) {
    const end = input.indexOf("\r\n\r\n");
    if (end < 0) {
      return;
    }
    const length = Number(/Content-Length: (\d+)/i.exec(input.toString("ascii", 0, end))[1]);
    if (input.length < end + 4 + length) {
      return;
    }
    const message = JSON.parse(input.toString("utf8", end + 4, end + 4 + length));
    input = input.subarray(end + 4 + length);
    if (process.env.NIXLS_FAKE_MESSAGES) {
      fs.appendFileSync(process.env.NIXLS_FAKE_MESSAGES, `${JSON.stringify({ ...message, pid: process.pid, cwd: process.cwd() })}\n`);
    }
    if (message.method === "initialize") {
      enabled = message.params.initializationOptions?.eval?.enable === true;
    }
    if (message.method === "initialized" && enabled) {
      announce();
    }
    if (message.method === "initialized" && process.env.NIXLS_FAKE_SAYS) {
      send({ method: "window/showMessage", params: { type: 2, message: process.env.NIXLS_FAKE_SAYS } });
    }
    if (message.method === "initialize" && mode === "refuse") {
      send({ id: message.id, error: { code: -32603, message: "no room" } });
    } else if (message.method === "initialized" && mode === "crash") {
      process.exit(1);
    } else if (message.method === "initialized" && mode === "indexing") {
      const token = "nix-lsp/indexing/1";
      const progress = (value) => send({ method: "$/progress", params: { token, value } });
      send({ id: 1, method: "window/workDoneProgress/create", params: { token } });
      setTimeout(() => progress({ kind: "begin", title: "Indexing Nix workspace" }), 50);
      setTimeout(() => progress({ kind: "report", message: "3/9 files" }), 100);
      setTimeout(() => progress({ kind: "end", message: "Indexed 9 files" }), 400);
    } else if (message.method === "initialize" && mode !== "hang-initialize") {
      reply(message.id, { capabilities: JSON.parse(process.env.NIXLS_FAKE_CAPABILITIES ?? "{}") });
    } else if (message.method === "initialized" && mode === "no-nix") {
      for (const reason of ["", "", "Update failed: no Nix"]) {
        send({ method: "nixls/nixMissing", params: { message: reason } });
      }
    } else if (message.method === "textDocument/formatting" && mode === "overtaken") {
      overtaken.push(message.id);
    } else if (message.method === "shutdown" && mode !== "hang-shutdown") {
      for (const id of overtaken) {
        send({ id, error: { code: -32600, message: "server is shutting down" } });
      }
      reply(message.id, null);
    } else if (message.method === "workspace/executeCommand") {
      const { command, arguments: args } = message.params;
      reply(message.id, results[command] ?? null);
      if (command === "nix-lsp.evalConfigure" && args[0].enable !== enabled) {
        enabled = args[0].enable;
        announce();
      } else if (command === "nix-lsp.evalSelectHost") {
        selected = args[0];
        announce();
      }
    } else if (message.method === "exit" && answers) {
      process.exit(0);
    } else if (message.method?.startsWith("textDocument/") && message.id !== undefined) {
      reply(message.id, null);
    }
  }
});
