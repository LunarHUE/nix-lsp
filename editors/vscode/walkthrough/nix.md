# What needs Nix

Completion, hover, rename and most checks work without it. These need `nix`:

- buttons that update a flake input or a hash
- evaluation of your configuration

The button runs the official installer from nixos.org, on Linux and macOS. On
Windows, open your folder in WSL first.
