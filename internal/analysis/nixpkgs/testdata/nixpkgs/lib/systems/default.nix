{ lib }:
let
  parse = import ./parse.nix { inherit lib; };
in
{
  inherit parse;
}
