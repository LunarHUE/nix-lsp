package mistakes

import (
	"bytes"
	_ "embed"
	"slices"
	"strings"
	"sync"

	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

//go:embed systemd.txt
var systemdText string

// systemdKeys maps each documented key to the sections systemd reads it from.
var systemdKeys = sync.OnceValue(func() map[string][]string {
	keys := map[string][]string{}
	for line := range strings.Lines(systemdText) {
		sections, names, ok := strings.Cut(line, ": ")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		set := strings.Fields(sections)
		for _, name := range strings.Fields(names) {
			keys[name] = set
		}
	}
	return keys
})

// sectionOptions maps the option for a section of a service to the section.
var sectionOptions = map[string]string{"serviceConfig": "Service", "unitConfig": "Unit"}

// otherUnits says where NixOS keeps the sections a service does not have.
var otherUnits = map[string]string{
	"Timer": "`timerConfig` under `systemd.timers`", "Socket": "`socketConfig` under `systemd.sockets`",
	"Path": "`pathConfig` under `systemd.paths`", "Mount": "`mountConfig` in `systemd.mounts`",
	"Automount": "`automountConfig` in `systemd.automounts`", "Slice": "`sliceConfig` under `systemd.slices`",
}

// serviceOptions maps keys that NixOS writes itself to the option that sets
// them. Writing such a key to unitConfig as well can conflict with NixOS's own.
var serviceOptions = map[string]string{
	"After": "after", "Before": "before", "BindsTo": "bindsTo", "Conflicts": "conflicts",
	"Description": "description", "Documentation": "documentation", "OnFailure": "onFailure",
	"OnSuccess": "onSuccess", "PartOf": "partOf", "Requires": "requires", "Requisite": "requisite",
	"Upholds": "upholds", "Wants": "wants",
	"Alias": "aliases", "RequiredBy": "requiredBy", "UpheldBy": "upheldBy", "WantedBy": "wantedBy",
}

// systemdSection reports a key of a systemd service in a section systemd does
// not read it from. systemd logs a warning at boot and ignores the setting.
func (c *checker) systemdSection(binding syntax.Node) {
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
	sections := systemdKeys()[key]
	if sections == nil || slices.Contains(sections, "Service") && slices.Contains(sections, "Unit") || binding.HasError() {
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
	case serviceOptions[key] != "":
		message += "Set `" + serviceOptions[key] + "` on the service instead."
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
	// Climb to the outermost literal set, which holds every definition that Nix
	// merges with this one.
	var path []string
	var root syntax.Node
	for n := binding; n.Kind() == "binding" && len(path) < maxHops; {
		c.steps++
		names, ok := syntax.StaticPath(n.ChildByFieldName("attrpath"))
		set := n.Parent().Parent()
		if !ok || set.Kind() != "attrset_expression" {
			return false // in a rec set the name may be in use elsewhere
		}
		path = append(names, path...)
		root = set
		n = set.Parent()
		for n.Kind() == "parenthesized_expression" {
			n = n.Parent()
		}
	}
	set := c.setOf(root)
	if set == nil || set.Incomplete {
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
