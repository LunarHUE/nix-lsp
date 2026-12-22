package eval

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Hosts lists the configurations of the flake, in the order of hostKinds.
func (e *Engine) Hosts(ctx context.Context) ([]Host, error) {
	return ask(ctx, e, priorityAsk, "hosts", func(ctx context.Context, s *session) ([]Host, error) {
		var names map[string][]string
		if err := s.ask(ctx, hostsExpr(), &names); err != nil {
			return nil, err
		}
		var hosts []Host
		for _, kind := range hostKinds {
			for _, name := range names[kind] {
				hosts = append(hosts, Host{kind, name})
			}
		}
		return hosts, nil
	})
}

// Option is what the configuration says about one option. Its texts have passed
// Value.Render, so they hold no value that looks like a secret.
type Option struct {
	// Path is the option's full name. For a home-manager module it starts with
	// home-manager.users.<name>.
	Path []string
	// Prefix is how many names of Path come before the name that was asked for.
	Prefix            int
	Type, Description string
	// Default and Value are Nix source text, or "" when there is none.
	Default, Value string
	// ValueError says why the value could not be evaluated.
	ValueError string
	// Set reports whether something other than the default sets the option.
	Set bool
	// Priority is the priority that won. It is 0 when unknown.
	Priority int
	// Definitions are the definitions with the winning priority. The module system
	// does not keep the others.
	Definitions []Definition
	// Declarations are the files that declare the option.
	Declarations []string
}

// Definition is one place that sets an option.
type Definition struct {
	// File is the path on disk, or "" when the file belongs to an input.
	File string
	// Name is the file in short, for showing.
	Name string
	// Value is Nix source text.
	Value string
	// Priority is 0 when unknown.
	Priority int
}

type rawOption struct {
	Found       bool     `json:"found"`
	Loc         []string `json:"loc"`
	Rest        []string `json:"rest"`
	Type        string   `json:"type"`
	Description string   `json:"description"`
	Default     *Value   `json:"default"`
	HasDefault  bool     `json:"hasDefault"`
	Priority    *int     `json:"prio"`
	Set         bool     `json:"set"`
	Value       *Value   `json:"value"`
	HasValue    bool     `json:"hasValue"`
	Definitions []struct {
		File     string `json:"file"`
		Priority *int   `json:"prio"`
		Value    *Value `json:"value"`
	} `json:"definitions"`
	Declarations []string `json:"declarations"`
}

// maxUsers bounds how many home-manager users are searched for one option.
const maxUsers = 8

// Option answers for the option at path in host. A path written in a home-manager
// module of a system configuration is looked up under each user too: file is where
// it was written, and an option that file sets is preferred. It returns nil when
// there is no such option.
func (e *Engine) Option(ctx context.Context, host Host, path []string, file string) (*Option, error) {
	if !host.valid() || len(path) == 0 {
		return nil, nil
	}
	key := cacheKey(append([]string{"option", host.Kind, host.Name, file}, path...)...)
	return ask(ctx, e, priorityAsk, key, func(ctx context.Context, s *session) (*Option, error) {
		own, err := s.option(ctx, host, path, 0)
		if err != nil || own.setBy(file) || host.Kind == "homeConfigurations" || path[0] == "home-manager" {
			return own, err
		}
		var users []string
		if err := s.ask(ctx, libName+".users "+host.expr(), &users); err != nil {
			if s.dead {
				return nil, err
			}
			return own, nil
		}
		var other *Option
		for _, user := range users[:min(len(users), maxUsers)] {
			prefix := []string{"home-manager", "users", user}
			home, err := s.option(ctx, host, slices.Concat(prefix, path), len(prefix))
			if s.dead {
				return nil, err
			}
			if err != nil || home == nil {
				continue
			}
			if home.setBy(file) {
				return home, nil
			}
			if other == nil {
				other = home
			}
		}
		if own == nil {
			return other, nil
		}
		return own, nil
	})
}

func (o *Option) setBy(file string) bool {
	return o != nil && slices.ContainsFunc(o.Definitions, func(d Definition) bool { return d.File == file && file != "" })
}

// option asks about one path. One broken value makes nix refuse the whole answer,
// so after a failure it asks for less.
func (s *session) option(ctx context.Context, host Host, path []string, prefix int) (*Option, error) {
	var first *Error
	for _, less := range []struct{ meta, values bool }{{true, true}, {false, true}, {true, false}, {false, false}} {
		var raw rawOption
		err := s.ask(ctx, libName+".option "+host.expr()+" "+nixArgument(map[string]any{
			"path": path, "meta": less.meta, "values": less.values,
		}), &raw)
		var failure *Error
		if errors.As(err, &failure) {
			if first == nil {
				first = failure
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		if !raw.Found {
			return nil, nil
		}
		o := raw.option(path, s.files, less.values)
		o.Prefix = prefix
		if !less.values && first != nil {
			o.ValueError = first.Message
		}
		// The rest of a path can be anything. Only what exists is an answer.
		if len(raw.Rest) > 0 && !raw.HasValue && len(o.Definitions) == 0 {
			return nil, nil
		}
		return o, nil
	}
	return nil, first
}

// option turns the answer into texts. values says whether the answer has values: a
// null in it means nothing otherwise.
func (r *rawOption) option(path []string, f files, values bool) *Option {
	text := func(v *Value) string {
		if !values {
			return ""
		}
		if v == nil {
			return "null"
		}
		return v.Render(path)
	}
	o := &Option{Path: path, Type: r.Type, Description: r.Description, Set: r.Set}
	if r.HasDefault {
		o.Default = text(r.Default)
	}
	if r.HasValue {
		o.Value = text(r.Value)
	}
	if r.Priority != nil {
		o.Priority = *r.Priority
	}
	for _, d := range r.Definitions {
		def := Definition{File: f.local(d.File), Name: f.short(d.File), Value: text(d.Value)}
		if d.Priority != nil {
			def.Priority = *d.Priority
		}
		if def.Priority < 1500 {
			o.Definitions = append(o.Definitions, def)
		}
	}
	for _, d := range r.Declarations {
		o.Declarations = append(o.Declarations, f.short(d))
	}
	return o
}

// short names a file for showing: relative to the workspace, or to the input it
// is in.
func (f files) short(name string) string {
	if local := f.local(name); local != "" {
		return "./" + strings.TrimPrefix(strings.TrimPrefix(local, f.root), "/")
	}
	if _, rest, ok := strings.Cut(name, "»/"); ok {
		return rest
	}
	return storeSource.ReplaceAllString(name, "")
}

// Check evaluates everything a build of host would need, without building. The
// error is an *Error when the configuration is at fault.
func (e *Engine) Check(ctx context.Context, host Host) error {
	if !host.valid() {
		return nil
	}
	_, err := ask(ctx, e, priorityCheck, cacheKey("check", host.Kind, host.Name), func(ctx context.Context, s *session) (string, error) {
		var drv string
		err := s.ask(ctx, libName+".check "+host.expr(), &drv)
		return drv, err
	})
	return err
}

// Package is one package a configuration installs.
type Package struct {
	Name    string
	Version string
}

// Packages lists what host puts on the PATH of the system and its users, at a git
// revision or, when rev is "", as it is on disk.
func (e *Engine) Packages(ctx context.Context, host Host, rev string) ([]Package, error) {
	if !host.valid() {
		return nil, nil
	}
	key := cacheKey("packages", host.Kind, host.Name, rev)
	return ask(ctx, e, priorityPreview, key, func(ctx context.Context, s *session) ([]Package, error) {
		if rev != "" {
			// Two loaded configurations could need twice the memory.
			e.drop()
			var err error
			if s, err = e.start(ctx, rev); err != nil {
				return nil, err
			}
			defer func() { e.note(s); s.close() }()
		}
		var raw [][2]string
		if err := s.ask(ctx, libName+".packages "+host.expr(), &raw); err != nil {
			return nil, err
		}
		packages := make([]Package, len(raw))
		for i, p := range raw {
			packages[i] = Package{p[0], p[1]}
		}
		return packages, nil
	})
}

// listBatch is about how many children of an option set one question covers when
// listing. Other questions get their turn in between.
const listBatch = 120

// OptionList streams the options of host in the format of nixpkgs' options.json.
// An option that cannot be described is left out.
func (e *Engine) OptionList(ctx context.Context, host Host) (io.ReadCloser, error) {
	if !host.valid() {
		return nil, errors.New("no configuration is chosen")
	}
	st := e.now(ctx)
	type part struct {
		Path  []string `json:"path"`
		Names []string `json:"names"`
	}
	list := func(p part) ([]map[string]json.RawMessage, error) {
		return run(e, st, priorityList, func(ctx context.Context, s *session) ([]map[string]json.RawMessage, error) {
			var entries []map[string]json.RawMessage
			err := s.ask(ctx, libName+".list "+host.expr()+" "+nixArgument(p), &entries)
			if err == nil {
				for _, entry := range entries {
					shortenDeclarations(entry, s.files)
				}
			}
			return entries, err
		})
	}
	children := func(path []string) ([]string, error) {
		return run(e, st, priorityList, func(ctx context.Context, s *session) ([]string, error) {
			var names []string
			err := s.ask(ctx, libName+".children "+host.expr()+" "+nixArgument(path), &names)
			return names, err
		})
	}
	names, err := children([]string{})
	if err != nil {
		return nil, err
	}
	var parts []part
	var small []string
	for _, name := range names {
		if name == "_module" {
			continue
		}
		below, err := children([]string{name})
		if err != nil && !isConfigError(err) {
			return nil, err
		}
		if len(below) < listBatch {
			small = append(small, name)
			continue
		}
		for batch := range slices.Chunk(below, listBatch) {
			parts = append(parts, part{[]string{name}, batch})
		}
	}
	for batch := range slices.Chunk(small, 20) {
		parts = append(parts, part{[]string{}, batch})
	}

	r, w := io.Pipe()
	stop := context.AfterFunc(ctx, func() { w.CloseWithError(ctx.Err()) })
	go func() {
		defer stop()
		written := 0
		var write func(p part) error
		write = func(p part) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			entries, err := list(p)
			if isConfigError(err) {
				if len(p.Names) == 1 {
					return nil
				}
				half := len(p.Names) / 2
				if err := write(part{p.Path, p.Names[:half]}); err != nil {
					return err
				}
				return write(part{p.Path, p.Names[half:]})
			}
			if err != nil {
				return err
			}
			for _, entry := range entries {
				name := optionName(entry["loc"])
				text, err := json.Marshal(entry)
				if err != nil || name == "" {
					continue
				}
				key, _ := json.Marshal(name)
				comma := ","
				if written == 0 {
					comma = "{"
				}
				written++
				if _, err := w.Write(slices.Concat([]byte(comma), key, []byte(":"), text)); err != nil {
					return err
				}
			}
			return nil
		}
		for _, p := range parts {
			if err := write(p); err != nil {
				w.CloseWithError(err)
				return
			}
		}
		end := "}"
		if written == 0 {
			end = "{}"
		}
		_, _ = io.WriteString(w, end)
		w.Close()
	}()
	return r, nil
}

func optionName(loc json.RawMessage) string {
	var path []string
	if json.Unmarshal(loc, &path) != nil {
		return ""
	}
	return PathName(path)
}

// PathName writes an option path as Nix source.
func PathName(path []string) string {
	names := make([]string, len(path))
	for i, name := range path {
		names[i] = syntax.QuoteAttr(name)
	}
	return strings.Join(names, ".")
}

func shortenDeclarations(entry map[string]json.RawMessage, f files) {
	var names []string
	if json.Unmarshal(entry["declarations"], &names) != nil {
		return
	}
	for i, name := range names {
		names[i] = f.short(name)
	}
	if text, err := json.Marshal(names); err == nil {
		entry["declarations"] = text
	}
}

// OptionsKey names everything the option list of host depends on, as far as that
// can be told without evaluating: the inputs, and the files that may declare or
// import something. It is fit for a file name.
func (e *Engine) OptionsKey(ctx context.Context, host Host) string {
	return optionsKey(ctx, e.cfg.Root, host)
}
