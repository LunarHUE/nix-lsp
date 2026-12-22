{ lib, runCommand }:
let
  examples = { hidden = 1; };
  buildImage = lib.makeOverridable (args: runCommand "image" { } "");
  imageTools = {
    inherit buildImage;
    pull = args: args;
  };
in
imageTools
