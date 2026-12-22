let
  makeExtensible' = rattrs: let self = rattrs self // { extend = f: f; }; in self;
  lib = makeExtensible' (
    self:
    let
      callLibs = file: import file { lib = self; };
    in
    {
      strings = callLibs ./strings.nix;
      modules = callLibs ./modules.nix;
      licenses = callLibs ./licenses;
      systems = callLibs ./systems;
      loop = 1;
      inherit (builtins) head;
      inherit (self.strings) concat "or" length viaLet;
      inherit (self.modules) mkIf mkRenamed missing;
      inherit (self.systems.parse) mkSystem;
      inherit (self) selfish;
    }
  );
in
lib
