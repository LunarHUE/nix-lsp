{ lib, runCommandCC }:
let
  prefix = "/";
in
rec {
  runCommand = name: env: runCommandCC name env;
  writeText = name: text: runCommand name { inherit text; } "";
  linkFarm = name: entries: runCommand name { } "";
}
