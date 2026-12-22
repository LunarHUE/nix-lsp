{ lib }:
let
  inherit (builtins) length;
  viaLet = x: x;
in
rec {
  inherit length viaLet;
  concat = a: b: a + b;
  "or" = a: b: a || b;
  upper = {
    inner = 1;
  };
}
