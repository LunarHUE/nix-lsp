// Checks the rules for editing in language-configuration.json. It applies them as
// VS Code does: the first rule that fits decides, and a word is a match of
// wordPattern around the cursor.
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { test } = require("node:test");
const ts = require("typescript");

const file = path.join(__dirname, "..", "language-configuration.json");
const { config, error } = ts.parseConfigFileTextToJson(file, fs.readFileSync(file, "utf8"));
assert.strictEqual(error, undefined);

// enter returns what Enter does at the | in line.
function enter(line) {
  const [before, after] = line.split("|");
  const rule = config.onEnterRules.find(
    ({ beforeText, afterText }) =>
      new RegExp(beforeText).test(before) && (!afterText || new RegExp(afterText).test(after))
  );
  return rule?.action.indent ?? "none";
}

for (const [line, want] of [
  ["let|", "indent"],
  ["  x = let|", "indent"],
  ["let | in x", "indentOutdent"],
  ["let |x = 1; in x", "indent"],
  ["if | then 1 else 2", "indentOutdent"],
  ["if | x then 1 else 2", "indent"],
  ["let | inherit (x) a;", "indent"],
  ["  a =|", "indent"],
  ["  a = with|", "indent"],
  ["x: rec|", "indent"],
  ["  my-let|", "none"],
  ["  let'|", "none"],
  ["  let-in|", "none"],
  ["  # this one or|", "none"],
  ["  # works with|", "none"],
  ["  a = 1; # see if|", "none"],
  ["  # a =|", "none"],
  ["in|", "none"],
  ["  a = ''|''", "indentOutdent"],
  ["  a = ''|", "indent"],
  ["  a = f ''|", "indent"],
  ["  a = [ ''x'' ''|", "indent"],
  ["  a = ''foo''|", "none"],
  ["    foo''|", "none"],
  ["  '';|", "none"],
  ["/**| */", "indentOutdent"],
  ["/**|", "indent"],
]) {
  test(`Enter at ${line}: ${want}`, () => assert.strictEqual(enter(line), want));
}

// word returns the word around the | in line.
function word(line) {
  const at = line.indexOf("|");
  const text = line.replace("|", "");
  for (const match of text.matchAll(new RegExp(config.wordPattern, "g"))) {
    if (match.index <= at && at <= match.index + match[0].length) {
      return match[0];
    }
  }
  return undefined;
}

for (const [line, want] of [
  ["x = fo|o-bar;", "foo-bar"],
  ["x = fo|o';", "foo'"],
  ["x = a-|b'c.d;", "a-b'c"],
  ["x = a.b|';", "b'"],
  ["x = ''fo|o'';", "foo"],
  ["x = ''a fo|o'';", "foo"],
  ["# the 'na|me' here", "name"],
  ["# na|ïve", "naïve"],
  ["pkgs.he|llo", "hello"],
  ["x = 1.|5;", "1.5"],
  ["x = ./a|/b.nix;", "./a/b.nix"],
]) {
  test(`the word at ${line}: ${want}`, () => assert.strictEqual(word(line), want));
}

test("arrows and comparisons are not brackets", () => {
  assert.ok(!config.brackets.flat().some((bracket) => /[<>]/.test(bracket)));
});

test("the rules are fast on a long line", () => {
  const start = performance.now();
  for (const line of ["'".repeat(20000), "a ''b'' ".repeat(3000), "a-'".repeat(7000), "let ".repeat(5000)]) {
    enter(`${line}|x`);
    word(`${line}|`);
  }
  assert.ok(performance.now() - start < 1000, `${performance.now() - start} ms`);
});
