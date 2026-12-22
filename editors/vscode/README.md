# nixls: Nix language server

Editor support for Nix, NixOS, home-manager and flakes. The server is included, so
there is nothing else to install.

## What it does

- **Checks** the whole workspace: unused and duplicate names, missing files, misspelled
  options and packages, wrong option types, and common mistakes in modules and flakes.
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
- **Values from your own configuration**, off by default. Hover shows what an option is
  set to and where, and evaluation errors appear on your line after a save.
- **Highlighting** for Nix and the shell code inside it.

It checks files for the Nix you use: Nix 2.3 to 2.36, Lix 2.91 to 2.96 or Determinate
Nix 3. Nix itself is needed only to update inputs and hashes, and to evaluate your
configuration if you turn that on. If it is missing,
the extension offers to install it on Linux and macOS.

## Supported systems

Linux and Windows on x64, Linux on ARM64, and Macs with Apple silicon.

## Settings

| Setting | Default | Meaning |
| --- | --- | --- |
| `nixls.serverPath` | `nixls` | Another server to run instead of the included one. |
| `nixls.nixVersion` | `auto` | The Nix version to check for, such as `2.18` or `lix-2.91`. |
| `nixls.formatter` | | The formatter to run, with its arguments. |
| `nixls.optionsPath` | | A local `options.json`, or `off`. |
| `nixls.packagesPath` | | A local `packages.json`, or `off`. |
| `nixls.eval.enable` | `false` | Run Nix on your flake to show option values and errors. This runs code from the workspace. |
| `nixls.eval.memoryLimitMB` | `4096` | The memory an evaluation may use before nixls stops it. |
| `nixls.eval.timeoutSeconds` | `180` | The seconds an evaluation may take before nixls stops it. |

The server starts only in a workspace that you trust. Without trust you get highlighting.

## Network and privacy

nixls sends nothing about your code. To know the options and packages of your locked
nixpkgs channel, it downloads their lists from `channels.nixos.org` and keeps them in
your cache directory. Set `nixls.optionsPath` and `nixls.packagesPath` to `off` to stop
that. Nix runs on your files only when you click an update button, or after
you turn on `nixls.eval.enable`.

## Credits

The grammar and language configuration come from
[vscode-nix-ide](https://github.com/nix-community/vscode-nix-ide) (MIT). The file icon is
the NixOS logo by the NixOS Foundation (CC BY 4.0).

[Source and issues](https://github.com/LunarHUE/nix-lsp)
