package outputs

import "github.com/wesleybaldwin/nix-lsp/internal/syntax"

// names.go lists what is directly below a path, for completion.

// names returns the names below path that the files spell.
func (o *Outputs) names(path []string) (names []string) {
	if o == nil || o.root.kind == unknownValue {
		return nil
	}
	w := o.walker()
	queue, _ := w.follow(o.root, path)
	for n := 0; n < len(queue) && w.fuel > 0; n++ {
		v := w.open(queue[n].value)
		w.fuel--
		switch v.kind {
		case setValue:
			for _, attr := range v.set.Attrs {
				names = append(names, attr.Name)
			}
		case tailValue:
			if name, ok := syntax.StaticName(v.tail[0]); ok {
				names = append(names, name)
			}
		case updateValue, deepValue:
			queue = append(queue, hit{value: v.args[0]}, hit{value: v.args[1]})
		case eachSystemValue:
			queue = append(queue, hit{value: call(v.args[1], unknownArg)})
		case maybeValue:
			queue = append(queue, hit{value: v.args[0]})
		case eitherValue:
			queue = append(queue, hit{value: v.args[0]}, hit{value: v.args[1]})
		case namesValue, mappedValue, ofSystemValue:
			names = append(names, w.listed(v.args[0])...)
		case moduleValue:
			spelled, more := w.moduleNames(v.args[0])
			names, queue = append(names, spelled...), append(queue, more...)
		default:
			spelled, _ := w.entries(v)
			names = append(names, spelled...)
		}
	}
	return names
}

// listed returns the names in a list of strings, without those it computes.
func (w *walker) listed(list value) (names []string) {
	elements, _ := w.elements(list)
	for _, element := range elements {
		if name, ok := w.text(element); ok {
			names = append(names, name)
		}
	}
	return names
}

// moduleNames returns the names of the outputs that have a system, and the values
// that hold the names of the others.
func (w *walker) moduleNames(module value) (names []string, more []hit) {
	sets, _, _ := w.modules(module)
	for _, set := range sets {
		flakes, _ := w.step(set, "flake")
		more = append(more, flakes...)
		systems, _ := w.step(set, "perSystem")
		for _, system := range systems {
			inner, _, _ := w.modules(system.value)
			for _, set := range inner {
				if set = w.force(set); set.kind != setValue {
					continue
				}
				for _, attr := range set.set.Attrs {
					if isPerSystem(attr.Name) {
						names = append(names, attr.Name)
					}
				}
			}
		}
	}
	return names, more
}
