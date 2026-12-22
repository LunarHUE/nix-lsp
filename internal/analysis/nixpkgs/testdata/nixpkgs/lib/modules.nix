{ lib }:
let
  private = {
    mkIf = condition: content: { inherit condition content; };
  };
in
private
// {
  inherit (private) mkIf;
  inherit (lib.strings) concat;
  mkRenamed = 1;
}
