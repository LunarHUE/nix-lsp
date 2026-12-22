// Tokenizes Nix with the grammars of the extension and the engine VS Code uses.
// source.shell comes with VS Code, so embedded shell has no colors of its own here.
const fs = require("node:fs");
const path = require("node:path");
const { INITIAL, Registry, parseRawGrammar } = require("vscode-textmate");
const { OnigScanner, OnigString, loadWASM } = require("vscode-oniguruma");

const root = path.join(__dirname, "..", "..");
const { grammars } = JSON.parse(fs.readFileSync(path.join(root, "package.json"), "utf8")).contributes;

const registry = new Registry({
  onigLib: loadWASM(fs.readFileSync(require.resolve("vscode-oniguruma/release/onig.wasm"))).then(() => ({
    createOnigScanner: (patterns) => new OnigScanner(patterns),
    createOnigString: (text) => new OnigString(text),
  })),
  loadGrammar: async (scope) => {
    const file = grammars.find(({ scopeName }) => scopeName === scope)?.path;
    return file ? parseRawGrammar(fs.readFileSync(path.join(root, file), "utf8"), file) : null;
  },
  getInjections: (scope) =>
    grammars.filter(({ injectTo }) => injectTo?.includes(scope)).map(({ scopeName }) => scopeName),
});

// tokenize returns every token as { text, scopes }, with the innermost scope last.
async function tokenize(source) {
  const grammar = await registry.loadGrammar("source.nix");
  let state = INITIAL;
  return source.split("\n").flatMap((line) => {
    const { tokens, ruleStack } = grammar.tokenizeLine(line, state);
    state = ruleStack;
    return tokens.map(({ startIndex, endIndex, scopes }) => ({
      text: line.slice(startIndex, endIndex),
      scopes: scopes.slice(1),
    }));
  });
}

module.exports = { tokenize };
