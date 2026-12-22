package outputs

import "github.com/wesleybaldwin/nix-lsp/internal/syntax"

// module.go reads flake-parts modules. The options under `flake` become outputs
// as they are. `perSystem` makes the outputs of one system.

// stepModule is step for the outputs of a module. A definition counts even when
// other modules cannot be read, because modules add up.
func (w *walker) stepModule(module value, name string) (hits []hit, known bool) {
	var elsewhere []hit
	add := func(found []hit, known bool) {
		if known {
			hits = append(hits, found...)
		} else {
			elsewhere = append(elsewhere, found...)
		}
	}
	sets, files, complete := w.modules(module)
	for _, set := range sets {
		flakes, _ := w.step(set, "flake")
		for _, flake := range flakes {
			add(w.step(flake.value, name))
		}
		if !isPerSystem(name) {
			continue
		}
		systems, _ := w.step(set, "perSystem")
		for _, system := range systems {
			inner, _, _ := w.modules(system.value)
			for _, set := range inner {
				found, known := w.step(set, name)
				add(bySystem(value{}, found), known)
			}
		}
	}
	if len(hits) > 0 {
		return hits, true
	}
	return elsewhere, complete && len(files) == 0 && len(elsewhere) == 0
}

// modules returns the option sets of a module and of the modules written inside
// its imports, and the files it imports. complete is false when it may have more.
func (w *walker) modules(module value) (sets []value, files []File, complete bool) {
	if w.fuel--; w.fuel <= 0 {
		return nil, nil, false
	}
	module = w.force(module)
	if module.kind == functionValue {
		module = w.force(call(module, unknownArg))
	}
	switch module.kind {
	case pathValue, fileValue:
		if len(module.rest) > 0 {
			return nil, nil, false // an attribute of a file is no file of its own
		}
		return nil, []File{module.file}, true
	case setValue:
	default:
		return nil, nil, false
	}
	sets, complete = []value{module}, true
	config, _ := w.step(module, "config")
	for _, h := range config {
		sets = append(sets, h.value)
	}
	lists, _ := w.step(module, "imports")
	for _, list := range lists {
		elements, all := w.elements(list.value)
		complete = complete && all
		for _, element := range elements {
			more, from, all := w.modules(element)
			sets, files, complete = append(sets, more...), append(files, from...), complete && all
		}
	}
	return sets, files, complete
}

// elements returns the elements of a list, or of several joined with `++`.
func (w *walker) elements(list value) (elements []value, complete bool) {
	complete = true
	for rest := []value{list}; len(rest) > 0; {
		v := w.force(rest[len(rest)-1])
		rest = rest[:len(rest)-1]
		switch {
		case v.node.Kind() == "list_expression":
			for _, node := range v.node.NamedChildren() {
				elements = append(elements, lazy(node, v.env))
			}
		case v.node.Kind() == "binary_expression" && v.node.ChildByFieldName("operator").Text() == "++":
			rest = append(rest, lazy(v.node.ChildByFieldName("right"), v.env), lazy(v.node.ChildByFieldName("left"), v.env))
		default:
			complete = false
		}
	}
	return elements, complete
}

// written returns the expression that v is written as, after following local
// names, or zero when there is no single one.
func (w *walker) written(v value) syntax.Node {
	for v.kind == lazyValue {
		if w.fuel--; w.fuel <= 0 {
			return syntax.Node{}
		}
		node := syntax.Unwrap(v.node)
		if node.Kind() != "variable_expression" {
			return node
		}
		next := w.variable(node.Range().Start, v.env)
		if next.kind != lazyValue && next.kind != setValue {
			return node
		}
		v = next
	}
	if v.kind == setValue {
		return syntax.Unwrap(v.node)
	}
	return syntax.Node{}
}
