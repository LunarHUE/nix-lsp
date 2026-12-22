self: super: with self; {
  requests = callPackage ../development/python-modules/requests { };
  setuptools = null;
}
