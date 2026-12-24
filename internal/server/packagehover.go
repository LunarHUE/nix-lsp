package server

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// packageHoverWait is how long a hover waits for the package data to download. That
// takes a few seconds and happens once per channel, and the editor shows that the
// hover is loading.
const packageHoverWait = 10 * time.Second

// packageHover answers a package-version hover for a nixpkgs attribute named in
// any workspace .nix file: after `pkgs.` or another name for it, in or from an
// `inherit (pkgs)`, and under a `with pkgs;`. It shows the package's name, version and
// description, and the channel that the data is from. Below a package, such as on
// `jq.dev`, it shows the package. Names that are no package, such as `runCommand`,
// come from the well-known table, which needs no data. It returns nil when the data is
// off or nothing knows the name.
func (h *Handler) packageHover(ctx context.Context, doc *document, file *scopes.File, pos syntax.Position) *Hover {
	name, ok := file.PackageNameAt(doc.tree, pos)
	other := ""
	if !ok {
		if name, other, ok = file.OtherPackageNameAt(doc.tree, pos); !ok {
			return nil
		}
		other = codeSpan(other)
	}
	hover := func(text string) *Hover { return wrapValueHover(text, name.Range) }
	attr := strings.Join(name.Path, ".")
	known, isKnown := packages.Wellknown(attr)
	// Only now, so that a hover on something else does not load the packages.
	f := doc.snap.flakeOf(doc.path)
	var data *dataset.Snapshot[*packages.Index]
	if name.Input != "" {
		wait := packageHoverWait
		if isKnown {
			wait = 0 // the table is enough
		}
		waiting, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		if data = h.inputPackagesWait(waiting, f, name.Input); data == nil {
			if other = codeSpan(name.Input); name.Input == scopes.OtherNixpkgs {
				other = setText(name)
			}
		}
	}
	if data == nil {
		data = h.packagesFor(f)
	}
	if data == nil {
		if isKnown {
			return hover(known.Markdown())
		}
		ctx, cancel := context.WithTimeout(ctx, packageHoverWait)
		defer cancel()
		var id dataset.ID
		var err error
		if data, id, err = h.packagesWait(ctx, doc.path, f); err != nil {
			return hover(noPackagesMarkdown(attr, id.Channel, err))
		}
		if data == nil {
			return nil
		}
	}
	pkg, below := lookupPackage(data.Index, name.Path)
	if pkg == nil || len(below) > 0 && isKnown {
		// These are not derivations, so the data does not have them.
		if isKnown {
			return hover(known.Markdown())
		}
		return nil
	}
	text := ""
	if len(below) > 0 {
		text = codeSpan(packages.JoinAttr(below)) + " of "
	}
	if other != "" {
		described := *pkg
		described.Version = ""
		text += described.Markdown() + "\n\n*" + other + " can be another nixpkgs than the project's, so nixls does not know the version*"
	} else {
		text += packageHoverMarkdown(pkg, data.ID.Channel)
	}
	return hover(text)
}

// setText is how the file spells the package set of name.
func setText(name scopes.Name) string {
	if base := syntax.Unwrap(name.Base); len(name.Path) > 0 && base.Kind() == "variable_expression" && base.Range() != name.Range {
		return codeSpan(base.Text())
	}
	return "This set"
}

// lookupPackage finds the package that path names or leads into, and the names below it.
func lookupPackage(index *packages.Index, path []string) (pkg *packages.Doc, below []string) {
	for n := len(path); n > 0; n-- {
		if pkg, ok := index.Lookup(path[:n]); ok {
			return pkg, slices.Clip(path[n:])
		}
	}
	return nil, nil
}

// noPackagesMarkdown says why a package has no description. An empty hover would look
// as if nixls did not work.
func noPackagesMarkdown(attr, channel string, err error) string {
	of := ""
	if channel != "" {
		of = " for " + channel
	}
	why := "nixls could not download the package data" + of + ". It will try again."
	if !errors.Is(err, dataset.ErrUnavailable) {
		why = "nixls is still downloading the package data" + of + ". Hover again in a moment."
	}
	return "**" + attr + "**\n\n*" + why + "*"
}

// packageHoverMarkdown renders a package Doc plus, when channel is not "", a
// provenance line that keeps channel data from being read as evaluated truth.
func packageHoverMarkdown(doc *packages.Doc, channel string) string {
	value := doc.Markdown()
	if channel != "" {
		value += "\n\n*" + channel + " channel data — an overlay may change the actual version*"
	}
	return value
}
