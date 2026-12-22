{ lib }:
let
  licenses = import ./licenses.nix { inherit lib; };
  operators = { AND = 1; };
in
licenses // operators
