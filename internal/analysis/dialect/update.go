package dialect

// UpdatesByName reports whether `nix flake update` takes the names of the inputs
// to update. Nix does since 2.19, and every Lix does. Before that, the argument
// was the flake itself.
func (d Dialect) UpdatesByName() bool {
	return d.impl == Lix || d.Known() && !d.base.less(Version{2, 19})
}
