# nixls: Nix language server

nixls checks your Nix files while you type, completes options and packages, and
renames across files. It works for NixOS, nix-darwin, Home Manager and any flake. The
server is included, and most of it needs no Nix on your machine.

Open a folder with `.nix` files and trust it. The `{}` button in the status bar shows
when nixls has read all files. For a tour, run **Welcome: Open Walkthrough** from the
Command Palette and pick **Get started with nixls**.

## What it does

- **Checks** the whole folder: unused and duplicate names, missing files, misspelled
  options and packages, wrong option types, and common mistakes in modules and flakes.
- **ShellCheck** warnings in build phases and other shell scripts, if you have `shellcheck`
  installed.
- **Completion** for options, packages, builtins, `lib` functions, function arguments,
  names in scope and file paths.
- **Hover** with the documentation of NixOS options, builtins and `lib` functions, package
  versions, and the locked revision of flake inputs.
- **Signature help** with the arguments of the function you are calling.
- **Go to definition**, references and symbol search across files.
- **Rename** for variables and arguments, including the callers of a file.
- **Quick fixes** that remove unused code, add a missing argument, update a hash or add
  a `follows` line. With evaluation on, also `vendorHash`, `cargoHash` and `npmDepsHash`.
- **Formatting** with your installed nixfmt, alejandra or nixpkgs-fmt.
- **Highlighting** for Nix and the shell code inside it.

It checks files for the Nix you use: Nix 2.3 to 2.36, Lix 2.91 to 2.96 or Determinate
Nix 3.

## Values from your own configuration

nixls can evaluate your flake with the Nix you have installed. Hover then shows what an
option is set to and where, evaluation errors appear on your line after a save, and
**nixls: Preview Rebuild** lists the packages that a rebuild would change.

This is off by default, because **it runs the Nix code of the repository**. Run
**nixls: Turn On Evaluation** to turn it on for one workspace or for all that you trust.
If the settings of a repository turn it on, nixls asks you first. It does not build
your system.

If the flake has several configurations, choose one with **nixls: Select
Configuration**. The `{}` button in the status bar shows which one is in use, if nixls is
evaluating it, and if that failed. **Show Error** there opens the whole error.

## When you need Nix

nixls runs `nix` to update flake inputs and hashes, and to evaluate. If Nix is missing,
the extension offers to install it on Linux and macOS. It shows you the command first.
On Windows, open your folder in WSL for that.

## Where it runs

There are versions for Linux and Windows on x64, Linux on ARM64, and Macs with Apple
silicon. In a WSL, SSH or dev container window, VS Code installs the extension on the
remote side, and nixls uses the Nix that is there.

- The server starts only in a workspace that you trust. Without trust you get
  highlighting.
- The server needs files on disk. In a virtual workspace, such as a repository that you
  opened from GitHub without a clone, you get highlighting. The same goes for a new file
  until you save it.
- With several folders in one window, each folder has its own server. It starts when you
  first open a Nix file of that folder. A folder inside another one shares the server of
  the outer one, and files outside of all folders go to the server of the first folder.
- A linked git worktree inside a folder has its own server too, because it is another
  checkout. It starts when you first open a Nix file of the worktree, and stops 5 minutes
  after you close the last one.

## Settings

| Setting | Default | Meaning |
| --- | --- | --- |
| `nixls.serverPath` | `nixls` | Another server to run instead of the included one. |
| `nixls.nixVersion` | `auto` | The Nix version to check for, such as `2.18` or `lix-2.91`. |
| `nixls.formatter` | | The formatter to run, with its arguments. |
| `nixls.shellcheck.enable` | `true` | Show what the `shellcheck` on your `PATH` finds in shell scripts. |
| `nixls.optionsPath` | | A local `options.json`, or `off`. |
| `nixls.packagesPath` | | A local `packages.json`, or `off`. |
| `nixls.eval.enable` | `false` | Run Nix on your flake to show option values and errors. This runs code from the workspace. |
| `nixls.eval.memoryLimitMB` | `4096` | The memory an evaluation may use before nixls stops it. |
| `nixls.eval.timeoutSeconds` | `180` | The seconds an evaluation may take before nixls stops it. |

The three paths, `serverPath`, `optionsPath` and `packagesPath`, take effect after
**nixls: Restart Server**. The extension offers that when you change one.

## If something is wrong

Click the `{}` button in the status bar. It says if the server stopped and why, and has
a link to restart it or to show its output. With several folders in the window, the button
and the commands are for the folder of the file you are editing. In a linked git worktree
they are for that worktree.

## Network and privacy

nixls sends nothing about your code. To know the options and packages of your locked
nixpkgs channel, it downloads their lists from `channels.nixos.org` and keeps them in
your cache directory. Set `nixls.optionsPath` and `nixls.packagesPath` to `off` to stop
that. For a faster start it also keeps some facts about each file without warnings there:
a hash of its content, the paths it names, and an index of its names. Nix runs on your
files only when you click an update button, or after you turn on evaluation.

## Credits

The grammar and language configuration come from
[vscode-nix-ide](https://github.com/nix-community/vscode-nix-ide) (MIT). The file icon is
the NixOS logo by the NixOS Foundation (CC BY 4.0).

[Source and issues](https://github.com/LunarHUE/nix-lsp)
