{
  description = "nix-lsp";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    flake-utils.url = "github:numtide/flake-utils";
  };

  outputs =
    {
      self,
      nixpkgs,
      flake-utils,
      ...
    }:
    flake-utils.lib.eachDefaultSystem (
      system:
      let
        pkgs = import nixpkgs {
          inherit system;

          config.allowUnfree = true;
        };

        # Build essentials shared by every devShell.
        buildPackages = with pkgs; [
          go_1_26
          gcc
          nodejs_22
        ];

        # Interactive bash + completion, shared by every devShell.
        bashPackages = with pkgs; [
          bashInteractive
          bash-completion
          nix-bash-completions
        ];

        # Extras layered on top of the lean shell for `full` only: the agent
        # CLIs plus the heavy service/tooling stack. claude-code and codex now
        # come straight from nixpkgs (no third-party sadjow flake inputs).
        fullPackages = with pkgs; [
          claude-code
          codex

          pnpm
          docker
          postgresql
          opentofu
        ];
        # ALLOWLIST sources: only paths a derivation actually reads are copied
        # into the store, so churn in README/CHANGELOG/.github/.devcontainer/
        # CLAUDE.md/etc can never invalidate a build hash. The Go server and the
        # VS Code extension get SEPARATE allowlisted sources so that editing one
        # can never rebuild the other.
        #
        # cleanSourceWith's filter also runs on directories; returning false for
        # one prunes its whole subtree, so a directory is kept when it is (or
        # lives under) an allowed root, OR when it is an ancestor of one (e.g.
        # "editors" must be kept so the walk can descend to "editors/vscode").
        # `exclude` re-drops paths under an allowed root (built artifacts).
        mkAllowlistSrc =
          {
            allowed,
            exclude ? [ ],
          }:
          let
            lib = nixpkgs.lib;
            root = toString ./.;
          in
          lib.cleanSourceWith {
            src = ./.;
            filter =
              path: _type:
              let
                rel = lib.removePrefix (root + "/") (toString path);
                underAllowed = lib.any (a: rel == a || lib.hasPrefix (a + "/") rel) allowed;
                ancestorOfAllowed = lib.any (a: lib.hasPrefix (rel + "/") a) allowed;
              in
              rel == ""
              || (
                (underAllowed || ancestorOfAllowed) && !lib.any (e: rel == e || lib.hasPrefix (e + "/") rel) exclude
              );
          };

        # The Go server build reads exactly:
        #   - go.mod, go.sum   (module + vendorHash inputs)
        #   - cmd/, internal/  (Go sources; checkPhase runs `go test ./...`)
        #   - third_party/     (vendored tree-sitter grammar, cgo-compiled from
        #                       internal/syntax)
        #   - testdata/        (fixtures the internal/* tests load)
        #   - examples/        (sample configurations the scope tests walk)
        # The one //go:embed file, internal/analysis/packages/names.txt, is under
        # internal/, so nothing else at the repo root is read.
        serverSrc = mkAllowlistSrc {
          allowed = [
            "go.mod"
            "go.sum"
            "cmd"
            "internal"
            "third_party"
            "testdata"
            "examples"
          ];
        };

        isDarwin = pkgs.stdenv.hostPlatform.isDarwin;

        # The version of the next release. Raise it before tagging: release.yml
        # refuses a tag that differs from it, and the VSIX carries it.
        releaseVersion = "0.0.12";

        # Single source of truth for the build's version so the store-path
        # `version` attribute and the binary's embedded `main.version` can never
        # diverge (a dirty tree yields `<release>+<rev>-dirty` for both).
        version = "${releaseVersion}+${self.shortRev or self.dirtyShortRev or "dev"}";

        # The vsix derivation reads only the extension tree. vsce rebuilds out/
        # from src via the "compile" script and prunes devDependencies itself,
        # so out/ and node_modules are regenerated in the build, not shipped.
        vsixSrc = mkAllowlistSrc {
          allowed = [ "editors/vscode" ];
          exclude = [
            "editors/vscode/node_modules"
            "editors/vscode/out"
          ];
        };

        # The language server. `subPackages` scopes the build and install to
        # cmd/nixls. The check phase runs the full test suite, which makes `nix
        # build`/`nix flake check` the real verification gate. It is one `go
        # test`, because the phase of buildGoModule tests one package at a time
        # and compiles everything again without -trimpath. git is in
        # nativeCheckInputs because tests in internal/{project,server,analysis}
        # exec `git init/add/ls-files/rev-parse` against throwaway repos (they
        # skip via exec.LookPath when git is absent, which is why this gap went
        # unnoticed). No test needs the network or a nix binary.
        nixls = (pkgs.buildGoModule.override { go = pkgs.go_1_26; }) {
          pname = "nixls";
          inherit version;
          src = serverSrc;
          vendorHash = "sha256-cNKRQ5ArES8Ffpq1TB4VV6cvqbPSr32qzzIdQm+mcpE=";
          # Without the version, which has the commit in it. With it, every commit
          # downloads the same modules again.
          overrideModAttrs = _: { name = "nixls-go-modules"; };
          subPackages = [ "cmd/nixls" ];
          env.CGO_ENABLED = "1";
          ldflags = [
            "-s"
            "-w"
            "-X main.version=${version}"
          ];
          nativeCheckInputs = [ pkgs.git ];
          checkPhase = ''
            runHook preCheck
            go test -p "$NIX_BUILD_CORES" ./...
            runHook postCheck
          '';
          passthru = { inherit releaseVersion; };
          # On macOS nixpkgs links its own libresolv. Load the copy that ships
          # with macOS instead, so the binary also runs without Nix. Editing the
          # binary breaks its signature, so the hook signs it again.
          nativeBuildInputs = nixpkgs.lib.optional isDarwin pkgs.darwin.autoSignDarwinBinariesHook;
          postInstall = nixpkgs.lib.optionalString isDarwin ''
            otool -L $out/bin/nixls | awk '/\/nix\/store\/.*\/libresolv/ { print $1 }' | while read -r lib; do
              install_name_tool -change "$lib" "/usr/lib/$(basename "$lib")" $out/bin/nixls
            done
          '';
        };

        # The Linux release binary. The plain build loads glibc from /nix/store,
        # so it cannot start on a machine without Nix. This one is linked
        # statically against musl.
        nixls-static = nixls.overrideAttrs (old: {
          pname = "nixls-static";
          doCheck = false;
          ldflags = old.ldflags ++ [
            "-linkmode external"
            "-extldflags -static"
          ];
          # glibc, not musl: musl's malloc costs a third more CPU time while indexing.
          buildInputs = (old.buildInputs or [ ]) ++ [ pkgs.glibc.static ];
          tags = (old.tags or [ ]) ++ [
            "netgo"
            "osusergo"
          ];
          # Fail the build if the binary needs a loader, which another
          # distribution may not have.
          postInstall = (old.postInstall or "") + ''
            if readelf -l $out/bin/nixls | grep -q INTERP; then
              echo "nixls is not a static binary" >&2
              exit 1
            fi
          '';
        });

        # The binary that releases ship on this system. It does not run the tests,
        # so that they can run at the same time: a release builds nixls too.
        nixls-release = if isDarwin then nixls.overrideAttrs { doCheck = false; } else nixls-static;

        # VS Code platform target for this nix system; the vsix package exists
        # only where the mapping does (Windows has no nix — its VSIX is built
        # by a plain Go job in CI).
        vsceTarget =
          {
            "x86_64-linux" = "linux-x64";
            "aarch64-linux" = "linux-arm64";
            "x86_64-darwin" = "darwin-x64";
            "aarch64-darwin" = "darwin-arm64";
          }
          .${system} or null;

        # Platform-specific VSIX with the release binary bundled at bin/nixls.
        vsix = pkgs.buildNpmPackage {
          pname = "nixls-vsix";
          inherit version;
          src = "${vsixSrc}/editors/vscode";
          npmDeps = pkgs.fetchNpmDeps {
            name = "nixls-npm-deps"; # without the version, like the Go modules
            src = "${vsixSrc}/editors/vscode";
            hash = "sha256-1HXQkEUMWBL3WikKIXb768tZZI7kR6scntBTrgZkjv4=";
          };
          npmBuildScript = "compile";
          dontNpmInstall = true;
          nativeBuildInputs = [
            pkgs.nodejs
            pkgs.vsce
          ];
          doCheck = true;
          checkPhase = ''
            runHook preCheck
            npm test
            runHook postCheck
          '';
          installPhase = ''
            runHook preInstall
            mkdir -p bin $out
            cp ${nixls-release}/bin/nixls bin/nixls
            bin/nixls -licenses > ServerNotices.txt
            vsce package ${releaseVersion} --no-update-package-json --no-git-tag-version \
              --target ${vsceTarget} --allow-missing-repository -o $out/nixls-${vsceTarget}.vsix
            runHook postInstall
          '';
        };

        test-editor = pkgs.writeShellApplication {
          name = "test-editor";
          runtimeInputs = [
            pkgs.git
            pkgs.nixfmt
            pkgs.nodejs_22
            pkgs.xvfb-run
          ];
          text = ''
            exec xvfb-run -a node ${vsixSrc}/editors/vscode/test/editor/run.js \
              ${pkgs.vscodium}/lib/vscode/codium ${unpackedVsix}/extension "$@"
          '';
        };

        # What an editor has after it installed the VSIX.
        unpackedVsix = pkgs.runCommand "nixls-vsix-unpacked" { nativeBuildInputs = [ pkgs.unzip ]; } ''
          unzip -q ${vsix}/nixls-${vsceTarget}.vsix 'extension/*' -d $out
        '';
      in
      {
        # `nix run .#test-editor` tries the VSIX in a real editor. It is not a check,
        # because it needs the editor and a display. nightly.yml runs it.
        apps = nixpkgs.lib.optionalAttrs pkgs.stdenv.hostPlatform.isLinux {
          test-editor = {
            type = "app";
            program = nixpkgs.lib.getExe test-editor;
            meta.description = "Test the extension in a real editor";
          };
        };

        # `nix fmt` formats Nix files with nixfmt (RFC 166 style). The
        # `checks.format` gate below enforces this for flake.nix only.
        formatter = pkgs.nixfmt;

        packages = {
          inherit nixls nixls-release;
          default = nixls;
        }
        // nixpkgs.lib.optionalAttrs (vsceTarget != null) { inherit vsix; };

        checks = {
          inherit nixls;

          # Enforce `nix fmt` on flake.nix ONLY. Sourcing the file via a path
          # literal copies just that one file into the store, so a README (or
          # any other) edit can never invalidate this check — only a flake.nix
          # change can, which is exactly what we want to gate.
          format = pkgs.runCommand "check-format" { nativeBuildInputs = [ pkgs.nixfmt ]; } ''
            nixfmt --check ${./flake.nix}
            touch $out
          '';

          # nixls warns about top-level names it does not know, so its list must
          # hold every name of the locked nixpkgs. This fails after a lock update
          # that adds names. Only attribute names are evaluated.
          package-names =
            let
              known = nixpkgs.lib.splitString "\n" (builtins.readFile ./internal/analysis/packages/names.txt);
              missing = builtins.attrNames (builtins.removeAttrs pkgs known);
            in
            if missing == [ ] then
              pkgs.runCommand "check-package-names" { } "touch $out"
            else
              throw "names.txt lacks ${toString missing}; run internal/analysis/packages/names.sh";
        }
        // nixpkgs.lib.optionalAttrs (vsceTarget != null) { inherit vsix; };

        # Lean shell: build essentials only. This is what CI's `nix develop`
        # gates, so a breakage in the heavy `full` extras can never brick the
        # `go`/`gcc`/`node` toolchain that all work depends on.
        devShells.default = pkgs.mkShell {
          packages = buildPackages ++ bashPackages;

          BASH_COMPLETION_PATH = "${pkgs.bash-completion}/etc/profile.d/bash_completion.sh";

          shellHook = ''
            echo "Nix default devShell ready. node $(node --version 2>/dev/null)"
          '';
        };

        # Full shell: everything in default plus the agent CLIs and the heavy
        # service/tooling extras. `.envrc` uses this so interactive terminals
        # keep the same environment as before.
        devShells.full = pkgs.mkShell {
          packages = buildPackages ++ bashPackages ++ fullPackages;

          BASH_COMPLETION_PATH = "${pkgs.bash-completion}/etc/profile.d/bash_completion.sh";

          shellHook = ''
            echo "Nix full devShell ready. node $(node --version 2>/dev/null), pnpm $(pnpm --version 2>/dev/null)"
          '';
        };
      }
    );
}
