package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// dialect.go decides which Nix the files are written for. The nixVersion setting
// wins, then the installed nix, then a guess that allows everything. The root
// flake's nixConfig adds features to any of them.

const (
	// nixTimeout bounds each question to the installed nix.
	nixTimeout = 5 * time.Second
	// clientTimeout bounds each question to the editor.
	clientTimeout = 5 * time.Second
	// settingsSection is what the editor calls the settings of this server.
	settingsSection = "nixls"
)

// dialectState is everything the dialect is made from.
type dialectState struct {
	mu      sync.Mutex
	current dialect.Dialect
	// setting is the last nixVersion received, and explicit what it parsed to.
	setting       string
	explicit      dialect.Dialect
	detected      dialect.Dialect
	flakeFeatures []string
	// detect is on in the real server. Tests leave it off, so that they do not
	// depend on the installed nix.
	detect bool
	// detection is closed when the installed nix has answered. It is nil when
	// nobody asked.
	detection chan struct{}
	// indexed is set once closed files are being diagnosed. Before that, a change
	// has none to refresh.
	indexed bool
	// canPull is set when the editor answers workspace/configuration. pulls counts
	// the questions, so that a late answer to an old one is dropped.
	canPull bool
	pulls   int
}

// nixSettings are the settings of this file. A nil NixVersion was not sent.
type nixSettings struct {
	NixVersion *string `json:"nixVersion"`
}

// EnableNixDetection lets initialize ask the installed nix for its version.
func (h *Handler) EnableNixDetection() {
	h.dialect.mu.Lock()
	h.dialect.detect = true
	h.dialect.mu.Unlock()
}

// startDialect reads the settings in the initialize parameters, and starts asking
// the installed nix and the editor. It does not wait for either.
func (h *Handler) startDialect(params json.RawMessage) {
	var decoded struct {
		Options      json.RawMessage `json:"initializationOptions"`
		Capabilities struct {
			Workspace struct {
				Configuration          bool `json:"configuration"`
				DidChangeConfiguration struct {
					DynamicRegistration bool `json:"dynamicRegistration"`
				} `json:"didChangeConfiguration"`
			} `json:"workspace"`
		} `json:"capabilities"`
	}
	_ = json.Unmarshal(params, &decoded)
	if version := readNixVersion(decoded.Options); version != nil {
		h.setNixVersion(*version)
	}
	h.formatter.start(params)
	h.formatter.read(decoded.Options)
	client := decoded.Capabilities.Workspace

	s := &h.dialect
	s.mu.Lock()
	s.canPull = client.Configuration
	start := s.detect && s.detection == nil
	if start {
		s.detection = make(chan struct{})
	}
	s.mu.Unlock()
	if start {
		go h.detectNix()
	}
	if client.DidChangeConfiguration.DynamicRegistration {
		// VS Code sends changes of a section only to a server that asks for them,
		// and answers this with the present settings.
		go h.callClient("client/registerCapability", map[string]any{"registrations": []any{map[string]any{
			"id": "nixls-configuration", "method": lsp.MethodWorkspaceDidChangeConfiguration,
			"registerOptions": map[string]any{"section": settingsSection},
		}}}, nil)
	}
	h.pullSettings()
}

// didChangeConfiguration takes the settings from the notification, or asks for
// them when it carries none.
func (h *Handler) didChangeConfiguration(params json.RawMessage) error {
	var decoded struct {
		Settings json.RawMessage `json:"settings"`
	}
	if err := json.Unmarshal(params, &decoded); err != nil {
		return fmt.Errorf("decode didChangeConfiguration params: %w", err)
	}
	var sections map[string]json.RawMessage
	if json.Unmarshal(decoded.Settings, &sections) != nil || len(sections) == 0 {
		h.pullSettings()
		return nil
	}
	h.formatter.read(sections[settingsSection])
	h.formatter.read(decoded.Settings)
	version := readNixVersion(sections[settingsSection])
	if version == nil {
		version = readNixVersion(decoded.Settings)
	}
	if version != nil {
		h.setNixVersion(*version)
	}
	return nil
}

func readNixVersion(settings json.RawMessage) *string {
	var decoded nixSettings
	if json.Unmarshal(settings, &decoded) != nil {
		return nil
	}
	return decoded.NixVersion
}

// pullSettings asks the editor for the settings in the background.
func (h *Handler) pullSettings() {
	s := &h.dialect
	s.mu.Lock()
	s.pulls++
	pull, can := s.pulls, s.canPull
	s.mu.Unlock()
	if !can {
		return
	}
	go func() {
		var sections []json.RawMessage
		params := map[string]any{"items": []any{map[string]any{"section": settingsSection}}}
		if !h.callClient("workspace/configuration", params, &sections) || len(sections) == 0 {
			return
		}
		s.mu.Lock()
		late := pull != s.pulls
		s.mu.Unlock()
		if late {
			return
		}
		h.formatter.read(sections[0])
		if version := readNixVersion(sections[0]); version != nil {
			h.setNixVersion(*version)
		}
	}()
}

// callClient sends a request to the editor and reports whether it was answered.
func (h *Handler) callClient(method string, params, result any) bool {
	h.mu.RLock()
	caller := h.caller
	h.mu.RUnlock()
	if caller == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(h.bgCtx, clientTimeout)
	defer cancel()
	return caller.Call(ctx, method, params, result) == nil
}

// notifyClient sends a window message in the background, because the connection
// takes none before the reply to initialize.
func (h *Handler) notifyClient(method string, kind int, message string) {
	h.mu.RLock()
	notifier := h.notifier
	h.mu.RUnlock()
	if notifier != nil {
		go func() {
			_ = notifier.Notify(h.bgCtx, method, map[string]any{"type": kind, "message": message})
		}()
	}
}

// setNixVersion applies a nixVersion setting. A bad one counts as "auto".
func (h *Handler) setNixVersion(setting string) {
	setting = strings.TrimSpace(setting)
	var explicit dialect.Dialect
	var err error
	if setting != "" && !strings.EqualFold(setting, "auto") {
		explicit, err = dialect.Parse(setting)
	}
	h.updateDialect(func(s *dialectState) {
		if err != nil && setting != s.setting {
			h.notifyClient("window/showMessage", 2, "nixls.nixVersion: "+err.Error()+". Using \"auto\".")
		}
		s.setting, s.explicit = setting, explicit
	})
}

// detectNix asks the installed nix what it is, once.
func (h *Handler) detectNix() {
	detected, ok := askNix(h.bgCtx)
	if ok {
		h.updateDialect(func(s *dialectState) { s.detected = detected })
	}
	h.dialect.mu.Lock()
	close(h.dialect.detection)
	h.dialect.mu.Unlock()
}

// askNix runs the nix on PATH from the root directory, so that nothing in the
// workspace has a say in it. No question evaluates code.
func askNix(ctx context.Context) (dialect.Dialect, bool) {
	path, err := exec.LookPath("nix")
	if err != nil {
		return dialect.Dialect{}, false
	}
	ask := func(args ...string) (string, bool) {
		ctx, cancel := context.WithTimeout(ctx, nixTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, path, args...)
		cmd.Dir = "/"
		// A child that keeps the output open must not outlast the timeout.
		cmd.WaitDelay = time.Second
		out, err := cmd.Output()
		return string(out), err == nil
	}
	out, ok := ask("--version")
	if !ok {
		return dialect.Dialect{}, false
	}
	d, ok := dialect.ParseVersionOutput(out)
	if !ok {
		return dialect.Dialect{}, false
	}
	show := []string{"--extra-experimental-features", "nix-command", "config", "show"}
	features, ok := ask(append(show, "experimental-features")...)
	if !ok {
		// Before Nix 2.20 the command had another name.
		all, _ := ask("--extra-experimental-features", "nix-command", "show-config")
		for line := range strings.Lines(all) {
			if value, found := strings.CutPrefix(line, "experimental-features ="); found {
				features, ok = value, true
			}
		}
	}
	if !ok {
		return d, true
	}
	var deprecated string
	if d.Implementation() == dialect.Lix {
		deprecated, _ = ask(append(show, "deprecated-features")...)
	}
	return d.WithFeatures(strings.Fields(features), strings.Fields(deprecated)), true
}

// updateDialect changes the state, works out the dialect again, and re-diagnoses
// every file when it is another one.
func (h *Handler) updateDialect(change func(*dialectState)) {
	s := &h.dialect
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s)
	next := s.detected
	source := "the installed nix"
	if s.explicit.Known() {
		next, source = s.explicit, "the setting nixls.nixVersion"
		// Another program has other features, so then they stay unknown.
		if next.Implementation() == s.detected.Implementation() {
			next = next.WithFeaturesOf(s.detected)
		}
	}
	next = next.AddFeatures(s.flakeFeatures)
	if next == s.current {
		return
	}
	if next.Name() != s.current.Name() && next.Known() {
		h.notifyClient("window/logMessage", 3, "nixls: checking files for "+next.Name()+", from "+source)
	}
	s.current = next
	facts.SetDialect(h.memo, next)
	h.refreshOpenDiagnostics()
	if s.indexed {
		go h.refreshClosedFiles(next)
	}
}

// refreshClosedFiles diagnoses the workspace again for d. It stops when there is a
// newer dialect, which has its own refresh.
func (h *Handler) refreshClosedFiles(d dialect.Dialect) {
	workspace, err := h.WaitForWorkspace(h.bgCtx)
	if err != nil {
		return
	}
	h.tasks.Submit(h.bgCtx, lsp.LaneBackground, func(ctx context.Context) error {
		snapshot := h.vfs.Snapshot()
		for _, file := range workspace.Files {
			h.dialect.mu.Lock()
			current := h.dialect.current
			h.dialect.mu.Unlock()
			if current != d || ctx.Err() != nil {
				break
			}
			// Open files were refreshed at once.
			if open, err := snapshot.HasOverlay(file.Path); err == nil && !open {
				h.republishFileDiagnostics(ctx, file.URI, file.Path, false)
			}
		}
		return nil
	})
}

// settleDialect waits for the installed nix before the workspace is indexed, so
// that closed files need no second pass.
func (h *Handler) settleDialect(ctx context.Context) {
	h.dialect.mu.Lock()
	detection := h.dialect.detection
	h.dialect.mu.Unlock()
	if detection != nil {
		select {
		case <-detection:
		case <-ctx.Done():
		}
	}
	h.refreshFlakeFeatures(ctx)
	h.dialect.mu.Lock()
	h.dialect.indexed = true
	h.dialect.mu.Unlock()
}

// refreshFlakeFeatures reads nixConfig from the root flake.nix. A file that does
// not parse, as while someone types in it, changes nothing.
func (h *Handler) refreshFlakeFeatures(ctx context.Context) {
	h.mu.RLock()
	root := h.workspace.Root
	h.mu.RUnlock()
	if root == "" {
		return
	}
	var features []string
	uri, err := vfs.PathToURI(filepath.Join(root, "flake.nix"))
	if err != nil {
		return
	}
	if fileID, ok := h.optionFileInputForURI(uri); ok {
		tree, err := facts.ParseTree(ctx, h.memo, fileID)
		if err != nil || tree == nil || tree.Root().HasError() {
			return
		}
		// A name that is no feature yet is one being typed.
		features = slices.DeleteFunc(flake.Features(tree), func(name string) bool { return !dialect.IsFeature(name) })
	}
	h.updateDialect(func(s *dialectState) { s.flakeFeatures = features })
}

// isRootFlake reports whether path is the flake.nix of the workspace.
func (h *Handler) isRootFlake(path string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.workspace.Root != "" && path == filepath.Join(h.workspace.Root, "flake.nix")
}

// builtinHover describes the builtin at pos.
func (h *Handler) builtinHover(ctx context.Context, uri string, pos syntax.Position) *Hover {
	fileID, ok := h.optionFileInputForURI(uri)
	if !ok {
		return nil
	}
	tree, err := facts.ParseTree(ctx, h.memo, fileID)
	if err != nil || tree == nil {
		return nil
	}
	file, err := facts.Scopes(ctx, h.memo, fileID)
	if err != nil || file == nil {
		return nil
	}
	use, ok := file.BuiltinAt(tree, pos)
	if !ok {
		return nil
	}
	return wrapValueHover(builtinMarkdown(file.Dialect, use.Builtin, use.Name), use.Range)
}

// builtinMarkdown renders how to call b under name, what it needs and its manual.
func builtinMarkdown(d dialect.Dialect, b *dialect.Builtin, name string) string {
	parts := []string{nixFence(strings.Join(append([]string{name}, b.Args...), " "))}
	if needs := b.Requirements(); needs != "" {
		parts = append(parts, "Needs "+needs+".")
	}
	if lacks := d.Builtin(b); !lacks.OK() {
		parts = append(parts, "Not available here: "+lacks.Reason+".")
	}
	if doc := b.Doc(); doc != "" {
		parts = append(parts, doc)
	}
	return strings.Join(parts, "\n\n")
}

// builtinCompletion offers the attributes of `builtins`. The ones the dialect
// lacks come last and say why.
func (h *Handler) builtinCompletion(d dialect.Dialect, cctx scopes.CompletionContext) *CompletionList {
	edit := toProtocolRange(cctx.Replace)
	var items []CompletionItem
	for b := range dialect.Builtins() {
		if !strings.HasPrefix(b.Name, cctx.Partial) {
			continue
		}
		item := CompletionItem{
			Label: b.Name, Kind: completionItemKindFunction, Detail: b.Requirements(), SortText: "0" + b.Name,
			TextEdit: &TextEditItem{Range: edit, NewText: b.Name},
			Data:     &CompletionData{Source: "builtin", Attr: b.Name},
		}
		if b.Arity == 0 {
			item.Kind = completionItemKindValue
		}
		if lacks := d.Builtin(b); !lacks.OK() {
			item.Detail, item.SortText = lacks.Reason, "1"+b.Name
		}
		items = append(items, item)
	}
	if len(items) == 0 {
		return nil
	}
	return &CompletionList{Items: items}
}

// resolveBuiltinDoc fills in the documentation of a builtin item.
func (h *Handler) resolveBuiltinDoc(item *CompletionItem) {
	b, ok := dialect.LookupBuiltin(item.Data.Attr)
	if !ok {
		return
	}
	h.dialect.mu.Lock()
	d := h.dialect.current
	h.dialect.mu.Unlock()
	item.Documentation = &MarkupContent{Kind: "markdown", Value: builtinMarkdown(d, b, "builtins."+b.Name)}
}
