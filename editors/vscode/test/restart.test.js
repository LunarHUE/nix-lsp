// Runs the compiled extension against a fake server and counts the server
// processes that are left. Run `npm run compile` first.
const assert = require("node:assert");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { after, afterEach, beforeEach, test } = require("node:test");
const { install } = require("./fixtures/vscode");

const dir = fs.mkdtempSync(path.join(os.tmpdir(), "nixls-restart-"));
const mode = path.join(dir, "mode");
const log = path.join(dir, "log");
process.env.NIXLS_FAKE = mode;
process.env.NIXLS_FAKE_LOG = log;

// The extension passes no arguments, so the fake server must be one executable
// file. The full path to node also works where /usr/bin/env does not exist.
const server = path.join(dir, "server.js");
const fake = JSON.stringify(path.join(__dirname, "fixtures", "fake-server.js"));
fs.writeFileSync(server, `#!${process.execPath}\nrequire(${fake});\n`, { mode: 0o755 });

const config = { serverPath: "", optionsPath: "off", packagesPath: "off" };
const { commands, errors, messages, terminals, user, closeTerminal, Uri } = install({ config, folder: dir });
const extension = require("../out/extension.js");

// When a server dies before it answers initialize, the client library calls its
// own stop and drops the rejected promise. VS Code logs that. Here it would fail
// the test that is running.
const { LanguageClient } = require("vscode-languageclient/node");
const stop = LanguageClient.prototype.stop;
LanguageClient.prototype.stop = function (...args) {
  const stopped = stop.apply(this, args);
  stopped.catch(() => undefined);
  return stopped;
};

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const started = () => fs.readFileSync(log, "utf8").split("\n").filter(Boolean).map(Number);

function alive() {
  return started().filter((pid) => {
    try {
      process.kill(pid, 0);
      return true;
    } catch {
      return false;
    }
  });
}

async function until(condition, what, ms = 8000) {
  for (const deadline = Date.now() + ms; !condition(); await sleep(20)) {
    assert.ok(Date.now() < deadline, `timed out waiting until ${what}`);
  }
}

const state = {};
const workspaceState = { get() {}, async update() {} };
const globalState = { get: (key) => state[key], update: async (key, value) => void (state[key] = value) };

function activate(serverMode) {
  fs.writeFileSync(mode, serverMode);
  const subscriptions = [];
  extension.activate({ extensionUri: Uri.file(dir), subscriptions, globalState, workspaceState });
  return subscriptions;
}

beforeEach(() => {
  fs.writeFileSync(log, "");
  errors.length = messages.length = terminals.length = 0;
  user.answer = () => undefined;
  delete state["nixls.installNixDismissed"];
  config.serverPath = server;
});

afterEach(async () => {
  await extension.deactivate();
  for (const pid of alive()) {
    process.kill(pid, "SIGKILL");
  }
});

after(() => {
  fs.rmSync(dir, { recursive: true, force: true });
  // The client library keeps timers for a while after a stop.
  setTimeout(() => process.exit(), 100).unref();
});

// onlyNewest waits past the client library's own cleanup delays, because a
// second server can also appear late.
async function onlyNewest() {
  await until(() => alive().length === 1, "one server is left");
  await sleep(300);
  assert.deepStrictEqual(alive(), started().slice(-1));
}

for (const delay of [0, 10, 500]) {
  test(`restart ${delay} ms after activation leaves one server`, async () => {
    activate("ok");
    if (delay > 0) {
      await sleep(delay);
    }
    await commands["nixls.restart"]();
    await onlyNewest();
    assert.strictEqual(started().length, 2);
    await extension.deactivate();
    await until(() => alive().length === 0, "the server stops");
  });
}

for (const hang of ["hang-initialize", "hang-shutdown"]) {
  test(`restart replaces a server that does ${hang}`, async () => {
    activate(hang);
    await until(() => started().length === 1, "the server starts");
    await sleep(300);
    fs.writeFileSync(mode, "ok");
    const restarted = commands["nixls.restart"]();
    await until(() => started().length === 2, "a new server starts");
    await restarted;
    await onlyNewest();
  });
}

test("a restart that hangs does not block the next one", async () => {
  activate("ok");
  await sleep(300);
  fs.writeFileSync(mode, "hang-initialize");
  void commands["nixls.restart"]();
  await until(() => started().length === 2, "the hung server starts");
  await sleep(100);
  fs.writeFileSync(mode, "ok");
  void commands["nixls.restart"]();
  await until(() => started().length === 3, "the third server starts");
  await onlyNewest();
  // The restart that was replaced must not be reported as failed.
  assert.deepStrictEqual(errors, []);
});

test("a missing server is reported, and a restart recovers", async () => {
  config.serverPath = path.join(dir, "missing");
  activate("ok");
  await commands["nixls.restart"]();
  await sleep(300);
  // One message, from the start that was not replaced. None is the library's own.
  const message = `nixls: there is no file ${config.serverPath}. The setting nixls.serverPath names this server.`;
  assert.deepStrictEqual(errors, [message]);
  assert.deepStrictEqual(messages.at(-1).buttons, ["Restart Server", "Open Settings"]);
  config.serverPath = server;
  await commands["nixls.restart"]();
  await onlyNewest();
});

test("a server that crashes is started again", async () => {
  activate("ok");
  await sleep(500);
  process.kill(started()[0], "SIGKILL");
  await until(() => started().length === 2, "the server starts again");
  await onlyNewest();
});

const offers = () => messages.filter(({ message }) => message.startsWith("Nix is not installed"));

test("a missing Nix is offered once, and a failure without it each time", async () => {
  user.answer = (_, buttons) => buttons.find((button) => button === "Don't Show Again");
  activate("no-nix");
  await until(() => errors.length === 1, "the failure shows");
  assert.deepStrictEqual(messages.at(-1).buttons, ["Install Nix"]);
  assert.strictEqual(offers().length, 1);
  assert.strictEqual(terminals.length, 0);
  await extension.deactivate();
  // The next window remembers the answer.
  activate("no-nix");
  await until(() => errors.length === 2, "the failure shows again");
  assert.strictEqual(offers().length, 1);
});

test("Nix is installed after the user agrees, and the server starts again", { skip: process.platform === "win32" }, async () => {
  activate("ok");
  await sleep(300);
  await commands["nixls.installNix"]();
  assert.strictEqual(terminals.length, 0, "ran without an answer");
  user.answer = (_, buttons) => buttons[0];
  await commands["nixls.installNix"]();
  await commands["nixls.installNix"]();
  assert.strictEqual(terminals.length, 1);
  const [flag, script] = terminals[0].options.shellArgs;
  assert.strictEqual(flag, "-c");
  const command = messages.at(-1).detail.split("\n").at(-1);
  assert.ok(script.startsWith(`${command}; `), `shown ${command}, ran ${script}`);
  closeTerminal({});
  closeTerminal(terminals[0]);
  await until(() => started().length === 2, "the server starts again");
  await onlyNewest();
});

test("the installer fits the machine", () => {
  const { installCommand } = require("../out/install.js");
  for (const [machine, want] of [
    [["linux", "x64", true], /nix-installer \| sh -s -- install --enable-flakes$/],
    [["darwin", "arm64", false], /nix-installer \| sh -s -- install --enable-flakes$/],
    [["linux", "x64", false], /install \| sh -s -- --no-daemon$/],
    [["linux", "ia32", true], /install \| sh -s -- --no-daemon$/],
    [["darwin", "x64", false], /install \| sh -s -- --daemon$/],
  ]) {
    assert.match(installCommand(...machine), want);
  }
  assert.strictEqual(installCommand("win32", "x64", false), undefined);
});
