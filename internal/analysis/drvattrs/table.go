package drvattrs

// table.go holds what is known about each attribute. The names and defaults come
// from the nixpkgs source, and TestTableInNixpkgs looks each name up there. The
// tables hold only constants, so Go lays them out at build time and nothing runs
// at start-up.

var (
	// derivationAttrs: What every derivation takes, also one that does not run the build phases.
	derivationAttrs = []Attr{
		{Name: "name", Type: "string", Summary: "The full name of the package, used in the store path. Set `pname` and `version` instead when there is a version, and the name is made from them.", Example: `"hello-2.12"`},
		{Name: "pname", Type: "string", Summary: "The name of the package without its version.", Example: `"hello"`},
		{Name: "version", Type: "string", Summary: "The version of the package. Together with `pname` it makes up `name`.", Example: `"2.12"`},
		{Name: "nativeBuildInputs", Type: "list of packages", Summary: "Tools that run during the build, such as compilers, `pkg-config` and setup hooks. They are built for the machine that does the building and are on its `PATH`.", Default: "[ ]", Example: "[ pkg-config cmake ]"},
		{Name: "buildInputs", Type: "list of packages", Summary: "Libraries and programs for the machine the package will run on, such as libraries to link against. Tools that run during the build go in `nativeBuildInputs`.", Default: "[ ]", Example: "[ openssl zlib ]"},
		{Name: "propagatedBuildInputs", Type: "list of packages", Summary: "Like `buildInputs`, but every package that depends on this one gets them too.", Default: "[ ]"},
		{Name: "propagatedNativeBuildInputs", Type: "list of packages", Summary: "Like `nativeBuildInputs`, but every package that depends on this one gets them too.", Default: "[ ]"},
		{Name: "depsBuildBuild", Type: "list of packages", Summary: "Dependencies that run on the build machine and make code for the build machine. A common one is the compiler for helper programs in a cross build.", Default: "[ ]", Example: "[ buildPackages.stdenv.cc ]"},
		{Name: "depsBuildTarget", Type: "list of packages", Summary: "Dependencies that run on the build machine and make code for the target machine. Only compilers need this.", Default: "[ ]"},
		{Name: "depsHostHost", Type: "list of packages", Summary: "Dependencies that run on the host machine and make code for the host machine. Rarely needed.", Default: "[ ]"},
		{Name: "depsTargetTarget", Type: "list of packages", Summary: "Dependencies that run on the target machine, such as the runtime library of a compiler. Only compilers need this.", Default: "[ ]"},
		{Name: "depsBuildBuildPropagated", Type: "list of packages", Summary: "Like `depsBuildBuild`, but passed on to packages that depend on this one.", Default: "[ ]"},
		{Name: "depsBuildTargetPropagated", Type: "list of packages", Summary: "Like `depsBuildTarget`, but passed on to packages that depend on this one.", Default: "[ ]"},
		{Name: "depsHostHostPropagated", Type: "list of packages", Summary: "Like `depsHostHost`, but passed on to packages that depend on this one.", Default: "[ ]"},
		{Name: "depsTargetTargetPropagated", Type: "list of packages", Summary: "Like `depsTargetTarget`, but passed on to packages that depend on this one.", Default: "[ ]"},
		{Name: "strictDeps", Type: "boolean", Summary: "Keeps the dependency lists apart, so that only `nativeBuildInputs` are on the `PATH` during the build. A package that works with this on is much more likely to cross compile."},
		{Name: "outputs", Type: "list of strings", Summary: "The outputs the build makes, each with its own store path. The first one is the default.", Default: `[ "out" ]`, Example: `[ "out" "dev" "man" ]`},
		{Name: "env", Type: "attribute set", Summary: "Environment variables for the build. The values must be strings, numbers, booleans or derivations.", Default: "{ }", Example: `{ NIX_CFLAGS_COMPILE = "-O3"; }`},
		{Name: "meta", Type: "attribute set", Summary: "Information about the package, such as its license and description. Changing it does not cause a rebuild.", Default: "{ }"},
		{Name: "passthru", Type: "attribute set", Summary: "Extra attributes to put on the resulting package. The build does not see them, so changing them does not cause a rebuild.", Default: "{ }"},
		{Name: "pos", Type: "source position", Summary: "The place in the source that the package's `meta.position` points to. It is found by itself in most cases.", Example: `builtins.unsafeGetAttrPos "pname" args`},
		{Name: "__structuredAttrs", Type: "boolean", Summary: "Passes the attributes to the builder as JSON and shell arrays instead of as environment variables. Variables to export then belong in `env`."},
		{Name: "hardeningDisable", Type: "list of strings", Summary: "Hardening flags to turn off in the compiler wrapper. `\"all\"` turns off every one.", Default: "[ ]", Example: `[ "format" ]`},
		{Name: "hardeningEnable", Type: "list of strings", Summary: "Hardening flags to turn on that are off by default.", Default: "[ ]"},
		{Name: "outputHash", Type: "string", Summary: "The expected hash of the output. It makes this a fixed-output derivation, which may use the network."},
		{Name: "outputHashAlgo", Type: "string or null", Summary: "The hash algorithm of `outputHash`. It can be left out when that is an SRI hash.", Example: `"sha256"`},
		{Name: "outputHashMode", Type: "string", Summary: "What `outputHash` covers. `\"flat\"` is the content of a single file, `\"recursive\"` is a whole file tree.", Default: `"flat"`, Example: `"recursive"`},
		{Name: "allowedReferences", Type: "list of packages or output names", Summary: "The only store paths the outputs may refer to directly. The build fails on any other.", Example: `[ "out" ]`},
		{Name: "allowedRequisites", Type: "list of packages or output names", Summary: "The only store paths allowed in the closure of the outputs."},
		{Name: "disallowedReferences", Type: "list of packages or output names", Summary: "Store paths the outputs may not refer to directly.", Example: "[ stdenv.cc ]"},
		{Name: "disallowedRequisites", Type: "list of packages or output names", Summary: "Store paths that may not be in the closure of the outputs."},
		{Name: "outputChecks", Type: "attribute set", Summary: "Reference and size limits for each output, by output name. It needs `__structuredAttrs`.", Example: "{ out.maxSize = 1048576; }"},
		{Name: "exportReferencesGraph", Type: "list or attribute set", Summary: "Gives the build files that list the closure of some store paths."},
		{Name: "impureEnvVars", Type: "list of strings", Summary: "Environment variables that a fixed-output derivation takes from the calling environment.", Example: "lib.fetchers.proxyImpureEnvVars"},
		{Name: "passAsFile", Type: "list of strings", Summary: "Attributes to pass as files. The variable `<name>Path` then holds the path of the file. It has no effect with `__structuredAttrs`.", Example: `[ "text" ]`},
		{Name: "preferLocalBuild", Type: "boolean", Summary: "Prefers to build on this machine over sending the build to a remote builder. It suits builds that take less time than copying their inputs.", Default: "false"},
		{Name: "allowSubstitutes", Type: "boolean", Summary: "Whether Nix may download the result from a binary cache. When false it is always built.", Default: "true"},
		{Name: "requiredSystemFeatures", Type: "list of strings", Summary: "Features the building machine must have.", Example: `[ "big-parallel" "kvm" ]`},
		{Name: "sandboxProfile", Type: "string", Summary: "Extra rules for the build sandbox on macOS."},
		{Name: "propagatedSandboxProfile", Type: "string", Summary: "Like `sandboxProfile`, but also applied to packages that depend on this one."},
		{Name: "__darwinAllowLocalNetworking", Type: "boolean", Summary: "Lets the build use the local network on macOS, which some test suites need.", Default: "false"},
		{Name: "__impureHostDeps", Type: "list of strings", Summary: "Paths outside the store that the build may read in the macOS sandbox."},
		{Name: "__contentAddressed", Type: "boolean", Summary: "Makes the store path depend on the content of the output instead of on the inputs. It needs an experimental Nix feature.", Default: "false"},
		{Name: "setupHook", Type: "path", Summary: "A shell script to install as this package's setup hook. It is sourced in the build of each package that depends on this one."},
	}

	// phaseAttrs: What the standard build phases read.
	phaseAttrs = []Attr{
		{Name: "src", Type: "path or package", Summary: "The source to build. The unpack phase unpacks it, or copies it when it is a directory.", Example: "fetchFromGitHub { ... }"},
		{Name: "srcs", Type: "list of paths or packages", Summary: "Several sources to unpack. Set `sourceRoot` too, to say which directory to build in."},
		{Name: "sourceRoot", Type: "string", Summary: "The directory to build in after unpacking. By default it is the single directory that the source unpacks to.", Example: `"${src.name}/subdir"`},
		{Name: "setSourceRoot", Type: "shell code", Summary: "Sets the variable `sourceRoot` after unpacking, for when the directory name is not known beforehand.", Example: `"sourceRoot=$(echo */subdir)"`},
		{Name: "unpackCmd", Type: "shell code", Summary: "Unpacks a source file whose type is not known. The path of the file is in `$curSrc`."},
		{Name: "patches", Type: "list of paths", Summary: "Patches to apply to the source in the patch phase. They may be compressed.", Default: "[ ]", Example: "[ ./fix-build.patch ]"},
		{Name: "patchFlags", Type: "list of strings", Summary: "Arguments for the `patch` command.", Default: `[ "-p1" ]`, Example: `[ "-p0" ]`},
		{Name: "configureFlags", Type: "list of strings", Summary: "Arguments for the configure script.", Default: "[ ]", Example: `[ "--disable-static" ]`},
		{Name: "configureScript", Type: "string", Summary: "The configure script or command to run.", Default: "./configure"},
		{Name: "configurePlatforms", Type: "list of strings", Summary: "Which of `--build`, `--host` and `--target` to pass to the configure script. When it is not set, a cross build passes the first two.", Example: `[ "build" "host" "target" ]`},
		{Name: "cmakeFlags", Type: "list of strings", Summary: "Arguments for `cmake`, read by the setup hook of `cmake`.", Default: "[ ]", Example: `[ (lib.cmakeBool "BUILD_TESTING" false) ]`},
		{Name: "cmakeDir", Type: "string", Summary: "The directory with `CMakeLists.txt`, relative to the build directory.", Default: `".."`},
		{Name: "cmakeBuildType", Type: "string", Summary: "The CMake build type.", Default: `"Release"`, Example: `"RelWithDebInfo"`},
		{Name: "mesonFlags", Type: "list of strings", Summary: "Arguments for `meson setup`, read by the setup hook of `meson`.", Default: "[ ]", Example: `[ (lib.mesonBool "tests" false) ]`},
		{Name: "mesonBuildType", Type: "string", Summary: "The Meson build type.", Default: `"plain"`},
		{Name: "qmakeFlags", Type: "list of strings", Summary: "Arguments for `qmake`, read by its setup hook.", Default: "[ ]"},
		{Name: "ninjaFlags", Type: "list of strings", Summary: "Arguments for `ninja`, read by its setup hook.", Default: "[ ]"},
		{Name: "prefix", Type: "string", Summary: "The directory to install under. The configure script gets it as `--prefix`.", Default: `"$out"`},
		{Name: "prefixKey", Type: "string", Summary: "The option that passes `prefix` to the configure script.", Default: `"--prefix="`, Example: `"PREFIX="`},
		{Name: "makefile", Type: "string", Summary: "The name of the makefile, when it is not a standard one."},
		{Name: "makeFlags", Type: "list of strings", Summary: "Arguments for `make` in the build, check and install phases.", Default: "[ ]", Example: `[ "PREFIX=$(out)" ]`},
		{Name: "buildFlags", Type: "list of strings", Summary: "Extra arguments for `make` in the build phase only. Targets to build go here.", Default: "[ ]"},
		{Name: "checkFlags", Type: "list of strings", Summary: "Extra arguments for the tests in the check phase.", Default: "[ ]"},
		{Name: "checkTarget", Type: "string", Summary: "The `make` target that runs the tests. By default it is `check` or else `test`, whichever exists."},
		{Name: "installFlags", Type: "list of strings", Summary: "Extra arguments for `make` in the install phase only.", Default: "[ ]"},
		{Name: "installTargets", Type: "string or list of strings", Summary: "The `make` targets that install the package.", Default: `"install"`},
		{Name: "installCheckTarget", Type: "string", Summary: "The `make` target that tests the installed package.", Default: `"installcheck"`},
		{Name: "installCheckFlags", Type: "list of strings", Summary: "Extra arguments for `make` in the installCheck phase only.", Default: "[ ]"},
		{Name: "doCheck", Type: "boolean", Summary: "Whether to run the check phase, which tests the build before it is installed. Cross builds that cannot run the result skip it.", Default: "false"},
		{Name: "doInstallCheck", Type: "boolean", Summary: "Whether to run the installCheck phase, which tests the installed package. Cross builds that cannot run the result skip it.", Default: "false"},
		{Name: "checkInputs", Type: "list of packages", Summary: "Libraries that only the tests need. They are added to `buildInputs` when `doCheck` is on.", Default: "[ ]"},
		{Name: "nativeCheckInputs", Type: "list of packages", Summary: "Tools that only the tests need. They are added to `nativeBuildInputs` when `doCheck` is on.", Default: "[ ]"},
		{Name: "installCheckInputs", Type: "list of packages", Summary: "Libraries that only the installCheck phase needs. They are added to `buildInputs` when `doInstallCheck` is on.", Default: "[ ]"},
		{Name: "nativeInstallCheckInputs", Type: "list of packages", Summary: "Tools that only the installCheck phase needs. They are added to `nativeBuildInputs` when `doInstallCheck` is on.", Default: "[ ]", Example: "[ versionCheckHook ]"},
		{Name: "enableParallelBuilding", Type: "boolean", Summary: "Lets `make` and similar tools use several cores.", Default: "false", Example: "true"},
		{Name: "enableParallelChecking", Type: "boolean", Summary: "Lets the check phase use several cores. By default it follows `enableParallelBuilding`."},
		{Name: "enableParallelInstalling", Type: "boolean", Summary: "Lets the install phase use several cores. By default it follows `enableParallelBuilding`."},
		{Name: "separateDebugInfo", Type: "boolean", Summary: "Builds with debug information and puts it in a separate output named `debug`. It works on Linux only.", Default: "false"},
		{Name: "unpackPhase", Type: "shell code", Summary: "Replaces the phase that unpacks the sources."},
		{Name: "patchPhase", Type: "shell code", Summary: "Replaces the phase that applies `patches`."},
		{Name: "configurePhase", Type: "shell code", Summary: "Replaces the phase that prepares the build, which runs `./configure` if there is one.", Example: "''\n  runHook preConfigure\n  ./configure --prefix=$out\n  runHook postConfigure\n''"},
		{Name: "buildPhase", Type: "shell code", Summary: "Replaces the phase that builds the package, which runs `make`. Call `runHook preBuild` and `runHook postBuild` in your own version."},
		{Name: "checkPhase", Type: "shell code", Summary: "Replaces the phase that tests the build. It only runs when `doCheck` is on."},
		{Name: "installPhase", Type: "shell code", Summary: "Replaces the phase that installs the package into `$out`, which runs `make install`. Call `runHook preInstall` and `runHook postInstall` in your own version."},
		{Name: "fixupPhase", Type: "shell code", Summary: "Replaces the phase that cleans up the installed files. It strips binaries, shrinks library search paths and rewrites `#!` lines."},
		{Name: "installCheckPhase", Type: "shell code", Summary: "Replaces the phase that tests the installed package. It only runs when `doInstallCheck` is on."},
		{Name: "distPhase", Type: "shell code", Summary: "Replaces the phase that makes a source release. It only runs when `doDist` is on."},
		{Name: "preUnpack", Type: "shell code", Summary: "Runs at the start of the unpack phase."},
		{Name: "postUnpack", Type: "shell code", Summary: "Runs at the end of the unpack phase."},
		{Name: "prePatch", Type: "shell code", Summary: "Runs at the start of the patch phase."},
		{Name: "postPatch", Type: "shell code", Summary: "Runs at the end of the patch phase. It is the usual place for `substituteInPlace` and other small edits to the source."},
		{Name: "preConfigure", Type: "shell code", Summary: "Runs at the start of the configure phase."},
		{Name: "postConfigure", Type: "shell code", Summary: "Runs at the end of the configure phase."},
		{Name: "preBuild", Type: "shell code", Summary: "Runs at the start of the build phase."},
		{Name: "postBuild", Type: "shell code", Summary: "Runs at the end of the build phase."},
		{Name: "preCheck", Type: "shell code", Summary: "Runs at the start of the check phase."},
		{Name: "postCheck", Type: "shell code", Summary: "Runs at the end of the check phase."},
		{Name: "preInstall", Type: "shell code", Summary: "Runs at the start of the install phase."},
		{Name: "postInstall", Type: "shell code", Summary: "Runs at the end of the install phase. It is the usual place to install completions and man pages or to wrap programs."},
		{Name: "preFixup", Type: "shell code", Summary: "Runs at the start of the fixup phase."},
		{Name: "postFixup", Type: "shell code", Summary: "Runs at the end of the fixup phase, after binaries are stripped and patched."},
		{Name: "preInstallCheck", Type: "shell code", Summary: "Runs at the start of the installCheck phase."},
		{Name: "postInstallCheck", Type: "shell code", Summary: "Runs at the end of the installCheck phase."},
		{Name: "preDist", Type: "shell code", Summary: "Runs at the start of the dist phase."},
		{Name: "postDist", Type: "shell code", Summary: "Runs at the end of the dist phase."},
		{Name: "phases", Type: "list of strings", Summary: "The phases to run, in order. Setting it is discouraged, because it is easy to lose the fixup phase. Use the `dont...` attributes to skip a phase."},
		{Name: "prePhases", Type: "list of strings", Summary: "Extra phases to run before all others."},
		{Name: "preConfigurePhases", Type: "list of strings", Summary: "Extra phases to run just before the configure phase."},
		{Name: "preBuildPhases", Type: "list of strings", Summary: "Extra phases to run just before the build phase."},
		{Name: "preInstallPhases", Type: "list of strings", Summary: "Extra phases to run just before the install phase."},
		{Name: "preFixupPhases", Type: "list of strings", Summary: "Extra phases to run just before the fixup phase."},
		{Name: "preDistPhases", Type: "list of strings", Summary: "Extra phases to run just before the dist phase."},
		{Name: "postPhases", Type: "list of strings", Summary: "Extra phases to run after all others."},
		{Name: "dontUnpack", Type: "boolean", Summary: "Skips the unpack phase. Use it when there is no `src`.", Default: "false"},
		{Name: "dontPatch", Type: "boolean", Summary: "Skips the patch phase.", Default: "false"},
		{Name: "dontConfigure", Type: "boolean", Summary: "Skips the configure phase.", Default: "false"},
		{Name: "dontBuild", Type: "boolean", Summary: "Skips the build phase.", Default: "false"},
		{Name: "dontInstall", Type: "boolean", Summary: "Skips the install phase.", Default: "false"},
		{Name: "dontFixup", Type: "boolean", Summary: "Skips the fixup phase, so nothing is stripped or patched.", Default: "false"},
		{Name: "doDist", Type: "boolean", Summary: "Whether to run the dist phase, which makes a source release.", Default: "false"},
		{Name: "distTarget", Type: "string", Summary: "The `make` target that makes the source release.", Default: `"dist"`},
		{Name: "distFlags", Type: "list of strings", Summary: "Extra arguments for `make` in the dist phase.", Default: "[ ]"},
		{Name: "tarballs", Type: "list of strings", Summary: "The files the dist phase copies to `$out/tarballs`. Wildcards are allowed.", Default: `[ "*.tar.gz" ]`},
		{Name: "dontCopyDist", Type: "boolean", Summary: "Keeps the dist phase from copying files to `$out/tarballs`.", Default: "false"},
		{Name: "dontStrip", Type: "boolean", Summary: "Keeps debug symbols in the installed binaries and libraries.", Default: "false"},
		{Name: "dontStripHost", Type: "boolean", Summary: "Like `dontStrip`, but only for files of the host platform.", Default: "false"},
		{Name: "dontStripTarget", Type: "boolean", Summary: "Like `dontStrip`, but only for files of the target platform.", Default: "false"},
		{Name: "stripAllList", Type: "list of strings", Summary: "Directories whose files lose all symbols, not only those for debugging.", Default: "[ ]", Example: `[ "bin" ]`},
		{Name: "stripDebugList", Type: "list of strings", Summary: "Directories whose files lose their debug symbols.", Default: `[ "lib" "lib32" "lib64" "libexec" "bin" "sbin" ]`},
		{Name: "stripAllFlags", Type: "list of strings", Summary: "Arguments for `strip` on the files under `stripAllList`.", Default: `[ "-s" "-p" ]`},
		{Name: "stripDebugFlags", Type: "list of strings", Summary: "Arguments for `strip` on the files under `stripDebugList`.", Default: `[ "-S" "-p" ]`},
		{Name: "stripExclude", Type: "list of strings", Summary: "Names or path patterns of files not to strip.", Default: "[ ]", Example: `[ "*.rlib" ]`},
		{Name: "dontPatchELF", Type: "boolean", Summary: "Leaves the library search path of installed binaries as it is. By default unused entries are removed.", Default: "false"},
		{Name: "dontPatchShebangs", Type: "boolean", Summary: "Leaves the `#!` lines of installed scripts as they are. By default they are changed to store paths.", Default: "false"},
		{Name: "dontAutoPatchelf", Type: "boolean", Summary: "Keeps `autoPatchelfHook` from running by itself, so that you can call `autoPatchelf` when you want.", Default: "false"},
		{Name: "autoPatchelfIgnoreMissingDeps", Type: "boolean or list of strings", Summary: "Libraries that `autoPatchelfHook` may fail to find. `true` allows any.", Default: "false", Example: `[ "libcuda.so.1" ]`},
		{Name: "runtimeDependencies", Type: "list of packages", Summary: "Libraries that `autoPatchelfHook` adds to the search path of every program, for those loaded while it runs.", Default: "[ ]"},
		{Name: "appendRunpaths", Type: "list of strings", Summary: "Directories that `autoPatchelfHook` adds to the end of the search path of every program.", Default: "[ ]"},
		{Name: "dontWrapGApps", Type: "boolean", Summary: "Keeps `wrapGAppsHook3` and its relatives from wrapping programs. Use it to add `gappsWrapperArgs` to a wrapper of your own.", Default: "false"},
		{Name: "dontWrapQtApps", Type: "boolean", Summary: "Keeps `wrapQtAppsHook` from wrapping programs.", Default: "false"},
		{Name: "qtWrapperArgs", Type: "list of strings", Summary: "Arguments for the wrappers that `wrapQtAppsHook` makes.", Default: "[ ]"},
		{Name: "makeWrapperArgs", Type: "list of strings", Summary: "Arguments for `makeWrapper`, read by hooks and builders that wrap programs.", Default: "[ ]"},
		{Name: "dontUseCmakeConfigure", Type: "boolean", Summary: "Keeps `cmake` in the inputs from replacing the configure phase.", Default: "false"},
		{Name: "dontUseMesonConfigure", Type: "boolean", Summary: "Keeps `meson` in the inputs from replacing the configure phase.", Default: "false"},
		{Name: "dontUseNinjaBuild", Type: "boolean", Summary: "Keeps `ninja` in the inputs from replacing the build phase.", Default: "false"},
		{Name: "dontAddPrefix", Type: "boolean", Summary: "Leaves out the `--prefix` argument of the configure script.", Default: "false"},
		{Name: "dontAddDisableDepTrack", Type: "boolean", Summary: "Leaves out `--disable-dependency-tracking`, which speeds up Automake builds.", Default: "false"},
		{Name: "dontAddStaticConfigureFlags", Type: "boolean", Summary: "Leaves out the configure flags that a static build adds.", Default: "false"},
		{Name: "dontDisableStatic", Type: "boolean", Summary: "Leaves out `--disable-static`, so that static libraries are built too.", Default: "false"},
		{Name: "dontFixLibtool", Type: "boolean", Summary: "Leaves `ltmain.sh` as it is. By default it is changed to not look in system directories.", Default: "false"},
		{Name: "dontUpdateAutotoolsGnuConfigScripts", Type: "boolean", Summary: "Keeps the `config.sub` and `config.guess` that came with the source.", Default: "false"},
		{Name: "dontPruneLibtoolFiles", Type: "boolean", Summary: "Keeps the dependency list in installed `.la` files.", Default: "false"},
		{Name: "dontMakeSourcesWritable", Type: "boolean", Summary: "Leaves the unpacked sources read-only when they were.", Default: "false"},
		{Name: "dontGzipMan", Type: "boolean", Summary: "Leaves installed man pages uncompressed.", Default: "false"},
		{Name: "dontMoveSbin", Type: "boolean", Summary: "Keeps files in `$out/sbin`. By default they move to `$out/bin`.", Default: "false"},
		{Name: "dontRewriteSymlinks", Type: "boolean", Summary: "Leaves absolute symlinks into the output as they are. By default they become relative.", Default: "false"},
		{Name: "dontCheckForBrokenSymlinks", Type: "boolean", Summary: "Allows installed symlinks that point nowhere.", Default: "false"},
		{Name: "forceShare", Type: "list of strings", Summary: "Directories to move from `$out` to `$out/share`.", Default: `[ "man" "doc" "info" ]`},
		{Name: "desktopItems", Type: "list of packages", Summary: "Desktop entries that `copyDesktopItems` installs.", Example: "[ (makeDesktopItem { ... }) ]"},
		{Name: "versionCheckProgram", Type: "string", Summary: "The program that `versionCheckHook` runs. By default it is the main program of the package.", Example: `"${placeholder "out"}/bin/foo"`},
		{Name: "versionCheckProgramArg", Type: "string", Summary: "The argument that makes the program print its version, for `versionCheckHook`.", Example: `"--version"`},
		{Name: "versionCheckKeepEnvironment", Type: "list of strings", Summary: "Environment variables that `versionCheckHook` keeps when it runs the program. It clears all others.", Example: `[ "HOME" ]`},
		{Name: "buildCommand", Type: "string", Summary: "A script that replaces all the build phases."},
		{Name: "buildCommandPath", Type: "path", Summary: "A file with the script that replaces all the build phases.", Example: "./build.sh"},
		{Name: "builder", Type: "path", Summary: "A Bash script that runs the whole build in place of the standard phases. It starts with the stdenv loaded.", Example: "./builder.sh"},
		{Name: "cargoDeps", Type: "package", Summary: "The vendored Rust dependencies, read by `rustPlatform.cargoSetupHook`.", Example: "rustPlatform.fetchCargoVendor { ... }"},
		{Name: "npmDeps", Type: "package", Summary: "The npm dependencies, read by `npmHooks.npmConfigHook`.", Example: "fetchNpmDeps { ... }"},
		{Name: "pnpmDeps", Type: "package", Summary: "The pnpm dependencies, read by `pnpmConfigHook`.", Example: "fetchPnpmDeps { ... }"},
		{Name: "yarnOfflineCache", Type: "package", Summary: "The Yarn dependencies, read by `yarnConfigHook`.", Example: "fetchYarnDeps { ... }"},
		{Name: "offlineCache", Type: "package", Summary: "The Yarn dependencies, which `yarnConfigHook` reads when `yarnOfflineCache` is not set.", Example: "fetchYarnDeps { ... }"},
		{Name: "mitmCache", Type: "package", Summary: "The Gradle dependencies, read by the setup hook of `gradle`.", Example: "gradle.fetchDeps { ... }"},
		{Name: "pythonPath", Type: "list of packages", Summary: "Python packages that `wrapPythonPrograms` makes available to the installed programs.", Example: "[ python3Packages.requests ]"},
		{Name: "disabledTests", Type: "list of strings", Summary: "Tests for `pytestCheckHook` to skip, by part of their name.", Example: `[ "test_download" ]`},
		{Name: "preAutoreconf", Type: "string", Summary: "Shell code to run before `autoreconfHook` makes the configure script."},
		{Name: "postAutoreconf", Type: "string", Summary: "Shell code to run after `autoreconfHook` has made the configure script."},
	}

	// metaAttrs: What `meta` takes.
	metaAttrs = []Attr{
		{Name: "description", Type: "string", Summary: "One short sentence about the package. Start with a capital, leave out the package name and do not end with a period.", Example: `"Library for decoding PNG images"`},
		{Name: "longDescription", Type: "string", Summary: "A longer description, in Markdown."},
		{Name: "homepage", Type: "string or list of strings", Summary: "The address of the project's home page.", Example: `"https://example.org"`},
		{Name: "downloadPage", Type: "string", Summary: "The page that links to the current release."},
		{Name: "donationPage", Type: "string", Summary: "The page for donating to the project."},
		{Name: "changelog", Type: "string or list of strings", Summary: "The address of the changelog, ideally of this very version.", Example: `"https://github.com/o/r/releases/tag/v${version}"`},
		{Name: "license", Type: "license or list of licenses", Summary: "The license or licenses of the package, from `lib.licenses`. An unfree one blocks the build unless the user allows it.", Example: "lib.licenses.mit"},
		{Name: "sourceProvenance", Type: "list of source types", Summary: "What the package is built from, for one that is not all built from source.", Example: "with lib.sourceTypes; [ binaryNativeCode ]"},
		{Name: "maintainers", Type: "list of maintainers", Summary: "The people who look after the package, from `lib.maintainers`.", Default: "[ ]", Example: "with lib.maintainers; [ alice ]"},
		{Name: "teams", Type: "list of teams", Summary: "The teams that look after the package, from `lib.teams`.", Default: "[ ]"},
		{Name: "mainProgram", Type: "string", Summary: "The name of the program that `nix run` and `lib.getExe` start. Set it when it differs from the package name.", Example: `"rg"`},
		{Name: "mainDarwinApp", Type: "string", Summary: "The name of the main macOS application, ending in `.app`.", Example: `"VSCodium.app"`},
		{Name: "platforms", Type: "list of platforms", Summary: "The systems the package works on. It does not evaluate on others unless the user allows it.", Example: "lib.platforms.linux"},
		{Name: "badPlatforms", Type: "list of platforms", Summary: "Systems the package does not work on, taken away from `platforms`.", Example: "lib.platforms.darwin"},
		{Name: "hydraPlatforms", Type: "list of platforms", Summary: "The systems that the build farm builds the package for. By default these are the `platforms`.", Example: "[ ]"},
		{Name: "broken", Type: "boolean", Summary: "Marks the package as broken, so that it does not evaluate unless the user allows it. It can depend on the platform.", Default: "false", Example: "stdenv.hostPlatform.isDarwin"},
		{Name: "insecure", Type: "boolean", Summary: "Marks the package as insecure. It is set for you when `knownVulnerabilities` is not empty.", Default: "false"},
		{Name: "knownVulnerabilities", Type: "list of strings", Summary: "Known security problems. When there are any, the package does not evaluate unless the user allows it.", Default: "[ ]", Example: `[ "CVE-2024-3094" ]`},
		{Name: "problems", Type: "attribute set", Summary: "Problems to tell users about, by name, each with a `message`."},
		{Name: "priority", Type: "integer", Summary: "Decides which package wins when two install the same file. A lower number wins.", Default: "5", Example: "10"},
		{Name: "outputsToInstall", Type: "list of strings", Summary: "The outputs that installing the package gives.", Example: `[ "bin" "man" ]`},
		{Name: "branch", Type: "string", Summary: "The release branch this package follows, when it does not move to newer ones.", Example: `"3.0"`},
		{Name: "pkgConfigModules", Type: "list of strings", Summary: "The `pkg-config` modules the package provides.", Example: `[ "libpng16" ]`},
		{Name: "cmakeConfigModules", Type: "list of strings", Summary: "The CMake packages this one provides."},
		{Name: "timeout", Type: "integer", Summary: "How many seconds the build may take on the build farm."},
		{Name: "maxSilent", Type: "integer", Summary: "How many seconds the build may go without output on the build farm."},
		{Name: "schedulingPriority", Type: "integer", Summary: "How early the build farm builds the package. A higher number goes first."},
		{Name: "identifiers", Type: "attribute set", Summary: "Identifiers of the package in outside databases, such as its CPE."},
	}

	// passthruAttrs: Attributes of `passthru` with a meaning in nixpkgs.
	passthruAttrs = []Attr{
		{Name: "tests", Type: "attribute set of packages", Summary: "Tests of the package, to build apart from it.", Example: "{ version = testers.testVersion { package = hello; }; }"},
		{Name: "updateScript", Type: "command", Summary: "The program that updates the package to a new version.", Example: "nix-update-script { }"},
	}

	// envAttrs: Variables in `env` that the compiler wrappers read.
	envAttrs = []Attr{
		{Name: "NIX_CFLAGS_COMPILE", Type: "string", Summary: "Extra arguments for the C and C++ compiler.", Example: `"-Wno-error"`},
		{Name: "NIX_LDFLAGS", Type: "string", Summary: "Extra arguments for the linker, passed to `ld` itself.", Example: `"-lm"`},
		{Name: "NIX_CFLAGS_LINK", Type: "string", Summary: "Extra arguments for the C and C++ compiler when it links."},
	}

	goEnvAttrs = []Attr{
		{Name: "CGO_ENABLED", Type: "0 or 1", Summary: "Whether Go code may call C code. With `0` the program is linked statically.", Default: "1", Example: "0"},
		{Name: "GOWORK", Type: "string", Summary: "The Go workspace file, or `\"off\"` to use none.", Example: `"off"`},
	}

	goAttrs = []Attr{
		{Name: "vendorHash", Type: "string or null", Summary: "The hash of the Go dependencies. Use `null` when the source has a `vendor` directory or there are no dependencies, and `lib.fakeHash` to find the hash.", Example: "lib.fakeHash", Required: true},
		{Name: "proxyVendor", Type: "boolean", Summary: "Downloads the dependencies from the module proxy instead of vendoring them. It helps when the hash differs between platforms or C files are missing.", Default: "false"},
		{Name: "modRoot", Type: "string", Summary: "The directory that holds `go.mod`, relative to the source.", Default: `"./"`},
		{Name: "subPackages", Type: "list of strings", Summary: "The only packages to build. By default every package in the module is built.", Example: `[ "cmd/server" ]`},
		{Name: "excludedPackages", Type: "list of strings", Summary: "Packages not to build or test.", Example: `[ "tools" ]`},
		{Name: "ldflags", Type: "list of strings", Summary: "Arguments for the Go linker.", Default: "[ ]", Example: `[ "-s" "-w" "-X main.version=${version}" ]`},
		{Name: "tags", Type: "list of strings", Summary: "Go build tags.", Default: "[ ]", Example: `[ "sqlite" ]`},
		{Name: "deleteVendor", Type: "boolean", Summary: "Deletes the `vendor` directory of the source first, for one that is out of date.", Default: "false"},
		{Name: "goSum", Type: "path or null", Summary: "The `go.sum` file. With it, a changed file makes Nix fetch the dependencies again.", Default: "null", Example: "./go.sum"},
		{Name: "allowGoReference", Type: "boolean", Summary: "Allows the result to refer to the Go compiler.", Default: "false"},
		{Name: "buildTestBinaries", Type: "boolean", Summary: "Builds the test programs instead of the normal ones.", Default: "false"},
		{Name: "modPostBuild", Type: "shell code", Summary: "Runs after the dependencies are vendored. It can change `vendorHash`."},
		{Name: "overrideModAttrs", Type: "function or attribute set", Summary: "Changes the derivation that fetches the dependencies.", Example: `old: { preBuild = ""; }`},
		{Name: "doCheck", Type: "boolean", Summary: "Whether to run the Go tests.", Default: "true"},
		{Name: "checkFlags", Type: "list of strings", Summary: "Arguments for `go test`.", Default: "[ ]", Example: `[ "-skip=^TestNetwork$" ]`},
		{Name: "enableParallelBuilding", Type: "boolean", Summary: "Whether to build and test with several cores.", Default: "true"},
		{Name: "GOFLAGS", Type: "list of strings", Summary: "Arguments for every `go` command.", Default: "[ ]"},
	}

	rustAttrs = []Attr{
		{Name: "cargoHash", Type: "string", Summary: "The hash of the Rust dependencies. One of `cargoHash`, `cargoLock`, `cargoDeps` or `cargoVendorDir` is needed.", Example: "lib.fakeHash"},
		{Name: "cargoLock", Type: "attribute set", Summary: "Reads the dependencies from a `Cargo.lock` file, so that no `cargoHash` is needed.", Example: "{ lockFile = ./Cargo.lock; }"},
		{Name: "cargoDeps", Type: "package", Summary: "The vendored dependencies, when you fetch them yourself.", Example: "rustPlatform.importCargoLock { lockFile = ./Cargo.lock; }"},
		{Name: "cargoVendorDir", Type: "string", Summary: "The directory in the source with vendored dependencies.", Example: `"vendor"`},
		{Name: "cargoPatches", Type: "list of paths", Summary: "Patches to apply before the dependencies are fetched, for ones that change `Cargo.lock`.", Default: "[ ]"},
		{Name: "cargoRoot", Type: "string", Summary: "The directory that holds `Cargo.lock`, relative to the source."},
		{Name: "buildAndTestSubdir", Type: "string", Summary: "The directory to build and test in, relative to the source.", Example: `"crates/cli"`},
		{Name: "cargoBuildFlags", Type: "list of strings", Summary: "Arguments for `cargo build`.", Default: "[ ]", Example: `[ "--package=cli" ]`},
		{Name: "cargoTestFlags", Type: "list of strings", Summary: "Arguments for `cargo test`.", Default: "[ ]", Example: `[ "--lib" ]`},
		{Name: "checkFlags", Type: "list of strings", Summary: "Arguments for the test programs, after the `--` of `cargo test`.", Default: "[ ]", Example: `[ "--skip=network" ]`},
		{Name: "buildFeatures", Type: "list of strings", Summary: "Cargo features to turn on.", Default: "[ ]", Example: `[ "cli" ]`},
		{Name: "buildNoDefaultFeatures", Type: "boolean", Summary: "Turns off the default Cargo features.", Default: "false"},
		{Name: "checkFeatures", Type: "list of strings", Summary: "Cargo features to turn on for the tests. By default these are `buildFeatures`."},
		{Name: "checkNoDefaultFeatures", Type: "boolean", Summary: "Turns off the default Cargo features for the tests. By default it follows `buildNoDefaultFeatures`."},
		{Name: "buildType", Type: "string", Summary: "The Cargo profile to build with.", Default: `"release"`, Example: `"debug"`},
		{Name: "checkType", Type: "string", Summary: "The Cargo profile to test with. By default it is `buildType`."},
		{Name: "useNextest", Type: "boolean", Summary: "Runs the tests with `cargo nextest`.", Default: "false"},
		{Name: "dontUseCargoParallelTests", Type: "boolean", Summary: "Runs the tests one at a time.", Default: "false"},
		{Name: "dontCargoBuild", Type: "boolean", Summary: "Keeps the Cargo build from being the build phase.", Default: "false"},
		{Name: "dontCargoCheck", Type: "boolean", Summary: "Keeps the Cargo tests from being the check phase.", Default: "false"},
		{Name: "dontCargoInstall", Type: "boolean", Summary: "Keeps the Cargo install from being the install phase.", Default: "false"},
		{Name: "auditable", Type: "boolean", Summary: "Stores the list of dependencies in the program, so that tools can check it for known problems."},
		{Name: "depsExtraArgs", Type: "attribute set", Summary: "Extra arguments for the derivation that fetches the dependencies.", Default: "{ }"},
		{Name: "cargoDepsName", Type: "string", Summary: "The name of the derivation that fetches the dependencies."},
		{Name: "RUSTFLAGS", Type: "string", Summary: "Arguments for every call of the Rust compiler."},
		{Name: "doCheck", Type: "boolean", Summary: "Whether to run the tests with Cargo.", Default: "true"},
	}

	cargoLockAttrs = []Attr{
		{Name: "lockFile", Type: "path", Summary: "The `Cargo.lock` file. It must be the same as the one in the source.", Example: "./Cargo.lock"},
		{Name: "lockFileContents", Type: "string", Summary: "The text of `Cargo.lock`, instead of `lockFile`."},
		{Name: "outputHashes", Type: "attribute set", Summary: "Hashes of dependencies that come from Git, by name and version.", Default: "{ }", Example: `{ "foo-0.1.0" = lib.fakeHash; }`},
		{Name: "extraRegistries", Type: "attribute set", Summary: "Download addresses of other registries, by index address.", Default: "{ }"},
		{Name: "allowBuiltinFetchGit", Type: "boolean", Summary: "Fetches Git dependencies without a hash while evaluating. nixpkgs itself does not allow it.", Default: "false"},
	}

	npmAttrs = []Attr{
		{Name: "npmDepsHash", Type: "string", Summary: "The hash of the npm dependencies. It is needed unless `npmDeps` is set.", Example: "lib.fakeHash"},
		{Name: "npmDeps", Type: "package", Summary: "The npm dependencies, when you fetch them yourself.", Example: "importNpmLock { npmRoot = ./.; }"},
		{Name: "npmDepsFetcherVersion", Type: "integer", Summary: "The version of the format in which the dependencies are stored. Changing it changes `npmDepsHash`.", Default: "1", Example: "2"},
		{Name: "npmRoot", Type: "string", Summary: "The directory that holds `package-lock.json`, relative to the source."},
		{Name: "npmBuildScript", Type: "string", Summary: "The script in `package.json` that builds the package.", Default: `"build"`},
		{Name: "npmFlags", Type: "list of strings", Summary: "Arguments for every `npm` command.", Default: "[ ]", Example: `[ "--legacy-peer-deps" ]`},
		{Name: "npmInstallFlags", Type: "list of strings", Summary: "Arguments for `npm ci`.", Default: "[ ]"},
		{Name: "npmRebuildFlags", Type: "list of strings", Summary: "Arguments for `npm rebuild`.", Default: "[ ]", Example: `[ "--ignore-scripts" ]`},
		{Name: "npmBuildFlags", Type: "list of strings", Summary: "Arguments for `npm run` with the build script.", Default: "[ ]"},
		{Name: "npmPackFlags", Type: "list of strings", Summary: "Arguments for `npm pack`.", Default: "[ ]"},
		{Name: "npmPruneFlags", Type: "list of strings", Summary: "Arguments for `npm prune`. By default these are `npmInstallFlags`."},
		{Name: "npmWorkspace", Type: "string", Summary: "The npm workspace to build and install.", Example: `"packages/cli"`},
		{Name: "makeCacheWritable", Type: "boolean", Summary: "Makes the dependency cache writable, which some install scripts need.", Default: "false"},
		{Name: "forceGitDeps", Type: "boolean", Summary: "Allows Git dependencies that have install scripts but no lock file.", Default: "false"},
		{Name: "forceEmptyCache", Type: "boolean", Summary: "Allows a package without any dependencies.", Default: "false"},
		{Name: "dontNpmBuild", Type: "boolean", Summary: "Skips the build script.", Default: "false"},
		{Name: "dontNpmInstall", Type: "boolean", Summary: "Keeps the npm install from being the install phase.", Default: "false"},
		{Name: "dontNpmPrune", Type: "boolean", Summary: "Keeps development dependencies in the result.", Default: "false"},
		{Name: "nodejs", Type: "package", Summary: "The Node.js to build and run with.", Default: "nodejs"},
	}

	pythonAttrs = []Attr{
		{Name: "pyproject", Type: "boolean or null", Summary: "Whether to build with `pyproject.toml`, which is the way to go for new packages. Set this or `format`.", Example: "true"},
		{Name: "build-system", Type: "list of packages", Summary: "The Python packages that `pyproject.toml` asks for to build.", Default: "[ ]", Example: "[ setuptools ]"},
		{Name: "dependencies", Type: "list of packages", Summary: "The Python packages needed to run this one.", Default: "[ ]", Example: "[ requests ]"},
		{Name: "optional-dependencies", Type: "attribute set of lists", Summary: "The Python packages for each optional extra.", Default: "{ }", Example: "{ cli = [ click ]; }"},
		{Name: "pythonImportsCheck", Type: "list of strings", Summary: "Modules to import after the install, as a quick test.", Example: `[ "requests" ]`},
		{Name: "pythonRelaxDeps", Type: "boolean or list of strings", Summary: "Dependencies whose version limits to drop. `true` drops all.", Example: `[ "numpy" ]`},
		{Name: "pythonRemoveDeps", Type: "boolean or list of strings", Summary: "Dependencies to drop from the package's own list. `true` drops all.", Example: `[ "opencv-python" ]`},
		{Name: "pytestFlags", Type: "list of strings", Summary: "Arguments for pytest, read by `pytestCheckHook`.", Default: "[ ]", Example: `[ "-v" ]`},
		{Name: "pytestFlagsArray", Type: "list of strings", Summary: "Older form of `pytestFlags`, where the shell expands each argument.", Default: "[ ]"},
		{Name: "enabledTestPaths", Type: "list of strings", Summary: "The only test files or directories for `pytestCheckHook` to run.", Example: `[ "tests/unit" ]`},
		{Name: "disabledTestPaths", Type: "list of strings", Summary: "Test files or directories for `pytestCheckHook` to skip.", Example: `[ "tests/test_network.py" ]`},
		{Name: "enabledTests", Type: "list of strings", Summary: "The only tests for `pytestCheckHook` to run, by name."},
		{Name: "disabledTests", Type: "list of strings", Summary: "Tests for `pytestCheckHook` to skip, by part of their name.", Example: `[ "test_download" ]`},
		{Name: "enabledTestMarks", Type: "list of strings", Summary: "The only pytest marks to run."},
		{Name: "disabledTestMarks", Type: "list of strings", Summary: "Pytest marks to skip.", Example: `[ "slow" ]`},
		{Name: "unittestFlags", Type: "list of strings", Summary: "Arguments for `unittest`, read by `unittestCheckHook`.", Default: "[ ]", Example: `[ "-s" "tests" ]`},
		{Name: "disabled", Type: "boolean", Summary: "Whether to refuse to evaluate, for Python versions the package does not support.", Default: "false", Example: `pythonOlder "3.10"`},
		{Name: "format", Type: "string", Summary: "The older way to say how to build, such as `\"setuptools\"` or `\"wheel\"`. New packages set `pyproject`.", Example: `"wheel"`},
		{Name: "doCheck", Type: "boolean", Summary: "Whether to run the tests. They run after the install, in the installCheck phase.", Default: "true"},
		{Name: "makeWrapperArgs", Type: "list of strings", Summary: "Arguments for the wrappers of the installed programs.", Default: "[ ]", Example: `[ "--prefix" "PATH" ":" (lib.makeBinPath [ git ]) ]`},
		{Name: "dontWrapPythonPrograms", Type: "boolean", Summary: "Leaves the installed programs without a wrapper.", Default: "false"},
		{Name: "catchConflicts", Type: "boolean", Summary: "Whether to fail when a dependency is there in two versions."},
		{Name: "permitUserSite", Type: "boolean", Summary: "Lets the programs use packages from the user's home directory.", Default: "false"},
		{Name: "removeBinBytecode", Type: "boolean", Summary: "Whether to delete compiled files from `bin`.", Default: "true"},
		{Name: "pythonNamespaces", Type: "list of strings", Summary: "Namespace packages, whose `__init__.py` is removed.", Example: `[ "google" ]`},
		{Name: "pypaBuildFlags", Type: "list of strings", Summary: "Arguments for `python -m build`.", Default: "[ ]"},
		{Name: "pipInstallFlags", Type: "list of strings", Summary: "Arguments for `pip install`.", Default: "[ ]"},
		{Name: "setupPyBuildFlags", Type: "list of strings", Summary: "Arguments for the build command of `setup.py`.", Default: "[ ]"},
		{Name: "setupPyGlobalFlags", Type: "list of strings", Summary: "Arguments for `setup.py` itself.", Default: "[ ]"},
		{Name: "dontUsePytestCheck", Type: "boolean", Summary: "Keeps `pytestCheckHook` from running the tests.", Default: "false"},
		{Name: "dontUsePythonImportsCheck", Type: "boolean", Summary: "Skips `pythonImportsCheck`.", Default: "false"},
		{Name: "dontCheckRuntimeDeps", Type: "boolean", Summary: "Skips the check that all dependencies are there in the right version.", Default: "false"},
		{Name: "pythonPath", Type: "list of packages", Summary: "The older name for packages that only this one's programs need. Use `dependencies`.", Default: "[ ]"},
	}

	shellAttrs = []Attr{
		{Name: "packages", Type: "list of packages", Summary: "The packages to have in the shell.", Default: "[ ]", Example: "[ go gopls ]"},
		{Name: "inputsFrom", Type: "list of packages", Summary: "Packages whose build dependencies to have in the shell.", Default: "[ ]", Example: "[ self.packages.${system}.default ]"},
		{Name: "shellHook", Type: "shell code", Summary: "Runs when the shell starts.", Example: `"export FOO=bar"`},
		{Name: "name", Type: "string", Summary: "The name of the shell.", Default: `"nix-shell"`},
	}

	shellApplicationAttrs = []Attr{
		{Name: "name", Type: "string", Summary: "The name of the program and the package.", Example: `"backup"`, Required: true},
		{Name: "text", Type: "shell code", Summary: "The script, without a `#!` line.", Required: true},
		{Name: "runtimeInputs", Type: "list of packages", Summary: "The packages to put on the `PATH` of the script.", Default: "[ ]", Example: "[ curl jq ]"},
		{Name: "runtimeEnv", Type: "attribute set or null", Summary: "Environment variables to set in the script.", Default: "null", Example: `{ LANG = "C"; }`},
		{Name: "bashOptions", Type: "list of strings", Summary: "Shell options to turn on.", Default: `[ "errexit" "nounset" "pipefail" ]`},
		{Name: "excludeShellChecks", Type: "list of strings", Summary: "ShellCheck rules to leave out.", Default: "[ ]", Example: `[ "SC2016" ]`},
		{Name: "extraShellCheckFlags", Type: "list of strings", Summary: "Extra arguments for ShellCheck.", Default: "[ ]"},
		{Name: "checkPhase", Type: "shell code or null", Summary: "Replaces the check of the script, which is a syntax check and ShellCheck.", Default: "null"},
		{Name: "inheritPath", Type: "boolean", Summary: "Whether the script also sees the `PATH` it is started with.", Default: "true"},
		{Name: "derivationArgs", Type: "attribute set", Summary: "Extra arguments for `stdenv.mkDerivation`.", Default: "{ }"},
		{Name: "meta", Type: "attribute set", Summary: "Information about the package, such as its description.", Default: "{ }"},
		{Name: "passthru", Type: "attribute set", Summary: "Extra attributes to put on the resulting package.", Default: "{ }"},
	}

	runCommandWithAttrs = []Attr{
		{Name: "name", Type: "string", Summary: "The name of the derivation.", Required: true},
		{Name: "stdenv", Type: "package", Summary: "The standard environment to build in.", Default: "stdenv"},
		{Name: "runLocal", Type: "boolean", Summary: "Whether to always build on this machine. It suits very short builds.", Default: "false"},
		{Name: "derivationArgs", Type: "attribute set", Summary: "Extra arguments for `stdenv.mkDerivation`.", Default: "{ }"},
	}

	// hashAttrs: How a fetcher takes its hash.
	hashAttrs = []Attr{
		{Name: "hash", Type: "string", Summary: "The expected hash of the result, in SRI form. Use `lib.fakeHash` first and copy the right one from the error.", Example: "lib.fakeHash"},
		{Name: "sha256", Type: "string", Summary: "The expected SHA-256 hash. New code uses `hash`."},
	}

	nameAttrs = []Attr{
		{Name: "name", Type: "string", Summary: "The name of the result in the store."},
	}

	// fetchAttrs: What most fetchers take besides the source.
	fetchAttrs = []Attr{
		{Name: "postFetch", Type: "shell code", Summary: "Runs after the download and can change the result. A change to it can change the hash."},
		{Name: "passthru", Type: "attribute set", Summary: "Extra attributes to put on the result.", Default: "{ }"},
		{Name: "meta", Type: "attribute set", Summary: "Information about the source.", Default: "{ }"},
		{Name: "nativeBuildInputs", Type: "list of packages", Summary: "Tools that `postFetch` needs.", Default: "[ ]"},
		{Name: "netrcPhase", Type: "shell code", Summary: "Writes a `netrc` file with a login for a private server."},
		{Name: "netrcImpureEnvVars", Type: "list of strings", Summary: "Environment variables that `netrcPhase` reads from the calling environment.", Default: "[ ]"},
	}

	urlAttrs = []Attr{
		{Name: "url", Type: "string", Summary: "The address of the file. Set this or `urls`. `mirror://` addresses work too.", Example: `"https://example.org/foo-1.0.tar.gz"`},
		{Name: "urls", Type: "list of strings", Summary: "Several addresses of the same file, tried in order.", Default: "[ ]"},
	}

	curlAttrs = []Attr{
		{Name: "curlOpts", Type: "string", Summary: "Extra arguments for `curl`, split at every space."},
		{Name: "curlOptsList", Type: "list of strings", Summary: "Extra arguments for `curl`, each passed as it is.", Default: "[ ]", Example: `[ "--header" "Accept: text/plain" ]`},
		{Name: "pname", Type: "string", Summary: "The name of the file without its version, instead of `name`."},
		{Name: "version", Type: "string", Summary: "The version of the file. Together with `pname` it makes up the name."},
	}

	fetchurlAttrs = []Attr{
		{Name: "executable", Type: "boolean", Summary: "Makes the downloaded file executable.", Default: "false"},
		{Name: "sha512", Type: "string", Summary: "The expected SHA-512 hash. New code uses `hash`."},
		{Name: "sha1", Type: "string", Summary: "The expected SHA-1 hash. It is not safe, so use `hash`."},
		{Name: "recursiveHash", Type: "boolean", Summary: "Hashes a whole file tree instead of one file, for a `postFetch` that makes a directory.", Default: "false"},
		{Name: "downloadToTemp", Type: "boolean", Summary: "Downloads to `$downloadedFile` instead of to `$out`, for `postFetch` to work on.", Default: "false"},
		{Name: "showURLs", Type: "boolean", Summary: "Writes the list of addresses instead of downloading.", Default: "false"},
	}

	fetchzipAttrs = []Attr{
		{Name: "stripRoot", Type: "boolean", Summary: "Drops the single top directory of the archive. Set it to false when the archive has more than one file or directory at the top.", Default: "true"},
		{Name: "extension", Type: "string", Summary: "The type of the archive, when the address does not end with it.", Example: `"tar.gz"`},
	}

	// refAttrs: Which revision of a repository to fetch.
	refAttrs = []Attr{
		{Name: "rev", Type: "string", Summary: "The commit to fetch. Use `tag` for a tag.", Example: `"0a1b2c3"`},
		{Name: "tag", Type: "string", Summary: "The tag to fetch. Set this or `rev`, not both.", Example: `"v${version}"`},
	}

	// gitAttrs: What `fetchgit` takes, also through the fetchers for Git hosts.
	gitAttrs = []Attr{
		{Name: "fetchSubmodules", Type: "boolean", Summary: "Also fetches the Git submodules. It is on in `fetchgit` and off in the fetchers for Git hosts."},
		{Name: "fetchLFS", Type: "boolean", Summary: "Also fetches the files kept in Git LFS.", Default: "false"},
		{Name: "leaveDotGit", Type: "boolean", Summary: "Keeps the `.git` directory. The hash can then change without a change to the source.", Default: "false"},
		{Name: "deepClone", Type: "boolean", Summary: "Fetches the whole history. It turns on `leaveDotGit`.", Default: "false"},
		{Name: "sparseCheckout", Type: "list of strings", Summary: "The only directories to check out.", Default: "[ ]", Example: `[ "src" ]`},
		{Name: "nonConeMode", Type: "boolean", Summary: "Reads `sparseCheckout` as patterns instead of directories.", Default: "false"},
		{Name: "rootDir", Type: "string", Summary: "The directory of the repository to use as the result."},
		{Name: "postCheckout", Type: "shell code", Summary: "Runs after the checkout, while the `.git` directory is still there."},
		{Name: "fetchTags", Type: "boolean", Summary: "Also fetches all tags.", Default: "false"},
	}

	fetchgitAttrs = []Attr{
		{Name: "url", Type: "string", Summary: "The address of the repository.", Example: `"https://git.example.org/foo.git"`, Required: true},
		{Name: "branchName", Type: "string", Summary: "The name to give the checked out branch, with `leaveDotGit`."},
		{Name: "preFetch", Type: "shell code", Summary: "Runs before the repository is fetched."},
		{Name: "gitConfigFile", Type: "path", Summary: "The Git configuration to fetch with."},
	}

	forgeAttrs = []Attr{
		{Name: "owner", Type: "string", Summary: "The user or organization that owns the repository.", Required: true},
		{Name: "repo", Type: "string", Summary: "The name of the repository.", Required: true},
	}

	githubAttrs = []Attr{
		{Name: "githubBase", Type: "string", Summary: "The server, for GitHub Enterprise.", Default: `"github.com"`},
		{Name: "private", Type: "boolean", Summary: "Fetches a private repository, with a login from the environment.", Default: "false"},
		{Name: "varPrefix", Type: "string", Summary: "The middle part of the names of the variables that hold that login."},
		{Name: "forceFetchGit", Type: "boolean", Summary: "Fetches with Git instead of downloading an archive.", Default: "false"},
	}

	giteaAttrs = []Attr{
		{Name: "domain", Type: "string", Summary: "The server the repository is on.", Example: `"codeberg.org"`, Required: true},
	}

	gitlabAttrs = []Attr{
		{Name: "domain", Type: "string", Summary: "The GitLab server.", Default: `"gitlab.com"`},
		{Name: "group", Type: "string", Summary: "The group that holds the owner, for a nested one."},
		{Name: "protocol", Type: "string", Summary: "The protocol to fetch with.", Default: `"https"`},
		{Name: "forceFetchGit", Type: "boolean", Summary: "Fetches with Git instead of downloading an archive.", Default: "false"},
	}

	sourcehutAttrs = []Attr{
		{Name: "domain", Type: "string", Summary: "The SourceHut server.", Default: `"sr.ht"`},
		{Name: "vc", Type: `"git" or "hg"`, Summary: "The version control system of the repository.", Default: `"git"`},
	}

	pypiAttrs = []Attr{
		{Name: "pname", Type: "string", Summary: "The name of the project on PyPI.", Required: true},
		{Name: "version", Type: "string", Summary: "The version to fetch.", Required: true},
		{Name: "format", Type: "string", Summary: "What to fetch, `\"setuptools\"` for the source or `\"wheel\"`.", Default: `"setuptools"`},
		{Name: "extension", Type: "string", Summary: "The file type of the source archive.", Default: `"tar.gz"`, Example: `"zip"`},
		{Name: "dist", Type: "string", Summary: "The Python tag in the directory of a wheel.", Default: `"py2.py3"`},
		{Name: "python", Type: "string", Summary: "The Python tag in the name of a wheel.", Default: `"py2.py3"`, Example: `"py3"`},
		{Name: "abi", Type: "string", Summary: "The ABI tag of a wheel.", Default: `"none"`},
		{Name: "platform", Type: "string", Summary: "The platform tag of a wheel.", Default: `"any"`},
	}

	crateAttrs = []Attr{
		{Name: "pname", Type: "string", Summary: "The name of the crate, unless `crateName` is set."},
		{Name: "crateName", Type: "string", Summary: "The name of the crate on the registry.", Default: "pname"},
		{Name: "version", Type: "string", Summary: "The version to fetch.", Required: true},
		{Name: "unpack", Type: "boolean", Summary: "Whether to unpack the crate.", Default: "true"},
		{Name: "registryDl", Type: "string", Summary: "The download address of the registry."},
	}

	fetchpatchAttrs = []Attr{
		{Name: "stripLen", Type: "integer", Summary: "How many leading directories to drop from the paths in the patch.", Default: "0", Example: "1"},
		{Name: "extraPrefix", Type: "string", Summary: "A directory to put in front of the paths in the patch.", Example: `"vendor/foo/"`},
		{Name: "relative", Type: "string", Summary: "Keeps only the changes below this directory and makes their paths relative to it.", Example: `"src"`},
		{Name: "excludes", Type: "list of strings", Summary: "Files whose changes to leave out. Wildcards are allowed.", Default: "[ ]", Example: `[ "CHANGELOG.md" ]`},
		{Name: "includes", Type: "list of strings", Summary: "The only files whose changes to keep. Wildcards are allowed.", Default: "[ ]"},
		{Name: "hunks", Type: "list of integers", Summary: "The only hunks to keep, counted from 1.", Default: "[ ]", Example: "[ 1 3 ]"},
		{Name: "revert", Type: "boolean", Summary: "Turns the patch around, so that it undoes the change.", Default: "false"},
		{Name: "decode", Type: "shell code", Summary: "A command that decodes the download first.", Default: `"cat"`, Example: `"base64 -d"`},
	}

	svnAttrs = []Attr{
		{Name: "url", Type: "string", Summary: "The address of the repository.", Required: true},
		{Name: "rev", Type: "string or integer", Summary: "The revision to fetch.", Default: `"HEAD"`},
		{Name: "ignoreExternals", Type: "boolean", Summary: "Leaves out external definitions.", Default: "false"},
		{Name: "ignoreKeywords", Type: "boolean", Summary: "Leaves keywords in files unexpanded.", Default: "false"},
	}

	hgAttrs = []Attr{
		{Name: "url", Type: "string", Summary: "The address of the repository.", Required: true},
		{Name: "rev", Type: "string", Summary: "The revision to fetch."},
		{Name: "fetchSubrepos", Type: "boolean", Summary: "Also fetches the subrepositories.", Default: "false"},
	}
)
