package optiondecl

import (
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// library.go has the functions of Nix and nixpkgs that option declarations are built
// with. A call of any other function is unknown.

// arity says how many arguments a function takes. The wrappers of the module system
// are not here, scopes.ModuleWrapper knows them.
var arity = map[string]int{
	"mkOption": 1, "mkEnableOption": 1, "mkPackageOption": 3,
	"mdDoc": 1, "literalExpression": 1, "literalExample": 1, "literalMD": 1,
	"optionalAttrs": 2, "recursiveUpdate": 2, "setAttrByPath": 2, "genAttrs": 2,
	"mapAttrs": 2, "mapAttrs'": 2, "mapAttrsToList": 2, "listToAttrs": 1,
	"nameValuePair": 2, "attrNames": 1, "removeAttrs": 2, "mergeAttrsList": 1,
	"map": 2, "optional": 2, "optionals": 2, "singleton": 1, "toList": 1,
	"splitString": 2, "concatStringsSep": 2, "toString": 1, "id": 1,
	"foldl'": 3, "import": 1, "importApply": 2, "callPackage": 2, "callPackageWith": 3,

	"types.listOf": 1, "types.nonEmptyListOf": 1, "types.attrsOf": 1, "types.lazyAttrsOf": 1,
	"types.nullOr": 1, "types.either": 2, "types.oneOf": 1, "types.enum": 1,
	"types.functionTo": 1, "types.uniq": 1, "types.unique": 2, "types.addCheck": 2,
	"types.coercedTo": 3, "types.strMatching": 1, "types.separatedString": 1,
	"types.submodule": 1, "types.submoduleWith": 1, "types.ints.between": 2, "types.numbers.between": 2,
}

func init() {
	for _, name := range scopes.ModuleWrappers() {
		before, _ := scopes.ModuleWrapper(name)
		arity[name] = before + 1
	}
}

// globalNames are the functions that need no lib or builtins in front.
var globalNames = map[string]bool{"map": true, "removeAttrs": true, "toString": true, "import": true}

// libSets are the parts of lib that also have functions which lib has directly.
var libSets = map[string]bool{
	"options": true, "modules": true, "attrsets": true, "lists": true,
	"strings": true, "trivial": true, "types": true, "types.ints": true, "types.numbers": true,
}

// library returns the value at path in nixpkgs' lib.
func library(path []string) value {
	at := path
	if len(at) == 2 && libSets[at[0]] && at[0] != "types" {
		at = at[1:]
	}
	name := strings.Join(at, ".")
	if arity[name] > 0 {
		return native{name: name}
	}
	if t := simpleTypes[name]; t != nil {
		return t
	}
	if name == "extend" {
		// The result is lib with more in it.
		return native{name: "extend"}
	}
	return outside{path: path, lib: true}
}

func (e *evaluator) native(name string, args []*thunk) value {
	last := args[len(args)-1]
	if _, ok := scopes.ModuleWrapper(name); ok {
		if name != "mkMerge" {
			return e.force(last)
		}
		l, ok := e.force(last).(list)
		if !ok {
			return nil
		}
		merged := e.mergeAll(l.items)
		if s, ok := merged.(*set); ok {
			s.open = s.open || l.open
		}
		return merged
	}
	if rest, ok := strings.CutPrefix(name, "types."); ok {
		return &optionType{name: rest, args: args}
	}
	switch name {
	case "mkOption":
		s, ok := e.force(last).(*set)
		if !ok {
			return &set{open: true, option: true}
		}
		return &set{attrs: s.attrs, open: s.open, rest: s.rest, option: true}
	case "mkEnableOption":
		about, _ := e.force(last).(text)
		if about.s == "" {
			about.s = "…"
		}
		return declared(map[string]value{
			"type": simpleTypes["types.bool"], "default": constant("false"), "example": constant("true"),
			"description": text{"Whether to enable " + about.s + ".", about.exact},
		})
	case "mkPackageOption":
		return e.packageOption(args)
	case "mdDoc", "id":
		return e.force(last)
	case "extend":
		return outside{lib: true}
	case "literalExpression", "literalExample", "literalMD":
		t, ok := e.force(last).(text)
		if !ok {
			return nil
		}
		return markup{t, name == "literalMD"}
	case "import", "importApply":
		file, ok := e.force(args[0]).(filePath)
		if !ok {
			return importedLib(args[0])
		}
		if v := e.load(string(file)); name == "importApply" {
			return e.apply(v, last)
		} else {
			return v
		}
	case "callPackage", "callPackageWith":
		file, ok := e.force(args[len(args)-2]).(filePath)
		if !ok {
			return nil
		}
		// The function gets what it asks for from a set that nobody knows.
		filled := &set{rest: outside{}}
		if given, ok := e.force(last).(*set); ok {
			filled.attrs = given.attrs
		}
		return e.apply(e.load(string(file)), known(filled))
	case "toString":
		switch v := e.force(last).(type) {
		case text:
			return v
		case constant:
			if v != "true" && v != "false" && v != "null" {
				return text{string(v), true}
			}
		}
		return nil
	case "splitString":
		sep, ok := e.exact(args[0])
		s, ok2 := e.exact(last)
		if !ok || !ok2 {
			return nil
		}
		return textList(strings.Split(s, sep))
	case "concatStringsSep":
		sep, ok := e.exact(args[0])
		parts, ok2 := e.texts(last)
		if !ok || !ok2 {
			return nil
		}
		return text{strings.Join(parts, sep), true}
	}
	return e.collection(name, args)
}

// callsFiles reports whether a function with this name can be callPackage or one that
// works like it.
func callsFiles(name string) bool { return strings.HasPrefix(name, "call") }

// importedLib is the value of `import <nixpkgs/lib>`.
func importedLib(argument *thunk) value {
	if syntax.Unwrap(argument.node).Text() == "<nixpkgs/lib>" {
		return outside{lib: true}
	}
	return nil
}

// collection evaluates the functions on lists and sets.
func (e *evaluator) collection(name string, args []*thunk) value {
	last := args[len(args)-1]
	switch name {
	case "singleton":
		return list{items: args}
	case "toList":
		if l, ok := e.force(last).(list); ok {
			return l
		}
		return list{items: args}
	case "optional", "optionals":
		on := e.force(args[0])
		if on == constant("false") {
			return list{}
		}
		items := list{items: args[1:]}
		if name == "optionals" {
			items, _ = e.force(last).(list)
		}
		items.open = items.open || on == nil
		return items
	case "map":
		l, ok := e.force(last).(list)
		if !ok {
			return nil
		}
		out := list{open: l.open}
		for _, item := range l.items {
			out.items = append(out.items, known(e.apply(e.force(args[0]), item)))
		}
		return out
	case "foldl'":
		l, ok := e.force(last).(list)
		if !ok || l.open {
			return nil
		}
		result := args[1]
		for _, item := range l.items {
			result = known(e.apply(e.apply(e.force(args[0]), result), item))
		}
		return e.force(result)
	case "mergeAttrsList":
		l, _ := e.force(last).(list)
		var result value = &set{attrs: map[string]*thunk{}, open: l.open}
		for _, item := range l.items {
			result = e.update(result, e.force(item))
		}
		return result
	case "optionalAttrs":
		s, ok := e.force(last).(*set)
		switch on := e.force(args[0]); {
		case on == constant("false"):
			return &set{}
		case on == constant("true") || !ok:
			return e.force(last)
		}
		out := &set{attrs: map[string]*thunk{}, open: s.open, option: s.option}
		for name, t := range s.attrs {
			out.attrs[name] = unsureOf(t)
		}
		return out
	case "recursiveUpdate":
		return e.mergeAll(args)
	case "setAttrByPath":
		names, ok := e.texts(args[0])
		if !ok {
			return nil
		}
		for _, name := range slices.Backward(names) {
			last = known(&set{attrs: map[string]*thunk{name: last}})
		}
		return e.force(last)
	case "nameValuePair":
		return &set{attrs: map[string]*thunk{"name": args[0], "value": last}}
	case "genAttrs":
		l, ok := e.force(args[0]).(list)
		out := &set{attrs: map[string]*thunk{}, open: !ok || l.open}
		for _, item := range l.items {
			if name, ok := e.exact(item); ok {
				out.attrs[name] = known(e.apply(e.force(last), item))
			} else {
				out.open = true
			}
		}
		return out
	case "listToAttrs":
		l, ok := e.force(last).(list)
		return e.pairs(l.items, !ok || l.open)
	}
	return e.overSet(name, args)
}

// overSet evaluates the functions that take a set last.
func (e *evaluator) overSet(name string, args []*thunk) value {
	if name == "removeAttrs" {
		return e.without(e.force(args[0]), args[1])
	}
	s, ok := e.force(args[len(args)-1]).(*set)
	if !ok {
		return nil
	}
	var items []*thunk
	out := &set{attrs: map[string]*thunk{}, open: s.open || s.rest != nil}
	for _, name1 := range sortedNames(s) {
		key := known(text{name1, true})
		if name == "attrNames" {
			items = append(items, key)
			continue
		}
		v := known(e.apply(e.apply(e.force(args[0]), key), s.attrs[name1]))
		out.attrs[name1] = v
		items = append(items, v)
	}
	switch name {
	case "attrNames", "mapAttrsToList":
		return list{items: items, open: out.open}
	case "mapAttrs'":
		return e.pairs(items, out.open)
	}
	return out
}

func (e *evaluator) without(v value, names *thunk) value {
	s, ok := v.(*set)
	removed, all := e.texts(names)
	if !ok || !all {
		return nil
	}
	out := *s
	out.attrs = map[string]*thunk{}
	for name, t := range s.attrs {
		if !slices.Contains(removed, name) {
			out.attrs[name] = t
		}
	}
	return &out
}

// pairs makes a set of `{ name, value }` items.
func (e *evaluator) pairs(items []*thunk, open bool) value {
	out := &set{attrs: map[string]*thunk{}, open: open}
	for _, item := range items {
		pair, _ := e.force(item).(*set)
		if pair == nil || pair.attrs["value"] == nil {
			out.open = true
			continue
		}
		if name, ok := e.exact(pair.attrs["name"]); ok {
			out.attrs[name] = pair.attrs["value"]
		} else {
			out.open = true
		}
	}
	return out
}

// exact returns the value of t if it is a string that is known in full.
func (e *evaluator) exact(t *thunk) (string, bool) {
	s, ok := e.force(t).(text)
	return s.s, ok && s.exact
}

func (e *evaluator) texts(t *thunk) ([]string, bool) {
	l, ok := e.force(t).(list)
	if !ok || l.open {
		return nil, false
	}
	var out []string
	for _, item := range l.items {
		s, ok := e.exact(item)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func textList(items []string) value {
	var out list
	for _, item := range items {
		out.items = append(out.items, known(text{item, true}))
	}
	return out
}

// declared returns an option with these fields.
func declared(fields map[string]value) value {
	s := &set{attrs: map[string]*thunk{}, option: true}
	for name, v := range fields {
		s.attrs[name] = known(v)
	}
	return s
}

// packageOption is `mkPackageOption pkgs name { ... }`.
func (e *evaluator) packageOption(args []*thunk) value {
	names := func(t *thunk) ([]string, bool) {
		if s, ok := e.exact(t); ok {
			return []string{s}, true
		}
		return e.texts(t)
	}
	path, ok := names(args[1])
	given, _ := e.force(args[2]).(*set)
	if !ok || len(path) == 0 || given == nil || given.open {
		return declared(map[string]value{"type": simpleTypes["types.package"], "default": nil, "description": nil})
	}
	fields := map[string]value{"type": simpleTypes["types.package"]}
	about := text{"The " + path[len(path)-1] + " package to use.", true}
	if more, ok := e.force(given.attrs["extraDescription"]).(text); ok && more.s != "" {
		about = text{about.s + " " + more.s, more.exact}
	}
	fields["description"] = about
	nullable := e.force(given.attrs["nullable"]) == constant("true")
	if nullable {
		fields["type"] = &optionType{name: "nullOr", args: []*thunk{known(simpleTypes["types.package"])}}
	}
	from := "pkgs"
	if s, ok := e.exact(given.attrs["pkgsText"]); ok {
		from = s
	}
	fallback := given.attrs["default"]
	switch {
	case fallback != nil && e.force(fallback) == constant("null"):
		if nullable {
			fields["default"] = constant("null")
		}
	case fallback != nil:
		if path, ok = names(fallback); !ok {
			fields["default"] = nil
			break
		}
		fallthrough
	default:
		fields["default"] = markup{text: text{attrPathText(from, path), true}}
	}
	if example := given.attrs["example"]; example != nil {
		fields["example"] = nil
		if path, ok := names(example); ok {
			fields["example"] = markup{text: text{attrPathText(from, path), true}}
		} else if m, ok := e.force(example).(markup); ok {
			fields["example"] = m
		}
	}
	return declared(fields)
}

func attrPathText(base string, path []string) string {
	for _, name := range path {
		base += "." + syntax.QuoteAttr(name)
	}
	return base
}
