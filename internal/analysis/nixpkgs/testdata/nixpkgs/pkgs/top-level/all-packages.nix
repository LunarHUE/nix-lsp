{ lib, config }:
let
  tool = "not a package";
in
pkgs:

with pkgs;

{
  inherit lib config;

  # commented = callPackage ../tools/tool { };
  tool = callPackage ../tools/tool { };
  single = lowPrio (callPackage ../tools/single.nix { inherit (pkgs) nested; });
  text = "decoy = callPackage ../tools/tool { };";
  wrapped = tool.override {
    nested = callPackage ../tools/tool { };
  };
  "quoted-name" = with pkgs; callPackage ../tools/tool { };
  member = (callPackage ../tools/tool { }).member;
  gone = callPackage ../tools/gone { };
  outside = callPackage ../../../outside { };
  inherit (callPackages ../tools/tool { }) first second;
  inherit ({ a = 1; }) third;
  themes = recurseIntoAttrs (callPackage ../sets/themes { });
  dotted.name = 1;
  imageTools = callPackage ../build-support/imagetools { };
}
