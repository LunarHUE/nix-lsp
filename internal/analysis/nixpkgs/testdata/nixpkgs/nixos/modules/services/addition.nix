{ lib, ... }:
{
  options.services.web.port = lib.mkOption { type = lib.types.submodule { }; };
  options.services.web.extra = lib.mkOption { type = lib.types.str; };
}
