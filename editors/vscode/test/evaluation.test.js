// Checks when the extension lets the server evaluate, and its commands. Run
// `npm run compile` first.
const assert = require("node:assert");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { after, afterEach, beforeEach, test } = require("node:test");
const { install } = require("./fixtures/vscode");

const dir = fs.mkdtempSync(path.join(os.tmpdir(), "nixls-eval-"));
const messages = path.join(dir, "messages");
process.env.NIXLS_FAKE = path.join(dir, "mode");
process.env.NIXLS_FAKE_LOG = path.join(dir, "log");
process.env.NIXLS_FAKE_MESSAGES = messages;
process.env.NIXLS_FAKE_ANSWERS = JSON.stringify({
  "nix-lsp.evalHosts": {
    hosts: [
      { kind: "nixosConfigurations", name: "box" },
      { kind: "homeConfigurations", name: "me" },
    ],
    selected: { kind: "nixosConfigurations", name: "box" },
  },
  "nix-lsp.evalPreview": { markdown: "# Packages" },
});
fs.writeFileSync(process.env.NIXLS_FAKE, "ok");

const server = path.join(dir, "server.js");
const fake = JSON.stringify(path.join(__dirname, "fixtures", "fake-server.js"));
fs.writeFileSync(server, `#!${process.execPath}\nrequire(${fake});\n`, { mode: 0o755 });

const config = { serverPath: server };
const ui = {};
const { commands, errors, status, Uri } = install({ config, folder: dir, ui });
const extension = require("../out/extension.js");

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const received = () =>
  fs.readFileSync(messages, "utf8").split("\n").slice(0, -1).filter(Boolean).map((line) => JSON.parse(line));
const ran = (command) =>
  received()
    .filter((m) => m.method === "workspace/executeCommand" && m.params.command === `nix-lsp.${command}`)
    .map((m) => m.params.arguments);

async function until(condition, what) {
  for (const deadline = Date.now() + 8000; !condition(); await sleep(20)) {
    assert.ok(Date.now() < deadline, `timed out waiting until ${what}`);
  }
}

let remembered;
function activate() {
  extension.activate({
    extensionUri: Uri.file(dir),
    subscriptions: [],
    globalState: { get() {}, async update() {} },
    workspaceState: {
      get: (key) => remembered[key],
      update: async (key, value) => void (remembered[key] = value),
    },
  });
}

// changeSettings tells every listener, as the client library has one too.
function changeSettings() {
  for (const listener of ui.configListeners) {
    listener({ affectsConfiguration: (name) => name === "nixls.eval" });
  }
}

// sent returns the evaluation settings of the initialize request.
async function sent() {
  await until(() => received().length > 0, "the server started");
  return received()[0].params.initializationOptions.eval;
}

beforeEach(() => {
  fs.writeFileSync(messages, "");
  remembered = {};
  errors.length = 0;
  for (const key of Object.keys(ui)) {
    delete ui[key];
  }
  delete config["eval.enable"];
});
afterEach(() => extension.deactivate());
after(() => {
  fs.rmSync(dir, { recursive: true, force: true });
  setTimeout(() => process.exit(), 100).unref();
});

test("evaluation is off by default", async () => {
  activate();
  const settings = await sent();
  assert.strictEqual(settings.enable, false);
  assert.strictEqual(settings.workspaceTrusted, true);
});

test("the user's own setting turns it on without a question", async () => {
  config["eval.enable"] = true;
  config["eval.memoryLimitMB"] = 2048;
  ui.userSettings = { "eval.enable": true };
  activate();
  const settings = await sent();
  assert.strictEqual(settings.enable, true);
  assert.strictEqual(settings.memoryLimitMB, 2048);
  assert.strictEqual(ui.asked, undefined);
});

test("no server starts before the workspace is trusted", async () => {
  config["eval.enable"] = true;
  ui.userSettings = { "eval.enable": true };
  ui.trusted = false;
  activate();
  await sleep(300);
  assert.deepStrictEqual(received(), []);
  ui.trusted = true;
  ui.grantTrust();
  assert.strictEqual((await sent()).workspaceTrusted, true);
});

// VS Code ignores these settings of the workspace until the user trusts it.
test("every setting that runs a program is restricted", () => {
  const { capabilities, contributes } = require("../package.json");
  const restricted = capabilities.untrustedWorkspaces.restrictedConfigurations;
  const names = Object.keys(contributes.configuration.properties);
  const risky = names.filter((name) => /eval|formatter|serverPath/.test(name));
  assert.strictEqual(risky.length, 5);
  assert.deepStrictEqual(risky.filter((name) => !restricted.includes(name)), []);
});

test("a setting of the repository needs a yes", async () => {
  config["eval.enable"] = true;
  ui.answer = "Evaluate";
  activate();
  assert.strictEqual((await sent()).enable, false);
  await until(() => ran("evalConfigure").length === 1, "the answer arrived");
  assert.strictEqual(ran("evalConfigure")[0][0].enable, true);
  assert.strictEqual(ui.asked.length, 1);
});

test("a no to the repository's setting is remembered", async () => {
  config["eval.enable"] = true;
  ui.answer = "Don't Evaluate";
  activate();
  await sent();
  await sleep(200);
  changeSettings();
  await until(() => ran("evalConfigure").length === 1, "the settings arrived");
  assert.strictEqual(ran("evalConfigure")[0][0].enable, false);
  assert.strictEqual(ui.asked.length, 1);
});

test("a changed setting reaches the running server", async () => {
  activate();
  await sent();
  config["eval.enable"] = true;
  ui.userSettings = { "eval.enable": true };
  changeSettings();
  await until(() => ran("evalConfigure").length === 1, "the settings arrived");
  assert.strictEqual(ran("evalConfigure")[0][0].enable, true);
});

test("the commands ask the server", async () => {
  activate();
  ui.pick = "me";
  await commands["nixls.selectConfiguration"]();
  assert.deepStrictEqual(ran("evalSelectHost"), [[{ kind: "homeConfigurations", name: "me" }]]);
  await commands["nixls.previewRebuild"]();
  const [command, uri] = ui.executed.at(-1);
  assert.strictEqual(command, "markdown.showPreview");
  assert.strictEqual(ui.pages.provideTextDocumentContent(uri), "# Packages");
  assert.deepStrictEqual(errors, []);
});

const evaluation = () => status["nixls.evaluation"];

test("the status names the machine and follows a change", async () => {
  config["eval.enable"] = true;
  ui.userSettings = { "eval.enable": true };
  activate();
  await until(() => evaluation().text === "Values from box", "the machine shows");
  assert.strictEqual(evaluation().detail, "NixOS");
  assert.strictEqual(evaluation().command.command, "nixls.selectConfiguration");
  assert.ok(evaluation().texts.includes("Evaluating box"));
  ui.pick = "me";
  await commands["nixls.selectConfiguration"]();
  await until(() => evaluation().text === "Values from me", "the other machine shows");
  assert.deepStrictEqual(ran("evalHosts").length, 1, "only the picker asks for the machines");
  config["eval.enable"] = false;
  ui.userSettings = {};
  changeSettings();
  await until(() => evaluation().text === "Evaluation is off", "it goes off");
});

test("the status shows a failed evaluation, with a button that opens the error", async () => {
  const answers = process.env.NIXLS_FAKE_ANSWERS;
  config["eval.enable"] = true;
  ui.userSettings = { "eval.enable": true };
  try {
    process.env.NIXLS_FAKE_ANSWERS = JSON.stringify({ ...JSON.parse(answers), "nix-lsp.evalTrace": { trace: "no x" } });
    activate();
    await until(() => evaluation().text === "Evaluation of box failed", "the failure shows");
  } finally {
    process.env.NIXLS_FAKE_ANSWERS = answers;
  }
  assert.deepStrictEqual([evaluation().detail, evaluation().severity], ["no x", 1]);
  assert.strictEqual(evaluation().command.command, "nixls.showEvaluationTrace");
  await commands["nixls.showEvaluationTrace"]();
  assert.deepStrictEqual([ran("evalTrace").length, errors], [1, []]);
});

test("the command turns evaluation on only after a yes", async () => {
  activate();
  await sent();
  await commands["nixls.turnOnEvaluation"]();
  assert.deepStrictEqual([config["eval.enable"], ran("evalConfigure").length], [undefined, 0]);
  ui.answer = "This Workspace";
  await commands["nixls.turnOnEvaluation"]();
  assert.deepStrictEqual(ui.workspaceSettings, { "eval.enable": true });
  assert.strictEqual(ui.userSettings, undefined);
  assert.strictEqual(ran("evalConfigure").at(-1)[0].enable, true);
  await sleep(200);
  // Two times the command, and no question about the setting it wrote itself.
  assert.strictEqual(ui.asked.length, 2);
});

test("the command can turn evaluation on for all workspaces", async () => {
  activate();
  await sent();
  ui.answer = "All Trusted Workspaces";
  await commands["nixls.turnOnEvaluation"]();
  assert.deepStrictEqual(ui.userSettings, { "eval.enable": true });
  assert.strictEqual(ran("evalConfigure").at(-1)[0].enable, true);
});

test("a yes that could not be saved does not allow the repository's setting", async () => {
  activate();
  await sent();
  ui.answer = "This Workspace";
  ui.readOnly = true;
  await commands["nixls.turnOnEvaluation"]();
  assert.deepStrictEqual(errors, ["nixls: the settings are read-only"]);
  assert.strictEqual(remembered["nixls.eval.allowed"], undefined);
});

test("a restart does not repeat a question that is still open", async () => {
  config["eval.enable"] = true;
  let reply;
  ui.answer = new Promise((resolve) => (reply = resolve));
  activate();
  await until(() => ui.asked?.length === 1, "the question shows");
  await commands["nixls.restart"]();
  await sleep(200);
  assert.strictEqual(ui.asked.length, 1);
  reply("Evaluate");
  await until(() => ran("evalConfigure").length === 1, "the answer arrived");
  assert.strictEqual(ran("evalConfigure")[0][0].enable, true);
});
