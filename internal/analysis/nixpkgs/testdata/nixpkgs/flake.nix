{
  outputs =
    { self }:
    let
      nixosSystem = "a decoy";
      lib = import ./lib;
    in
    {
      lib = lib.extend (
        final: prev: {
          nixosSystem = args: import ./nixos/lib/eval-config.nix args;
        }
      );
      decoy = { mkFlakeOnly = 1; };
    };
}
