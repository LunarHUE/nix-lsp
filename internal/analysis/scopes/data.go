package scopes

import (
	"path"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// data.go recognizes the calls that read a JSON or TOML file.

// originText is the content of the file at Path. It never leaves the walker.
const originText OriginKind = -3

// data returns the origin of a function of nixpkgs or Nix applied to argument, if it
// reads a file.
func (w *originWalker) data(function Origin, argument syntax.Node) Origin {
	name := function.Name
	if function.Kind != OriginGlobal {
		p, _ := function.libPath()
		if len(p) == 2 && p[0] == "trivial" {
			p = p[1:]
		}
		if len(p) != 1 {
			return Origin{}
		}
		name = "lib." + p[0]
	}
	from, to := OriginPath, OriginData
	switch name {
	case "readFile":
		if !w.copies {
			return Origin{}
		}
		to = originText
	case "fromJSON", "fromTOML":
		from = originText
	case "lib.importJSON", "lib.importTOML":
	default:
		return Origin{}
	}
	inner := &originWalker{file: w.file, fuel: w.fuel, paths: true, copies: true}
	o := inner.settled(inner.origin(argument))
	if w.fuel = inner.fuel; w.fuel <= 0 || o.Kind != from {
		return Origin{}
	}
	return Origin{Kind: to, Path: o.Path, TOML: strings.HasSuffix(name, "TOML")}
}

// readerOfWith returns the origin of function if it is a name such as importJSON that
// `with lib;` provides.
func (w *originWalker) readerOfWith(function syntax.Node) Origin {
	switch syntax.Unwrap(function).Text() {
	case "importJSON", "importTOML", "fromJSON", "readFile":
		if env, name, ok := w.innermostWith(function); ok {
			return w.selectName(env, name)
		}
	}
	return Origin{}
}

// interpolated returns the path that `"${base}/text"` is a copy of. The copy has nothing
// around it.
func (w *originWalker) interpolated(expr syntax.Node) Origin {
	parts := expr.NamedChildrenWithComments()
	if len(parts) != 2 || parts[0].Kind() != "interpolation" || parts[1].Kind() != "string_fragment" {
		return Origin{}
	}
	text := parts[1].Text()
	if !strings.HasPrefix(text, "/") || strings.Contains(text+"/", "/../") {
		return Origin{}
	}
	o := w.settled(w.origin(parts[0].ChildByFieldName("expression")))
	if o.Kind != OriginPath {
		return Origin{}
	}
	return Origin{Kind: OriginPath, Path: path.Join(o.Path, text)}
}

// DataAt returns which part of a data file the name at pos stands for. It is not
// ok for the whole file.
func (f *File) DataAt(tree *syntax.Tree, pos syntax.Position) (o Origin, name Name, ok bool) {
	name, ok = NameAt(tree, pos)
	if !ok {
		return Origin{}, Name{}, false
	}
	w := newWalker(f)
	o = w.finish(w.selectFrom(name.Base, w.origin(name.Base), name.Path))
	return o, name, o.Kind == OriginData && len(o.Rest) > 0
}
