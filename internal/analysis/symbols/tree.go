package symbols

import "github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"

// Of calls add with the bindings of file that are symbols, and their names. Left
// out are arguments, names that a let or rec set inherits, and names that only
// evaluation can tell.
func Of(file *scopes.File, add func(name string, b *scopes.Binding)) {
	for _, b := range file.Bindings {
		switch b.Kind {
		case scopes.LetBinding, scopes.RecAttr, scopes.AttrBinding:
		default:
			continue
		}
		name := b.AttrPath
		if name == "" {
			name = b.Name
		}
		if name != "" && !b.Dynamic {
			add(name, b)
		}
	}
}
