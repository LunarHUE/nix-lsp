{ config, lib, ... }:
let
  hostOptions = {
    options = {
      root = lib.mkOption { };
    };
  };
in
{
  options = {
    services.web = {
      enable = lib.mkEnableOption "web";
      hosts = lib.mkOption {
        type = lib.types.attrsOf (lib.types.submodule {
          options.ssl.enable = lib.mkOption { };
          options.port = lib.mkOption { };
        });
      };
      port = lib.mkOption { };
    };
  };
  options.services.web.package = lib.mkPackageOption { } "web" { };
  config.services.web.enable = false;
}
