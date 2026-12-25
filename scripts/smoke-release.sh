#!/usr/bin/env bash
# Check that a release binary, and the copy inside its VSIX, run on a machine
# without Nix.
#
# Usage: scripts/smoke-release.sh BINARY VSIX
set -euo pipefail

smoke="$(dirname "$0")/smoke-lsp.py"
unpacked="$(mktemp -d)"
trap 'rm -rf "$unpacked"' EXIT
# unzip keeps the file mode, so a VSIX with a binary that is not executable fails.
unzip -q "$2" extension/bin/nixls extension/ServerNotices.txt -d "$unpacked"
grep -q "GNU LESSER GENERAL PUBLIC LICENSE" "$unpacked/extension/ServerNotices.txt"

for binary in "$(realpath "$1")" "$unpacked/extension/bin/nixls"; do
  case "$(uname -s)" in
    Linux)
      for image in debian:stable-slim alpine:latest; do
        # Pull first, so a slow download does not count as a hung server.
        docker pull --quiet "$image"
        python3 "$smoke" docker run --rm -i --network none -v "$binary:/nixls:ro" "$image" /nixls
      done
      ;;
    Darwin)
      # There is no container to hide /nix here, so check what the binary loads.
      if otool -L "$binary" | tail -n +2 | grep -v -E '^[[:space:]]+(/usr/lib|/System/Library)/'; then
        echo "$binary loads the libraries above, which only exist on the build machine" >&2
        exit 1
      fi
      python3 "$smoke" "$binary"
      ;;
  esac
done
