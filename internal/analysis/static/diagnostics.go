// Package static produces conservative static diagnostics from indexed facts.
package static

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/attrset"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/diag"
	importedges "github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// Diagnostic codes are stable, machine-readable identifiers for each static
// diagnostic kind. Code actions and clients key on them.
const (
	// CodeMissingImport marks an import whose target does not exist.
	CodeMissingImport = "missing-import"
	// CodeUntrackedImport marks a flake import whose target exists on disk but
	// is not git-tracked (so a Nix flake will not see it).
	CodeUntrackedImport = "untracked-import"
	// CodeUnusedBinding marks a let binding that is never referenced.
	CodeUnusedBinding = "unused-binding"
	// CodeDuplicateBinding marks a name introduced twice in one binding set.
	CodeDuplicateBinding = "duplicate-binding"
	// CodeBadInherit marks a bare inherit of an undefined variable.
	CodeBadInherit = "bad-inherit"
)

// FileDiagnostics returns static diagnostics for one parsed file.
func FileDiagnostics(workspace project.Workspace, sourcePath string, tree *syntax.Tree) ([]syntax.Diagnostic, error) {
	tracked := trackedFiles(workspace)
	edges, err := importedges.Analyze(sourcePath, tree, tracked)
	if err != nil {
		return nil, err
	}
	return ImportDiagnostics(workspace, tree, edges), nil
}

// ImportDiagnostics converts the import edges of tree into the diagnostics that
// pass the publish gate.
func ImportDiagnostics(workspace project.Workspace, tree *syntax.Tree, edges []importedges.Edge) []syntax.Diagnostic {
	var findings []diag.Finding
	for _, edge := range edges {
		if !edge.Exists {
			if generated(edge.TargetPath) {
				continue
			}
			findings = append(findings, diag.New(edge.Range, 0, CodeMissingImport,
				"missing import target "+edge.Literal))
			continue
		}
		if ShouldWarnUntracked(workspace, edge) {
			findings = append(findings, diag.New(edge.Range, syntax.SeverityWarning, CodeUntrackedImport,
				fmt.Sprintf("import target %s exists but is not git-tracked; Nix flakes only see git-tracked files, so run git add", edge.Literal)))
		}
	}
	diagnostics := make([]syntax.Diagnostic, 0)
	for _, p := range diag.Publish(tree, func() *diag.Guards { return diag.GuardsOf(tree) }, findings) {
		diagnostics = append(diagnostics, p.Diagnostic)
	}
	return diagnostics
}

// generated reports whether a build makes the file at path from a template next to
// it, as autoconf does from defs.nix.in.
func generated(path string) bool {
	info, err := os.Lstat(path + ".in")
	return err == nil && info.Mode().IsRegular()
}

// BindingDiagnostics returns conservative diagnostics derived from a scope
// analysis: unused let bindings (warning), duplicate names within a single
// binding set (error), and bare inherits of an undefined variable (error). The
// bar is zero false positives, so every check bails out on anything it cannot
// understand.
func BindingDiagnostics(file *scopes.File, tree *syntax.Tree) []syntax.Diagnostic {
	if file == nil {
		return nil
	}

	diagnostics := make([]syntax.Diagnostic, 0)
	diagnostics = append(diagnostics, unusedBindingDiagnostics(file)...)
	diagnostics = append(diagnostics, duplicateBindingDiagnostics(tree)...)
	diagnostics = append(diagnostics, badInheritDiagnostics(file)...)

	sort.SliceStable(diagnostics, func(i, j int) bool {
		return rangeLess(diagnostics[i].Range, diagnostics[j].Range)
	})
	return diagnostics
}

// unusedBindingDiagnostics flags let bindings and let-scoped inherit entries
// that are never referenced. Function params, rec attrs, and plain attribute
// keys are deliberately never flagged, and names beginning with an underscore
// are treated as intentionally unused.
func unusedBindingDiagnostics(file *scopes.File) []syntax.Diagnostic {
	var diagnostics []syntax.Diagnostic
	for _, b := range file.UnusedBindings() {
		if !ReportsUnused(b) {
			continue
		}
		diagnostics = append(diagnostics, syntax.Diagnostic{
			Message:  fmt.Sprintf("unused binding %q", b.Name),
			Range:    b.NameRange,
			Code:     CodeUnusedBinding,
			Severity: syntax.SeverityWarning,
		})
	}
	return diagnostics
}

// ReportsUnused reports whether b is flagged when nothing refers to it.
func ReportsUnused(b *scopes.Binding) bool {
	if b.Var == nil || b.DefScope == nil || b.DefScope.Kind != scopes.ScopeLet {
		return false
	}
	if b.Kind != scopes.LetBinding && b.Kind != scopes.InheritEntry {
		return false
	}
	// A name defined more than once in the same let is a duplicate, reported by
	// the duplicate check.
	return !strings.HasPrefix(b.Name, "_") && len(b.Var.Defs) == 1
}

// badInheritDiagnostics flags bare `inherit name;` entries whose implied outer
// reference resolves to nothing and is not made uncertain by an enclosing
// `with`. The `inherit (expr) name;` form implies no such reference and is
// therefore never flagged.
func badInheritDiagnostics(file *scopes.File) []syntax.Diagnostic {
	var diagnostics []syntax.Diagnostic
	for _, ref := range file.References {
		if !ref.FromInherit || ref.Target != nil || ref.WithUncertain {
			continue
		}
		if _, _, ok := file.Dialect.Global(ref.Name); ok {
			// A builtin of another release, which DialectDiagnostics reports.
			continue
		}
		diagnostics = append(diagnostics, syntax.Diagnostic{
			Message:  fmt.Sprintf("inherit of undefined variable %q", ref.Name),
			Range:    ref.Range,
			Code:     CodeBadInherit,
			Severity: syntax.SeverityError,
		})
	}
	return diagnostics
}

// duplicateBindingDiagnostics reports each definition of a name that Nix rejects
// because the name is already defined. Sets with a syntax error are skipped, to
// avoid noise while the user is still typing.
func duplicateBindingDiagnostics(tree *syntax.Tree) []syntax.Diagnostic {
	if tree == nil {
		return nil
	}
	var diagnostics []syntax.Diagnostic
	for _, d := range attrset.Duplicates(tree) {
		diagnostics = append(diagnostics, syntax.Diagnostic{
			Message:  fmt.Sprintf("duplicate binding %q", strings.Join(d.Path, ".")),
			Range:    d.Name.Range(),
			Code:     CodeDuplicateBinding,
			Severity: syntax.SeverityError,
		})
	}
	return diagnostics
}

// rangeLess orders ranges by start position for stable diagnostic output.
func rangeLess(a, b syntax.Range) bool {
	if a.Start.Line != b.Start.Line {
		return a.Start.Line < b.Start.Line
	}
	return a.Start.Character < b.Start.Character
}

// TrackedFiles returns a path-keyed set of git-tracked files in workspace.
func TrackedFiles(workspace project.Workspace) map[string]bool {
	return trackedFiles(workspace)
}

// WorkspaceDiagnostics returns static diagnostics for every readable workspace
// file, keyed by file URI.
func WorkspaceDiagnostics(workspace project.Workspace, snapshot *vfs.Snapshot) map[string][]syntax.Diagnostic {
	diagnostics := make(map[string][]syntax.Diagnostic)
	if snapshot == nil {
		return diagnostics
	}

	for _, file := range workspace.Files {
		read, err := snapshot.ReadFile(file.Path)
		if err != nil {
			continue
		}
		tree, err := syntax.Parse(read.Content)
		if err != nil {
			continue
		}
		fileDiagnostics, err := FileDiagnostics(workspace, file.Path, tree)
		if err != nil || len(fileDiagnostics) == 0 {
			continue
		}
		diagnostics[file.URI] = fileDiagnostics
	}
	return diagnostics
}

// ShouldWarnUntracked reports whether edge triggers the flake untracked-import
// warning: a flake+git workspace, an existing but untracked .nix target inside
// the workspace root. The code-action handler reuses it to decide where the
// quick fix applies, so it must stay in lockstep with the diagnostic.
func ShouldWarnUntracked(workspace project.Workspace, edge importedges.Edge) bool {
	if !workspace.HasFlake || !workspace.HasGit || edge.GitTracked {
		return false
	}
	if edge.TargetPath == "" || filepath.Ext(edge.TargetPath) != ".nix" {
		return false
	}
	return withinRoot(workspace.Root, edge.TargetPath)
}

func trackedFiles(workspace project.Workspace) map[string]bool {
	tracked := make(map[string]bool, len(workspace.Files))
	for _, file := range workspace.Files {
		if file.GitTracked {
			tracked[file.Path] = true
		}
	}
	return tracked
}

func withinRoot(root, path string) bool {
	if root == "" || path == "" {
		return false
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "..")
}
