// Package codes lists every diagnostic code the server can publish.
package codes

import (
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datadiag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/fetchers"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/gosource"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/ignore"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/mistakes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/static"
)

// CodeEvalError is on an error from evaluating the user's configuration, which the
// server adds itself.
const CodeEvalError = "eval-error"

// All returns every code. TestAllIsComplete fails when one is missing.
func All() []string {
	return []string{
		CodeEvalError,
		ignore.CodeSyntaxError,
		ignore.CodeMissingSyntax,
		ignore.CodeUnknownIgnore,
		datadiag.CodeOptionTypeMismatch,
		datadiag.CodeRemovedOption,
		datadiag.CodeRenamedOption,
		datadiag.CodeUnknownOption,
		datadiag.CodeUnknownOptionRead,
		datadiag.CodeUnknownPackage,
		fetchers.CodeOutdatedHash,
		flake.CodeDanglingFollows,
		flake.CodeFlakesOff,
		flake.CodeInputNotLocked,
		flake.CodeStaleLockEntry,
		flake.CodeUnavailableSelfAttr,
		flake.CodeUnusedInput,
		gosource.CodeSourceMissingPackage,
		mistakes.CodeImportsUsesConfig,
		mistakes.CodeListCallNeedsParens,
		mistakes.CodeMixedModule,
		mistakes.CodeOverlaySelfReference,
		mistakes.CodeSystemdWrongSection,
		mistakes.CodeUntrackedFile,
		static.CodeBadInherit,
		static.CodeDuplicateBinding,
		static.CodeMissingImport,
		static.CodeUnavailableBuiltin,
		static.CodeUnavailableSyntax,
		static.CodeUntrackedImport,
		static.CodeUnusedBinding,
	}
}
