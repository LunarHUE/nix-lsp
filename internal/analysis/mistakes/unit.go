package mistakes

import (
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/units"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// UnknownUnits reports the names of systemd units in tree, the file at path, that are
// one typing mistake away from a unit of the workspace. See units.File.Typos for the
// other arguments and ask.
func UnknownUnits(tree *syntax.Tree, path string, file *units.File, workspace *units.Index, sameFlake func(path string) bool) (found []Finding, ask bool) {
	typos, ask := file.Typos(path, tree.Content(), workspace, sameFlake)
	for _, typo := range typos {
		at := typo.Ref.Range
		found = append(found, Finding{
			Diagnostic: syntax.Diagnostic{
				Message: "no file in the workspace defines the unit " + typo.Ref.Text + "; did you mean " + typo.Right + "?",
				Range:   at, Code: CodeUnknownUnit, Severity: syntax.SeverityWarning,
			},
			Title: "Change to '" + typo.Right + "'",
			Edits: []edit.Edit{{Start: tree.OffsetAt(at.Start), End: tree.OffsetAt(at.End), Text: typo.Right}},
		})
	}
	return found, ask
}
