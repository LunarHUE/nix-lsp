package mistakes

import (
	"bytes"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/attrset"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/systemd"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// sectionOptions maps the option for a section of a service to the section.
var sectionOptions = map[string]string{"serviceConfig": "Service", "unitConfig": "Unit"}

// otherUnits says where NixOS keeps the sections a service does not have.
var otherUnits = map[string]string{
	"Timer": "`timerConfig` under `systemd.timers`", "Socket": "`socketConfig` under `systemd.sockets`",
	"Path": "`pathConfig` under `systemd.paths`", "Mount": "`mountConfig` in `systemd.mounts`",
	"Automount": "`automountConfig` in `systemd.automounts`", "Slice": "`sliceConfig` under `systemd.slices`",
}

// systemdSetting reports a key of a systemd unit that systemd does not know, or does
// not read from that section. systemd logs a warning and ignores the setting.
func (c *checker) systemdSetting(binding syntax.Node) {
	attrpath := binding.ChildByFieldName("attrpath")
	// Every key starts with a capital and most names do not, so look at the text
	// before spending an allocation.
	text := c.content[attrpath.StartByte():attrpath.EndByte()]
	text = bytes.TrimLeft(text[bytes.LastIndexByte(text, '.')+1:], "\" \t\r\n")
	if len(text) == 0 || text[0] < 'A' || text[0] > 'Z' {
		return
	}
	names := syntax.AttrPathOf(attrpath)
	if len(names) == 0 {
		return
	}
	key, ok := names[len(names)-1].Static()
	if !ok {
		return
	}
	sections := systemd.Sections(key)
	if sections == nil {
		c.unknownSetting(binding, names[len(names)-1], key)
		return
	}
	if slices.Contains(sections, "Service") && slices.Contains(sections, "Unit") || binding.HasError() {
		return
	}
	path, ok := c.path(binding.ChildByFieldName("expression"))
	if !ok || len(path) < 5 {
		return
	}
	option := path[len(path)-2]
	section, known := sectionOptions[option]
	owner := path[:len(path)-3]
	if !known || slices.Contains(sections, section) || !endsWith(owner, "systemd", "services") && !endsWith(owner, "systemd", "user", "services") {
		return
	}

	message := "systemd ignores `" + key + "` in `" + option + "`. "
	target := ""
	switch {
	case systemd.NixOSOption(key) != "":
		message += "Set `" + systemd.NixOSOption(key) + "` on the service instead."
	case slices.Contains(sections, "Unit"):
		target = "unitConfig"
	case slices.Contains(sections, "Service"):
		target = "serviceConfig"
	case len(sections) == 1 && otherUnits[sections[0]] != "":
		message += "It belongs in " + otherUnits[sections[0]] + "."
	case sections[0] == "Install":
		message += "It belongs in the [Install] section, which NixOS does not write."
	default:
		return
	}
	var edits []edit.Edit
	if target != "" {
		message += "Move it to `" + target + "`."
		edits = c.moveKey(binding, names, option, target, key)
	}
	c.report(names[len(names)-1].Range(), CodeSystemdWrongSection, message,
		syntax.SeverityWarning, "Move `"+key+"` to `"+target+"`", edits)
}

// unknownSetting reports a key that is one typing mistake away from a real one.
func (c *checker) unknownSetting(binding syntax.Node, name syntax.AttrName, key string) {
	if strings.HasPrefix(key, "X-") || binding.HasError() {
		return
	}
	path, stop, ok := c.pathTo(binding.ChildByFieldName("expression"))
	if !ok || len(path) < 2 {
		return
	}
	option := path[len(path)-2]
	section := systemd.Section(option)
	if section == "" || !c.inUnit(path[:len(path)-2], option, stop) {
		return
	}
	right := systemd.Misspelled(section, key)
	if right == "" {
		return
	}
	var edits []edit.Edit
	if segments := binding.ChildByFieldName("attrpath").NamedChildren(); c.canRename(binding, right) {
		at := segments[len(segments)-1]
		edits = []edit.Edit{{Start: at.StartByte(), End: at.EndByte(), Text: right}}
	}
	c.report(name.Range(), CodeUnknownSystemdSetting,
		"systemd has no setting "+key+", so it ignores this; did you mean "+right+"?",
		syntax.SeverityWarning, "Change to '"+right+"'", edits)
}

// unitGroups maps the options under `systemd` that hold units by name to the option
// for the section of their own. Every unit has unitConfig too.
var unitGroups = map[string]string{
	"services": "serviceConfig", "timers": "timerConfig", "sockets": "socketConfig",
	"paths": "pathConfig", "slices": "sliceConfig", "targets": "",
}

// unitLists maps the options under `systemd` that hold a list of units likewise.
var unitLists = map[string]string{"mounts": "mountConfig", "automounts": "automountConfig"}

// inUnit reports whether path, where option is set, is certainly a systemd unit of a
// NixOS configuration. Other modules have options of the same names that take other
// settings. The path begins at stop.
func (c *checker) inUnit(path []string, option string, stop syntax.Node) bool {
	groups, inSystemd := unitGroups, 2
	if len(path) == 0 {
		if stop.Kind() != "list_expression" {
			return false
		}
		if path, _, _ = c.pathTo(stop); len(path) == 0 {
			return false
		}
		groups, inSystemd = unitLists, 1
	}
	if len(path) <= inSystemd {
		return false
	}
	own, ok := groups[path[len(path)-inSystemd]]
	owner := path[:len(path)-inSystemd]
	if !ok || option != "unitConfig" && option != own {
		return false
	}
	switch {
	case endsWith(owner, "systemd"):
		owner = owner[:len(owner)-1]
	case endsWith(owner, "systemd", "user"):
		owner = owner[:len(owner)-2]
	default:
		return false
	}
	return len(owner) == 0 || slices.Equal(owner, []string{"boot", "initrd"}) ||
		endsWith(owner, "config") || endsWith(owner, "configuration") ||
		len(owner) == 2 && owner[0] == "nodes" ||
		endsWith(owner, "config", "boot", "initrd")
}

// canRename reports whether the last name of binding can become key.
func (c *checker) canRename(binding syntax.Node, key string) bool {
	set, path, ok := c.outermost(binding)
	if !ok {
		return false
	}
	path[len(path)-1] = key
	attr, rest := set.Lookup(path[:len(path)-1])
	if attr != nil {
		set = attr.Set
	}
	if len(rest) > 0 || set == nil || set.Incomplete {
		return false
	}
	taken, _ := set.Lookup([]string{key})
	return taken == nil
}

func endsWith(path []string, suffix ...string) bool {
	return len(path) >= len(suffix) && slices.Equal(path[len(path)-len(suffix):], suffix)
}

// moveKey returns the edits that move a key from section option to target, or
// nil when the result could clash with something already written.
func (c *checker) moveKey(binding syntax.Node, names syntax.AttrPath, option, target, key string) []edit.Edit {
	if !c.isFree(binding, target, key) {
		return nil
	}
	if len(names) > 1 {
		// `serviceConfig.Key = 1;` only needs another name for the section.
		at := binding.ChildByFieldName("attrpath").NamedChildren()[len(names)-2]
		return []edit.Edit{{Start: at.StartByte(), End: at.EndByte(), Text: target}}
	}
	// `serviceConfig = { Key = 1; };` needs a new binding after the section's.
	set := binding.Parent().Parent()
	section := set.Parent()
	if set.Kind() != "attrset_expression" || section.Kind() != "binding" {
		return nil
	}
	if _, ok := section.EditTarget(); !ok {
		return nil
	}
	segments := section.ChildByFieldName("attrpath").NamedChildren()
	prefix := string(c.content[section.StartByte():segments[len(segments)-1].StartByte()])
	removed, ok := binding.EditTarget()
	if !ok || strings.ContainsAny(prefix, "\n#") {
		return nil
	}
	edits, ok := edit.Delete(c.content, removed)
	if !ok {
		return nil
	}
	indent := section.StartByte()
	for indent > 0 && (c.content[indent-1] == ' ' || c.content[indent-1] == '\t') {
		c.steps++
		indent--
	}
	separator := " "
	if indent > 0 && c.content[indent-1] == '\n' {
		separator = "\n" + string(c.content[indent:section.StartByte()])
	}
	end := section.EndByte()
	return append(edits, edit.Edit{Start: end, End: end, Text: separator + prefix + target + "." + binding.Text()})
}

// isFree reports whether the service that holds binding can take target.key.
func (c *checker) isFree(binding syntax.Node, target, key string) bool {
	set, path, ok := c.outermost(binding)
	if !ok {
		return false
	}
	if len(path) < 2 {
		return false
	}
	if service := path[:len(path)-2]; len(service) > 0 {
		attr, rest := set.Lookup(service)
		if len(rest) > 0 || attr.Set == nil || attr.Set.Incomplete {
			return false
		}
		set = attr.Set
	}
	attr, _ := set.Lookup([]string{target})
	if attr == nil {
		return true
	}
	if attr.Set == nil || attr.Set.Incomplete {
		return false
	}
	for _, def := range attr.Defs {
		if isRec(def.Value) {
			return false
		}
	}
	taken, _ := attr.Set.Lookup([]string{key})
	return taken == nil
}

// outermost returns the outermost literal set around binding, which holds every
// definition that Nix merges with this one, and the path of binding in it.
func (c *checker) outermost(binding syntax.Node) (set *attrset.Set, path []string, ok bool) {
	var root syntax.Node
	for n := binding; n.Kind() == "binding" && len(path) < maxHops; {
		c.steps++
		names, ok := syntax.StaticPath(n.ChildByFieldName("attrpath"))
		set := n.Parent().Parent()
		if !ok || set.Kind() != "attrset_expression" {
			return nil, nil, false // in a rec set the name may be in use elsewhere
		}
		path = append(names, path...)
		root = set
		n = set.Parent()
		for n.Kind() == "parenthesized_expression" {
			n = n.Parent()
		}
	}
	set = c.setOf(root)
	if set == nil || set.Incomplete {
		return nil, nil, false
	}
	return set, path, len(path) > 0
}

// ServiceOption returns the name of the systemd service that binding sets an option of, as
// in `systemd.services.name.script = "";`. It reports false unless that is certainly a
// service of a NixOS configuration. Those of the initrd do not count, as they run in
// another system.
func ServiceOption(tree *syntax.Tree, binding syntax.Node) (service string, ok bool) {
	c := &checker{content: tree.Content()}
	path, stop, ok := c.pathTo(binding.ChildByFieldName("expression"))
	if !ok || len(path) < 4 || !c.inUnit(path[:len(path)-1], "serviceConfig", stop) || slices.Contains(path, "initrd") {
		return "", false
	}
	return path[len(path)-2], true
}
