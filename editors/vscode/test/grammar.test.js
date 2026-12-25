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

// text is what the shell grammar gets on a line that closes the string, and open what it
// gets before a ${ that ends on a later line.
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
  { line: "    a ${b} ${f ''", open: "    a ${b} " },
  { line: "    ''${a ${f {", open: "    ''${a " },
];

for (const { line, text, open } of lines) {
  const whole = text === undefined && open === undefined;
  test(`${whole ? "is all shell" : "is not all shell"}: ${JSON.stringify(line)}`, () => {
    const { begin, while: condition } = rule(shell, "shell-lines");
    assert.strictEqual(new RegExp(begin).test(line), whole, "begin");
    assert.strictEqual(new RegExp(condition).test(line), whole, "while");
    const opening = new RegExp(rule(shell, "shell-open-interpolation").begin).exec(line);
    assert.strictEqual(opening?.index === 0 ? opening[1] : undefined, open);
    if (text !== undefined) {
      assert.strictEqual(new RegExp(rule(shell, "shell-text").match).exec(line)[1], text);
    }
  });
}

test("every shell string has the same patterns in the same order", () => {
  const names = ["shell-lines", "shell-open-interpolation", "shell-text"];
  for (const [scope, name, prefix] of [
    [shell, "attr-shell", "#"],
    [shell, "shell-string", "#"],
    [shebang, "shebang-shell", `${shell}#`],
  ]) {
    assert.deepStrictEqual(rule(scope, name).patterns.map(({ include }) => include), names.map((n) => prefix + n));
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

// shellText returns the text that is colored as shell, without the Nix inside it.
async function shellText(source) {
  const tokens = await tokenize(source);
  const inside = ({ scopes }) => scopes.findLast((scope) => scope.startsWith("meta.embedded")) === "meta.embedded.block.shellscript";
  return tokens.filter(inside).map(({ text }) => text.trim()).filter(Boolean);
}

// Each source ends with a number that is colored only if the string ended in the right place.
for (const [name, source, want] of [
  ["text of writeShellApplication", "a = writeShellApplication {\n  name = \"x\";\n  text = ''\n    one\n  '';\n};", ["one"]],
  ["text as the first attribute", "a = pkgs.writeShellApplication { text = ''\n    one\n  ''; name = \"x\"; };", ["one"]],
  ["text after a nested set", "a = writeShellApplication rec {\n  meta = { a = 1; };\n  text = ''\n    one\n  '' + ''\n    two\n  '';\n};", ["one", "two"]],
  ["text with the brace on the next line", "a = writeShellApplication\n  {\n    text =\n      ''\n        one\n      '';\n  };", ["one"]],
  ["text on one line", "a = writeShellApplication { text = ''one''; };", ["one"]],
  ["writeShellApplication in a string", "a = \"writeShellApplication {\"; b = { text = ''\n  one\n''; };", []],
  ["text of another set", "a.text = ''\n  one\n''; b = { text = ''\n  two\n''; };", []],
  ["text after the call", "a = writeShellApplication { name = \"x\"; } // { text = ''\n  one\n''; }; text = ''\n  two\n'';", []],
  ["text deeper in the call", "a = writeShellApplication { passthru = { text = ''\n  one\n''; }; };", []],
  ["runCommand", "a = runCommand \"x\" { } ''\n  one\n'';", ["one"]],
  ["runCommand with a set over lines", "a = pkgs.runCommand \"x\" {\n  b = [ c ];\n  d = ''\n    no\n  '';\n} ''\n  one\n'';", ["one"]],
  ["runCommand with a named set", "a = runCommand \"x\" args ''\n  one\n'';", ["one"]],
  ["runCommand with a selected set", "a = runCommand \"x\" b.args ''\n  one\n'';", ["one"]],
  ["runCommand with a name in parentheses", "a = runCommand (\"x-\" + b) (args // { c = 1; }) ''\n  one\n'';", ["one"]],
  ["runCommand with an interpolated name", "a = runCommand \"x-${b.\"c\"}\" { } ''\n  one\n'';", ["one"]],
  ["runCommand with each argument on a line", "a = runCommand\n  \"x\"\n  # why\n  { }\n  ''\n    one\n  '';", ["one"]],
  ["runCommand in parentheses", "a = [ (runCommand \"x\" { } ''one'') ''two'' ];", ["one"]],
  ["what follows runCommand", "a = runCommand \"x\" { } ''one'' // { b = ''two''; };", ["one"]],
  ["runCommandLocal", "a = runCommandLocal \"x\" { } ''\n  one\n'';", ["one"]],
  ["runCommandCC", "a = runCommandCC \"x\" { } ''\n  one\n'';", ["one"]],
  ["runCommandNoCC", "a = runCommandNoCC \"x\" { } ''\n  one\n'';", ["one"]],
  ["runCommand as a plain name", "inherit runCommand; a = [ runCommand ]; b = ''one'';", []],
  ["runCommand in a string", "a = \"runCommand x\"; b = ''one'';", []],
  ["writeShellScript", "a = writeShellScript \"x\" ''\n  one\n'';", ["one"]],
  ["writeShellScriptBin", "a = writeShellScriptBin \"x-${b}\" ''\n  one\n'';", ["one"]],
  ["writeShellScript with a named name", "a = writeShellScript b.name ''\n  one\n'';", ["one"]],
  ["writeText", "a = writeText \"x\" ''\n  one\n'';", []],
  ["a phase on one line", "installPhase = ''one $x'';", ["one $x"]],
  ["the commands of a check", "commands = ''one $x'';", ["one $x"]],
  ["the commands before a check", "preCommands = ''one $x'';", ["one $x"]],
  ["a string in ${}", "script = ''\n  one\n  ${f c ''\n    no\n  ''}\n  two\n'';", ["one", "two"]],
  ["text around ${}", "script = ''\n  one ${f ''\n    no\n  ''} two ${f ''\n    no\n  ''} three\n  four\n'';", ["one", "two", "three", "four"]],
  ["strings of if and else in ${}", "script = ''\n  ${g (e: if e then ''\n    no\n  '' else ''\n    no\n  '') x}\n  two\n'';", ["two"]],
  ["a string in a string in ${}", "script = ''\n  ${f ''\n    ${g ''\n      no\n    ''}\n  ''}\n  two'';", ["two"]],
  ["sets in ${} on one line", "script = ''\n  ${f { a = { b = ''no''; }; }} one\n  two\n'';", ["one", "two"]],
  ["shell in ${}", "script = ''\n  one ${runCommand \"x\" { } ''\n    two\n  ''}\n  three\n'';", ["one", "two", "three"]],
  ["${} in runCommand", "a = runCommand \"x\" { } ''\n  one\n  ${f ''\n    no\n  ''}\n  two\n'';", ["one", "two"]],
  ["${} after a shebang", "a = writeText \"x\" ''\n  #!/bin/sh\n  one\n  ${f ''\n    no\n  ''}\n  two\n'';", ["/bin/sh", "one", "two"]],
]) {
  test(`colors as shell: ${name}`, async () => {
    const whole = `{ ${source} z = 7; }`;
    assert.deepStrictEqual(await shellText(whole), want);
    assert.deepStrictEqual(await colors(whole, "invalid"), []);
    assert.strictEqual((await colors(whole, "constant.numeric")).at(-1), "7");
  });
}

// The editor shows colors late, and only for the part in view, if a grammar is slow.
test("the embedded shell grammars add little time to plain Nix", async () => {
  const source = `{
${'  "@scope/some-package@1.2.3" = fetchurl { url = "https://example.org/some-package-1.2.3.tgz"; };\n'.repeat(300)}}`;
  const [plain, all] = [await timer(false), await timer(true)];
  // The quickest runs count, not those that waited for a busy machine. More runs
  // follow only while the times look bad, as a slow grammar is slow in all of them.
  let [least, most] = [Infinity, Infinity];
  for (let run = 0; run < 7 || (run < 100 && most >= 4 * least); run++) {
    least = Math.min(least, plain(source));
    most = Math.min(most, all(source));
  }
  assert.ok(most < 4 * least, `${most.toFixed(1)} ms with embedded shell, ${least.toFixed(1)} ms without`);
});
