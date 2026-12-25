package outputs

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// library.go evaluates the strings, conditions and library functions that decide which
// names a set has. What it cannot tell stays unknown.

// arity has the functions that library knows.
var arity = map[string]int{
	"abort": 1, "attrNames": 1, "attrValues": 1, "concatLists": 1, "concatMap": 2,
	"eachDefaultSystem": 1, "eachDefaultSystemMap": 1, "eachSystem": 2, "eachSystemMap": 2,
	"elem": 2, "filter": 2, "filterAttrs": 2, "flatten": 1, "foldl": 3, "foldl'": 3,
	"genAttrs": 2, "hasPrefix": 2, "hasSuffix": 2, "import": 1, "isAttrs": 1,
	"isDerivation": 1, "listToAttrs": 1, "map": 2, "mapAttrs": 2, "mapAttrs'": 2,
	"mapAttrsToList": 2, "mergeAttrsList": 1, "mkFlake": 2, "nameValuePair": 2,
	"optional": 2, "optionalAttrs": 2, "optionals": 2, "readDir": 1,
	"recursiveUpdate": 2, "removeAttrs": 2, "throw": 1,
}

// library returns the result of a known library function. The name is enough to
// recognize one, because nothing in the files that were read defines it.
func (w *walker) library(f value) value {
	args := f.args
	n, known := arity[f.name]
	switch {
	case !known:
		return value{kind: outsideValue}
	case len(args) < n:
		return f
	}
	switch f.name {
	case "import":
		if path := w.open(args[0]); path.kind == pathValue {
			path.kind = fileValue
			return path
		}
	case "throw", "abort":
		return value{kind: neverValue}
	case "eachDefaultSystem":
		return value{kind: eachSystemValue, args: []value{{}, args[0]}}
	case "eachDefaultSystemMap":
		return value{kind: mappedValue, args: []value{{}, args[0]}}
	case "eachSystem":
		return value{kind: eachSystemValue, args: args}
	case "genAttrs", "eachSystemMap":
		return value{kind: mappedValue, args: args}
	case "recursiveUpdate":
		return value{kind: deepValue, args: args}
	case "mkFlake":
		// Only flake-parts takes the inputs first and then a module.
		if hits, _ := w.step(args[0], "inputs"); len(hits) == 1 {
			return value{kind: moduleValue, args: args[1:]}
		}
		return value{}
	case "optionalAttrs":
		switch is, known := w.boolean(args[0]); {
		case !known:
			return value{kind: maybeValue, args: args[1:]}
		case is:
			return args[1]
		}
		return value{kind: attrListValue, args: []value{{kind: listValue}}}
	case "mapAttrs":
		return value{kind: mapAttrsValue, args: args}
	case "filterAttrs":
		return value{kind: filterValue, args: args}
	case "removeAttrs":
		return value{kind: removeValue, args: args}
	case "listToAttrs":
		return value{kind: attrListValue, args: args}
	case "mapAttrs'":
		return value{kind: attrListValue, args: []value{w.mapEntries(args[0], args[1])}}
	case "nameValuePair":
		return value{kind: pairValue, args: args}
	case "foldl", "foldl'":
		elements, others := w.list(args[2])
		if len(others) > 0 {
			return value{}
		}
		result := args[1]
		for _, element := range elements {
			result = call(call(args[0], result), element)
		}
		return result
	case "mergeAttrsList":
		elements, others := w.list(args[0])
		if len(others) > 0 {
			return value{}
		}
		result := value{kind: attrListValue, args: []value{{kind: listValue}}}
		for _, element := range elements {
			result = value{kind: updateValue, args: []value{result, element}}
		}
		return result
	case "readDir":
		if path := w.open(args[0]); path.kind == pathValue && path.file.path != "" && w.readDir != nil {
			return value{kind: folderValue, name: path.file.path}
		}
		return value{}
	case "elem":
		var name string
		name, known = w.text(args[0])
		if known {
			return truthOf(w.holds(args[1], name))
		}
		return value{}
	case "hasPrefix", "hasSuffix":
		part, ok := w.text(args[0])
		text, all := w.text(args[1])
		if !ok || !all {
			return value{}
		}
		if f.name == "hasPrefix" {
			return truth(strings.HasPrefix(text, part))
		}
		return truth(strings.HasSuffix(text, part))
	case "isAttrs":
		return truthOf(w.isSet(args[0]))
	case "isDerivation":
		is, known := w.isSet(args[0])
		if is {
			hits, all := w.step(args[0], "type")
			is, known = false, all && len(hits) == 0
		}
		return truthOf(is, known)
	default:
		return w.listFunction(f.name, args)
	}
	return value{kind: outsideValue}
}

// listFunction returns the results that are lists.
func (w *walker) listFunction(name string, args []value) value {
	list := value{kind: listValue}
	join := func(inner value, maybe bool) {
		elements, others := w.list(inner)
		if maybe {
			others = slices.Concat(others, elements)
		} else {
			list.args = append(list.args, elements...)
		}
		list.others = append(list.others, others...)
	}
	switch name {
	case "attrNames":
		names, complete := w.entries(args[0])
		slices.Sort(names)
		for _, name := range names {
			list.args = append(list.args, text(name))
		}
		if !complete {
			list.others = []value{anyText}
		}
	case "attrValues":
		return w.mapEntries(value{}, args[0])
	case "mapAttrsToList":
		return w.mapEntries(args[0], args[1])
	case "map":
		elements, others := w.list(args[1])
		for _, element := range elements {
			list.args = append(list.args, call(args[0], element))
		}
		for _, element := range others {
			list.others = append(list.others, call(args[0], element))
		}
	case "filter":
		elements, others := w.list(args[1])
		for _, element := range elements {
			if is, known := w.boolean(call(args[0], element)); is {
				list.args = append(list.args, element)
			} else if !known {
				list.others = append(list.others, element)
			}
		}
		list.others = append(list.others, others...)
	case "optional", "optionals":
		is, known := w.boolean(args[0])
		if is || !known {
			inner := args[1]
			if name == "optional" {
				inner = value{kind: listValue, args: args[1:]}
			}
			join(inner, !known)
		}
	case "concatMap":
		elements, others := w.list(args[1])
		for _, element := range elements {
			join(call(args[0], element), false)
		}
		for _, element := range others {
			join(call(args[0], element), true)
		}
	case "concatLists":
		elements, others := w.list(args[0])
		for _, element := range elements {
			join(element, false)
		}
		for _, element := range others {
			join(element, true)
		}
	case "flatten":
		elements, others := w.list(args[0])
		for _, element := range elements {
			switch element = w.open(element); {
			case isList(element):
				join(w.listFunction("flatten", []value{element}), false)
			case element.kind == unknownValue || element.kind == outsideValue:
				list.others = append(list.others, value{})
			default:
				list.args = append(list.args, element)
			}
		}
		if len(others) > 0 {
			list.others = append(list.others, value{})
		}
	}
	if w.fuel <= 0 {
		return value{}
	}
	return list
}

// mapEntries applies f to every name and value of set. Without f it returns the values.
func (w *walker) mapEntries(f, set value) value {
	apply := func(name, v value) value {
		if f.kind == unknownValue {
			return v
		}
		return call(call(f, name), v)
	}
	list := value{kind: listValue}
	names, complete := w.entries(set)
	for _, name := range names {
		list.args = append(list.args, apply(text(name), w.selectName(set, name)))
	}
	if !complete {
		list.others = []value{apply(anyText, value{})}
	}
	return list
}

func isList(v value) bool {
	return v.kind == listValue || v.kind == unknownValue && (v.node.Kind() == "list_expression" ||
		v.node.Kind() == "binary_expression" && v.node.ChildByFieldName("operator").Text() == "++")
}

// list returns the elements of a list. If it can have more, others has what those can
// look like, each any number of times.
func (w *walker) list(v value) (elements, others []value) {
	for rest := []value{v}; len(rest) > 0; {
		v := w.open(rest[len(rest)-1])
		rest = rest[:len(rest)-1]
		switch {
		case v.kind == listValue:
			elements, others = append(elements, v.args...), append(others, v.others...)
		case !isList(v):
			others = append(others, value{})
		case v.node.Kind() == "list_expression":
			for _, node := range v.node.NamedChildren() {
				elements = append(elements, lazy(node, v.env))
			}
		default:
			rest = append(rest, lazy(v.node.ChildByFieldName("right"), v.env), lazy(v.node.ChildByFieldName("left"), v.env))
		}
	}
	return elements, others
}

// elements returns the elements of a list, or of several joined with `++`.
func (w *walker) elements(list value) (elements []value, complete bool) {
	elements, others := w.list(list)
	return elements, len(others) == 0
}

// entries returns the names in a set. complete is false if it can have more.
func (w *walker) entries(v value) (names []string, complete bool) {
	if v = w.open(v); w.fuel <= 0 {
		return nil, false
	}
	w.fuel--
	add := func(more []string) {
		for _, name := range more {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	switch v.kind {
	case setValue:
		for _, attr := range v.set.Attrs {
			names = append(names, attr.Name)
		}
		complete = !v.set.Broken()
		w.computed(v, func(path []syntax.Node, _ syntax.Node) {
			if parts := w.nameParts(path[0], v.env); len(parts) == 1 {
				add(parts)
			} else {
				complete = false
			}
		})
		return names, complete
	case tailValue:
		parts := w.nameParts(v.tail[0], v.env)
		if len(parts) == 1 {
			return parts, true
		}
	case updateValue, deepValue:
		left, all := w.entries(v.args[0])
		right, both := w.entries(v.args[1])
		add(left)
		add(right)
		return names, all && both
	case mapAttrsValue:
		return w.entries(v.args[1])
	case filterValue:
		all, complete := w.entries(v.args[1])
		for _, name := range all {
			if hits, known := w.step(v, name); len(hits) > 0 && !maybes(hits) {
				names = append(names, name)
			} else if !known || len(hits) > 0 {
				complete = false
			}
		}
		return names, complete
	case removeValue:
		all, complete := w.entries(v.args[0])
		for _, name := range all {
			if gone, known := w.holds(v.args[1], name); !known {
				complete = false
			} else if !gone {
				names = append(names, name)
			}
		}
		return names, complete
	case attrListValue:
		elements, others := w.list(v.args[0])
		complete = len(others) == 0
		for _, element := range elements {
			if name, ok := w.text(w.selectName(element, "name")); ok {
				add([]string{name})
			} else {
				complete = false
			}
		}
		return names, complete
	case pairValue:
		return []string{"name", "value"}, true
	case folderValue:
		entries, ok := w.readDir(v.name)
		for name := range entries {
			names = append(names, name)
		}
		slices.Sort(names)
		return names, ok
	case namesValue, mappedValue:
		elements, complete := w.elements(v.args[0])
		for _, element := range elements {
			if name, ok := w.text(element); ok {
				add([]string{name})
			} else {
				complete = false
			}
		}
		return names, complete
	}
	return nil, false
}

// stepList is step for listToAttrs, where the first of two equal names counts.
func (w *walker) stepList(list value, name string) ([]hit, bool) {
	elements, others := w.list(list)
	for _, element := range elements {
		parts, ok := w.parts(w.selectName(element, "name"))
		if !ok || len(parts) > 1 && mayBe(parts, name) {
			return nil, false
		}
		if len(parts) == 1 && sameName(parts[0], name) {
			return []hit{{value: w.selectName(element, "value")}}, true
		}
	}
	for _, element := range others {
		if parts, ok := w.parts(w.selectName(element, "name")); !ok || mayBe(parts, name) {
			return nil, false
		}
	}
	return nil, true
}

func (w *walker) stepFilter(keep, set value, name string) ([]hit, bool) {
	hits, known := w.step(set, name)
	var kept []hit
	for _, h := range hits {
		is, sure := w.boolean(call(call(keep, nameText(name)), h.value))
		if sure && !is {
			continue
		}
		h.maybe = h.maybe || !sure
		kept = append(kept, h)
	}
	return kept, known
}

func maybe(hits []hit) []hit {
	hits = slices.Clone(hits)
	for i := range hits {
		hits[i].maybe = true
	}
	return hits
}

func maybes(hits []hit) bool {
	return !slices.ContainsFunc(hits, func(h hit) bool { return !h.maybe })
}

func text(s string) value { return value{kind: textValue, parts: []string{s}} }

// anyText is a string that nothing is known about.
var anyText = value{kind: textValue, parts: []string{"", ""}}

// nameText is the string that name of a path stands for.
func nameText(name string) value {
	if name == AnySystem {
		return unknownArg
	}
	return text(name)
}

func truth(is bool) value {
	if is {
		return value{kind: boolValue, name: "true"}
	}
	return value{kind: boolValue}
}

func truthOf(is, known bool) value {
	if !known {
		return value{}
	}
	return truth(is)
}

// parts returns a string as the parts that are known, with something unknown between
// each two.
func (w *walker) parts(v value) ([]string, bool) {
	if v = w.open(v); v.kind != textValue {
		return nil, false
	}
	return v.parts, true
}

func (w *walker) stringParts(node syntax.Node, env *frame) []string {
	texts, holes, ok := syntax.StringParts(node)
	if !ok {
		return anyText.parts
	}
	parts := texts[:1:1]
	for i, hole := range holes {
		inside := w.holeParts(hole, env)
		parts = joinParts(joinParts(parts, inside), texts[i+1:i+2])
	}
	return parts
}

// holeParts returns the text of `${...}`.
func (w *walker) holeParts(hole syntax.Node, env *frame) []string {
	if parts, ok := w.parts(lazy(hole.ChildByFieldName("expression"), env)); ok {
		return parts
	}
	return anyText.parts
}

// nameParts returns the text of a name in a path.
func (w *walker) nameParts(node syntax.Node, env *frame) []string {
	if name, ok := syntax.StaticName(node); ok {
		return []string{name}
	}
	switch node.Kind() {
	case "interpolation":
		return w.holeParts(node, env)
	case "string_expression":
		return w.stringParts(node, env)
	}
	return anyText.parts
}

func joinParts(a, b []string) []string {
	joined := slices.Clone(a)
	joined[len(joined)-1] += b[0]
	return append(joined, b[1:]...)
}

// mayBe reports whether a string with these parts can be name.
func mayBe(parts []string, name string) bool {
	if name == AnySystem {
		return len(parts) > 1 || isSystem(parts[0])
	}
	if len(parts) == 1 {
		return parts[0] == name
	}
	name, ok := strings.CutPrefix(name, parts[0])
	if !ok {
		return false
	}
	if name, ok = strings.CutSuffix(name, parts[len(parts)-1]); !ok {
		return false
	}
	for _, part := range parts[1 : len(parts)-1] {
		_, after, found := strings.Cut(name, part)
		if !found {
			return false
		}
		name = after
	}
	return true
}

// plus returns the sum of two strings, or of a path and a string.
func (w *walker) plus(left, right value) (value, bool) {
	more, ok := w.parts(right)
	if !ok {
		return value{}, false
	}
	left = w.open(left)
	switch {
	case left.kind == textValue:
		return value{kind: textValue, parts: joinParts(left.parts, more)}, true
	case left.kind == pathValue && left.file.path != "" && len(more) == 1:
		// The sum of `./a` and "b" is `./ab`.
		left.file.path = filepath.Clean(left.file.path + filepath.FromSlash(more[0]))
		return left, true
	}
	return value{}, false
}

func (w *walker) conditional(node syntax.Node, env *frame) value {
	then, other := lazy(node.ChildByFieldName("consequence"), env), lazy(node.ChildByFieldName("alternative"), env)
	switch is, known := w.condition(node.ChildByFieldName("condition"), env); {
	case known && is:
		return then
	case known:
		return other
	case w.open(then).kind == neverValue:
		return other
	case w.open(other).kind == neverValue:
		return then
	}
	return value{kind: eitherValue, node: node, env: env, args: []value{then, other}}
}

func (w *walker) boolean(v value) (is, known bool) {
	v = w.open(v)
	switch {
	case v.kind == boolValue:
		return v.name == "true", true
	case v.kind == outsideValue && len(v.args) == 0 && (v.name == "true" || v.name == "false"):
		return v.name == "true", true
	}
	return false, false
}

// condition evaluates the operators that give true or false.
func (w *walker) condition(node syntax.Node, env *frame) (is, known bool) {
	if node = syntax.Unwrap(node); w.fuel <= 0 {
		return false, false
	}
	w.fuel--
	switch node.Kind() {
	case "unary_expression":
		if node.ChildByFieldName("operator").Text() == "!" {
			is, known = w.condition(node.ChildByFieldName("argument"), env)
			return known && !is, known
		}
		return false, false
	case "has_attr_expression":
		hits, known := w.selected(node, env)
		return len(hits) > 0, known && (len(hits) == 0 || !maybes(hits))
	case "binary_expression":
		left, right := node.ChildByFieldName("left"), node.ChildByFieldName("right")
		operator := node.ChildByFieldName("operator").Text()
		switch operator {
		case "==", "!=":
			is, known = w.equal(lazy(left, env), lazy(right, env))
			return known && is == (operator == "=="), known
		case "&&", "||", "->":
			a, knowA := w.condition(left, env)
			b, knowB := w.condition(right, env)
			if operator == "->" {
				a, operator = !a, "||"
			}
			decides := operator == "||" // the value of one side that is enough
			if knowA && a == decides || knowB && b == decides {
				return decides, true
			}
			return knowA && knowB && !decides, knowA && knowB
		}
	}
	return w.boolean(lazy(node, env))
}

func (w *walker) equal(a, b value) (is, known bool) {
	a, b = w.open(a), w.open(b)
	if a.kind == textValue && b.kind == textValue {
		switch {
		case len(a.parts) == 1:
			return b.isText(a.parts[0])
		case len(b.parts) == 1:
			return a.isText(b.parts[0])
		}
		return false, false
	}
	if isList(a) && isList(b) {
		one, all := w.elements(a)
		other, both := w.elements(b)
		return len(one) == 0 && len(other) == 0, all && both && (len(one) != len(other) || len(one) == 0)
	}
	one, ok := w.boolean(a)
	other, both := w.boolean(b)
	return one == other, ok && both
}

func (v value) isText(text string) (is, known bool) {
	if len(v.parts) == 1 {
		return v.parts[0] == text, true
	}
	return false, !mayBe(v.parts, text)
}

// isSet reports whether v is an attribute set.
func (w *walker) isSet(v value) (is, known bool) {
	switch v = w.open(v); v.kind {
	case setValue, tailValue, updateValue, deepValue, namesValue, mappedValue, eachSystemValue,
		ofSystemValue, maybeValue, mapAttrsValue, filterValue, removeValue, attrListValue,
		pairValue, folderValue:
		return true, true
	case textValue, boolValue, listValue, functionValue, pathValue:
		return false, true
	}
	return false, isList(v)
}

// selected returns what the path of node, `a.b.c` or `a ? b.c`, leads to.
func (w *walker) selected(node syntax.Node, env *frame) (hits []hit, known bool) {
	at := lazy(node.ChildByFieldName("expression"), env)
	names := node.ChildByFieldName("attrpath").NamedChildren()
	may := false
	for i, segment := range names {
		name, ok := w.segment(segment, env)
		if !ok {
			return nil, false
		}
		if hits, known = w.step(at, name); !known || len(hits) == 0 {
			return nil, known
		}
		if len(hits) > 1 {
			return nil, false
		}
		may = may || hits[0].maybe
		if i < len(names)-1 {
			at = hits[0].value
			if is, known := w.isSet(at); known && !is {
				return nil, true
			}
		}
	}
	if may {
		hits = maybe(hits)
	}
	return hits, known
}
