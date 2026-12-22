// Checks linked git worktrees inside a folder of the window. Each is a checkout of its
// own, so it has a server of its own. Run `npm run compile` first.
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { beforeEach, test } = require("node:test");
const {
  activate, alive, changed, commands, config, dir, editor, errors, evaluation, events, file, folder, got, memory,
  messages, opened, ran, received, running, settle, started, text, ui, until, user, Uri,
} = require("./fixtures/window");
const { timing } = require("../out/servers");
const { forgetAll, gitDirOf, isWorktree } = require("../out/worktrees");

// worktree makes what the extension sees of `git worktree add`.
function worktree(at, repository = "main") {
  const gitDir = path.join(dir, repository, ".git", "worktrees", path.basename(at));
  fs.mkdirSync(gitDir, { recursive: true });
  fs.mkdirSync(path.join(dir, at), { recursive: true });
  fs.writeFileSync(path.join(dir, at, ".git"), `gitdir: ${gitDir}\n`);
  return gitDir;
}

const w1 = "main/.worktrees/w1";
const w2 = "main/w2";
const inner = `${w1}/deep/inner`;
worktree(w1);
worktree(w2);
worktree(inner);
fs.mkdirSync(path.join(dir, "main/.git/modules/sub"), { recursive: true });
fs.mkdirSync(path.join(dir, "main/sub"));
fs.writeFileSync(path.join(dir, "main/sub/.git"), "gitdir: ../.git/modules/sub\n");
["other", "crowd"].forEach((name) => fs.mkdirSync(path.join(dir, name)));

const uri = (name) => file(name).toString();
const at = (list) => list.map(({ at }) => at);
const token = { isCancellationRequested: false, onCancellationRequested: () => ({ dispose() {} }) };

beforeEach(() => {
  timing.idleMs = 60_000;
});

test("the .git file decides what a linked worktree is", () => {
  const place = path.join(dir, "odd");
  const main = path.join(dir, "main", ".git");
  fs.mkdirSync(place);
  const read = (content) => {
    fs.writeFileSync(path.join(place, ".git"), content);
    return gitDirOf(place);
  };
  const w = path.join(main, "worktrees", "w");
  assert.strictEqual(read(`gitdir: ${w}`), w);
  assert.strictEqual(read(`gitdir: ${w}\n`), w);
  assert.strictEqual(read(`gitdir: ${w}\r\n`), w);
  assert.strictEqual(read(`gitdir: ${w}/\n\n`), w);
  assert.strictEqual(read("gitdir: ../main/.git/worktrees/w\n"), w);
  assert.ok(read("gitdir: C:\\src\\main\\.git\\worktrees\\w\r\n"));
  assert.ok(read("gitdir: C:/src/main/.git/worktrees/w\n"));
  // A worktree of a bare repository.
  assert.strictEqual(read("gitdir: /src/main.git/worktrees/w\n"), "/src/main.git/worktrees/w");
  assert.strictEqual(read("gitdir: ../main/.git/modules/sub\n"), undefined);
  assert.strictEqual(read(`gitdir: ${w}/modules/sub\n`), undefined);
  assert.strictEqual(read("gitdir: worktrees\n"), undefined);
  assert.strictEqual(read(w), undefined);
  assert.strictEqual(read(""), undefined);
  fs.rmSync(path.join(place, ".git"));
  assert.strictEqual(gitDirOf(place), undefined);
  fs.mkdirSync(path.join(place, ".git", "worktrees"), { recursive: true });
  assert.strictEqual(gitDirOf(place), undefined);
});

test("a worktree gets its own server when a file of it opens", async () => {
  activate(["main"]);
  await running("main");
  editor.open(file("main/a.nix"));
  editor.open(file("main/sub/a.nix"));
  editor.open(file(`${w1}/readme.md`), "markdown");
  editor.fileChanged(file(`${w1}/a.nix`));
  await settle();
  assert.deepStrictEqual(started(), ["main"]);

  editor.open(file(`${w1}/a.nix`));
  editor.open(file(`${w1}/lib/b.nix`));
  await running("main", w1);
  editor.open(file(`${w2}/a.nix`));
  editor.open(file(`${inner}/lib/a.nix`));
  await running("main", w1, w2, inner);
  await until(() => opened().length === 6, "the files open");
  await settle();
  assert.deepStrictEqual(
    opened().sort(),
    [
      ["main", uri("main/a.nix")],
      ["main", uri("main/sub/a.nix")],
      [w1, uri(`${w1}/a.nix`)],
      [w1, uri(`${w1}/lib/b.nix`)],
      [w2, uri(`${w2}/a.nix`)],
      [inner, uri(`${inner}/lib/a.nix`)],
    ].sort()
  );
  for (const { at, params } of got("initialize")) {
    assert.strictEqual(params.rootUri, uri(at));
    assert.deepStrictEqual(params.workspaceFolders, [{ uri: uri(at), name: path.basename(at) }]);
  }
});

test("everything about a document goes to the server of its checkout", async () => {
  process.env.NIXLS_FAKE_CAPABILITIES = JSON.stringify({
    textDocumentSync: 1,
    hoverProvider: true,
    documentFormattingProvider: true,
  });
  activate(["main"]);
  const documents = [editor.open(file("main/a.nix")), editor.open(file(`${w1}/a.nix`))];
  await running("main", w1);
  await until(() => opened().length === 2, "the files open");
  for (const document of documents) {
    const matching = (all) => [...all].filter(({ selector }) => editor.match(selector, document));
    // VS Code asks which one to use if there are two.
    const [formatter, ...others] = matching(ui.formatters);
    assert.deepStrictEqual(others, []);
    await formatter.provider.provideDocumentFormattingEdits(document, { tabSize: 2, insertSpaces: true }, token);
    for (const { provider } of matching(ui.hovers)) {
      await provider.provideHover(document, { line: 0, character: 0 }, token);
    }
    editor.edit(document);
  }
  await until(() => got("textDocument/didChange").length === 2, "the edits arrive");
  documents.forEach((document) => editor.close(document));
  await until(() => got("textDocument/didClose").length === 2, "the files close");
  await settle();
  for (const method of ["formatting", "hover", "didChange", "didClose"]) {
    assert.deepStrictEqual(
      got(`textDocument/${method}`).map(({ at, params }) => [at, params.textDocument.uri]).sort(),
      [["main", uri("main/a.nix")], [w1, uri(`${w1}/a.nix`)]].sort(),
      method
    );
  }
});

test("a worktree's file that is open at the start gets its server", async () => {
  ui.documents = [{ uri: file(`${w1}/a.nix`), languageId: "nix", version: 1, getText: () => "" }];
  activate(["main"]);
  await running("main", w1);
  await until(() => opened().length === 1, "the file opens");
  await settle();
  assert.deepStrictEqual(opened(), [[w1, uri(`${w1}/a.nix`)]]);
});

test("a window with several folders has servers for their worktrees too", async () => {
  activate(["main", "other"]);
  editor.open(file(`${w1}/a.nix`));
  await running(w1);
  editor.open(file("main/a.nix"));
  editor.open(file("other/a.nix"));
  await running(w1, "main", "other");
  await until(() => opened().length === 3, "the files open");
  await settle();
  assert.deepStrictEqual(opened().map(([at]) => at).sort(), ["main", "other", w1].sort());
  // Without its folder a worktree is a directory like any other.
  editor.setFolders(["other"].map(folder));
  await until(() => alive().length === 1, "the servers of the folder and its worktree stop");
});

test("a worktree's server stops some time after its last file closes", async () => {
  timing.idleMs = 700;
  activate(["main"]);
  const main = editor.open(file("main/a.nix"));
  const a = editor.open(file(`${w1}/a.nix`));
  const b = editor.open(file(`${w1}/b.nix`));
  await running("main", w1);
  editor.close(main);
  editor.close(a);
  await settle();
  await settle();
  assert.strictEqual(alive().length, 2, "a file is still open");
  editor.close(b);
  await settle();
  const c = editor.open(file(`${w1}/c.nix`));
  await settle();
  await settle();
  assert.strictEqual(alive().length, 2, "a file opened again in time");
  editor.close(c);
  await until(() => alive().length === 1, "the server stops");
  assert.deepStrictEqual(at(got("exit")), [w1]);
  assert.deepStrictEqual(errors, []);
  editor.open(file(`${w1}/a.nix`));
  await running("main", w1, w1);
  await until(() => opened().at(-1)[0] === w1 && opened().length === 5, "the file opens");
});

test("what is known about directories is bounded", (t) => {
  forgetAll();
  const stat = t.mock.method(fs, "statSync");
  const name = (i) => path.join(dir, "none", String(i));
  for (let i = 0; i < 25_000; i++) {
    isWorktree(name(i % 5));
  }
  assert.strictEqual(stat.mock.callCount(), 5);
  for (let i = 0; i <= 10_000; i++) {
    isWorktree(name(i));
  }
  isWorktree(name(0));
  assert.strictEqual(stat.mock.callCount(), 10_002, "it forgot the first ones");
});

// burst is what a program that writes to all worktrees causes.
const crowd = 500;
async function burst() {
  for (let i = 0; i < crowd; i++) {
    if (!fs.existsSync(path.join(dir, `crowd/.worktrees/t${i}`))) {
      worktree(`crowd/.worktrees/t${i}`, "crowd");
    }
  }
  const counted = ["statSync", "lstatSync", "readFileSync", "openSync", "readdirSync", "existsSync"];
  const real = Object.fromEntries(counted.map((name) => [name, fs[name]]));
  let reads = 0;
  counted.forEach((name) => (fs[name] = (...args) => (reads++, real[name](...args))));
  try {
    const began = performance.now();
    for (let i = 0; i < 5000; i++) {
      const name = ["a.nix", "flake.lock", "lib/b.nix", `new${i}/c.nix`][i % 4];
      const happens = [editor.fileChanged, editor.fileCreated, editor.fileDeleted][i % 3];
      happens(file(`crowd/.worktrees/t${i % crowd}/${name}`));
    }
    return { reads, ms: performance.now() - began };
  } finally {
    Object.assign(fs, real);
  }
}

test("changes in worktrees that nobody has open cost no message and few reads", async (t) => {
  activate(["crowd"]);
  editor.open(file("crowd/a.nix"));
  await running("crowd");
  await until(() => opened().length === 1, "the file opens");
  const first = await burst();
  const second = await burst();
  await settle();
  await settle();
  const sent = got("workspace/didChangeWatchedFiles");
  t.diagnostic(`${sent.length} messages with ${events().length} changes, ${JSON.stringify([first, second])}`);
  assert.strictEqual(sent.length, 0);
  assert.ok(first.reads <= 2 * crowd + 10, `${first.reads} reads`);
  assert.strictEqual(second.reads, 0);
  assert.deepStrictEqual(started(), ["crowd"]);
});

test("a server hears only of changed files in its own checkout", async () => {
  activate(["main"]);
  editor.open(file(`${inner}/a.nix`));
  await running("main", inner);
  await until(() => opened().length === 1, "the file opens");
  editor.fileChanged(file("main/b.nix"));
  editor.fileCreated(file(`${inner}/flake.lock`));
  editor.fileDeleted(file(`${inner}/b.nix`));
  editor.fileChanged(file(`${w1}/b.nix`));
  editor.fileChanged(file(`${w2}/b.nix`));
  await until(() => events().length >= 3, "the changes arrive");
  await settle();
  assert.deepStrictEqual(events().sort(), [
    [inner, uri(`${inner}/b.nix`)],
    [inner, uri(`${inner}/flake.lock`)],
    ["main", uri("main/b.nix")],
  ].sort());
  const types = got("workspace/didChangeWatchedFiles").flatMap(({ params }) => params.changes.map(({ type }) => type));
  assert.deepStrictEqual(types.sort(), [1, 2, 3]);
});

test("worktrees come and go while the window is open", async () => {
  const late = "main/.worktrees/late";
  activate(["main"]);
  await running("main");
  // The extension knows the directory before it is a worktree.
  fs.mkdirSync(path.join(dir, late));
  editor.open(file(`${late}/a.nix`));
  editor.fileChanged(file(`${late}/b.nix`));
  await until(() => opened().length === 1 && events().length === 1, "main hears of it");
  worktree(late);
  editor.fileCreated(file(`${late}/.git`));
  await running("main", late);
  await until(() => opened().length === 2, "the file moves");
  assert.deepStrictEqual(got("textDocument/didClose").map(({ at }) => at), ["main"]);
  editor.fileChanged(file(`${late}/b.nix`));
  await until(() => events().length === 2, "the change arrives");
  assert.strictEqual(events()[1][0], late);

  // VS Code says only that the directory has gone, not what was in it.
  fs.rmSync(path.join(dir, late), { recursive: true });
  editor.fileDeleted(file(late));
  await until(() => alive().length === 1, "its server stops");
  await until(() => opened().length === 3, "the open file moves back");
  assert.strictEqual(opened()[2][0], "main");

  // The .git file alone goes, and the directory stays.
  worktree(late);
  editor.fileCreated(file(`${late}/.git`));
  await until(() => alive().length === 2, "a server runs again");
  fs.rmSync(path.join(dir, late, ".git"));
  editor.fileDeleted(file(`${late}/.git`));
  await until(() => alive().length === 1, "the server stops again");
  editor.fileChanged(file(`${late}/c.nix`));
  await until(() => events().at(-1)[1] === uri(`${late}/c.nix`), "the change arrives");
  assert.strictEqual(events().at(-1)[0], "main");
  assert.deepStrictEqual(errors, []);
});

test("a yes to the main checkout does not count for a worktree", async () => {
  ui.workspaceSettings = { "eval.enable": true };
  config["eval.enable"] = true;
  ui.answer = (message) => (message.includes("w1") ? undefined : "Evaluate");
  activate(["main"]);
  editor.open(file("main/a.nix"));
  editor.open(file(`${w1}/a.nix`));
  await running("main", w1);
  await until(() => ui.asked?.length === 2, "it asks for both");
  await until(() => ran("evalConfigure").some(({ at, params }) => at === "main" && params.arguments[0].enable), "main evaluates");
  await settle();
  const enabled = () => ran("evalConfigure").filter(({ params }) => params.arguments[0].enable).map(({ at }) => at);
  assert.ok(got("initialize").every(({ params }) => !params.initializationOptions.eval.enable));
  assert.ok(!enabled().includes(w1));

  // A yes to the worktree is for it alone.
  ui.answer = "Evaluate";
  changed("nixls.eval.enable");
  await until(() => enabled().includes(w1), "w1 evaluates");
  editor.open(file(`${w2}/a.nix`));
  ui.answer = undefined;
  await running("main", w1, w2);
  await until(() => ui.asked.length === 4, "it asks for w2");
  assert.match(ui.asked[3], /w2/);
  await settle();
  assert.ok(!enabled().includes(w2));

  // The answers go with the setting.
  ui.workspaceSettings = {};
  config["eval.enable"] = false;
  changed("nixls.eval.enable");
  await until(() => Object.values(memory).every((value) => value === undefined), "the answers are gone");
});

test("evaluation that is on for the user is on for a worktree, with the settings of its folder", async () => {
  ui.userSettings = { "eval.enable": true };
  config["eval.enable"] = true;
  ui.folderSettings = { [file("main").path]: { "eval.timeoutSeconds": 7 } };
  activate(["main", "other"]);
  editor.open(file(`${w1}/a.nix`));
  await running(w1);
  const { enable, timeoutSeconds } = got("initialize")[0].params.initializationOptions.eval;
  assert.deepStrictEqual([enable, timeoutSeconds], [true, 7]);
  assert.strictEqual(ui.asked, undefined);
});

test("turning evaluation on in a worktree is no yes for the main checkout", async () => {
  activate(["main"]);
  editor.open(file("main/a.nix"));
  editor.open(file(`${w1}/a.nix`));
  await running("main", w1);
  ui.answer = "This Worktree";
  await commands["nixls.turnOnEvaluation"]();
  assert.match(ui.asked[0], /in w1\?/);
  await settle();
  const enabled = ran("evalConfigure").filter(({ params }) => params.arguments[0].enable).map(({ at }) => at);
  assert.deepStrictEqual([...new Set(enabled)], [w1]);
});

// The rest of the window already has a server for each folder, and reads what is inside
// one with the server of the outer folder.
test("a worktree that is a folder of the window is like any folder", async () => {
  activate([w1]);
  await running(w1);
  editor.open(file(`${w1}/a.nix`));
  editor.open(file(`${inner}/a.nix`));
  await running(w1, inner);
  await until(() => opened().length === 2, "the files open");
  assert.deepStrictEqual(opened().sort(), [[w1, uri(`${w1}/a.nix`)], [inner, uri(`${inner}/a.nix`)]].sort());
});

test("a worktree next to its main checkout in the window is like any folder", async () => {
  worktree("beside");
  activate(["main", "beside"]);
  editor.open(file("beside/a.nix"));
  editor.open(file("main/a.nix"));
  await running("beside", "main");
  timing.idleMs = 0;
  ui.documents.slice().forEach((document) => editor.close(document));
  await settle();
  assert.strictEqual(alive().length, 2, "servers of folders stay");
});

test("a worktree that is a folder inside another one stays with the outer server", async () => {
  activate(["main", w1]);
  editor.open(file(`${w1}/a.nix`));
  editor.open(file("main/a.nix"));
  await running("main");
  await until(() => opened().length === 2, "the files open");
  assert.deepStrictEqual(started(), ["main"]);
});

// Git keeps the index of a worktree in the main checkout. The server knows the event of
// an index only by the path <checkout>/.git/index.
test("a server hears of git add in its worktree", async () => {
  const indexes = () => events().filter(([, name]) => name.endsWith("index"));
  const index = (name) => file(`main/.git/worktrees/${name}/index`);
  const watched = () => [...ui.watchers].filter(({ glob }) => glob.pattern === "index").length;
  timing.idleMs = 0;
  activate(["main"]);
  const document = editor.open(file(`${w1}/a.nix`));
  await running("main", w1);
  await until(() => opened().length === 1, "the file opens");
  editor.fileCreated(index("w1"));
  editor.fileChanged(index("w2"));
  await until(() => indexes().length > 0, "the event arrives");
  await settle();
  assert.deepStrictEqual(indexes(), [[w1, uri(`${w1}/.git/index`)]]);
  assert.strictEqual(watched(), 1);
  editor.close(document);
  await until(() => alive().length === 1, "the server stops");
  assert.strictEqual(watched(), 0);
});

test("a window that is opened on a worktree hears of git add too", async () => {
  activate([w2]);
  await running(w2);
  editor.fileChanged(file("main/.git/worktrees/w2/index"));
  await until(() => events().length === 1, "the event arrives");
  assert.deepStrictEqual(events(), [[w2, uri(`${w2}/.git/index`)]]);
});

test("the status, the commands and a restart are for the worktree of the active editor", async () => {
  ui.userSettings = { "eval.enable": true };
  config["eval.enable"] = true;
  activate(["main"]);
  const main = editor.open(file("main/a.nix"));
  editor.open(file(`${w1}/a.nix`));
  await running("main", w1);
  await until(() => text() === "nixls is ready" && evaluation().text === "Values from box", "it is ready");
  await commands["nixls.previewRebuild"]();
  await commands["nix-lsp.hello"]({ uri: uri(`${w1}/a.nix`) });
  await commands["nix-lsp.hello"]({ uri: uri("main/a.nix") });
  assert.deepStrictEqual(at(ran("evalPreview")), [w1]);
  assert.match(ui.executed[0][1].path, /^\/w1\//);
  assert.deepStrictEqual(at(ran("hello")), [w1, "main"]);
  await commands["nixls.restart"]();
  assert.deepStrictEqual(started(), ["main", w1, w1].sort());
  await until(() => opened().length === 3, "the file opens again");
  assert.strictEqual(opened()[2][0], w1);
  editor.focus(main);
  await commands["nixls.restart"]();
  assert.deepStrictEqual(started(), ["main", "main", w1, w1].sort());

  // Without a telling editor the user picks one.
  editor.focus(undefined);
  ui.pick = "w1";
  await commands["nixls.previewRebuild"]();
  assert.deepStrictEqual(ui.picks.at(-1).labels, ["main", "w1"]);
  assert.strictEqual(at(ran("evalPreview")).at(-1), w1);
  assert.strictEqual(alive().length, 2);
});

test("the message of a worktree's server names its directory", async () => {
  config.serverPath = path.join(dir, "missing");
  activate(["other", "main"]);
  editor.open(file(`${w1}/a.nix`));
  editor.open(file(`${w2}/a.nix`));
  await until(() => errors.length > 0, "the error shows");
  await settle();
  assert.strictEqual(errors.length, 1);
  assert.match(errors[0], /^nixls \(w1, w2\): there is no file/);
});

test("a command of a worktree without files starts a server that stops again", async () => {
  // Long enough for the command on a busy machine.
  timing.idleMs = 4000;
  activate(["main"]);
  await running("main");
  editor.open(file(`${w1}/readme.md`), "markdown");
  await commands["nixls.previewRebuild"]();
  assert.deepStrictEqual(at(ran("evalPreview")), [w1]);
  await until(() => alive().length === 1, "it stops");
});

test("files outside of the checkouts stay with the first server", async () => {
  activate(["main"]);
  editor.open(file(`${w1}/a.nix`));
  await running("main", w1);
  editor.open(file("loose.nix"));
  editor.open(Uri.file("/nix/store/x/e.nix"));
  editor.open(Uri.from({ scheme: "untitled", path: "Untitled-1" }));
  editor.open(Uri.from({ scheme: "git", path: file(`${w1}/a.nix`).path }));
  await until(() => opened().length === 3, "the files open");
  await settle();
  assert.deepStrictEqual(opened().map(([at]) => at).sort(), ["main", "main", w1].sort());
  assert.deepStrictEqual(started(), ["main", w1].sort());
});
