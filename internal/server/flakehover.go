package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Hover is the LSP textDocument/hover result: rendered markdown plus the range
// the hover applies to.
type Hover struct {
	Contents MarkupContent `json:"contents"`
	Range    protocolRange `json:"range"`
}

// MarkupContent is an LSP markup string; here always markdown.
type MarkupContent struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// hover answers textDocument/hover. The first of these that applies wins: a flake
// input, the name of a systemd unit, a path literal, a command in a shell script, a key
// of a JSON or TOML file, the name of a Go test, an attribute of a derivation, a name in
// lib or an argument of a known function, a nixpkgs package, a NixOS option, a builtin,
// and what a local name is bound to, or what the callers of the file pass for it. Where a
// name comes from is added below. Every other position returns null, unless other places
// set the option there.
func (h *Handler) hover(ctx context.Context, params json.RawMessage) (any, error) {
	decoded, err := decode[textDocumentPositionParams]("hover", params)
	if err != nil {
		return nil, err
	}
	doc, err := h.document(ctx, decoded.TextDocument.URI)
	if err != nil || doc == nil || !doc.isNix() {
		return nil, err
	}
	pos := syntax.Position(decoded.Position)
	hover, err := h.hoverAt(ctx, doc, pos)
	if err != nil {
		return nil, err
	}
	if hover = h.settingsHover(ctx, doc, pos, hover); hover == nil {
		return nil, nil
	}
	return hover, nil
}

func (h *Handler) hoverAt(ctx context.Context, doc *document, pos syntax.Position) (*Hover, error) {
	// Before the path hover, because a path used as an input url is both.
	if doc.isFlake() {
		model, err := doc.file.FlakeModel(ctx)
		if err != nil {
			return nil, err
		}
		lock := doc.ownLock()
		if hover := flakeHoverAt(model, lock, lock != nil, pos); hover != nil {
			return hover, nil
		}
	}
	file, err := h.scopesOf(ctx, doc)
	if err != nil {
		return nil, err
	}
	if hover := h.unitHover(ctx, doc, pos); hover != nil {
		return hover, nil
	}
	if hover := h.pathHover(doc, file, pos); hover != nil {
		return hover, nil
	}
	if hover := commandHover(doc, file, pos); hover != nil {
		return hover, nil
	}
	if hover := h.dataHover(doc, file, pos); hover != nil {
		return withSources(hover, doc, file, pos), nil
	}
	if hover := h.goTestHover(ctx, doc, file, pos); hover != nil {
		return hover, nil
	}
	// First, as it says more about an argument than callHover. The arguments of a builder are never options.
	if hover := derivationHover(doc, file, pos); hover != nil {
		return withSources(hover, doc, file, pos), nil
	}
	if hover := h.callHover(ctx, doc, file, pos); hover != nil {
		return withSources(hover, doc, file, pos), nil
	}
	if hover := h.packageHover(ctx, doc, file, pos); hover != nil {
		return withSources(hover, doc, file, pos), nil
	}
	if hover := h.optionHover(ctx, doc, file, pos); hover != nil {
		return withSources(hover, doc, file, pos), nil
	}
	if hover := h.groupHover(doc, pos); hover != nil {
		return withSources(hover, doc, file, pos), nil
	}
	if use, ok := file.BuiltinAt(doc.tree, pos); ok {
		return wrapValueHover(builtinMarkdown(file.Dialect, use.Builtin, use.Name), use.Range), nil
	}
	if hover := withSources(h.passedHover(ctx, doc, file, pos, valueHoverAt(file, pos)), doc, file, pos); hover != nil {
		return hover, nil
	}
	return nil, nil
}

// flakeHoverAt returns the hover for the input under pos, or nil. It matches an
// input name or url range directly, and a follows target (top-level or nested)
// by describing the input it points at.
func flakeHoverAt(file *flake.File, lock *flake.Lock, hasLock bool, pos syntax.Position) *Hover {
	if file == nil {
		return nil
	}
	byName := inputsByName(file)

	for _, in := range file.Inputs {
		if rangeContainsPosition(in.NameRange, pos) {
			return inputHover(in, lock, hasLock, in.NameRange)
		}
		if in.HasURL && rangeContainsPosition(in.URLRange, pos) {
			return inputHover(in, lock, hasLock, in.URLRange)
		}
	}

	for _, in := range file.Inputs {
		if in.HasTopFollows && rangeContainsPosition(in.TopFollowsRange, pos) {
			return followsTargetHover(in.TopFollows, in.TopFollowsRange, byName, lock, hasLock)
		}
		for _, edge := range in.Follows {
			if rangeContainsPosition(edge.TargetRange, pos) {
				return followsTargetHover(edge.Target, edge.TargetRange, byName, lock, hasLock)
			}
		}
	}
	return nil
}

// followsTargetHover renders the hover for the input named by target's first
// segment, anchored on r. A target that names no declared input yields nil (the
// dangling-follows diagnostic already covers it).
func followsTargetHover(target string, r syntax.Range, byName map[string]*flake.Input, lock *flake.Lock, hasLock bool) *Hover {
	in, ok := byName[firstFollowsSegment(target)]
	if !ok {
		return nil
	}
	return inputHover(in, lock, hasLock, r)
}

// inputHover renders the markdown hover for one input, anchored on r. The lock
// section is included only when a lock is present.
func inputHover(in *flake.Input, lock *flake.Lock, hasLock bool, r syntax.Range) *Hover {
	var b strings.Builder
	fmt.Fprintf(&b, "**input** `%s`", in.Name)
	if in.HasURL {
		fmt.Fprintf(&b, "\n- url: `%s`", in.URL)
	}
	if in.HasTopFollows {
		fmt.Fprintf(&b, "\n- follows: `%s`", in.TopFollows)
	}
	if in.Flake != nil && !*in.Flake {
		b.WriteString("\n- flake = false")
	}
	if hasLock && lock != nil {
		writeLockSection(&b, in.Name, lock)
	}
	return &Hover{
		Contents: MarkupContent{Kind: "markdown", Value: b.String()},
		Range:    toProtocolRange(r),
	}
}

// writeLockSection appends the lock detail for input name. It resolves the root
// lock ref: a direct key renders the locked source, rev and lastModified; a
// follows path is reported but not chased. An input absent from the lock's root
// inputs is flagged.
func writeLockSection(b *strings.Builder, name string, lock *flake.Lock) {
	ref, ok := lock.RootInputs()[name]
	if !ok {
		b.WriteString("\n- not in flake.lock")
		return
	}
	if len(ref.Follows) > 0 {
		fmt.Fprintf(b, "\n- locked via follows: `%s`", strings.Join(ref.Follows, "/"))
		return
	}
	if ref.Key == "" {
		return
	}
	node, ok := lock.Nodes[ref.Key]
	if !ok {
		return
	}
	// A flake.lock pins a revision, not a version; the original ref is the honest
	// answer to "what does this input track" when the pin names a channel or tag
	// (e.g. `nixos-25.05`, `v1.17.4`).
	if node.Original != nil && node.Original.Ref != "" {
		fmt.Fprintf(b, "\n- ref: `%s`", node.Original.Ref)
	}
	if node.Locked == nil {
		return
	}
	locked := node.Locked
	if src := lockedSource(locked); src != "" {
		fmt.Fprintf(b, "\n- locked: `%s`", src)
	}
	if locked.Rev != "" {
		rev := locked.Rev
		if len(rev) > 12 {
			rev = rev[:12]
		}
		fmt.Fprintf(b, "\n- rev: `%s`", rev)
	}
	if locked.LastModified > 0 {
		fmt.Fprintf(b, "\n- lastModified: %s", time.Unix(locked.LastModified, 0).UTC().Format("2006-01-02"))
	}
}

// lockedSource renders a locked source as `<type>:<owner>/<repo>` when owner and
// repo are present, else the raw URL, else empty.
func lockedSource(src *flake.SourceRef) string {
	if src.Owner != "" && src.Repo != "" {
		return fmt.Sprintf("%s:%s/%s", src.Type, src.Owner, src.Repo)
	}
	return src.URL
}

// flakeDefinitionAt resolves a follows target or an outputs formal under pos to
// the declaration of the input it names, or nil.
func flakeDefinitionAt(file *flake.File, uri string, pos syntax.Position) *Location {
	byName := inputsByName(file)

	for _, in := range file.Inputs {
		if in.HasTopFollows && rangeContainsPosition(in.TopFollowsRange, pos) {
			return inputNameLocation(byName, in.TopFollows, uri)
		}
		for _, edge := range in.Follows {
			if rangeContainsPosition(edge.TargetRange, pos) {
				return inputNameLocation(byName, edge.Target, uri)
			}
		}
	}

	if file.Outputs != nil {
		for name, r := range file.Outputs.Formals {
			if name == "self" || !rangeContainsPosition(r, pos) {
				continue
			}
			if in, ok := byName[name]; ok {
				return &Location{URI: uri, Range: toProtocolRange(in.NameRange)}
			}
			return nil
		}
	}
	return nil
}

// inputNameLocation returns the declaration location of the input named by
// target's first segment, or nil.
func inputNameLocation(byName map[string]*flake.Input, target, uri string) *Location {
	if in, ok := byName[firstFollowsSegment(target)]; ok {
		return &Location{URI: uri, Range: toProtocolRange(in.NameRange)}
	}
	return nil
}

// inputsByName indexes a flake file's inputs by name.
func inputsByName(file *flake.File) map[string]*flake.Input {
	byName := make(map[string]*flake.Input, len(file.Inputs))
	for _, in := range file.Inputs {
		byName[in.Name] = in
	}
	return byName
}

// firstFollowsSegment returns the first slash-separated segment of a follows
// target, which names the top-level input the target resolves through.
func firstFollowsSegment(target string) string {
	if i := strings.IndexByte(target, '/'); i >= 0 {
		return target[:i]
	}
	return target
}
