# tree-sitter-nix

Vendored from: `https://github.com/nix-community/tree-sitter-nix`

Revision: `3d0173d903e630b6e14d17f1cf79488791379ded`

Fetched for the parser foundation work on 2026-07-02. The grammar is used through `github.com/smacker/go-tree-sitter` via a local CGO bridge in `internal/syntax`.


## Local changes

`grammar.js` differs from that revision in three places. Upstream has none of them
as of 2026-12-22.

- The pipe operators `|>` and `<|`.
- Paths that start with an interpolation after `~/`, as in `~/${x}`.
- `inherit;` and `inherit (x);` with no names.

After changing `grammar.js`, write `src/` again with tree-sitter CLI 0.27.1. The Go
bindings read ABI 14 at most, and upstream now generates 15.

```sh
tree-sitter generate --abi 14
```
