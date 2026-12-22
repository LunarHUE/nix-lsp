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
const { commands, errors, Uri } = install({ config, folder: dir });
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

function activate(serverMode) {
  fs.writeFileSync(mode, serverMode);
  extension.activate({ extensionUri: Uri.file(dir), subscriptions: [] });
}

beforeEach(() => {
  fs.writeFileSync(log, "");
  errors.length = 0;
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
  // The client library may report the lost connection. The restart that was
  // replaced must not be reported as failed.
  assert.ok(!errors.some((message) => message.includes("failed to restart")), `errors: ${errors}`);
});

test("a missing server is reported, and a restart recovers", async () => {
  config.serverPath = path.join(dir, "missing");
  activate("ok");
  await commands["nixls.restart"]();
  assert.ok(
    errors.some((message) => message.includes("failed to restart server")),
    `errors: ${errors}`
  );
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
