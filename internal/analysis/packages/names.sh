#!/usr/bin/env bash
# Regenerates names.txt: every top-level nixpkgs name, aliases included, in the
# revisions the channels below point at now and the one flake.lock pins. Needs
# nix, curl, jq and the network. nixls itself only reads the result.
set -euo pipefail
cd "$(dirname "$0")"

channels=(nixos-25.05 nixos-25.11 nixos-26.05 nixos-26.11 nixos-unstable nixpkgs-unstable)

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

names() { # <label> <revision>
  nix-instantiate --eval --strict --json --expr "
    builtins.attrNames (import (fetchTarball \"https://github.com/NixOS/nixpkgs/archive/$2.tar.gz\") {
      system = \"x86_64-linux\";
      config = { };
      overlays = [ ];
    })" | jq -r '.[]' >"$tmp/$1.names"
  echo "#   $2 $1" >"$tmp/$1.source"
}

pids=()
for channel in "${channels[@]}"; do
  names "$channel" "$(curl -sfL "https://channels.nixos.org/$channel/git-revision")" &
  pids+=($!)
done
names flake.lock "$(jq -r '.nodes.nixpkgs.locked.rev' ../../../flake.lock)" &
pids+=($!)
for pid in "${pids[@]}"; do wait "$pid"; done

{
  echo "# Top-level nixpkgs names, aliases included, from these revisions:"
  cat "$tmp"/*.source
  echo "# Regenerate with internal/analysis/packages/names.sh"
  cat "$tmp"/*.names | LC_ALL=C sort -u
} >"$tmp/names.txt"
cp "$tmp/names.txt" names.txt
