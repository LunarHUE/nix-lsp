# Changelog

All notable changes to nixls and its VS Code extension. Format loosely follows
[Keep a Changelog](https://keepachangelog.com); dates are UTC.

## Unreleased

## 0.0.13 - 2026-12-25

### Added (2026-12-25)

- **Hover and completion for systemd settings.** In `serviceConfig`, `unitConfig`,
  `timerConfig` and the like, hover says what a setting does, which values it takes and
  its default, with a link to the manual. Completion offers the names that are not set
  yet, and the values of settings with a fixed list, such as `Restart`.
- **A warning for a misspelled systemd setting.** systemd ignores a line such as
  `ProtectKernelTunable = true`, so the service runs without the protection. nixls says
  so (`unknown-systemd-setting`), with a quick fix.
- **Values from JSON and TOML files.** Hover on `pin.hash`, where `pin` is
  `lib.importJSON ./pin.json`, shows the value and the line it is on. Go to definition
  opens that line, and `pin.` completes the keys. It also works for `importTOML`, and for
  `fromJSON` and `fromTOML` of `readFile`. Values from files that may have secrets stay
  hidden.
- **A warning for a key that is not in the file.** `pin.hsah` gets `missing-data-key`,
  with a quick fix when another key is one typing mistake away. Code that tests for the
  key or has a fallback gets no warning.
- **Hover on a command in a shell script says which package it is from.** On `arping`, it
  says that the command is from `iputils`, with a link to the line in `runtimeInputs` or
  `path` that lists it. It works in `writeShellApplication` and in the scripts of systemd
  services.
- **A warning for a command that the `path` of a service does not have.** A service whose
  script runs `curl` without `pkgs.curl` in its `path` gets `missing-command`. nixls only
  warns when it knows every program of every listed package.
- **Find references on a flake output also lists its uses outside Nix code.** nixls finds
  `nix build .#name` and the like in shell scripts, GitHub workflows, Makefiles, justfiles
  and Markdown files. It leaves out a use when it cannot tell which flake or output is
  meant.
- **nixls follows more ways to put flake outputs together.** Go to definition and find
  references now work for outputs that come from `//`, `mapAttrs`, imported files or a
  merge function of your own.
- **The licenses of the documentation in nixls.** `nixls -licenses` prints them for the
  systemd, Nix and nixpkgs texts, and the extension has them in `ServerNotices.txt`.
- **Names of Go tests are links.** Go to definition on `TestX` in a Nix string, such as a
  list of tests or `go test -run '^TestX$'`, opens the test. Hover shows its comment and
  signature.
- **A warning for a Go test that does not exist.** A list of tests that names one nobody
  wrote gets `unknown-go-test`, with a quick fix when one test is a typing mistake away.
  Patterns that can match several tests get no warning.
- **Hover shows who else sets an option.** On an option in a NixOS, Home Manager or
  nix-darwin module, hover lists the other places in the same configuration that set it,
  with their value and priority. It says which one wins when that is certain. Find
  references lists the same places for options that the workspace does not declare.
- **nixls follows values into files that a folder listing loads.** When a file loads its
  neighbours with `builtins.readDir` and passes them a set, hover on an argument in a
  loaded file shows the value and who passes it. Go to definition opens that place,
  `packages.` completes the names, and find references on the attribute lists its uses in
  the loaded files. When nixls cannot tell who loads a file, it says nothing.
- **Links between systemd units.** In a string such as `"nas-storage.service"`, go to
  definition leads to where your workspace defines the unit, and hover shows its
  description. Find references lists both the definitions and the strings.
- **Completion for unit names.** `after`, `wantedBy`, `Unit` and similar options offer the
  units of your workspace and the targets of systemd.
- **A warning for a misspelled unit.** With `after = [ "nas-storge.service" ]` systemd just
  ignores the name. nixls says so (`unknown-unit`), with a quick fix, if the name is one
  typing mistake away from a unit of yours.

### Fixed (2026-12-25)

- **Freeing memory can no longer start thousands of threads.** nixls ends spare threads
  when it goes idle. If that happened several times at once, their number could double
  each time until nixls stopped.

## 0.0.12 - 2026-12-25

### Fixed (2026-12-24)

- **nixls no longer offers a `follows` line that you decided against.** An input whose
  comment talks about `follows` keeps its own copy, and so does one that would move to
  another branch while the flake has the right branch under another name.
- **No more red text in the hover of library functions and builtins.** The types and the
  results of examples were colored as broken Nix. Types are plain text now, and results
  are comments, as in `# => [ "xa" "yb" ]`.
- **Options from a helper file show up only where you put them.** With
  `options.my.vms = (import ./storage.nix { ... }).options`, nixls also listed the options
  of `storage.nix` at the top level, where they do not exist.

### Added (2026-12-24)

- **A warning for a Go package that a build leaves out.** When the `lib.fileset` source of
  a `buildGoModule` does not list a package that the build imports, `go build` works in
  your checkout and fails in the sandbox. nixls says so (`source-missing-package`), with a
  quick fix that adds the package.
- **A warning for a misspelled option that `or` hides.** `config.flock.update.chanel or
  "stable"` never fails, it just always gives `"stable"`. nixls says so for options that
  your own modules declare (`unknown-option-read`), with a quick fix.
- **A warning for an outdated `vendorHash`.** nixls says so when `go.mod`, `go.sum`,
  `package-lock.json`, `npm-shrinkwrap.json` or `Cargo.lock` changed since the last commit
  and `vendorHash`, `npmDepsHash` or `cargoHash` did not (`outdated-hash`).
- **Shell colors in more places:** the scripts of `writeShellApplication` and `runCommand`,
  `writeShellScript` with any name, and `commands` and `preCommands`. A string inside a
  `${...}` no longer ends the colors of the script around it.
- **ShellCheck in the scripts of a Nix file.** With `shellcheck` on `PATH`, nixls shows its
  errors and warnings in the shell scripts of open files, without those that Nix makes
  meaningless. `nixls.shellcheck.enable` turns it off.
- **Values that one file passes to another.** In a file loaded with
  `import ./host.nix { inherit cfg; }`, hover, go to definition, completion and find
  references now work on `cfg.mode`. nixls reads every call of the file, and says nothing
  if they pass different things or if it cannot read one of them.
- **Paths that the code puts together.** `root + "/lib/a.nix"` and `"${root}/lib/a.nix"`
  have hover, links, go to definition and completion, also when another file passes `root`.
- **Versions from the right nixpkgs.** A package from another input, such as
  `inputs.nixpkgs-stable.legacyPackages.${system}.restic`, shows the version of that
  input's channel. If the lock names no channel, the hover shows no version.

## 0.0.11 - 2026-12-24

### Fixed (2026-12-24)

- **Hovering a package no longer shows nothing.** The first hover in a project was empty
  until the package data had downloaded, which takes a few seconds. The hover now waits
  for it, and says so if the data is slow or cannot be downloaded.

### Added (2026-12-24)

- **Hover on more names in `pkgs`:** helpers such as `runCommand`, `linkFarm` and
  `formats.json` with their arguments, `stdenv.hostPlatform.system`, attributes of a
  package such as `jq.dev`, and other package sets such as `clusterPkgs.restic`. nixls does
  not know which nixpkgs another set is, so it leaves out the version there.

## 0.0.10 - 2026-12-24

### Fixed (2026-12-23)

- **Highlighting is about ten times faster on large files.** Colors came late, and only
  for the part of the file in view, because the rule for embedded shell code did a slow
  check at every character. A file of 4,500 lines took 3.7 seconds and now takes 0.4.

## 0.0.9 - 2026-12-23

### Added (2026-12-22)

- **Options that you declare yourself.** Hover and completion know the options in your
  modules, with type, default, description and the file that declares them. This works
  without evaluation, also for options in submodules and for those that go through a
  function of your own, like `myLib.mkModule { ... }`, even if several files define a
  function with that name or `callPackage` loads it. Paths inside a submodule start at
  its own options. Options of your home-manager modules also work below
  `home-manager.users.<name>`. An option whose name depends on something nixls cannot
  read from the source is left out. Hover also works inside `mkIf`, `mkMerge` and
  similar functions.
- **Several flakes in one repository.** Each file now uses the nixpkgs release of the
  closest flake with a `flake.lock`, for options, packages, warnings and jumps. Before,
  the root flake decided for all files. The checks of `flake.nix` run for those flakes too.
- **More hovers and jumps for nixpkgs.** Go to Definition works on `pkgs.writeText`,
  `pkgs.callPackage`, `pkgs.dockerTools.buildImage` and similar helpers, and on `lib` from
  `inherit (nixpkgs) lib;`. Hover explains `lib.nixosSystem`, number types such as
  `lib.types.ints.positive`, and groups of options such as `services.openssh`.
- **Every folder of a VS Code window.** With several folders in one window, nixls now reads
  each of them, not only the first. The server of a folder starts when you first open one
  of its Nix files.
- **Linked git worktrees inside a folder.** A file in one now gets the answers for its own
  checkout, with that checkout's `flake.lock`. Before, the main checkout decided. The
  server of a worktree starts when you open one of its Nix files, and stops 5 minutes
  after you close the last one. If the workspace's own settings turn evaluation on, nixls
  asks you for each worktree. A file that changes in a worktree without a server no longer
  costs the other servers any work.
- **The evaluation in the status bar.** The `{}` button shows when nixls evaluates, which
  configuration the values come from, and if the evaluation failed, with a link to the error.

### Changed (2026-12-22)

- **Hover, Go to Definition, completion and argument help agree** on where a name comes
  from, through `with`, `inherit`, other names for a set, quoted names and imported files.
  Before, one could work where another did not.
- **Symbol search answers while you type, also in nixpkgs.** nixls no longer parses every
  file for each letter. Names that match your text exactly come first, then names that
  start with it, then names that contain it. An idle server also gives back more memory.
- **References, renames and jumps in large workspaces read fewer files.** nixls remembers
  which names each file mentions, and skips the files that cannot hold a use. In nixpkgs
  it used to read all 46,000 files for each request.
- **A restart is faster.** nixls keeps the results of files without warnings in your cache
  directory and does not check them again while they are the same. home-manager, with
  4,000 files, is ready in 0.25 seconds instead of 1.
- **Errors in small files show sooner.** nixls waited 150 ms after each edit. Now it waits
  three times as long as the last check of the file took, at least 10 ms and at most 150 ms.
- **Moving the cursor in a large file costs less.** Code actions, hovers and jumps no
  longer look at the whole file again each time.
- **Directories that git ignores are left out**, unless they hold a tracked file. Build
  output and copies of other repositories no longer take time and memory. You can still
  open a file in one.

### Fixed (2026-12-22)

- **A changed setting always takes effect.** When you changed `nixls.nixVersion` or
  `nixls.formatter` twice in a short time, the older value could win.
- **A new file works as soon as you save it.** Until then it has highlighting only. nixls
  cannot read a file that is not on disk, and before it logged an error for each request.
- **No error when a restart overtakes a request**, such as formatting.

## 0.0.8 - 2026-12-22

### Added (2026-12-22)

- **An Install Nix button.** When Nix is missing on Linux or macOS, the editor offers to
  install it instead of only showing an error. It shows the command first and runs it in
  a terminal after you agree. "nixls: Install Nix" in the command palette does the same.
- **Help while you write a call.** The editor shows the arguments of the function you are
  calling, and completes their names. This works for functions in the file, files you
  `import` or `callPackage`, nixpkgs `lib` and common builders. Hover explains `lib`
  functions and arguments, and `lib.` completes with documentation.
- **Values from your own configuration.** This is off by default, because it runs Nix on
  your files. Turn on `nixls.eval.enable` in a workspace you trust. Hover on an option
  then shows its value and every place that sets it, also for home-manager and your own
  modules, and evaluation errors appear on your line after a save. Completion knows
  those options, and "Go to Definition" lists every place that sets one.
- **Rebuild preview.** With evaluation on, "nixls: Preview Rebuild" lists the packages
  that your changes add, remove or update. It builds nothing.
- **Renamed and removed options.** A warning on a NixOS or Home Manager option that has a
  new name or is gone in the release your `flake.lock` names. Quick fixes change one
  option or all of them in the file.
- **Untracked files that Nix reads.** A warning when `readFile`, `src`, `source` or
  `patches` names a file that git does not track, since a flake cannot see it. "Run git
  add" fixes it.
- **Comments that silence a diagnostic.** `# nixls: ignore unused-binding` covers its own
  line or the next one, and `# nixls: ignore-file` at the top covers the file. The quick
  fix "Ignore ... here" writes the comment. `# deadnix: skip` works too.
- **Actions that rewrite code without changing its meaning.** Replace a `with` by the
  full names or remove one that is not used, write a list as `with pkgs; [ ... ]`, turn
  `x = a.x;` into `inherit (a) x;` and back, and turn `a.b = 1;` into `a = { b = 1; };`
  and back. An action is missing when nixls is not certain about every name.
- **Where a name comes from, in hover.** The parameter, `let`, `inherit` or `with` that
  brings a name into scope, with a link to a file when there is one.
- **Attributes of derivations.** Hover explains the attributes of `mkDerivation`,
  `mkShell`, `buildGoModule`, `fetchFromGitHub` and similar functions, and completion
  offers the ones you did not set yet. It also completes licenses in `meta.license`.
- **Jumps into nixpkgs.** Go to definition on a package, a `lib` function or a NixOS
  option opens its source in the nixpkgs that `flake.lock` pins. This works when Nix has
  already fetched that nixpkgs. nixls downloads nothing.
- **The outputs of your own flake.** Go to definition, find references and completion
  work on `self.packages.x86_64-linux.foo`, `inputs.self.nixosModules.bar` and the like,
  also when `flake.nix` imports the output from another file.
- **Update vendorHash, cargoHash and npmDepsHash.** After you change a version, a quick
  fix finds the new hash and writes it. It needs evaluation to be on. It downloads the
  dependencies but does not build the package. If the source hash is old too, it tells
  you to update that one first.
- **Completion under `with lib;`, in modules inside `flake.nix` and for values.** Names
  from `with lib;`, `with lib.types;` and `with builtins;` complete with documentation.
  Option names complete in the modules you write in `nixosSystem`, `darwinSystem` and
  `homeManagerConfiguration`, and in lists such as `peers = [ { } ]`. After `=`, a
  boolean or enum option offers its values, and `cfg.` completes when `cfg` is part of
  `config`. `lib.` marks the builtins that your Nix lacks and lists them last.
- **References in other files.** "Find All References" on an attribute lists its uses in
  the files that import it. It also works on an argument of a file, a flake output where
  it is defined, an option that your modules declare, and a path. "Go to Definition" on
  such an option opens its declaration.
- **The state of nixls in VS Code.** The `{}` button in the status bar shows if the server
  is indexing, ready or stopped, and which machine it evaluates.
- **"nixls: Turn On Evaluation"** in the command palette, and a walkthrough for the first
  start.

### Changed (2026-12-22)

- **The VS Code extension starts the server only in a trusted workspace.** Highlighting
  works without trust.
- **Faster indexing.** All 46,053 files of nixpkgs take 15 to 50 seconds, depending on
  the machine, instead of minutes. Files you have open are checked first, also while
  the rest is still being indexed.
- **Less work for the processor on Linux.** The release is still one static binary, but
  with the memory allocator of glibc. Indexing takes about a third less processor time.
- **Saving in a huge workspace costs almost nothing.** In nixpkgs, saving a file takes
  about 3 ms of processor time instead of more than 2 seconds, and creating or deleting
  one about 12 ms. After indexing nixpkgs the server keeps 37 MB of memory instead of 58.
- **A smaller VS Code extension.** Its own code is half the size and loads in about half
  the time.
- **A restart is offered** when you change the path of the server or its data.

### Fixed (2026-12-22)

- **Git worktrees inside the workspace.** nixls no longer reads linked worktrees, such as
  those in `.worktrees`. With hundreds of them it was busy for minutes before it answered
  anything, and it reported problems in every copy.
- **"Set in" and go to definition** open the `default.nix` of a module that is imported by
  its directory. They led to the directory.
- **An evaluation stopped for its memory** says so, also when nixls was looking through
  the home-manager users.
- **Hovers show documentation whole.** A comment in an example no longer counts as a
  heading, and a value that contains three backticks no longer breaks the hover.
- **The `lib` output of a flake** no longer shows the NixOS option named `lib`.
- **Go to definition on a path to a directory** without a `default.nix` no longer opens
  the directory, which an editor cannot show.
- **Symbolic links to directories** no longer cause false "missing import" and "not
  git-tracked" warnings.
- **Answers fit the text you asked about.** A rename, quick fix or hover that is still
  running while you type no longer mixes the old and the new text.
- **An installed Nix is found** when it is not on the `PATH` of the editor, as when macOS
  starts it from the Dock.
- **Hover on a path** no longer says that it exists when nixls could not check.
- **A long text without its comment sign** no longer slows the check of a file down.
- **Evaluation that you turned off stays off** after a crash of the server.
- **One clear message** when the server is missing or keeps crashing, with a button to
  restart it.
- **Highlighting** of comments that end in `**/`, names such as `rec-b`, floats, and paths
  with `${}`.
- **Editing.** Enter no longer indents after a comment or a closing `''`, and a double
  click selects names that contain `'`.

## 0.0.7 - 2026-12-22

### Added (2026-12-22)

- **Completion in more places.** Option names inside nested sets, on a blank line or
  after a letter, without the ones you already set. Names in `inherit`, from the scope
  around it or from `pkgs`, `builtins`, `config` and sets in the file. Files and
  directories in `./` and `../` paths.
- **Nix versions.** The server checks files for the Nix you use: Nix 2.3 to 2.36,
  Lix 2.91 to 2.96 or Determinate Nix 3. It asks the `nix` on `PATH`, or takes the
  new `nixls.nixVersion` setting, which applies without a restart. A builtin or
  syntax your Nix lacks gets one message that names the version or feature it
  needs. When the version is unknown, nothing is reported.
- **Experimental features.** The server reads which ones are on from Nix and from
  `nixConfig` in the root `flake.nix`. Pipe operators `|>` and `<|` work in every
  feature. With flakes off, `flake.nix` gets one note and keeps its checks.
- **Hover and completion for `builtins`**, with the manual text and the version or
  feature each one needs.
- **Quick fixes** remove unused, duplicate and empty code, and add a missing
  argument such as `ripgrep` or `lib`. For the name of a command, such as `rg`, they
  offer the package that has it. The source action `source.removeUnused` removes
  every unused binding of a file.
- **Formatting** with the installed nixfmt, alejandra or nixpkgs-fmt, or the program
  in the new `nixls.formatter` setting. Programs inside the opened folder never run.
- **Links** on paths that exist and on URLs in strings.
- **Rename** for variables and arguments. Renaming an argument of a file also updates
  the calls through `import` and `callPackage`. When some use cannot be found for
  certain, nixls says why and changes nothing.
- **Expand selection** follows the syntax.
- **Flake inputs** show their locked revision and its age in `flake.nix`, with buttons
  to update one input or all of them. When an input locks its own copy of another one,
  a quick fix adds the `follows` line.
- **Update hash** downloads what a fetcher such as `fetchFromGitHub` does and writes
  the hash. Nix runs only after a click.
- **Five new checks**, four of them with a quick fix: `imports` that depends on
  `config`, settings next to a top-level `config`, a call in a package list without
  parentheses, an overlay that uses the package it defines, and systemd keys in a
  section systemd ignores. Hovering `stateVersion` says why to leave it alone.

### Changed (2026-12-22)

- **The VS Code extension is now `LunarHUE.nixls`**, with an icon and a new README. It
  was `nix-lsp.nixls-dev-client`; remove that one before you install this one.
- **Much less memory.** Files you don't have open no longer keep their syntax tree.
  Indexing home-manager peaks at about 21 MB instead of 463 MB, and rust-overlay at
  17 MB instead of 1,288 MB, with the same diagnostics. Both also use about a
  quarter of the processor time. All of nixpkgs stays under 350 MB, though indexing
  it still takes minutes.
- **Options and packages** load into one compact store that adds about 14 MB, and a
  failed download is retried.
- **The Linux release is a static binary**, so it runs on any distribution.

### Fixed (2026-12-22)

- **Far fewer false warnings.** Over 15,792 files from 78 public Nix projects, wrong
  warnings fell from 1,278 to 22. A name is reported as unknown only when it is one
  typing mistake from a real one and the correction fits the value you gave. 95% of
  planted one-letter typos in option names are still caught.
- **Sets that Nix merges**, such as `a = { b = 1; }; a = { c = 2; };`, are no longer
  duplicates, and real clashes inside them are now found.
- **Imports that may be missing** are left alone: those behind `pathExists`, and files
  a build makes from a `.in` template.
- **Quoted flake input names** are read like any other.
- **`~/${name}` paths and empty `inherit;`** are no longer syntax errors.
- **`inputs.self`** settings such as `inputs.self.submodules` no longer count as an
  input missing from `flake.lock`.
- **Large files no longer hang the editor.** Outline, hover, completion and
  diagnostics took time that grew with the square of the file size. They now grow
  in step with it, and a test fails if that changes.
- **The server survives bad messages.** Malformed requests, crashes inside one
  request and early exits get a proper reply instead of ending the session.
- **Caret just after a name works** for hover, definition, references and
  highlights, and references include every definition of `a.b = 1; a.c = 2;`.
- **Hover on `a` in `a.b = 1;`** shows `a.b`, not the value under the wrong name.
- **Comments and quoted names** no longer confuse flake, option and scope checks.
- **Undefined names in `inherit`** are judged by the real list of Nix globals, and
  the old `let { }` form has a scope.
- **Workspace discovery** skips pipes and devices, follows symlinks as Nix does,
  and stages only the exact file when you accept "git add".

### Added — 2026-07-02 (evening)

- **Lazy completion documentation** (`completionItem/resolve`): completion
  lists ship lean items and the full markdown documentation loads only for the
  item you highlight, using the same renderers as hover.
- **Clickable hover links**: package homepages render as markdown links, and
  option "Declared in" paths link to the declaring module's source on the
  dataset channel's branch of nixpkgs on GitHub (plain text in offline/fixture
  mode or for non-nixpkgs paths).

- **Dot-triggered completion everywhere**: typing `.` (or invoking completion)
  now completes NixOS option paths (`networking.<cursor>` offers `firewall`
  with type and docs; works through submodule instances like
  `systemd.services.myservice.<cursor>`), nixpkgs attributes (`pkgs.cl<cursor>`
  offers `claude-code` with its version; namespaces like `python312Packages`
  collapse to a single group entry), bare names under `with pkgs;` (after two
  typed characters, curated helpers like `mkShell` included), and lexically
  visible local bindings — all working on mid-edit, syntactically incomplete
  code. Flake input completion (follows targets, outputs formals) keeps its
  existing behavior and priority.

### Added — 2026-07-02

- **NixOS option hover**: hovering an option attrpath (flat, nested, or read via
  `config.*`) in any `.nix` file shows its description, type, default, example,
  and declaring module, from the official channel `options.json` (24k+ options).
  Submodule wildcards resolve through concrete instances
  (`users.users.alice.home` → `users.users.<name>.home` docs), headers name the
  path you hovered, and hovering an instance segment (`demo-web` in
  `systemd.services.demo-web`) falls back to the nearest documented prefix.
- **Package version hover**: `pkgs.<attr>` selects and bare identifiers under
  `with pkgs;` show the package's name, version, and description from the
  channel `packages.json` (145k+ packages), with a provenance line noting the
  channel (overlays may change actual versions). Well-known non-derivation
  attrs (`runtimeShell`, `lib`, `callPackage`, `mkShell`, fetchers, trivial
  writers) get curated doc-only hovers.
- **Binding-value hover**: hovering a locally bound identifier (including
  inside `${...}`) shows the source expression it is bound to — let bindings,
  attributes, function parameters with defaults. Indented strings dedent
  properly, single-line strings collapse to one line, and script-carrying
  attributes (`script`, `preStart`, `shellHook`, ...) render their content in a
  bash fence for real shell highlighting in the hover.
- **Flake input hover**: now shows the pinned `ref:` (channel or version tag)
  alongside the locked revision and date.
- **Dataset auto-download**: both datasets fetch for the channel named by
  flake.lock's nixpkgs pin (fallback nixos-unstable), cache under the user
  cache dir with a 7-day TTL and stale-cache fallback, load off the request
  path, and can be overridden or disabled via `nixls.optionsPath` /
  `nixls.packagesPath` ("off" disables; a local file path serves offline).
- **Syntax highlighting** (extension): vendored the nix-community TextMate
  grammar and language configuration; original injection grammar highlights
  bash embedded in Nix strings (shebang bodies, `script`/`preStart`/
  `shellHook`-style attrs, `writeShellScript(Bin)` calls) with Nix
  interpolations inside them still scoped as Nix; `flake.lock` associates with
  JSON.
- **Example workspaces**: `examples/{nixos,monorepo,iso,scripts}` demonstrating
  option hover, monorepo navigation, an installer-ISO build (with the
  `isoImage.*` hover gap documented), and embedded shell scripts.
- **Server robustness**: unknown `$/` notifications (e.g. `$/setTrace`) are
  ignored per the LSP spec instead of killing the connection; notification
  handler errors log to stderr and never tear down the server; the binary
  accepts `--stdio` for client compatibility.

### Added — 2026-07-03

- **Enum and pattern value checks**: an enum-typed option bound to an illegal
  string warns with the full legal list (`PermitRootLogin expects one of
  "yes", "without-password", ...; got "maybe"`), with a "Change to" quick fix
  when a legal value is a near-miss; `string without spaces` and
  `string matching the pattern <regex>` types validate literal values too.
  Only plain literals are judged; interpolations, `mkIf`, and anything opaque
  stays silent.
- **Enum value completion inside strings**: with the cursor inside the string
  value of an enum option (`PermitRootLogin = "pro"`), completion offers the
  legal values — including mid-edit with an unclosed quote.
- **Hover notes missing defaults**: an option with no default renders
  "*No default — must be set when used.*" in its hover.

- **Option-aware syntax guidance**: a missing `;` after a binding — previously
  invisible (tree-sitter reports it as an anonymous zero-width token the
  diagnostics walk never visited) — now reports `missing ';' after binding`,
  and when the broken binding sits inside a known option path the message
  appends what belongs there:
  `— networking.wireguard.interfaces.wg0 accepts options like ips, peers,
  privateKey`. Name-bearing hints are emitted only when the parse tree proves
  the complete identifier, so a stale keystroke can never blame a truncated
  name.
- **Empty-body option completion**: invoking completion inside the empty
  braces of `wg0 = { }` under an options attrset lists the submodule's
  options (`ips`, `peers`, `privateKey`, ...), not just after typing begins.
- **Real Nix logo file icons**: the language icon now uses the NixOS
  lambda-snowflake (CC-BY-4.0, NixOS Foundation) — near-black for light
  themes, brand light blue for dark themes — replacing the placeholder mark.
- **Option type checks**: a documented option bound to a literal of the wrong
  kind warns, e.g. `type mismatch: networking.firewall.enable expects boolean,
  got string` (code `option-type-mismatch`). Only unambiguous literals are
  judged — references, `lib.mkIf`/`mkForce` calls, selects, and interpolated
  strings are never second-guessed, and unmapped types (enums, packages,
  paths) are skipped.
- **Clearer syntax errors**: recognizable mid-edit mistakes get specific
  messages — a bare name in binding position (`{ wg0 }`) says
  `attribute 'wg0' has no value (expected 'wg0 = <value>;')`, and a missing
  `;` between bindings is called out — without ever adding a diagnostic the
  parser did not already report.
- **Path-literal navigation**: go-to-definition follows any static path
  literal to its target (bare binding values like
  `nixosModules.x = ./module.nix`, list elements, directory imports via
  `default.nix`), and hovering a path shows where it resolves plus its status
  (exists / missing / not git-tracked). Interpolated paths and `<...>` search
  paths stay unfollowed.
- **Typo diagnostics with quick fixes**: a misspelled option path in a NixOS
  module (`networking.firewal.enable`) warns `unknown-option` with "Change to
  'firewall'" fixes, and a misspelled `pkgs.<attr>` (`pkgs.htoop`) warns
  `unknown-package` suggesting `htop`. Deliberately conservative: options only
  in module-shaped files under known namespaces (installer-profile paths like
  `isoImage.*` stay silent), wildcard instance names always accepted, packages
  only flagged when a near-miss exists (so `pkgs.lib.mkIf` never squiggles).
  Diagnostics refresh automatically for open files when a dataset finishes
  loading.

- **Release packaging, nix-first**: the flake now builds everything —
  `nix build .#nixls` produces the server (tests run in the check phase) and
  `nix build .#vsix` a platform-specific VSIX with the server bundled at
  `bin/nixls`. CI runs `nix flake check` on PRs, and the release workflow runs
  `nix build .#vsix` on linux x64/arm64 and macOS arm64 runners (Intel macOS
  is not built — the last x64 runner image is deprecated); Windows
  (where nix does not run) keeps a plain Go + npm job producing the same
  artifact shape. The extension resolves the server as explicit
  `nixls.serverPath` → bundled binary → PATH, and standalone binaries attach
  to releases for non-VS Code editors. Added the repo's MIT LICENSE file
  (matching the declared package license) — vsce requires one to package.

### Fixed — 2026-07-03

- **Stale diagnostics surviving a fix-up edit (semicolon stays "missing" until
  restart)**: background republish paths — the watched-files refresh (which VS
  Code triggers via `.git/index` after every autosave in a git repo), the
  dataset-load refresh, and initial workspace indexing — pinned a VFS snapshot
  up front but took publish generations per file after arbitrarily long work.
  An edit landing in that window published the corrected buffer under an older
  generation, and the refresh then republished the pinned stale content under a
  newer one, permanently: re-adding a deleted `;` left the "missing ';'" error
  on screen until the server restarted. All republish paths now read fresh
  state under a generation taken before the read, and open documents always
  republish through the per-URI coalescer so a background refresh can never
  race the edit path.
- **Stale untracked-import warning after terminal `git add`**: git state was
  invisible to both the file watcher (which ignored `.git`) and the memoized
  import analysis (git-tracking was baked into cached edges). The extension
  now watches `.git/index`, and git state is a real input to the analysis, so
  a terminal `git add`/`commit` clears the warning with no edit needed.
- **Embedded bash now covers the full shell-attr family**: `shellInit`,
  `interactiveShellInit` and friends, `extraCommands`, and all stdenv builder
  phases (`buildPhase`, `postInstall`, ...) highlight as bash — 41 trigger
  names total. Two grammar fixes rode along: a trigger attr as the first
  binding of an attrset no longer desyncs the host's brace matching, and Nix
  `${...}` interpolation inside shell double-quoted strings scopes as Nix
  instead of shell parameter expansion.
- **Frozen diagnostics requiring a restart**: bursts of edits could fill the
  background task queue, and the blocking submit then wedged the LSP read
  loop itself — freezing every feature with stale errors stuck on screen.
  Diagnostics recomputes are now coalesced per file (only the newest buffer
  matters) and the notification path never blocks, so heavy typing always
  converges to the current content.
- **`unknown-option` false positive on hidden options**: real options
  declared `internal`/invisible are absent from the docs dataset (e.g.
  `system.disableInstallerTools`); the warning now requires a near-miss
  did-you-mean suggestion to fire, so it never flags what it cannot correct.
- **Misplaced missing-`;` errors**: deleting the `;` after a binding like
  `pkgs = import nixpkgs { ... }` used to error below the real mistake; the
  diagnostic now anchors where the `;` belongs and names the swallowed
  binding when provable (`missing ';' before 'corePackages'`).
- **Precise expected-token syntax errors**: previously invisible parser
  recoveries now report `expected '}'` / `expected ']'` / `expected ')'` at
  their exact position, and unclosed delimiters at end of file say
  `unclosed '{' (expected '}')`; generic "syntax error" messages are dropped
  when a precise one covers the same spot.

- Completion now fires on trailing dots at any depth (`networking.firewall.`,
  nested attrsets, `config.`-prefixed paths, quoted segments like
  `services."my-svc".`) — previously only a single-segment trailing dot
  classified, because deeper mid-edit parses produce different error-tree
  shapes.

### Fixed — 2026-07-02

- Extension no longer passes `--stdio` to a server that rejected it (crash
  loop on activation).
- Embedded-shell regions no longer desync the host grammar: trailing `;` after
  `script = ''...'';` bindings is scoped as a normal binding terminator
  (was rendered invalid/red), and region delimiters carry the host's string
  scopes (were uncolored).
- Option hover headers no longer render `<name>` as a stripped HTML tag
  (`systemd.services..description`).
