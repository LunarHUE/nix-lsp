// A small language server. NIXLS_FAKE picks how it behaves:
//   ok              answers everything
//   hang-initialize never answers initialize
//   hang-shutdown   never answers shutdown
// It ignores SIGTERM and closed input, so only a forced kill stops a hung one.
// Every start appends its pid to the file NIXLS_FAKE_LOG.
const fs = require("fs");

fs.appendFileSync(process.env.NIXLS_FAKE_LOG, `${process.pid}\n`);
const mode = fs.readFileSync(process.env.NIXLS_FAKE, "utf8").trim();
if (mode !== "ok") {
  process.on("SIGTERM", () => undefined);
  setInterval(() => undefined, 1000);
}

function reply(id, result) {
  const body = JSON.stringify({ jsonrpc: "2.0", id, result });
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
    if (message.method === "initialize" && mode !== "hang-initialize") {
      reply(message.id, { capabilities: {} });
    } else if (message.method === "shutdown" && mode !== "hang-shutdown") {
      reply(message.id, null);
    } else if (message.method === "exit" && mode === "ok") {
      process.exit(0);
    }
  }
});
