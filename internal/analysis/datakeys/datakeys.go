// Package datakeys finds reads of keys that a JSON or TOML file does not have.
package datakeys

import (
	"bytes"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datafile"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/diag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/editdist"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// CodeMissingDataKey is on a key that is not in the JSON or TOML file it is read from.
const CodeMissingDataKey = "missing-data-key"

// Applies reports whether a file with content can have a read of a data
// file. It is much cheaper than scopes.File.DataReads.
func Applies(content []byte) bool {
	for _, name := range []string{"importJSON", "importTOML", "fromJSON", "fromTOML"} {
		if bytes.Contains(content, []byte(name)) {
			return true
		}
	}
	return false
}

// Check reports the reads of keys that do not exist. open returns the file of an origin, or
// nil if Nix may see another one or none.
func Check(tree *syntax.Tree, names *scopes.File, reads []scopes.DataRead, open func(scopes.Origin) *datafile.File) []diag.Published {
	if tree.Root().HasError() {
		return nil
	}
	var doubts *scopes.DataDoubts
	var findings []diag.Finding
	for _, read := range reads {
		file := open(read.From)
		if file == nil || !file.Complete {
			continue
		}
		full := slices.Clone(read.From.Rest)
		for _, name := range read.Names {
			full = append(full, name.Text)
		}
		found := file.Find(full)
		at := len(full) - len(found.Missing) - len(read.From.Rest)
		if len(found.Missing) == 0 || at < 0 || found.Value.Kind != datafile.Set {
			continue // at < 0: the read that From comes from fails first
		}
		if doubts == nil {
			doubts = names.DataDoubts(tree)
		}
		if doubts.Names[found.Missing[0]] || doubts.Files[read.From.Path] {
			continue
		}
		spelled := make([]string, len(read.From.Rest)+at+1)
		for i := range spelled {
			spelled[i] = syntax.QuoteAttr(full[i])
		}
		message := fmt.Sprintf("`%s` is not in %s", strings.Join(spelled, "."), path.Base(read.From.Path))
		var fixes []string
		for _, k := range found.Value.Keys {
			// Every name of one or two letters is one slip away from another.
			if len(k.Name) > 2 && editdist.OneMistake(found.Missing[0], k.Name) {
				fixes = append(fixes, syntax.QuoteAttr(k.Name))
			}
		}
		if len(fixes) > 3 {
			fixes = nil // they are names of a kind, such as a1 and a2
		}
		if len(fixes) > 0 {
			message += ". Did you mean `" + strings.Join(fixes, "` or `") + "`?"
		}
		findings = append(findings, diag.New(read.Names[at].Range, syntax.SeverityWarning, CodeMissingDataKey, message, fixes...))
	}
	return diag.Publish(tree, func() *diag.Guards { return diag.GuardsOf(tree) }, findings)
}
