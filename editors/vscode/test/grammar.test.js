// Checks the line patterns that decide where embedded shell starts and ends.
// This is not a tokenizer: vscode-textmate is not a dependency. The patterns use
// only syntax that JavaScript shares with the editor's regex engine.
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { test } = require("node:test");

const root = path.join(__dirname, "..");
const read = (file) => JSON.parse(fs.readFileSync(path.join(root, file), "utf8"));
const grammars = read("package.json").contributes.grammars.map((entry) => ({
  entry,
  grammar: read(entry.path),
}));
const rule = (scope, name) =>
  grammars.find(({ entry }) => entry.scopeName === scope)?.grammar.repository[name];

const shell = "source.nix.embedded-shell";
const shebang = "source.nix.embedded-shebang";

// text is what the shell grammar gets on the line that closes the string.
const lines = [
  { line: "    cp a b" },
  { line: "" },
  { line: "    echo 'one' $HOME ${x}" },
  { line: "    echo ''' ''$x ''${y} ''\\n" },
  { line: "    echo ${f ''x''} end" },
  { line: "    echo ${f { a = ''x''; }} end" },
  { line: "  '';", text: "  " },
  { line: "    cp a b'';", text: "    cp a b" },
  { line: "    echo ''' ${f ''x''}'';", text: "    echo ''' ${f ''x''}" },
];

for (const { line, text } of lines) {
  test(`${text === undefined ? "stays in" : "closes"} the string: ${JSON.stringify(line)}`, () => {
    const shellLines = rule(shell, "shell-lines");
    assert.strictEqual(new RegExp(shellLines.begin).test(line), text === undefined, "begin");
    assert.strictEqual(new RegExp(shellLines.while).test(line), text === undefined, "while");
    assert.strictEqual(
      new RegExp(rule(shebang, "shebang-shell").while).test(line),
      text === undefined,
      "shebang while"
    );
    assert.strictEqual(new RegExp(rule(shell, "shell-last-line").match).exec(line)?.[1], text);
  });
}

test("both shell strings try the last line before other lines", () => {
  for (const name of ["attr-shell", "call-shell"]) {
    assert.deepStrictEqual(
      rule(shell, name).patterns.map((pattern) => pattern.include),
      ["#shell-last-line", "#shell-lines"]
    );
  }
});

test("a shebang only starts shell inside an indented string", () => {
  for (const { entry, grammar } of grammars) {
    if (JSON.stringify(grammar).includes("(#!)")) {
      assert.strictEqual(grammar.injectionSelector, "L:string.quoted.other.nix", entry.path);
      assert.deepStrictEqual(entry.injectTo, ["source.nix"]);
    }
  }
  const begin = new RegExp(rule(shebang, "shebang-shell").begin);
  assert.ok(begin.test("    #!/bin/sh"));
  assert.ok(!begin.test("    #! b'';"));
});

test("a long line does not make the patterns slow", () => {
  const start = performance.now();
  const line = "echo ' $x ${y} ''' {".repeat(500);
  assert.ok(new RegExp(rule(shell, "shell-lines").begin).test(line));
  assert.ok(performance.now() - start < 1000);
});
