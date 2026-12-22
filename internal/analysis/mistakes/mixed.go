package mistakes

import (
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/attrset"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// moduleKeys are the names a module may have next to `config` or `options`. The
// list is the one in nixpkgs' lib/modules.nix, plus `_module`: Nix rejects that
// too, but its message already names the cure.
var moduleKeys = map[string]bool{
	"_class": true, "_file": true, "key": true, "disabledModules": true, "imports": true,
	"options": true, "config": true, "meta": true, "freeformType": true, "_module": true,
}

// mixedModule reports option settings next to a top-level `config` or `options`.
// Either of the two makes Nix reject every other name there.
func (c *checker) mixedModule(tree *syntax.Tree) {
	if !c.options.Module || c.options.Data == nil {
		return
	}
	body := syntax.Unwrap(tree.Body())
	open, takesConfig := false, false
	for range maxHops {
		if body.Kind() != "function_expression" {
			break
		}
		if !body.ChildByFieldName("formals").ChildByFieldName("ellipses").IsZero() {
			open = true
		}
		if _, ok := c.configFormal(body); ok {
			takesConfig = true
		}
		body = syntax.Unwrap(body.ChildByFieldName("body"))
	}
	if !isAttrset(body) || body.HasError() {
		return
	}
	set := c.setOf(body)
	config, _ := set.Lookup([]string{"config"})
	declared, _ := set.Lookup([]string{"options"})
	trigger := "options"
	if config != nil {
		trigger = "config"
	} else if declared == nil {
		return
	}
	// Other formats have a `config` too, such as a host description that a
	// flake turns into modules. Only a module takes `config`, or takes `lib` and
	// declares options with it.
	if !open || !takesConfig && !c.declaresOption(declared) {
		return
	}

	var known []string
	var at syntax.Range
	var edits []edit.Edit
	safe := !set.Incomplete && body.Kind() == "attrset_expression"
	if config != nil {
		safe = safe && config.Set != nil && !config.Set.Incomplete
		for _, def := range config.Defs {
			safe = safe && !isRec(def.Value)
		}
	}
	for _, attr := range set.Attrs {
		c.steps++
		if moduleKeys[attr.Name] {
			continue
		}
		if c.setsOption(attr, []string{attr.Name}) {
			if len(known) == 0 {
				at = attr.Defs[0].Name.Range()
			}
			known = append(known, attr.Name)
		}
		if config != nil {
			// The two definitions may not merge, so leave that to the user.
			if both, _ := config.Set.Lookup([]string{attr.Name}); both != nil {
				safe = false
			}
		}
		for _, def := range attr.Defs {
			if _, ok := def.Entry.EditTarget(); !ok || def.Entry.Kind() != "binding" {
				safe = false
				continue
			}
			// `config.a = 1;` is the same as `config = { a = 1; };` and leaves the
			// rest of the file alone.
			start := def.Entry.StartByte()
			edits = append(edits, edit.Edit{Start: start, End: start, Text: "config."})
		}
	}
	if len(known) == 0 {
		return
	}
	if !safe {
		edits = nil
	}
	c.report(at, CodeMixedModule,
		"This module has a top-level `"+trigger+"`, so Nix rejects "+quoteList(known)+" next to it. Settings must go inside `config = { ... };`.",
		syntax.SeverityError, "Move the settings into `config`", edits)
}

// optionMakers are the lib functions that declare an option.
var optionMakers = map[string]bool{"mkOption": true, "mkEnableOption": true, "mkPackageOption": true}

// declaresOption reports whether attr, a literal `options` set, declares an
// option anywhere in it.
func (c *checker) declaresOption(attr *attrset.Attr) bool {
	if attr == nil {
		return false
	}
	for _, def := range attr.Defs {
		c.steps++
		if function, args := head(syntax.Unwrap(def.Value)); args > 0 && optionMakers[lastName(function)] {
			return true
		}
	}
	return attr.Set != nil && slices.ContainsFunc(attr.Set.Attrs, c.declaresOption)
}

// setsOption reports whether attr at path sets a documented option. A name such
// as `system` or `i18n` alone proves nothing, since data files use them too.
func (c *checker) setsOption(attr *attrset.Attr, path []string) bool {
	c.steps++
	if _, ok := c.options.Data.Type(path); ok {
		return true
	}
	return attr.Set != nil && len(path) < maxHops && slices.ContainsFunc(attr.Set.Attrs, func(child *attrset.Attr) bool {
		return c.setsOption(child, append(path, child.Name))
	})
}

func isRec(value syntax.Node) bool {
	return parens(value).Kind() == "rec_attrset_expression"
}

// maxNamed is how many names a message lists before it says "and more".
const maxNamed = 3

// quoteList writes names as "`a`, `b` and `c`", or "`a`, `b`, `c` and more".
func quoteList(names []string) string {
	last := len(names) - 1
	if len(names) > maxNamed {
		return "`" + strings.Join(names[:maxNamed], "`, `") + "` and more"
	}
	if last == 0 {
		return "`" + names[0] + "`"
	}
	return "`" + strings.Join(names[:last], "`, `") + "` and `" + names[last] + "`"
}
