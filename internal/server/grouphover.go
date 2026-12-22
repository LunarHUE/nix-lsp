package server

import (
	"fmt"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// groupNames is how many names below a group its hover lists.
const groupNames = 6

// groupHover describes a set of NixOS options that has no documentation of its own,
// such as services.openssh. Any set can have a single name like that of a group, so
// for one name the file has to be a module.
func (h *Handler) groupHover(doc *document, pos syntax.Position) *Hover {
	path, r, ok := scopes.OptionPathAt(doc.tree, pos)
	if !ok || doc.isFlake() || len(path) == 1 && !h.isModule(doc, pos) {
		return nil
	}
	for _, view := range h.optionViews(doc.path) {
		if count, names := view.index.Group(view.path(path), groupNames); count > 0 {
			return wrapValueHover(groupMarkdown(path, count, names), r)
		}
	}
	return nil
}

func groupMarkdown(path []string, count int, names []string) string {
	noun := "options"
	if count == 1 {
		noun = "option"
	}
	text := fmt.Sprintf("**%s**\n\nA group of %d %s", packages.JoinAttr(path), count, noun)
	if len(names) == 0 {
		return text + "."
	}
	more := ""
	if len(names) > groupNames {
		names, more = names[:groupNames], ", ..."
	}
	return text + ": `" + strings.Join(names, "`, `") + "`" + more
}
