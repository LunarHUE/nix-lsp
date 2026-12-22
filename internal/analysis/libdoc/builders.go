package libdoc

import (
	_ "embed"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/signature"
)

//go:embed builders.txt
var builders string

// Builder returns the package builder at path below the package set, or nil.
func Builder(path []string) *signature.Function {
	name := strings.Join(path, ".")
	formals := builderFormals(name)
	if formals == nil {
		return nil
	}
	return &signature.Function{Name: name, Params: []signature.Param{{
		Name: "attrs", Pattern: true, Open: true, Fixpoint: true, Partial: true, Formals: formals,
	}}}
}

func builderFormals(name string) []signature.Formal {
	formals, base := OwnAttributes(name)
	if base == "" {
		return formals
	}
	own := (&signature.Param{Formals: formals})
	inherited, _ := OwnAttributes(base)
	for _, f := range inherited {
		if own.Formal(f.Name) == nil {
			formals = append(formals, f)
		}
	}
	return formals
}

// OwnAttributes returns the attributes that the builder at a dotted path adds to
// those of the builder base, which is "" when there is none.
func OwnAttributes(name string) (own []signature.Formal, base string) {
	_, text, ok := strings.Cut(builders, "\n= "+name)
	if !ok || text[0] != ' ' && text[0] != '\n' {
		return nil, ""
	}
	text, _, _ = strings.Cut(text, "\n= ")
	base, text, _ = strings.Cut(text, "\n")
	for line := range strings.Lines(text) {
		if attr, doc, ok := strings.Cut(strings.TrimSpace(line), ": "); ok {
			attr, required := strings.CutPrefix(attr, "*")
			own = append(own, signature.Formal{Name: attr, Optional: !required, Doc: doc})
		}
	}
	return own, strings.TrimSpace(base)
}
