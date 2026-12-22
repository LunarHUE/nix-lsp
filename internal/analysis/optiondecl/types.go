package optiondecl

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// types.go words types as nixpkgs' own documentation does, so that a type from the
// source reads like one from the option list.

// optionType is a type of nixpkgs' lib.types.
type optionType struct {
	name string
	args []*thunk
	// text and class describe a type without arguments. The class says where the
	// text needs parentheses.
	text, class string
	// renamed says that `//` changed the type in a way that nothing describes.
	renamed bool
}

var simpleTypes = map[string]*optionType{}

func init() {
	for name, about := range map[string]string{
		"bool": "boolean", "boolByOr": "boolean (merged using or)", "int": "signed integer",
		"str": "string", "string": "string", "nonEmptyStr": "non-empty string",
		"singleLineStr": "(optionally newline-terminated) single-line string",
		"lines":         `strings concatenated with "\n"`, "commas": `strings concatenated with ","`,
		"envVar": `strings concatenated with ":"`,
		"path":   "absolute path", "externalPath": "absolute path not in the Nix store", "pathInStore": "path in the Nix store",
		"package": "package", "shellPackage": "package that can be used as a shell",
		"pkgs": "Nixpkgs package set", "float": "floating point number", "raw": "raw value",
		"anything": "anything", "unspecified": "unspecified value", "deferredModule": "module",
		"optionType": "optionType", "port": bits(16, 0, 65535),
		"ints.u8": bits(8, 0, 255), "ints.u16": bits(16, 0, 65535), "ints.u32": bits(32, 0, 4294967295),
		"ints.s8": bits(8, -128, 127), "ints.s16": bits(16, -32768, 32767), "ints.s32": bits(32, -2147483648, 2147483647),
	} {
		simpleTypes["types."+name] = &optionType{text: about, class: "noun"}
	}
	for name, about := range map[string]string{
		"ints.unsigned": "unsigned integer, meaning >=0", "ints.positive": "positive integer, meaning >0",
		"numbers.nonnegative": "nonnegative integer or floating point number, meaning >=0",
		"numbers.positive":    "positive integer or floating point number, meaning >0",
	} {
		simpleTypes["types."+name] = &optionType{text: about, class: "nonRestrictiveClause"}
	}
	simpleTypes["types.attrs"] = &optionType{text: "attribute set"}
	simpleTypes["types.number"] = &optionType{text: "signed integer or floating point number", class: "conjunction"}
}

// formats has the type that a function in pkgs.formats gives with its result.
var formats = map[string]string{"json": "JSON value", "yaml": "YAML 1.1 value", "yaml_1_1": "YAML 1.1 value", "yaml_1_2": "YAML 1.2 value", "toml": "TOML value"}

// renamedType is typ after `typ // changes`.
func (e *evaluator) renamedType(typ *optionType, changes value) *optionType {
	changed := *typ
	changed.renamed = true
	_, class := e.describe(known(typ))
	if s, ok := changes.(*set); ok && !s.open {
		if about, ok := e.exact(s.attrs["description"]); ok && about != "" {
			changed.text, changed.class, changed.renamed = strings.Join(strings.Fields(about), " "), class, false
		} else {
			changed.renamed = typ.renamed || s.attrs["description"] != nil
		}
	}
	return &changed
}

func bits(n int, low, high int64) string {
	sign := "unsigned"
	if low < 0 {
		sign = "signed"
	}
	return fmt.Sprintf("%d bit %s integer; between %d and %d (both inclusive)", n, sign, low, high)
}

// phrase words the type t inside another, in parentheses unless its class is one of
// these. It is "" for a type it cannot word.
func (e *evaluator) phrase(t *thunk, classes ...string) string {
	about, class := e.describe(t)
	if about == "" || slices.Contains(classes, class) {
		return about
	}
	return "(" + about + ")"
}

func (e *evaluator) describe(t *thunk) (about, class string) {
	typ, ok := e.force(t).(*optionType)
	if !ok || typ.renamed || e.depth >= evalDepth {
		return "", ""
	}
	leave, ok := e.enter(typ)
	if !ok {
		return "", ""
	}
	defer leave()
	e.depth++
	defer func() { e.depth-- }()
	if typ.text != "" {
		return typ.text, typ.class
	}
	last := typ.args[len(typ.args)-1]
	wrap := func(before, inner, class string) (string, string) {
		if inner == "" {
			return "", ""
		}
		return before + inner, class
	}
	switch typ.name {
	case "listOf":
		return wrap("list of ", e.phrase(last, "noun", "composite"), "composite")
	case "nonEmptyListOf":
		inner, class := wrap("non-empty (list of ", e.phrase(last, "noun", "composite"), "noun")
		if inner != "" {
			inner += ")"
		}
		return inner, class
	case "attrsOf":
		return wrap("attribute set of ", e.phrase(last, "noun", "composite"), "composite")
	case "lazyAttrsOf":
		return wrap("lazy attribute set of ", e.phrase(last, "noun", "composite"), "composite")
	case "functionTo":
		return wrap("function that evaluates to a(n) ", e.phrase(last, "noun", "composite"), "composite")
	case "nullOr":
		return wrap("null or ", e.phrase(last, "noun", "conjunction"), "conjunction")
	case "uniq", "unique":
		return e.describe(last)
	case "addCheck":
		return e.describe(typ.args[0])
	case "either":
		return e.eitherText(typ.args)
	case "oneOf":
		l, _ := e.force(last).(list)
		if len(l.items) == 0 || l.open {
			return "", ""
		}
		joined := l.items[0]
		for _, item := range l.items[1:] {
			joined = known(&optionType{name: "either", args: []*thunk{joined, item}})
		}
		return e.describe(joined)
	case "coercedTo":
		from, to := e.phrase(typ.args[0], "noun"), e.phrase(last, "noun")
		if from == "" || to == "" {
			return "", ""
		}
		return to + " or " + from + " convertible to it", ""
	case "enum":
		return e.enumText(last)
	case "strMatching":
		pattern, ok := e.exact(last)
		if ok {
			return "string matching the pattern " + pattern, "noun"
		}
	case "separatedString":
		if sep, ok := e.exact(last); ok {
			quoted, _ := json.Marshal(sep)
			return "strings concatenated with " + string(quoted), "noun"
		}
	case "ints.between", "numbers.between":
		low, ok := e.force(typ.args[0]).(constant)
		high, ok2 := e.force(last).(constant)
		if ok && ok2 {
			what := "integer"
			if typ.name == "numbers.between" {
				what = "integer or floating point number"
			}
			return fmt.Sprintf("%s between %s and %s (both inclusive)", what, low, high), "noun"
		}
	case "submodule", "submoduleWith":
		return e.submoduleText(last)
	}
	return "", ""
}

func (e *evaluator) eitherText(args []*thunk) (string, string) {
	left, class := e.describe(args[0])
	or := " or "
	switch class {
	case "nonRestrictiveClause":
		or = ", or "
	case "noun", "conjunction":
	default:
		left = "(" + left + ")"
	}
	right := e.phrase(args[1], "noun", "conjunction", "composite")
	if or == ", or " {
		right = e.phrase(args[1], "noun", "conjunction")
	}
	if left == "()" || left == "" || right == "" {
		return "", ""
	}
	return left + or + right, "conjunction"
}

func (e *evaluator) enumText(values *thunk) (string, string) {
	l, ok := e.force(values).(list)
	if !ok || l.open {
		return "", ""
	}
	var shown []string
	for _, item := range l.items {
		switch v := e.force(item).(type) {
		case text:
			if !v.exact {
				return "", ""
			}
			shown = append(shown, `"`+v.s+`"`)
		case constant:
			if v == "null" {
				v = "<null>"
			}
			shown = append(shown, string(v))
		default:
			return "", ""
		}
	}
	switch len(shown) {
	case 0:
		return "impossible (empty enum)", "noun"
	case 1:
		return "value " + shown[0] + " (singular enum)", "noun"
	}
	return "one of " + strings.Join(shown, ", "), "conjunction"
}

// submoduleText adds the type of the attributes that a submodule takes without
// declaring them.
func (e *evaluator) submoduleText(argument *thunk) (string, string) {
	for _, module := range e.modulesOf(argument) {
		free := module.attrs["freeformType"]
		if free == nil {
			continue
		}
		inner := e.phrase(free, "noun", "composite")
		if inner == "" {
			return "open submodule", ""
		}
		return "open submodule of " + inner, ""
	}
	return "submodule", ""
}
