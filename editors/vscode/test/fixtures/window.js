// A window of the stand-in editor with folders in a temporary directory, and what a test
// asks about the servers that run in it. It resets itself around each test.
const assert = require("node:assert");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { after, afterEach, beforeEach } = require("node:test");
const { install } = require("./vscode");

const dir = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), "nixls-folders-")));
const mode = path.join(dir, "mode");
const log = path.join(dir, "log");
const received = path.join(dir, "messages");
process.env.NIXLS_FAKE = mode;
process.env.NIXLS_FAKE_LOG = log;
process.env.NIXLS_FAKE_MESSAGES = received;
const box = { kind: "nixosConfigurations", name: "box" };
const answers = {
  "nix-lsp.evalHosts": { hosts: [box], selected: box },
  "nix-lsp.evalPreview": { markdown: "# Packages" },
};
const capabilities = {
  textDocumentSync: 1,
  documentFormattingProvider: true,
  executeCommandProvider: { commands: ["nix-lsp.hello"] },
};
const server = path.join(dir, "server.js");
const fake = JSON.stringify(path.join(__dirname, "fake-server.js"));
fs.writeFileSync(server, `#!${process.execPath}\nrequire(${fake});\n`, { mode: 0o755 });

const config = {};
const ui = {};
const editor = install({ config, folder: dir, ui });
const { commands, errors, messages, status, user, Uri } = editor;
const extension = require("../../out/extension.js");

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
// lines leaves out a last line that a server is still writing.
const lines = (file) => fs.readFileSync(file, "utf8").split("\n").slice(0, -1).filter(Boolean);
const folder = (name) => ({ uri: Uri.file(path.join(dir, name)), name: path.basename(name) });
const file = (name) => Uri.file(path.join(dir, name));

// got returns the messages of one kind that the servers received, with the name of
// the directory that the server runs in.
const got = (name) =>
  lines(received)
    .map((line) => JSON.parse(line))
    .filter(({ method }) => method === name)
    .map((message) => ({ ...message, at: path.relative(dir, message.cwd) }));
// Servers that start together may log in any order.
const started = () => got("initialize").map(({ at }) => at).sort();
const opened = () => got("textDocument/didOpen").map(({ at, params }) => [at, params.textDocument.uri]);
const ran = (command) =>
  got("workspace/executeCommand").filter(({ params }) => params.command === `nix-lsp.${command}`);
const alive = () =>
  lines(log).filter((pid) => {
    try {
      return process.kill(Number(pid), 0);
    } catch {
      return false;
    }
  });

async function until(condition, what) {
  for (const deadline = Date.now() + 10000; !condition(); await sleep(20)) {
    assert.ok(Date.now() < deadline, `timed out waiting until ${what}`);
  }
}
const running = (...names) =>
  until(() => got("initialized").length === names.length, `${names} run`).then(() =>
    assert.deepStrictEqual(started(), [...names].sort())
  );
const text = () => status["nixls.server"].text;
const evaluation = () => status["nixls.evaluation"];
// settle gives a server that should not start, or a message that should not come,
// the time to show up.
const settle = () => sleep(400);

let subscriptions = [];
const memory = {}; // what the extension remembers for the workspace
function activate(names, serverMode = "ok") {
  fs.writeFileSync(mode, serverMode);
  ui.folders = names.map(folder);
  Object.keys(memory).forEach((key) => delete memory[key]);
  const state = { get: (key) => memory[key], update: async (key, value) => void (memory[key] = value) };
  subscriptions = [];
  extension.activate({ extensionUri: Uri.file(dir), subscriptions, globalState: state, workspaceState: state });
}

function changed(setting, uri) {
  for (const listener of ui.configListeners) {
    listener({
      affectsConfiguration: (section, scope) =>
        setting.startsWith(section) && (!uri || !scope || scope.path === uri.path),
    });
  }
}

beforeEach(() => {
  fs.writeFileSync(log, "");
  fs.writeFileSync(received, "");
  errors.length = messages.length = 0;
  user.answer = () => undefined;
  for (const values of [ui, config, commands, status]) {
    for (const key of Object.keys(values)) {
      delete values[key];
    }
  }
  config.serverPath = server;
  process.env.NIXLS_FAKE_ANSWERS = JSON.stringify(answers);
  process.env.NIXLS_FAKE_CAPABILITIES = JSON.stringify(capabilities);
  delete process.env.NIXLS_FAKE_SAYS;
});
afterEach(async () => {
  await extension.deactivate();
  for (const item of subscriptions) {
    item.dispose();
  }
  assert.deepStrictEqual(alive(), [], "no server outlives the extension");
});
after(() => {
  fs.rmSync(dir, { recursive: true, force: true });
  setTimeout(() => process.exit(), 100).unref();
});

// events returns the changed files that the servers heard of.
const events = () =>
  got("workspace/didChangeWatchedFiles").flatMap(({ at, params }) => params.changes.map(({ uri }) => [at, uri]));

module.exports = {
  activate, alive, changed, commands, config, dir, editor, errors, evaluation, events, extension, file, folder, got,
  memory, messages, mode, opened, ran, received, running, server, settle, started, status, text, ui, until, user, Uri,
};
