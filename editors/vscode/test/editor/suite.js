// The checks for each window of windows.js. The editor loads this file into its
// extension host, so `vscode` is the real one. run.js starts the editor.
const assert = require("node:assert");
const { execFileSync } = require("node:child_process");
const fs = require("node:fs");
const path = require("node:path");
const vscode = require("vscode");

const { NIXLS_TEST_WINDOW, NIXLS_TEST_FILES, NIXLS_TEST_STARTS, NIXLS_TEST_REPORT } = process.env;
const { executeCommand } = vscode.commands;
const unused = 'unused binding "unused"';

const file = (name) => vscode.Uri.file(path.join(NIXLS_TEST_FILES, name));
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

// until returns the first result of get that is true. The editor starts slowly on a
// busy machine, so the limit is far above the usual time.
async function until(get, what) {
  for (const deadline = Date.now() + 120_000; ; await sleep(50)) {
    const result = await get();
    if (result) {
      return result;
    }
    assert.ok(Date.now() < deadline, `timed out waiting until ${what}`);
  }
}

// settle gives something that must not happen the time to happen.
const settle = () => sleep(1000);

function alive({ pid }) {
  try {
    return process.kill(pid, 0);
  } catch {
    return false;
  }
}

// starts returns every start of a server, with the name of the directory it runs in.
const starts = () =>
  fs
    .readFileSync(NIXLS_TEST_STARTS, "utf8")
    .split("\n")
    .filter(Boolean)
    .map((line) => {
      const [, pid, cwd] = /^(\d+) (.*)$/.exec(line);
      return { pid: Number(pid), at: path.relative(NIXLS_TEST_FILES, cwd) };
    });
const running = () => starts().filter(alive);
const runningIn = () => running().map(({ at }) => at).sort();

async function open(name) {
  const document = await vscode.workspace.openTextDocument(file(name));
  await vscode.window.showTextDocument(document, { preview: false });
  return document;
}

// at returns the position inside text, a little after its start.
function at(document, text, offset = 1) {
  const start = document.getText().indexOf(text);
  assert.ok(start >= 0, `${document.uri.path} has ${text}`);
  return document.positionAt(start + offset);
}

async function replace(document, from, to) {
  const start = document.getText().indexOf(from);
  assert.ok(start >= 0, `${document.uri.path} has ${from}`);
  const edit = new vscode.WorkspaceEdit();
  edit.replace(
    document.uri,
    new vscode.Range(document.positionAt(start), document.positionAt(start + from.length)),
    to
  );
  assert.ok(await vscode.workspace.applyEdit(edit));
}

// format runs the command of the editor, which asks when a file has two formatters.
// Just after the window opens the command does nothing, not even ask the server,
// because the editor creates the part that picks a formatter when it is idle. So this
// runs it until it works.
async function format(document, expected) {
  await until(async () => {
    await executeCommand("editor.action.formatDocument");
    return document.getText().includes(expected);
  }, `${document.uri.path} is formatted`);
}

const messages = (document) => vscode.languages.getDiagnostics(document.uri).map(({ message }) => message);
// Two servers for one file would show the message twice.
const shows = async (document, ...expected) => {
  await until(() => messages(document).length >= expected.length, `${document.uri.path} has ${expected}`);
  if (expected.length === 0) {
    await until(() => messages(document).length === 0, `${document.uri.path} has no diagnostics`);
  }
  assert.deepStrictEqual(messages(document), expected);
};

const textOf = (hovers) => hovers.flatMap(({ contents }) => contents.map((part) => part.value ?? part)).join("\n");
const hovers = (document, text) => executeCommand("vscode.executeHoverProvider", document.uri, at(document, text));

// hoverOnce waits for a hover and checks that one server gave it.
async function hoverOnce(document, text, pattern) {
  const found = await until(async () => {
    const all = await hovers(document, text);
    return all.length > 0 && all;
  }, `${document.uri.path} has a hover`);
  assert.strictEqual(found.length, 1, "one server answers");
  assert.match(textOf(found), pattern);
}

// watching waits for the file watcher of the editor. It starts some time after the
// window, and says nothing of what changed before.
async function watching(folder) {
  const watcher = vscode.workspace.createFileSystemWatcher(new vscode.RelativePattern(file(folder), "probe*"));
  let seen = false;
  watcher.onDidCreate(() => (seen = true));
  let probes = 0;
  await until(async () => {
    fs.writeFileSync(file(`${folder}/probe${probes++}`).fsPath, "");
    await sleep(200);
    return seen;
  }, `the editor watches ${folder}`);
  watcher.dispose();
}

const locations = (found) => found.map((one) => (one.targetUri ?? one.uri).fsPath);
const symbols = async (query) =>
  (await executeCommand("vscode.executeWorkspaceSymbolProvider", query))
    .filter(({ name }) => name === query)
    .map(({ location }) => path.relative(NIXLS_TEST_FILES, location.uri.fsPath));

const serverCommands = async () =>
  (await vscode.commands.getCommands(true)).filter((name) => name.startsWith("nix-lsp.")).sort();
const expectedCommands = [
  "nix-lsp.evalHosts",
  "nix-lsp.evalPreview",
  "nix-lsp.evalSelectHost",
  "nix-lsp.evalTrace",
  "nix-lsp.gitAdd",
  "nix-lsp.updateFlakeInput",
  "nix-lsp.updateFlakeInputs",
  "nix-lsp.updateHash",
];

// gitAdd runs a command of the server through its code action. The server learns of
// the result from the watcher on .git/index.
async function gitAdd(folder) {
  await watching(folder);
  const document = await open(`${folder}/user.nix`);
  await until(() => messages(document).length === 1, "the untracked file shows");
  const [{ range }] = vscode.languages.getDiagnostics(document.uri);
  const actions = await executeCommand("vscode.executeCodeActionProvider", document.uri, range);
  const { command } = actions.find(({ title }) => title === "Run git add new.nix") ?? assert.fail("there is no fix");
  await executeCommand(command.command, ...command.arguments);
  await shows(document);
}

// unsaved opens a file that is not on disk yet. The server refuses it, and run.js
// finds each refusal in the log of the editor. After a save the file is like any other.
async function unsaved(name) {
  const draft = await vscode.workspace.openTextDocument(file(name).with({ scheme: "untitled" }));
  await vscode.languages.setTextDocumentLanguage(draft, "nix");
  const editor = await vscode.window.showTextDocument(draft, { preview: false });
  await editor.edit((edit) => edit.insert(new vscode.Position(0, 0), "let\n  unused = 1;\nin\nmap\n"));
  await settle();
  assert.deepStrictEqual(await hovers(draft, "map"), []);
  assert.ok(await draft.save());
  const saved = await open(name);
  await shows(saved, unused);
  await hoverOnce(saved, "map", /list/i);
}

const extension = () => vscode.extensions.getExtension("LunarHUE.nixls");
const isActive = () => until(() => extension()?.isActive, "the extension is active");

const one = {
  async "the extension starts with the first Nix file"() {
    assert.ok(!extension().isActive);
    assert.deepStrictEqual(starts(), []);
    await open("project/main.nix");
    await isActive();
    await until(() => running().length === 1, "the server runs");
    assert.deepStrictEqual(runningIn(), ["project"]);
  },

  async "a mistake shows, and goes away after an edit"() {
    const document = await open("project/main.nix");
    await shows(document, unused);
    await replace(document, "toString", "unused");
    await shows(document);
    await replace(document, "map unused", "map toString");
    await shows(document, unused);
  },

  async hover() {
    await hoverOnce(await open("project/main.nix"), "map toString", /list/i);
  },

  async completion() {
    const document = await open("project/main.nix");
    const { items } = await executeCommand(
      "vscode.executeCompletionItemProvider",
      document.uri,
      at(document, "number;\n  names", 2)
    );
    const named = items.filter(({ label }) => (label.label ?? label) === "number");
    assert.strictEqual(named.length, 1);
  },

  async "definition in another file"() {
    const document = await open("project/main.nix");
    const found = await executeCommand("vscode.executeDefinitionProvider", document.uri, at(document, "double number"));
    assert.deepStrictEqual(locations(found), [file("project/tools.nix").fsPath]);
  },

  async "document symbols"() {
    const document = await open("project/main.nix");
    const found = await executeCommand("vscode.executeDocumentSymbolProvider", document.uri);
    const names = (all) => all.flatMap(({ name, children = [] }) => [name, ...names(children)]);
    assert.strictEqual(names(found).filter((name) => name === "value").length, 1);
  },

  async "workspace symbols, also of a file that another program writes"() {
    assert.deepStrictEqual(await symbols("double"), [path.join("project", "tools.nix")]);
    await watching("project");
    fs.writeFileSync(file("project/late.nix").fsPath, "{ lateSymbol = 1; }\n");
    await until(async () => (await symbols("lateSymbol")).length === 1, "the new file has symbols");
  },

  async rename() {
    const document = await open("project/main.nix");
    const edit = await executeCommand(
      "vscode.executeDocumentRenameProvider",
      document.uri,
      at(document, "number = 2"),
      "amount"
    );
    assert.ok(await vscode.workspace.applyEdit(edit));
    assert.match(document.getText(), /amount = 2;[^]*tools\.double amount;[^]*\[ amount \]/);
    assert.doesNotMatch(document.getText(), /number/);
  },

  async formatting() {
    const document = await open("project/main.nix");
    const before = document.getText();
    await replace(document, "amount = 2;", "amount   =   2;");
    await format(document, "amount = 2;");
    assert.strictEqual(document.getText(), before);
  },

  async "a code action removes the mistake"() {
    const document = await open("project/main.nix");
    await shows(document, unused);
    const [{ range }] = vscode.languages.getDiagnostics(document.uri);
    const actions = await executeCommand("vscode.executeCodeActionProvider", document.uri, range);
    const [fix, ...others] = actions.filter(({ title }) => title === "Remove unused 'unused'");
    assert.ok(fix, `there is the fix in ${actions.map(({ title }) => title)}`);
    assert.deepStrictEqual(others, []);
    assert.ok(await vscode.workspace.applyEdit(fix.edit));
    assert.doesNotMatch(document.getText(), /unused/);
    await shows(document);
  },

  async "the commands of the server exist once"() {
    assert.deepStrictEqual(await serverCommands(), expectedCommands);
    await gitAdd("project");
  },

  async "a file works once it is saved"() {
    await unsaved("project/draft.nix");
  },

  async "Restart Server brings the server back"() {
    const [old] = running();
    await executeCommand("nixls.restart");
    await until(() => running().length === 1 && running()[0].pid !== old.pid, "another server runs");
    assert.strictEqual(starts().length, 2);
    const document = await open("project/main.nix");
    await hoverOnce(document, "map toString", /list/i);
    await replace(document, "amount = 2;", "amount = 2;\n  unused = 1;");
    await shows(document, unused);
    assert.deepStrictEqual(await serverCommands(), expectedCommands);
  },

  async "a server that crashes comes back"() {
    const [old] = running();
    process.kill(old.pid, "SIGKILL");
    await until(() => running().length === 1 && running()[0].pid !== old.pid, "another server runs");
    const document = await open("project/main.nix");
    await hoverOnce(document, "map toString", /list/i);
    await shows(document, unused);
  },
};

const web = "web {a} [b]";
const two = {
  async "each folder gets a server when a file of it opens"() {
    const api = await open("api/main.nix");
    await isActive();
    await shows(api, unused);
    assert.deepStrictEqual(runningIn(), ["api"]);
    const other = await open(`${web}/main.nix`);
    await shows(other, unused);
    assert.deepStrictEqual(runningIn(), ["api", web]);
    await settle();
    await shows(api, unused);
    await shows(other, unused);
  },

  async "one server answers for each file"() {
    for (const name of ["api", web]) {
      const document = await open(`${name}/main.nix`);
      await hoverOnce(document, "map toString", /list/i);
      const found = await executeCommand("vscode.executeDefinitionProvider", document.uri, at(document, "double number"));
      assert.deepStrictEqual(locations(found), [file(`${name}/tools.nix`).fsPath]);
      await replace(document, "number = 2;", "number   =   2;");
      await format(document, "number = 2;");
    }
    assert.deepStrictEqual((await symbols("double")).sort(), [
      path.join("api", "tools.nix"),
      path.join(web, "tools.nix"),
    ]);
  },

  async "edits reach the server of the file"() {
    for (const name of ["api", web]) {
      const document = await open(`${name}/main.nix`);
      await replace(document, "toString", "unused");
      await shows(document);
      await replace(document, "map unused", "map toString");
      await shows(document, unused);
    }
  },

  async "the server of the first folder reads files that are in no folder"() {
    for (const name of ["loose.nix", "elsewhere/deep/loose.nix"]) {
      const document = await open(name);
      await shows(document, unused);
      await hoverOnce(document, "map", /list/i);
      await replace(document, "map\n", "unused\n");
      await shows(document);
    }
    assert.deepStrictEqual(runningIn(), ["api", web]);
  },

  async "a file works once it is saved"() {
    await unsaved("api/draft.nix");
  },

  async "the commands work, and exist once"() {
    assert.deepStrictEqual(await serverCommands(), expectedCommands);
    for (const name of ["api", web]) {
      await gitAdd(name);
    }
  },

  async "a restart is for the folder of the active editor"() {
    const before = running();
    await open(`${web}/main.nix`);
    await executeCommand("nixls.restart");
    await until(() => running().length === 2 && starts().length === 3, "the server is back");
    assert.strictEqual(starts()[2].at, web);
    assert.deepStrictEqual(before.filter(alive).map(({ at }) => at), ["api"]);
    const document = await open(`${web}/main.nix`);
    await hoverOnce(document, "map toString", /list/i);
    await shows(document, unused);
  },

  async "a folder that leaves takes its server along"() {
    const document = await open(`${web}/main.nix`);
    assert.ok(vscode.workspace.updateWorkspaceFolders(1, 1));
    await until(() => !runningIn().includes(web), "its server stops");
    // Its file is still open, and is now one that is in no folder.
    await until(() => runningIn().includes("api"), "the first server runs");
    await shows(document, unused);
    await hoverOnce(document, "map toString", /list/i);
    await settle();
    assert.deepStrictEqual(runningIn(), ["api"]);
    await shows(document, unused);
  },

  async "a folder that joins gets a server"() {
    assert.ok(vscode.workspace.updateWorkspaceFolders(1, 0, { uri: file(web), name: "web" }));
    await until(() => runningIn().includes(web) && runningIn().includes("api"), "both servers run");
    const document = await open(`${web}/main.nix`);
    await shows(document, unused);
    await hoverOnce(document, "map toString", /list/i);
    await settle();
    assert.deepStrictEqual(runningIn(), ["api", web]);
    await shows(document, unused);
    assert.deepStrictEqual(await serverCommands(), expectedCommands);
  },
};

const w1 = path.join("project", ".worktrees", "w1");
const worktree = {
  async "each checkout gets the answers for its own flake.lock"() {
    const main = await open("project/flake.nix");
    await isActive();
    await shows(main, 'flake.lock entry "old" has no matching input; run nix flake lock');
    assert.deepStrictEqual(runningIn(), ["project"]);
    const other = await open(`${w1}/flake.nix`);
    await shows(other, 'input "dep" is not in flake.lock; run nix flake lock');
    await settle();
    assert.deepStrictEqual(runningIn(), ["project", w1]);
    await shows(main, 'flake.lock entry "old" has no matching input; run nix flake lock');
    await shows(other, 'input "dep" is not in flake.lock; run nix flake lock');
  },

  async "one server answers for each file"() {
    for (const dir of ["project", w1]) {
      const document = await open(`${dir}/main.nix`);
      await shows(document, unused);
      await hoverOnce(document, "map toString", /list/i);
      await replace(document, "number = 2;", "number   =   2;");
      await format(document, "number = 2;");
      await gitAdd(dir);
    }
  },

  async "a worktree that is removed takes its server along"() {
    execFileSync("git", ["-C", file("project").fsPath, "worktree", "remove", "--force", file(w1).fsPath]);
    await until(() => runningIn().join() === "project", "its server stops");
    await settle();
    assert.deepStrictEqual(starts().map(({ at }) => at), ["project", w1]);
  },
};

const untrusted = {
  async "nothing starts in a window that is not trusted"() {
    const document = await open("project/main.nix");
    await isActive();
    assert.strictEqual(vscode.workspace.isTrusted, false);
    await settle();
    await settle();
    assert.deepStrictEqual(starts(), []);
    assert.deepStrictEqual(messages(document), []);
    assert.deepStrictEqual(await serverCommands(), []);
  },
};

// Each check goes on where the one before stopped, so the first failure is the end.
module.exports.run = async () => {
  const report = (line) => fs.appendFileSync(NIXLS_TEST_REPORT, `${line}\n`);
  for (const [name, check] of Object.entries({ one, two, worktree, untrusted }[NIXLS_TEST_WINDOW])) {
    const began = Date.now();
    try {
      await check();
    } catch (error) {
      report(`FAILED ${name}\n${error.stack}`);
      throw error;
    }
    report(`ok ${name} (${Date.now() - began} ms)`);
  }
  report("done");
};
