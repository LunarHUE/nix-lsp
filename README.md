# nix-lsp

`nix-lsp` is a Go language server for Nix focused on whole-workspace analysis, flake-aware diagnostics, and fast interactive editor features.

This repository is being built in phases. The initial implementation starts with the Phase 0 foundation:

- JSON-RPC/LSP transport over stdio
- request scheduling and cancellation seams
- VFS overlay snapshots for open editor buffers
- syntax diagnostics surface area
- memoized analysis primitives

See [docs/implementation-plan.md](docs/implementation-plan.md) for the phased roadmap.

## Development

```sh
go test ./...
go run ./cmd/nixls
```

## Testing in VS Code

The server speaks LSP/JSON-RPC over stdio. It publishes diagnostics and answers
within-file document symbols (outline), go-to-definition (which also follows
import paths and attribute selection into other files), find-all-references,
folding ranges, document highlights, workspace-wide symbol search, signature
help, hover (flake inputs, NixOS options with full documentation, package
versions, functions and their arguments, derivation attributes, locally bound
values, and where a name comes from), and completion for option paths, package
attributes, `lib` functions, names from a `with`, option values, derivation
attributes, and local bindings. Code actions fix problems and rewrite `with`,
`inherit` and nested sets in another form with the same meaning.
You can try it end-to-end
in VS Code with the bundled development client under
[editors/vscode](editors/vscode).

### 1. Build the server

From the repository root:

```sh
go build -o nixls ./cmd/nixls
```

This produces a `./nixls` binary in the repo root.

### 2. Sanity check

```sh
./nixls -version
```

This prints the version and exits. If it prints, the binary is good to go.
`./nixls -licenses` prints the licenses of the systemd, Nix and nixpkgs
documentation that nixls shows.

### 3. Try it in an editor

**a. Bundled dev extension (recommended)**

```sh
cd editors/vscode
npm install
npm run compile
```

Then open the `editors/vscode/` folder in VS Code and press `F5`
("Run Extension") to launch an Extension Development Host. In that new window,
set `nixls.serverPath` (Settings -> search "nixls") to the **absolute path** of
the built binary, e.g. `/absolute/path/to/nix-lsp/nixls`. Leave it as `nixls`
if the binary is already on your `PATH`. See
[editors/vscode/README.md](editors/vscode/README.md) for details.

After rebuilding `./nixls` (or changing `nixls.serverPath`), run **nixls: Restart
Server** from the Command Palette to pick up the change without reloading the
window. For a guided tour of the features, open
[examples/demo](examples/demo) as its own workspace folder — its README walks
through each diagnostic, hover, completion, and quick fix.

**b. Any generic LSP client (optional)**

Any editor/extension that can launch an arbitrary language server works too:
point it at the `nixls` binary, use **stdio** transport, and associate it with
`.nix` files. No command-line arguments are needed to start the server.

### 4. Smoke test

1. Open a folder in the Extension Development Host.
2. Create `default.nix` containing:

   ```nix
   import ./does-not-exist.nix
   ```

3. You should see a diagnostic (red squiggle) on the path with the message
   `missing import target ./does-not-exist.nix`.
4. Create the target file `does-not-exist.nix` (any valid Nix, e.g. `{}`), then
   save/edit `default.nix`. The diagnostic clears once the target resolves.
5. To see a syntax diagnostic, put a lone `{` in a file — tree-sitter reports
   the parse error as a diagnostic.
6. Unused, duplicate, and bad-`inherit` bindings surface as diagnostics with
   their own severities (unused bindings are warnings; the rest are errors).
7. Open the Outline view to see the file's attribute/let structure. Put the
   cursor on a `let` binding or attribute name (or a use of it) and try
   **Go to Definition**, **Find All References**, and **Highlight** (highlighting
   shows the definition as a write and every use as a read). Highlight works
   within the file. **Find All References** also lists the uses in other files:
   ask on an attribute of a file that others import, an argument of a file, a
   flake output, an option that your modules declare, or a path. Use the editor's
   folding controls to collapse attribute sets, `let` blocks, lists, and functions.
8. Put the cursor on an `import ./foo.nix` path (or a `./x.nix` inside
   `imports = [ ... ]` or after `callPackage`) and **Go to Definition** to jump
   to the top of the target file.
9. **Go to Definition** also follows attribute selection. Put the cursor on the
   attribute part of `lib.foo` (where `let lib = import ./lib.nix`),
   `(import ./lib.nix).foo`, a called import (`import ./x.nix { }`), or
   `inherit (import ./lib.nix) foo` and jump straight to that attribute's
   definition inside the target file; nested paths (`lib.a.b`) land on the right
   binding. Selection into a local attribute set works too
   (`let cfg = { port = 80; }; in cfg.port`). Dynamic (`${...}`) segments and
   names provided by `with` are conservatively not followed.
10. Press `Ctrl+T` (Go to Symbol in Workspace) and type part of a name to search
   let/rec/attribute bindings across every `.nix` file in the workspace.
10a. In a `flake.nix`, hover over an input name (or its `url`,
    or a `follows` target) to see its declared url and, when a `flake.lock` is
    present, its locked source, revision, and last-modified date.
    **Go to Definition** on a `follows` target or an `outputs` formal jumps to
    that input's declaration.
11. External changes refresh automatically: switch git branches, `git add` an
    import target, or edit a `.nix` file outside the editor, and diagnostics
    update without reopening. This relies on the bundled client's file watcher
    (`**/*.nix`), which forwards changes as `workspace/didChangeWatchedFiles`;
    open editor buffers stay the source of truth for their own documents.
12. On a large workspace, an "Indexing Nix workspace" progress indication shows
    in the status bar during startup while the server computes initial
    diagnostics for every file.

The same import checks fire for `imports = [ ./x.nix ]` and
`callPackage ./x.nix` references. In a flake workspace under git, an import
target that exists but is not git-tracked reports
`import target ./x.nix exists but is not git-tracked; Nix flakes only see
git-tracked files, so run git add`. That warning carries a quick fix: put the
cursor on the import path and open the lightbulb (`Ctrl+.`) to run
**Run git add &lt;target&gt;**. Accepting it stages the file with `git add` and
the diagnostics refresh on their own once the file is tracked — no manual
reload. The quick fix only appears where the warning does; a missing (not just
untracked) import target has no fix, since `git add` cannot conjure the file.

### Current limitations

`nixls` is early. Today it provides:

- Syntax diagnostics (tree-sitter `ERROR`/`MISSING` nodes).
- Import diagnostics (missing / untracked `import`, `imports = [ ... ]`, and
  `callPackage` targets), with a **Run git add** quick fix for the untracked case.
- A warning for a file in a flake that Nix code reads and git does not track
  (`untracked-file`): the argument of `readFile`, `src`, `source` and the elements of
  `patches`. It has the same quick fix.
- A warning for a `lib.fileset.toSource` source that leaves out a Go package which the
  build's `subPackages` import (`source-missing-package`), with a quick fix that adds it.
  `go build` works in the checkout then, but not in the sandbox. A build with any part
  that `nixls` cannot work out gets no warning.
- A warning for a `vendorHash`, `npmDepsHash` or `cargoHash` that is still the one of the
  last commit although the dependencies in its lock file are not (`outdated-hash`). The
  lock files are `go.mod` and `go.sum`, `package-lock.json` or `npm-shrinkwrap.json`, and
  `Cargo.lock`. A package that has no `src` of its own, or a fetched one, gets none.
- Warnings for NixOS and Home Manager options that were renamed (`renamed-option`) or
  removed (`removed-option`) by the release that `flake.lock` names, with quick fixes
  that write the new name. An unknown or pinned release gets none.
- A warning for a misspelled option in a read with a fallback (`unknown-option-read`), as
  in `config.my.optoin or 1`, with a quick fix. It covers only namespaces in which your own
  modules declare options, and a name that nothing else in the workspace uses.
- A warning for a misspelled setting of a systemd unit (`unknown-systemd-setting`), as in
  `serviceConfig.ProtectKernelTunable = true`, with a quick fix. systemd ignores such a
  line. The name has to be one typing mistake away from a single real setting, in a set
  that is certainly part of a NixOS unit. Names that systemd used to have get none.
- A warning for a key that is not in the JSON or TOML file it is read from
  (`missing-data-key`), with a quick fix when another key is one typing mistake away. It
  covers `lib.importJSON`, `lib.importTOML`, and `builtins.fromJSON` and `fromTOML` of
  `builtins.readFile`. The file that has the read must name the data file itself. A read
  with `or`, a key that the code tests anywhere in the file, and code whose conditions
  depend on the same data get none. Neither does a data file with a syntax error, a
  duplicate key or a TOML date, one over 1 MiB, or one that git does not track.
- A warning for the name of a Go test that does not exist (`unknown-go-test`), with a
  quick fix when exactly one test is one typing mistake away. It covers a list of only
  test names, if two others are in one package, and an exact pattern such as
  `-run '^TestX$'` or `-skip '^(TestX|TestY)$'`, if the code around it names the package.
  Patterns that can match more, subtests and strings with interpolation get none. Neither
  does code that fetches a source, takes `src` from its caller or generates tests.
- A warning for a command that no package on the `path` of a systemd service has
  (`missing-command`), in `script`, `preStart`, `postStart`, `preStop`, `postStop` and
  `reload`. A script of `writeShellApplication` gets it only with `inheritPath = false`,
  as it can otherwise use the commands of whoever starts it. nixls has a list of the
  programs of about 400 common packages. It says nothing when a package is not in that
  list, when an overlay replaces one, when another file can add to the `path`, or when
  the script changes `PATH`, tests for the command or has parts that nixls cannot read.
- A warning for a misspelled systemd unit (`unknown-unit`), as in
  `after = [ "nas-storge.service" ]`, with a quick fix. systemd ignores a unit that it
  cannot find in `after`. The name has to be one typing mistake away from a single unit
  that the same flake defines. It gets no warning if nixpkgs has a unit of that name, if
  anything else in the workspace uses it, or if a unit with a computed name could be it.
- Comments that silence diagnostics. `# nixls: ignore` covers its own line, or the next
  line of code when it stands alone. `# nixls: ignore-file` covers the file and goes
  above the first line of code. Both take a list of codes, as in
  `# nixls: ignore unused-binding, bad-inherit -- why`. Syntax errors always show, and a
  code that does not exist gets a warning (`unknown-ignore-code`). **Ignore ... here** is
  a quick fix on every diagnostic that a comment can silence.
- The errors and warnings of [ShellCheck](https://www.shellcheck.net) in the shell scripts
  of open files, if `shellcheck` is on `PATH`: build phases and hooks, `script` and
  `preStart` of systemd units, and the scripts of `writeShellScript(Bin)`,
  `writeShellApplication` and `runCommand`. Only indented strings (`''`) are checked.
  Findings that Nix makes meaningless are left out, such as SC2154 for a variable that the
  build sets. `# shellcheck disable=SC2068` works in the script. `# nixls: ignore SC2068`
  works above the attribute or call and covers the whole script. ShellCheck reads no
  `.shellcheckrc` and no other file, and a program inside the opened folder or repository
  never runs. To turn it off, set `nixls.shellcheck.enable` to `false`. Other editors can
  send `{"shellcheck": {"enable": false}}` the way they send `nixVersion`.
- Binding diagnostics: unused bindings (warning), plus duplicate and
  bad-`inherit` bindings (error).
- Flake diagnostics on the root `flake.nix`, and on every other one with its own
  `flake.lock`: a `follows` target that
  names no declared input (`dangling-follows`, error), a declared input missing
  from `flake.lock` (`input-not-locked`, warning), a `flake.lock` entry with no
  matching input (`stale-lock-entry`, warning), and an input never consumed by
  `outputs` (`unused-input`, warning). These are deliberately conservative:
  only static string URLs/targets are
  read (interpolated or dynamic values are ignored), the lock-dependent checks
  run only when a parseable `flake.lock` is present, and `unused-input` fires
  only when `outputs` uses a strict destructured signature with no `...` and no
  `@`-pattern (so `self` and follows-referenced inputs are never flagged).
- Edit-based quick fixes on the same `flake.nix` files: an `unused-input` warning
  offers **Remove input '&lt;name&gt;'** (deletes every binding that declares it)
  and **Add '&lt;name&gt;' to outputs** (inserts it into the `outputs` formals),
  and a `dangling-follows` error offers **Change follows target to '&lt;name&gt;'**
  did-you-mean fixes for each declared input within edit distance 2 of the
  misspelled target (preserving any nested path after the first `/`). Each fix
  appears only where its own diagnostic does.
- Document symbols (outline), go-to-definition, find-all-references, folding
  ranges, and document highlights.
- Go-to-definition on a package, a `lib` function or a NixOS option opens its
  source in the nixpkgs that `flake.lock` pins, if Nix has already fetched it. So do
  package helpers such as `pkgs.writeText`. nixls never downloads it. An option that
  a module of the workspace declares opens that declaration.
- Links between systemd units. In a string such as `"nas-storage.service"`,
  go-to-definition leads to the places in the workspace that define the unit, and hover
  shows its description. Find-all-references lists the definitions and the strings.
  `after`, `wantedBy`, `Unit` and the other options that take units complete the units of
  the workspace and the targets of systemd.
- Go-to-definition, find-all-references and completion for the flake's own
  outputs, such as `self.packages.x86_64-linux.foo`. The closest `flake.nix`
  above the file is the one that counts.
  Find-all-references also lists uses such as `nix build .#foo` in shell scripts, GitHub
  workflows, Makefiles, justfiles and the code in Markdown files. It leaves out a use
  when it cannot tell which flake or output is meant.
- Several flakes in one repository. The closest directory at or above a file that has a
  `flake.nix` with a `flake.lock` decides which nixpkgs release its options, packages,
  warnings and jumps come from. Evaluation always uses the root flake.
- Values from JSON and TOML files. Hover on `pin.hash`, where `pin` is
  `lib.importJSON ./pin.json`, shows the value and the line that has it.
  Go-to-definition opens that line, and `pin.` completes the keys. The path can be put
  together (`root + "/pin.json"`) or come from the callers of the file. A file whose path
  has a word such as `secret`, `credential`, `token` or `.env` in it, or that sops
  encrypted, never shows a value.
- Names of Go tests in strings. Go-to-definition on `TestX` in `tests = [ "TestX" ]` or
  in `go test -run '^TestX$'` opens the test, and hover shows its comment and signature.
  Benchmarks, fuzz tests and examples work too. If several packages have the name, the
  code around it decides (`./tools/x`), and otherwise you get all of them.
- Hover on `flake.nix` inputs (declared url plus locked source, pinned
  ref, rev, and last-modified date from `flake.lock`), and go-to-definition on a
  `follows` target or an `outputs` formal jumps to the input's declaration.
- NixOS option hover and completion in any `.nix` file: description, type,
  default, example, and a linked declaring module for 24k+ options from the
  official channel `options.json` (auto-downloaded for the locked nixpkgs
  channel and cached; `nixls.optionsPath` overrides or disables). Submodule
  wildcards resolve through concrete instances, and typing `networking.`
  completes option paths with docs. That also works in modules written inside
  `nixosSystem`, `darwinSystem` and `homeManagerConfiguration`, and in lists of
  submodules such as `peers = [ { } ]`. After `=`, a boolean or enum option offers
  its values. Options that your own modules declare are included, read from the source
  without evaluation.
- nixls follows the values that one file passes to another, also when the files come from
  `builtins.readDir`.
- Who else sets an option. Hover on an option that a module sets lists the other places in
  the same configuration that set it, their priority (`mkForce`, `mkDefault` and so on),
  and which one wins when that is certain.
- Hover and completion for systemd settings in `serviceConfig`, `unitConfig`,
  `timerConfig` and the like: what a setting does, its default, the values it takes, and
  a link to the manual of systemd. The descriptions come from the manual of v262, so the
  systemd of an older nixpkgs can lack some settings.
- Hover on a command in the script of `writeShellApplication` or of a systemd service
  says which package it is from, with a link to where `runtimeInputs` or `path` lists it.
- Package version hover and completion: `pkgs.<attr>` selects and bare names
  under `with pkgs;` show name, version, description, and a linked homepage
  from the channel `packages.json` (145k+ packages; `nixls.packagesPath`
  overrides or disables), with curated docs for well-known non-derivation attrs
  like `runtimeShell` and `mkShell`. `pkgs.` completes attributes with
  versions.
- Binding-value hover: any locally bound identifier (including inside
  `${...}`) shows the source expression it is bound to; script-carrying
  attributes like `shellHook` render their content as highlighted bash.
- Signature help, hover and completion for calls. Inside a call the editor shows the
  arguments of the function, for functions in the file, files called with `import` or
  `callPackage`, `lib` functions and common builders such as `mkDerivation`. Argument
  names complete inside the braces of the call. `lib.` completes the functions of
  nixpkgs `lib` with their documentation.
- Completion for names without a dot: local names first, then what `with lib;`,
  `with lib.types;` or `with builtins;` brings in, then packages from `with pkgs;`.
  Packages need two letters.
- Without Nix, the VS Code extension offers to install it on Linux and macOS. It shows
  the command of the official installer and runs it in a terminal after you agree.
- Checks for the Nix you use. The server asks the `nix` on `PATH` for its version
  and experimental features, and `nixls.nixVersion` overrides the version with one
  like `"2.18"`, `"lix-2.91"` or `"determinate-3.11"`. The change applies without a
  restart. Features in the root flake's `nixConfig` count too. Builtins and syntax
  that this Nix lacks get a message that names what they need. Other editors can
  send `nixVersion` in `initializationOptions` or `workspace/didChangeConfiguration`.
- Hover and completion for `builtins.*`, with the versions and features each needs.
- Quick fixes that remove unused bindings, arguments and empty code, and that add a
  missing argument. For a command name such as `rg` they offer `pkgs.ripgrep`. To
  remove every unused binding on save, turn on `source.removeUnused` in
  `editor.codeActionsOnSave`.
- Formatting with `nixfmt`, `alejandra` or `nixpkgs-fmt` from `PATH`, in that order,
  or with the program in `nixls.formatter`. Other editors can send `formatter` the way
  they send `nixVersion`. The program reads stdin, runs in `/` and has 10 seconds. A
  program inside the opened folder or repository never runs.
- Rename for variables and arguments, with the callers in other files. It refuses,
  with the reason, when it cannot find every use. Attributes cannot be renamed.
- Expand and shrink selection along the syntax.
- The locked revision and age of each input in `flake.nix`, with buttons that run
  `nix flake update`, and a quick fix that makes an input follow yours.
- "Update hash" on `fetchurl`, `fetchzip`, `fetchgit`, `fetchFromGitHub` and similar
  calls. It runs `nix-prefetch-url` or `nix flake prefetch` after you click it.
- "Update vendorHash", also for `cargoHash` and `npmDepsHash`, when evaluation is on.
  After you click it, Nix downloads the dependencies of the package to learn their hash.
  The package itself is not built. It has to be an output of the flake, or installed by
  the selected configuration, and the file has to be saved. Needs Nix 2.13 or newer.
- Clickable paths, where a directory opens its `default.nix`, and URLs in strings.
- Values from your own configuration, off by default. See
  [Evaluating your configuration](#evaluating-your-configuration).
- Editor niceties from the bundled extension: full TextMate syntax highlighting
  with embedded-bash regions in shebang strings, `script`/`shellHook` attrs,
  and calls of `writeShellScript(Bin)`, `writeShellApplication` and `runCommand`;
  `flake.lock` highlighted as JSON; Nix file icons.
- Workspace symbol search (`Ctrl+T`) over let/rec/attribute bindings in every
  `.nix` file (case-insensitive substring match, results capped at 128).
- Automatic diagnostics refresh on external file changes and branch switches,
  driven by the bundled client's `**/*.nix` file watcher.

Highlights are **within-file only**, and a bare identifier reference that
resolves to a binding in another file is not followed yet. Find-all-references
crosses files wherever go-to-definition leads back to the same place. It also
finds the calls that pass an argument to a file with `import` or `callPackage`,
and the modules that set or read an option of the workspace. It leaves out what it
cannot be sure of: names from `with`, dynamic names, `.override`, options inside
submodules, options with a single name, and imports through symbolic links.
Go-to-definition does cross files in two cases: import paths (on an `import`,
`imports`, or `callPackage` path it jumps to the top of the target file), and
attribute selection through an import — `lib.foo`, `(import ./lib.nix).foo`,
called imports (`import ./x.nix { }`), and `inherit (import ./x.nix) name` land
on the attribute's definition in the target file (local attribute sets too).
This selection support is deliberately conservative: dynamic (`${...}`) keys,
names provided by `with`, and a base whose value has zero or multiple import
edges are not followed, so it never guesses a wrong jump.
Option and package data reflects the nixpkgs **channel tip**, not your exact
locked revision, and overlays can change real package versions (hovers say so).
The server uses **full-document** text sync (the whole document is resent on
each change). Checks are static analysis plus the two downloaded datasets. The
server evaluates your Nix files only when you turn that on, as described below.

### Evaluating your configuration

This is off by default, because it runs Nix on your files. With
`nixls.eval.enable` on, the server uses your installed Nix to evaluate one of the
flake's `nixosConfigurations`, `darwinConfigurations` or `homeConfigurations`.
You get:

- the value of an option on hover, with every place that sets it, also for the
  options of home-manager, sops-nix and your own modules
- a jump from an option to every place that sets it
- completion of the options of home-manager and your own modules
- evaluation errors after a save, on the line in your files that caused them
- a rebuild preview, which lists the packages added, removed and changed

**Evaluation runs code from the repository.** It needs the setting and, in VS Code,
a trusted workspace. If only the workspace's own settings turn it on, VS Code asks
you first. Evaluation is pure, ignores the flake's `nixConfig`, builds nothing,
does not import from derivations and leaves `flake.lock` alone. Only the "Update
vendorHash" quick fix starts a build, of the dependencies, when you click it. Hover shows option
values as they are, so a password written in plain text in your configuration
shows too. The server never opens a file that a value points to.

Nix runs in its own process and exits after 5 idle minutes. It can use about 1 GB
for a NixOS configuration. The server stops it above `nixls.eval.memoryLimitMB`
(4096) or after `nixls.eval.timeoutSeconds` (180).

The commands are **nixls: Select Configuration**, **nixls: Preview Rebuild** and
**nixls: Show Evaluation Error**.

Other editors turn it on with `initializationOptions`. Set `workspaceTrusted` only
for repositories whose code you are willing to run:

```json
{ "eval": { "enable": true, "workspaceTrusted": true, "memoryLimitMB": 4096, "timeoutSeconds": 180 } }
```

They can run the server commands `nix-lsp.evalHosts`, `nix-lsp.evalSelectHost`
(argument: the name), `nix-lsp.evalPreview` and `nix-lsp.evalTrace`.
