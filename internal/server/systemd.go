package server

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/systemd"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// systemd.go describes and completes the settings of systemd units, which go in options
// such as serviceConfig. NixOS passes them on, so the options data lacks them.

// mayHaveSettings is a cheap test that leaves most files out. The serviceConfig of
// launchd in nix-darwin takes other settings.
func mayHaveSettings(doc *document) bool {
	content := doc.tree.Content()
	return bytes.Contains(content, []byte("Config")) && !bytes.Contains(content, []byte("launchd"))
}

// systemdHover describes the setting at pos.
func systemdHover(doc *document, pos syntax.Position) (text string, r syntax.Range, ok bool) {
	if !mayHaveSettings(doc) {
		return "", syntax.Range{}, false
	}
	option, name, r, ok := scopes.SettingAt(doc.tree, pos)
	if !ok {
		return "", syntax.Range{}, false
	}
	section := systemd.Section(option)
	setting, ok := systemd.Lookup(section, name)
	if !ok {
		return "", syntax.Range{}, false
	}
	return setting.Markdown(section), r, true
}

// withSettings adds to list the settings that can go at place, or the values of the one
// that it is the value of. Names and values in list are from options, which know better.
func withSettings(list *CompletionList, doc *document, place *scopes.CompletionPlace) *CompletionList {
	if !mayHaveSettings(doc) {
		return list
	}
	at, ok := place.Setting(func(name string) bool { return systemd.Section(name) != "" })
	section := systemd.Section(at.Parent)
	if !ok || list != nil && (at.Name == "" || slices.ContainsFunc(list.Items, isValue)) {
		return list
	}
	var items []CompletionItem
	if at.Name == "" {
		items = settingNames(section, at)
	} else {
		items = settingValues(section, at)
	}
	switch {
	case len(items) == 0:
		return list
	case list == nil:
		return &CompletionList{Items: items}
	}
	for _, item := range list.Items {
		if !slices.ContainsFunc(items, func(i CompletionItem) bool { return i.Label == item.Label }) {
			items = append(items, item)
		}
	}
	return &CompletionList{IsIncomplete: list.IsIncomplete, Items: items}
}

func isValue(item CompletionItem) bool { return item.Kind == completionItemKindValue }

func settingNames(section string, at scopes.SettingContext) []CompletionItem {
	var items []CompletionItem
	for _, s := range systemd.Settings(section) {
		// NixOS writes some from options of their own.
		if !strings.HasPrefix(s.Name, at.Partial) || at.Taken[s.Name] || section == "Unit" && systemd.NixOSOption(s.Name) != "" {
			continue
		}
		items = append(items, CompletionItem{
			Label: s.Name, Kind: completionItemKindField, Detail: s.Page + "(5)",
			TextEdit: &TextEditItem{Range: toProtocolRange(at.Replace), NewText: s.Name},
			Data:     &CompletionData{Source: "systemd", Path: []string{section, s.Name}},
		})
	}
	return items
}

func settingValues(section string, at scopes.SettingContext) []CompletionItem {
	setting, _ := systemd.Lookup(section, at.Name)
	values := setting.NixValues()
	if at.InString {
		values = slices.DeleteFunc(slices.Clone(setting.Values), func(v string) bool { return v == "true" || v == "false" })
	}
	var items []CompletionItem
	for i, value := range values {
		if strings.HasPrefix(value, at.Partial) {
			items = append(items, CompletionItem{
				Label: value, Kind: completionItemKindValue, SortText: fmt.Sprintf("0%02d", i),
				TextEdit: &TextEditItem{Range: toProtocolRange(at.Replace), NewText: value},
			})
		}
	}
	return items
}

// resolveSetting describes the setting that a completion item offers.
func resolveSetting(item *CompletionItem) {
	if path := item.Data.Path; len(path) == 2 {
		if setting, ok := systemd.Lookup(path[0], path[1]); ok {
			item.Documentation = &MarkupContent{Kind: "markdown", Value: setting.Markdown(path[0])}
		}
	}
}
