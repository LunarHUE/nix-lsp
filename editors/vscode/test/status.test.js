// Checks what the extension tells the user about the server: the language status,
// the messages, and which commands work when. Run `npm run compile` first.
const assert = require("node:assert");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { after, afterEach, beforeEach, test } = require("node:test");
const { install } = require("./fixtures/vscode");

const dir = fs.mkdtempSync(path.join(os.tmpdir(), "nixls-status-"));
const mode = path.join(dir, "mode");
const log = path.join(dir, "log");
const received = path.join(dir, "messages");
process.env.NIXLS_FAKE = mode;
process.env.NIXLS_FAKE_LOG = log;
process.env.NIXLS_FAKE_MESSAGES = received;

const server = path.join(dir, "server.js");
const fake = JSON.stringify(path.join(__dirname, "fixtures", "fake-server.js"));
fs.writeFileSync(server, `#!${process.execPath}\nrequire(${fake});\n`, { mode: 0o755 });

const config = {};
const ui = {};
const { commands, errors, messages, status, channels, user, Uri } = install({ config, folder: dir, ui });
const extension = require("../out/extension.js");

// The client library drops a promise that is rejected when a server dies early.
// VS Code logs that. Here it would fail the test that is running.
const { LanguageClient } = require("vscode-languageclient/node");
const stop = LanguageClient.prototype.stop;
LanguageClient.prototype.stop = function (...args) {
  const stopped = stop.apply(this, args);
  stopped.catch(() => undefined);
  return stopped;
};

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const lines = (file) => fs.readFileSync(file, "utf8").split("\n").slice(0, -1).filter(Boolean);
const starts = () => lines(log).length;
const got = (name) => lines(received).map((line) => JSON.parse(line)).filter(({ method }) => method === name);

async function until(condition, what, ms = 15000) {
  for (const deadline = Date.now() + ms; !condition(); await sleep(20)) {
    assert.ok(Date.now() < deadline, `timed out waiting until ${what}`);
  }
}
const ready = () => until(() => status["nixls.server"].text === "nixls is ready", "the server is ready");

let subscriptions = [];
function activate(serverMode = "ok") {
  fs.writeFileSync(mode, serverMode);
  const memory = {};
  const state = { get: (key) => memory[key], update: async (key, value) => void (memory[key] = value) };
  subscriptions = [];
  extension.activate({
    extensionUri: Uri.file(dir),
    subscriptions,
    globalState: state,
    workspaceState: state,
  });
}

function changed(setting) {
  for (const listener of ui.configListeners) {
    listener({ affectsConfiguration: (section) => setting.startsWith(section) });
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
});
afterEach(async () => {
  await extension.deactivate();
  for (const item of subscriptions) {
    item.dispose();
  }
});
after(() => {
  fs.rmSync(dir, { recursive: true, force: true });
  setTimeout(() => process.exit(), 100).unref();
});

test("the status follows the server from its start to the end of indexing", async () => {
  activate("indexing");
  await until(() => status["nixls.server"].texts.includes("nixls is indexing"), "indexing shows");
  await until(() => status["nixls.server"].detail === "3/9 files", "the count shows");
  assert.strictEqual(status["nixls.server"].busy, true);
  await ready();
  assert.strictEqual(status["nixls.server"].busy, false);
  assert.strictEqual(status["nixls.server"].texts[0], "nixls is starting");
  assert.strictEqual(status["nixls.evaluation"].text, "Evaluation is off");
  assert.strictEqual(status["nixls.evaluation"].command.command, "nixls.turnOnEvaluation");
});

test("a server that crashes again and again is reported once", async () => {
  activate("crash");
  await until(() => status["nixls.server"].text === "nixls stopped", "the client gives up");
  await sleep(300);
  assert.deepStrictEqual(errors, [
    "nixls: the server stopped again and again, so it stays off. The setting nixls.serverPath names this server.",
  ]);
  assert.strictEqual(status["nixls.server"].command.command, "nixls.restart");
  assert.strictEqual(status["nixls.server"].severity, 1);
});

test("a server that refuses to start is reported once", async () => {
  activate("refuse");
  await until(() => status["nixls.server"].text === "nixls stopped", "the refusal shows");
  await sleep(300);
  assert.strictEqual(errors.length, 1, `errors: ${errors}`);
  assert.match(errors[0], /the server refused to start: no room/);
});

test("a server that is not on the PATH is reported, and the button starts it again", async () => {
  config.serverPath = "";
  const PATH = process.env.PATH;
  process.env.PATH = dir;
  try {
    let asked = 0;
    user.answer = (_, buttons) => {
      config.serverPath = server;
      return asked++ ? undefined : buttons[0];
    };
    activate();
    await ready();
  } finally {
    process.env.PATH = PATH;
  }
  assert.deepStrictEqual(errors, ['nixls: there is no program "nixls" on the PATH.']);
  assert.deepStrictEqual(messages[0].buttons, ["Restart Server", "Show Output"]);
});

test("spaces around the path of the server do not matter", async () => {
  config.serverPath = ` ${server} `;
  activate();
  await ready();
});

test("restarts keep one output channel, and the end closes it", async () => {
  activate();
  await ready();
  await commands["nixls.restart"]();
  await commands["nixls.restart"]();
  assert.strictEqual(channels.length, 1);
  await commands["nixls.showOutput"]();
  assert.strictEqual(channels[0].shown, true);
  await extension.deactivate();
  for (const item of subscriptions) {
    item.dispose();
  }
  assert.strictEqual(channels.length, 0);
});

test("a restart that is under way starts no server after deactivate", async () => {
  activate();
  await ready();
  const restarted = commands["nixls.restart"]();
  await extension.deactivate();
  await restarted;
  await sleep(300);
  assert.strictEqual(starts(), 1);
});

test("a crash does not bring back evaluation that was turned off", async () => {
  config["eval.enable"] = true;
  ui.userSettings = { "eval.enable": true };
  activate();
  // The client library also drops a rejected promise when a server dies in the
  // handshake or during a request. So no server ends here before those are over.
  const machine = status["nixls.evaluation"];
  await until(() => machine.text === "Evaluation is on" && !machine.busy, "the server answers");
  config["eval.enable"] = false;
  ui.userSettings = {};
  changed("nixls.eval.enable");
  await until(() => machine.text === "Evaluation is off", "the server knows");
  process.kill(Number(lines(log)[0]), "SIGKILL");
  await until(() => got("initialized").length === 2, "the server starts again");
  assert.deepStrictEqual(
    got("initialize").map(({ params }) => params.initializationOptions.eval.enable),
    [true, false]
  );
});

test("a changed path asks for a restart, once, and does nothing by itself", async () => {
  activate();
  await ready();
  let answer;
  user.answer = () => new Promise((resolve) => (answer = resolve));
  changed("nixls.serverPath");
  changed("nixls.optionsPath");
  changed("nixls.formatter");
  await sleep(200);
  assert.strictEqual(messages.length, 1);
  assert.strictEqual(starts(), 1);
  answer(messages[0].buttons[0]);
  await until(() => starts() === 2, "the server starts again");
});

test("every command of an untrusted workspace says what is missing", async () => {
  ui.trusted = false;
  activate();
  assert.strictEqual(status["nixls.server"].text, "nixls is off");
  assert.strictEqual(status["nixls.server"].command.command, "workbench.trust.manage");
  ui.answer = "Manage Trust";
  const names = Object.keys(commands).filter((name) => name !== "nixls.showOutput");
  assert.strictEqual(names.length, 6);
  for (const name of names) {
    await commands[name]();
  }
  assert.deepStrictEqual(new Set(ui.asked), new Set(["nixls is off: it starts when you trust this workspace."]));
  assert.strictEqual(ui.asked.length, 6);
  assert.deepStrictEqual(ui.executed[0], ["workbench.trust.manage"]);
  assert.deepStrictEqual([starts(), messages, errors], [0, [], []]);
});

test("no server starts for a folder that is not on disk", async () => {
  ui.folders = [{ uri: Uri.from({ scheme: "vscode-vfs", path: "/repo" }), name: "repo", index: 0 }];
  activate();
  await sleep(200);
  assert.strictEqual(starts(), 0);
  assert.strictEqual(status["nixls.server"].text, "nixls is off");
  assert.deepStrictEqual(errors, []);
});

test("the manifest and the code have the same commands", () => {
  activate();
  const { contributes } = require("../package.json");
  const names = contributes.commands.map(({ command }) => command).sort();
  assert.deepStrictEqual(Object.keys(commands).sort(), names);
  assert.deepStrictEqual(contributes.menus.commandPalette.map(({ command }) => command).sort(), names);
  for (const { when } of contributes.menus.commandPalette) {
    assert.match(when, /^isWorkspaceTrusted\b/);
  }
  for (const { steps } of contributes.walkthroughs) {
    for (const { description, media } of steps) {
      assert.ok(fs.existsSync(path.join(__dirname, "..", media.markdown)), media.markdown);
      for (const [, name] of description.matchAll(/\(command:(nixls\.\w+)\)/g)) {
        assert.ok(names.includes(name), name);
      }
    }
  }
});

test("the bundle, which is what ships, loads and has the same commands", () => {
  activate();
  const names = Object.keys(commands).sort();
  const { main } = require("../package.json");
  const bundle = require(path.join("..", main));
  assert.notStrictEqual(bundle, extension);
  for (const name of names) {
    delete commands[name];
  }
  ui.trusted = false;
  bundle.activate({ extensionUri: Uri.file(dir), subscriptions: [], globalState: {}, workspaceState: {} });
  assert.deepStrictEqual(Object.keys(commands).sort(), names);
});

test("the notices have the license of every package in the bundle", () => {
  const root = path.join(__dirname, "..");
  const { metafile } = require("esbuild").buildSync({
    absWorkingDir: root,
    entryPoints: ["src/extension.ts"],
    bundle: true,
    platform: "node",
    mainFields: ["module", "main"],
    external: ["vscode"],
    write: false,
    metafile: true,
  });
  const inputs = Object.keys(metafile.inputs).join("\n");
  const packages = new Set([...inputs.matchAll(/node_modules\/((?:@[^/]+\/)?[^/]+)/g)].map(([, name]) => name));
  assert.ok(packages.has("vscode-languageclient"));
  const notices = fs.readFileSync(path.join(root, "ThirdPartyNotices.txt"), "utf8");
  assert.deepStrictEqual([...packages].filter((name) => !notices.includes(`\n== ${name}\n`)), []);
});
