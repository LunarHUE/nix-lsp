package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"runtime/debug"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/server"
)

var version = "dev"

func main() {
	os.Exit(run())
}

// run returns the exit code instead of exiting, so deferred cleanup always runs.
func run() int {
	showVersion := flag.Bool("version", false, "print version and exit")
	showLicenses := flag.Bool("licenses", false, "print the licenses of the documentation in nixls and exit")
	// Accepted for compatibility with LSP clients that pass --stdio; stdio is
	// the only transport the server supports, so the flag is a no-op.
	flag.Bool("stdio", true, "communicate over stdin/stdout (default and only transport)")
	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		return 0
	}

	if *showLicenses {
		fmt.Print(licenses())
		return 0
	}

	// Most of what indexing allocates is garbage once a file is done. Collecting it
	// at half the usual growth took the peak on nixpkgs from 353 MB to 329 MB, the
	// means of three runs each.
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(50)
	}

	handler := server.NewHandler()
	// Enable the NixOS option-hover dataset auto-download for the real server; the
	// default (empty optionsPath) mode fetches and caches it for the locked
	// nixpkgs channel. Explicit-path and "off" modes are unaffected.
	handler.EnableOptionsDownload()
	handler.EnableNixDetection()
	// The client still has to turn evaluation on for a workspace.
	handler.EnableEvaluation()
	handler.EnableShellCheck()
	defer handler.Close()

	lspServer := lsp.NewServer(os.Stdin, os.Stdout, handler)
	if err := lspServer.Run(context.Background()); err != nil {
		fmt.Fprintf(os.Stderr, "nixls: %v\n", err)
		return 1
	}
	return 0
}
