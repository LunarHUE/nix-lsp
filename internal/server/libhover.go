package server

import (
	"context"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/libdoc"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/signature"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// callHover describes a name in nixpkgs' lib, a package builder, or an argument
// of a known function, or a name in a set of the workspace.
func (h *Handler) callHover(ctx context.Context, doc *document, file *scopes.File, pos syntax.Position) *Hover {
	name, ok := file.LibraryNameAt(doc.tree, pos)
	if !ok {
		if hover := h.argumentHover(ctx, doc, file, pos); hover != nil {
			return hover
		}
		return h.memberHover(ctx, doc, file, pos)
	}
	if name.Lib {
		return wrapValueHover(libMarkdown(file.Dialect, name.Path), name.Range)
	}
	return wrapValueHover(builderMarkdown(name.Path), name.Range)
}

// libMarkdown documents the name at path below lib. It returns "" when nothing
// is known about it.
func libMarkdown(d dialect.Dialect, path []string) string {
	entry, ok := libdoc.Lookup(path)
	if !ok {
		return ""
	}
	name := "lib." + strings.Join(path, ".")
	if entry.Kind == libdoc.Builtin {
		b, ok := dialect.LookupBuiltin(entry.Builtin)
		if !ok {
			return ""
		}
		if entry.Fallback {
			return strings.TrimSpace(nixFence(strings.Join(append([]string{name}, b.Args...), " ")) + "\n\n" + colorable(b.Doc()))
		}
		return builtinMarkdown(d, b, name)
	}
	if entry.Type == "" && entry.Doc == "" && entry.Signature == nil {
		return ""
	}
	if entry.Signature != nil {
		entry.Signature.Name = name
		name = entry.Signature.Header()
	}
	parts := []string{nixFence(name)}
	if entry.Type != "" {
		parts = append(parts, plainFence(entry.Type))
	}
	if entry.Doc != "" {
		parts = append(parts, smallHeadings(colorable(entry.Doc)))
	}
	return strings.Join(parts, "\n\n")
}

// libDialect returns the dialect to look up the builtin of entry in. Every Nix
// has one that lib has its own version of.
func libDialect(d dialect.Dialect, entry libdoc.Entry) dialect.Dialect {
	if entry.Fallback {
		return dialect.Dialect{}
	}
	return d
}

// builderMarkdown lists the attributes a package builder takes, or returns "".
func builderMarkdown(path []string) string {
	builder := libdoc.Builder(path)
	if builder == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(nixFence(builder.Header()) + "\n\n")
	if known, ok := packages.Wellknown(strings.Join(path, ".")); ok {
		b.WriteString(known.Description + "\n\n")
	}
	b.WriteString("Common attributes:\n")
	own, base := libdoc.OwnAttributes(strings.Join(path, "."))
	for _, f := range own {
		b.WriteString("\n- `" + f.Name + "`: " + f.Doc)
	}
	if base != "" {
		b.WriteString("\n\nIt also takes the attributes of `" + base + "`.")
	}
	return b.String()
}

// smallHeadings turns Markdown headings outside code into bold lines, because
// editors show headings in a hover very large.
func smallHeadings(doc string) string {
	lines := strings.Split(doc, "\n")
	fence := false
	for i, line := range lines {
		if signature.IsFence(line) {
			fence = !fence
		}
		if title := strings.TrimLeft(line, "#"); !fence && title != line && strings.HasPrefix(title, " ") {
			lines[i] = "**" + strings.TrimSpace(title) + "**"
		}
	}
	return strings.Join(lines, "\n")
}
