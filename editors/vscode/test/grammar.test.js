// Checks the colors of Nix code, and the line patterns that decide where embedded
// shell starts and ends. Those patterns use only syntax that JavaScript shares with
// the editor's regex engine.
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { test } = require("node:test");
const { timer, tokenize } = require("./fixtures/tokenize");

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

// colors returns the text of every token whose innermost scope has the prefix.
async function colors(source, prefix) {
  const tokens = await tokenize(source);
  return tokens.filter(({ scopes }) => scopes.at(-1)?.startsWith(prefix)).map(({ text }) => text.trim());
}

for (const source of [
  "{ a = rec-b; c = let-d; e = if-then; z = 1; }",
  "{ inherit-x = 3; let' = 1; z = 1; }",
  "let in-x = 1; in in-x",
  "{ a = { b, c }: b; d = b@{ c }: c; z = 1; }",
  "{ a = 1.5; b = [ .5 0.5 ]; z = 1; }",
  "{ a = ./${x}/y; b = ./a/${x}.nix; z = 1; }",
  "{ a = ''x ''' ''$ ''${b} ''\\n $${c} ${d} $x''; z = 1; }",
  "{ a = https://e.org/x?y=1; b = <nixpkgs/lib>; c = x |> f; z = 1; }",
]) {
  test(`has no error and reads to the end: ${source}`, async () => {
    assert.deepStrictEqual(await colors(source, "invalid"), []);
    assert.ok((await colors(source, "constant.numeric")).includes("1"));
  });
}

test("a comment ends at its first */", async () => {
  for (const comment of ["/** a **/", "/* a **/", "/***/", "/**/", "/** a\n * b\n **/"]) {
    assert.deepStrictEqual(await colors(`${comment} 1`, "constant.numeric"), ["1"], comment);
  }
});

test("names that hold a keyword or a builtin are plain names", async () => {
  const source = "[ true' import-x map-y null-x (x.import) (x.map) ]";
  for (const prefix of ["keyword.control", "constant.language", "support.function"]) {
    assert.deepStrictEqual(await colors(source, prefix), [], prefix);
  }
  assert.deepStrictEqual(await colors("[ true null ]", "constant.language"), ["true", "null"]);
  const functions = await colors("[ builtins.map map ]", "support.function");
  assert.strictEqual(functions.filter((text) => text === "map").length, 2);
});

test("a float is one number", async () => {
  assert.deepStrictEqual(await colors("[ 1.5 .5 2 ]", "constant.numeric"), ["1.5", ".5", "2"]);
});

test("a path with ${} in it stays a path", async () => {
  assert.deepStrictEqual(await colors("[ ./${x}/y ]", "string.unquoted.path"), ["./", "/y"]);
});

// The editor shows colors late, and only for the part in view, if a grammar is slow.
test("the embedded shell grammars add little time to plain Nix", async () => {
  const source = `{
${'  "@scope/some-package@1.2.3" = fetchurl { url = "https://example.org/some-package-1.2.3.tgz"; };\n'.repeat(300)}}`;
  const [plain, all] = [await timer(false), await timer(true)];
  // The quickest of a few runs, so a busy machine does not count.
  let [least, most] = [Infinity, Infinity];
  for (let run = 0; run < 7; run++) {
    least = Math.min(least, plain(source));
    most = Math.min(most, all(source));
  }
  assert.ok(most < 4 * least, `${most.toFixed(1)} ms with embedded shell, ${least.toFixed(1)} ms without`);
});
