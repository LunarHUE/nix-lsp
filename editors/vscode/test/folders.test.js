// Checks windows with several folders: which server reads which file, and what the
// user sees of it. Run `npm run compile` first.
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { test } = require("node:test");
const {
  activate, alive, changed, commands, config, dir, editor, errors, evaluation, events, file, folder, got, messages,
  opened, ran, received, running, server, settle, started, text, ui, until, user, Uri,
} = require("./fixtures/window");

for (const name of ["api/nested", "web", "docs", "loose/deep"]) {
  fs.mkdirSync(path.join(dir, name), { recursive: true });
}

test("one folder has one server, from the start, for every file", async () => {
  activate(["api"]);
  await running("api");
  editor.open(file("api/a.nix"));
  editor.open(file("loose/b.nix"));
  await until(() => opened().length === 2, "the files open");
  assert.deepStrictEqual(started(), ["api"]);
});

// The server refuses every request about a file that is not on disk.
test("a file that was never saved goes to no server, and starts none", async () => {
  const unsaved = Uri.from({ scheme: "untitled", path: "Untitled-1" });
  activate(["api", "web"]);
  editor.open(unsaved);
  await settle();
  assert.deepStrictEqual(started(), []);
  editor.open(file("api/a.nix"));
  await running("api");
  await until(() => opened().length > 0, "the file opens");
  await settle();
  assert.deepStrictEqual(opened(), [["api", file("api/a.nix").toString()]]);
  assert.deepStrictEqual([...ui.formatters].filter((f) => editor.match(f.selector, ui.documents[0])), []);
});

test("a file that was never saved goes to no server in a window with one folder", async () => {
  activate(["api"]);
  await running("api");
  editor.open(Uri.from({ scheme: "untitled", path: "Untitled-1" }));
  editor.open(file("api/a.nix"));
  await until(() => opened().length > 0, "the file opens");
  await settle();
  assert.deepStrictEqual(opened(), [["api", file("api/a.nix").toString()]]);
});

test("each folder gets a server when its first Nix file opens", async () => {
  activate(["api", "web", "docs"]);
  editor.open(file("docs/readme.md"), "markdown");
  await settle();
  assert.deepStrictEqual(started(), []);
  editor.open(file("web/a.nix"));
  await running("web");
  editor.open(file("web/b.nix"));
  editor.open(file("api/c.nix"));
  await running("web", "api");
  await until(() => opened().length === 3, "the files open");
  assert.deepStrictEqual(opened().sort(), [
    ["api", file("api/c.nix").toString()],
    ["web", file("web/a.nix").toString()],
    ["web", file("web/b.nix").toString()],
  ]);
  for (const { at, params } of got("initialize")) {
    assert.deepStrictEqual(params.workspaceFolders, [{ uri: file(at).toString(), name: at }]);
    assert.strictEqual(params.rootUri, file(at).toString());
  }
});

test("a file that is open at the start starts only its server", async () => {
  ui.documents = [{ uri: file("web/a.nix"), languageId: "nix", version: 1, getText: () => "" }];
  activate(["api", "web"]);
  await running("web");
  await settle();
  assert.deepStrictEqual(started(), ["web"]);
});

test("the server of the outer folder reads a folder inside it", async () => {
  activate(["api/nested", "web", "api"]);
  editor.open(file("api/nested/a.nix"));
  await running("api");
  editor.open(file("api/b.nix"));
  await until(() => opened().length === 2, "both files open");
  await settle();
  assert.deepStrictEqual(started(), ["api"]);
  const both = ui.documents.map((document) => [...ui.formatters].filter((f) => editor.match(f.selector, document)).length);
  assert.deepStrictEqual(both, [1, 1]);
});

test("files in no folder go to the first folder's server, and to no other", async () => {
  activate(["api", "web"]);
  editor.open(file("web/a.nix"));
  await running("web");
  editor.open(file("loose/b.nix"));
  await running("web", "api");
  editor.open(file("loose/deep/c.nix"));
  editor.open(Uri.from({ scheme: "untitled", path: "Untitled-1" }));
  editor.open(file("d.nix"));
  editor.open(Uri.file("/nix/store/x/e.nix"));
  editor.open(Uri.from({ scheme: "git", path: file("web/a.nix").path }));
  await until(() => opened().length === 5, "the files open");
  await settle();
  assert.deepStrictEqual(opened().map(([at]) => at), ["web", "api", "api", "api", "api"]);
  const formatters = ui.documents.map(
    (document) => [...ui.formatters].filter((f) => editor.match(f.selector, document)).length
  );
  assert.deepStrictEqual(formatters, [1, 1, 1, 0, 1, 1, 0]);
});

test("a folder that leaves the window takes its server along, and a new one works", async () => {
  activate(["api", "web", "docs"]);
  editor.open(file("api/a.nix"));
  const web = editor.open(file("web/a.nix"));
  await running("api", "web");
  ui.documents = ui.documents.filter((document) => document !== web);
  editor.focus(undefined);
  editor.setFolders(["api", "docs"].map(folder));
  await until(() => alive().length === 1, "the server stops");
  assert.deepStrictEqual(got("exit").map(({ at }) => at), ["web"]);
  editor.setFolders(["api", "docs", "web"].map(folder));
  await settle();
  assert.deepStrictEqual(started(), ["api", "web"], "the folder alone starts nothing");
  editor.open(file("web/a.nix"));
  await running("api", "web", "web");
  assert.strictEqual(alive().length, 2);
});

test("from one folder to two and back", async () => {
  activate(["api"]);
  await running("api");
  editor.open(file("api/a.nix"));
  editor.setFolders(["api", "web"].map(folder));
  editor.open(file("web/a.nix"));
  await until(() => started().includes("web"), "web runs");
  await until(() => alive().length === 2, "two servers run");
  editor.setFolders(["api"].map(folder));
  await until(() => alive().length === 1, "one server runs");
  await until(() => text() === "nixls is ready", "it is ready");
  await settle();
  assert.strictEqual(alive().length, 1);
});

test("a server hears only of changed files in its own folder", async () => {
  activate(["api", "web"]);
  editor.open(file("api/a.nix"));
  editor.open(file("web/a.nix"));
  await running("api", "web");
  await until(() => opened().length === 2, "the files open");
  editor.fileChanged(file("web/flake.lock"));
  editor.fileChanged(file("api/b.nix"));
  await until(() => events().length >= 2, "the changes arrive");
  await settle();
  assert.deepStrictEqual(events().sort(), [
    ["api", file("api/b.nix").toString()],
    ["web", file("web/flake.lock").toString()],
  ]);
});

test("a command of the server goes to the server of its file", async () => {
  activate(["api", "web"]);
  editor.open(file("api/a.nix"));
  editor.open(file("web/a.nix"));
  await running("api", "web");
  await until(() => commands["nix-lsp.hello"], "the command exists");
  await commands["nix-lsp.hello"]({ uri: file("api/a.nix").toString() });
  await commands["nix-lsp.hello"](file("web/a.nix").toString());
  await commands["nix-lsp.hello"]();
  assert.deepStrictEqual(ran("hello").map(({ at }) => at), ["api", "web", "web"]);
});

test("a restart is for the folder of the active editor, and names it", async () => {
  activate(["api", "web"]);
  editor.open(file("api/a.nix"));
  editor.open(file("web/a.nix"));
  await running("api", "web");
  editor.focus(ui.documents[0]);
  await commands["nixls.restart"]();
  assert.deepStrictEqual(started(), ["api", "api", "web"]);
  assert.strictEqual(alive().length, 2);
});

test("a request that a restart overtakes shows no error", async () => {
  activate(["api", "web"], "overtaken");
  editor.open(file("api/a.nix"));
  await running("api");
  await until(() => ui.formatters?.size > 0, "the server formats");
  const [{ provider }] = ui.formatters;
  const token = { isCancellationRequested: false, onCancellationRequested: () => ({ dispose() {} }) };
  const edits = provider.provideDocumentFormattingEdits(ui.documents[0], { tabSize: 2, insertSpaces: true }, token);
  await until(() => got("textDocument/formatting").length === 1, "the server has the request");
  editor.focus(ui.documents[0]);
  await Promise.all([commands["nixls.restart"](), edits.then((found) => assert.ok(!found?.length))]);
  assert.deepStrictEqual(errors, []);
});

test("a restart of a folder without a server starts one", async () => {
  activate(["api", "web"]);
  ui.pick = "web";
  await commands["nixls.restart"]();
  await running("web");
  await settle();
  assert.deepStrictEqual(started(), ["web"]);
});

test("servers that miss the same program say so once, and one button restarts them", async () => {
  config.serverPath = path.join(dir, "missing");
  let answer;
  user.answer = () => new Promise((resolve) => (answer = resolve));
  activate(["api", "web", "docs"]);
  editor.open(file("api/a.nix"));
  editor.open(file("web/a.nix"));
  await until(() => errors.length > 0, "the error shows");
  await settle();
  assert.strictEqual(errors.length, 1);
  assert.match(errors[0], /^nixls \(api, web\): there is no file .*missing\. The setting nixls\.serverPath/);
  config.serverPath = server;
  answer("Restart Server");
  await running("api", "web");
});

test("a server that stops again and again names its folder", async () => {
  activate(["api", "web"], "crash");
  editor.open(file("web/a.nix"));
  await until(() => errors.length > 0, "the error shows");
  assert.strictEqual(errors.length, 1);
  assert.match(errors[0], /^nixls \(web\): the server stopped again and again, so it stays off\./);
});

test("a missing Nix is offered once, and the same message of two servers shows once", async () => {
  process.env.NIXLS_FAKE_SAYS = "cannot evaluate";
  activate(["api", "web"], "no-nix");
  editor.open(file("api/a.nix"));
  editor.open(file("web/a.nix"));
  await running("api", "web");
  await settle();
  assert.deepStrictEqual(ui.asked, ["api, web: cannot evaluate"]);
  assert.deepStrictEqual(messages.map(({ message }) => message.replace(/\. .*/, "")), [
    "Nix is not installed",
    "api, web: Update failed: no Nix",
  ]);
});

test("commands are for the folder of the active editor, and ask without one", async () => {
  activate(["api", "web"]);
  const api = editor.open(file("api/a.nix"));
  editor.open(file("web/a.nix"));
  await running("api", "web");
  await commands["nixls.previewRebuild"]();
  editor.focus(api);
  await commands["nixls.previewRebuild"]();
  assert.deepStrictEqual(ran("evalPreview").map(({ at }) => at), ["web", "api"]);
  assert.strictEqual(ui.picks, undefined);

  // The settings of the user are in no folder, but say nothing about one.
  editor.open(file("settings.json"), "json");
  ui.pick = "web";
  await commands["nixls.previewRebuild"]();
  assert.deepStrictEqual(ui.picks, [{ title: "Folder for this nixls command", labels: ["api", "web"] }]);
  assert.strictEqual(ran("evalPreview").at(-1).at, "web");
  ui.pick = undefined;
  await commands["nixls.previewRebuild"]();
  assert.strictEqual(ran("evalPreview").length, 3);
  assert.deepStrictEqual(errors, []);
});

test("the status is about the folder of the active editor", async () => {
  ui.folderSettings = { [file("web").path]: { "eval.enable": true } };
  ui.userSettings = { "eval.enable": true };
  activate(["api", "web"]);
  const api = editor.open(file("api/a.nix"));
  const web = editor.open(file("web/a.nix"));
  await running("api", "web");
  await until(() => evaluation().text === "Values from box", "web shows its machine");
  editor.focus(api);
  await until(() => evaluation().text === "Evaluation is off", "api shows that it is off");
  editor.focus(web);
  assert.strictEqual(evaluation().text, "Values from box");
});

test("the settings and the consent are those of the folder", async () => {
  ui.folderSettings = {
    [file("api").path]: { "eval.enable": true, "eval.timeoutSeconds": 7 },
    [file("web").path]: { "eval.enable": true },
  };
  ui.answer = (message) => (message.includes("folder api") ? "Evaluate" : undefined);
  activate(["api", "web"]);
  editor.open(file("api/a.nix"));
  editor.open(file("web/a.nix"));
  await running("api", "web");
  for (const { at, params } of got("initialize")) {
    const { enable, timeoutSeconds } = params.initializationOptions.eval;
    assert.deepStrictEqual([enable, timeoutSeconds], [false, at === "api" ? 7 : 0]);
  }
  await until(() => ui.asked?.length === 2, "it asks for both");
  await until(() => ran("evalConfigure").some(({ at, params }) => at === "api" && params.arguments[0].enable), "api evaluates");
  await settle();
  assert.ok(ran("evalConfigure").every(({ at, params }) => at === "api" || !params.arguments[0].enable));

  fs.writeFileSync(received, "");
  changed("nixls.eval.enable", file("web"));
  await until(() => ran("evalConfigure").length > 0, "the change arrives");
  await settle();
  assert.deepStrictEqual(ran("evalConfigure").map(({ at }) => at), ["web"]);
});

test("nothing runs in an untrusted window, and trust starts only what is open", async () => {
  ui.trusted = false;
  activate(["api", "web"]);
  editor.open(file("web/a.nix"));
  editor.setFolders(["api", "web", "docs"].map(folder));
  await commands["nixls.restart"]();
  await settle();
  assert.deepStrictEqual(started(), []);
  ui.trusted = true;
  ui.grantTrust();
  await running("web");
});
