lib: pkgs: actuallySplice:
{
  callPackage = pkgs.newScope { };
  newScope = extra: lib.callPackageWith (pkgs // extra);
}
