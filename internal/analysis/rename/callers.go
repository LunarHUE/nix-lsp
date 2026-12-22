package rename

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Argument is a renamed argument of the function a file evaluates to.
type Argument struct {
	Name, NewName string
	// args counts the arguments the function takes before the one with Name.
	args int
}

// Workspace is where callers are looked for.
type Workspace struct {
	Root string
	// Paths are the absolute paths of the Nix files.
	Paths []string
	// Read returns the content of one of them. A file that is gone gives
	// fs.ErrNotExist.
	Read    func(path string) ([]byte, error)
	Dialect dialect.Dialect
}

// FileEdit is a file and the edits that change it.
type FileEdit struct {
	Path   string
	Source []byte
	Edits  []edit.Edit
}

// Callers returns the edits in every file that calls the function in target. It
// refuses unless every mention of target in the workspace is a call it can read.
// It keeps only the files it edits, and parses only those that load target.
func (a *Argument) Callers(ctx context.Context, w Workspace, target string) ([]FileEdit, error) {
	base := filepath.Base(target)
	switch {
	case base == "flake.nix":
		return nil, refuse("%s is an argument of a flake, which Nix passes by name.", a.Name)
	case filepath.Dir(target) == filepath.Clean(w.Root) && (base == "default.nix" || base == "shell.nix"):
		return nil, refuse("%s is an argument of %s, which can be passed by name on the command line.", a.Name, base)
	}
	var edits []FileEdit
	called, packaged, overrider := false, false, ""
	for _, path := range w.Paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		src, err := w.Read(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, refuse("%s cannot be read, so not all callers of this function are known.", path)
		}
		in := func(err error) error {
			var refusal Refusal
			if errors.As(err, &refusal) {
				name, relErr := filepath.Rel(w.Root, path)
				if relErr != nil {
					name = path
				}
				return Refusal(filepath.ToSlash(name) + ": " + string(refusal))
			}
			return err
		}
		if overrider == "" && bytes.Contains(src, []byte("override")) && bytes.Contains(src, []byte(a.Name)) && overrides(src, a.Name) {
			overrider = path
		}
		loads, err := a.loads(path, src, target)
		if err != nil {
			return nil, in(err)
		}
		if len(loads) == 0 {
			continue
		}
		if path == target {
			return nil, in(refuse("The file loads itself, so not all calls of its function can be followed."))
		}
		tree, err := syntax.ParseCtx(ctx, src)
		if err != nil {
			return nil, err
		}
		changed, usesPackage, err := a.callsIn(ctx, tree, scopes.AnalyzeIn(w.Dialect, tree), loads)
		if err != nil {
			return nil, in(err)
		}
		called, packaged = true, packaged || usesPackage
		if len(changed) > 0 {
			edits = append(edits, FileEdit{Path: path, Source: src, Edits: changed})
		}
	}
	if !called {
		return nil, refuse("%s is an argument that callers pass by name, and no file in the workspace calls this function, so its callers are not known.", a.Name)
	}
	if packaged && overrider != "" {
		return nil, refuse("%s may be passed by name in an override in %s.", a.Name, overrider)
	}
	return edits, nil
}

// callsIn returns the edits in one file, which has a path to the function at each
// offset of loads.
func (a *Argument) callsIn(ctx context.Context, tree *syntax.Tree, file *scopes.File, loads []int) (edits []edit.Edit, packaged bool, err error) {
	p := newPlan(ctx, tree, file, a.Name, a.NewName)
	p.caller = true
	paths := map[int]syntax.Node{}
	tree.Walk(func(n syntax.Node) bool {
		if n.Kind() == "path_expression" {
			paths[n.StartByte()] = n
		}
		return true
	})
	for _, at := range loads {
		path := paths[at]
		v := value{function: true, steps: slices.Repeat([]step{{call: true}}, a.args)}
		node := path
		for node.Parent().Kind() == "parenthesized_expression" {
			node = node.Parent()
		}
		call := node.Parent()
		function, argument, ok := syntax.Application(call)
		switch {
		case path.IsZero():
			return nil, false, refuse("The file has a syntax error, so not every use of %s can be found.", a.Name)
		case !ok || argument != node:
			return nil, false, p.lost(path, v)
		case isImport(file, function):
		case isCallPackage(file, function):
			v.fills, packaged = true, true
		default:
			return nil, false, p.lost(path, v)
		}
		if err := p.follow(v.in(call)); err != nil {
			return nil, false, err
		}
	}
	edits, err = p.finish()
	return edits, packaged, err
}

func isImport(file *scopes.File, function syntax.Node) bool {
	o := file.Origin(function)
	return o.Kind == scopes.OriginGlobal && o.Name == "import"
}

// isCallPackage goes by the name when the package set comes from outside the file,
// as in `final: prev: final.callPackage`.
func isCallPackage(file *scopes.File, function syntax.Node) bool {
	if o := file.Origin(function); o.Kind == scopes.OriginPackages {
		return len(o.Rest) > 0 && o.Rest[len(o.Rest)-1] == "callPackage"
	}
	function = syntax.Unwrap(function)
	if function.Kind() != "select_expression" || !function.ChildByFieldName("default").IsZero() {
		return false
	}
	path, ok := syntax.StaticPath(function.ChildByFieldName("attrpath"))
	return ok && path[len(path)-1] == "callPackage" &&
		file.Origin(function.ChildByFieldName("expression")).Kind == scopes.OriginUnknown
}

// loads returns the offsets of the paths in src that lead to target. It refuses
// when src computes a path that could. It reads tokens, because most files hold no
// such path and need no syntax tree.
func (a *Argument) loads(source string, src []byte, target string) ([]int, error) {
	folder, base := filepath.Split(target)
	folder = filepath.ToSlash(filepath.Clean(folder))
	target = filepath.ToSlash(target)
	// text is how a string that ends in the path of target spells it.
	text, isDefault := "/"+base, base == "default.nix"
	if isDefault {
		text = "/" + filepath.Base(folder) + "/" + base
	}
	folderText := "/" + filepath.Base(filepath.Dir(folder)) + "/" + filepath.Base(folder)
	if !bytes.Contains(src, []byte("./")) && !bytes.Contains(src, []byte(base)) &&
		!(isDefault && bytes.Contains(src, []byte(filepath.Base(folder)))) {
		return nil, nil
	}

	tokens := slices.DeleteFunc(syntax.Lex(src), func(t syntax.Token) bool { return t.Kind == syntax.TokenComment })
	word := func(i int) string {
		if i < 0 || i >= len(tokens) {
			return ""
		}
		return string(src[tokens[i].Start:tokens[i].End])
	}
	kind := func(i int, k syntax.TokenKind) bool { return i >= 0 && i < len(tokens) && tokens[i].Kind == k }
	computed := func(i int) error {
		return refuse("Line %d computes a path that can lead to the function with argument %s, so not all callers are known.",
			bytes.Count(src[:tokens[i].Start], []byte("\n"))+1, a.Name)
	}
	// reaches reports whether path names target, or its folder when that stands for
	// target.
	reaches := func(path string) bool { return path == target || isDefault && path == folder }

	var found []int
	for i := range tokens {
		if kind(i, syntax.TokenStringText) {
			if s := word(i); strings.Contains(s, text) || isDefault && strings.HasSuffix(s, folderText) {
				return nil, computed(i)
			}
			continue
		}
		literal := word(i)
		if !kind(i, syntax.TokenPath) || strings.ContainsAny(literal, "<:~") {
			continue
		}
		path := literal
		if !filepath.IsAbs(path) {
			path = filepath.Join(filepath.Dir(source), filepath.FromSlash(literal))
		}
		path = filepath.ToSlash(path)
		if kind(i+1, syntax.TokenInterpOpen) && tokens[i+1].Start == tokens[i].End {
			if strings.HasSuffix(literal, "/") {
				path += "/"
			}
			if strings.HasPrefix(target, path) {
				return nil, computed(i)
			}
			continue
		}
		if !reaches(path) && !strings.HasPrefix(target, path+"/") {
			continue
		}
		before, after := i-1, i+1
		for word(before) == "(" && word(after) == ")" {
			before, after = before-1, after+1
		}
		// What the literal is joined to, when it is a string without interpolation.
		joined, closed := "", true
		switch {
		case word(after) == "+":
			switch {
			case kind(after+1, syntax.TokenStringOpen) && kind(after+2, syntax.TokenStringText):
				joined, closed = word(after+2), kind(after+3, syntax.TokenStringClose)
			case !kind(after+1, syntax.TokenStringOpen) || !kind(after+2, syntax.TokenStringClose):
				closed = false
			}
		case kind(before, syntax.TokenInterpOpen) && kind(after, syntax.TokenInterpClose):
			switch {
			case kind(after+1, syntax.TokenStringText):
				joined, closed = word(after+1), kind(after+2, syntax.TokenStringClose)
			case !kind(after+1, syntax.TokenStringClose):
				closed = false
			}
		case reaches(path):
			found = append(found, tokens[i].Start)
			continue
		case !harmless(word(before), word(before-1), word(after)):
			return nil, computed(i)
		}
		if whole := path + joined; reaches(filepath.ToSlash(filepath.Clean(whole))) || !closed && strings.HasPrefix(target, whole) {
			return nil, computed(i)
		}
	}
	return found, nil
}

// harmless reports whether a folder is used in a way that does not look for the
// files in it: loaded as its own default.nix, in a list of modules, or as sources
// to build.
func harmless(before, beforeThat, after string) bool {
	switch before {
	case "import", "callPackage", "cleanSource", "gitTracked":
		return true
	case "=":
		switch beforeThat {
		case "src", "root", "path", "self", "outPath":
			return after == ";"
		}
	}
	isPath := func(word string) bool { return strings.Contains(word, "/") && word != "//" }
	return (before == "[" || isPath(before)) && (after == "]" || after == "(" || isPath(after))
}

// overrides reports whether src calls an `override` with something that has name
// in it, or that cannot be read.
func overrides(src []byte, name string) bool {
	tokens := slices.DeleteFunc(syntax.Lex(src), func(t syntax.Token) bool { return t.Kind == syntax.TokenComment })
	word := func(i int) string { return string(src[tokens[i].Start:tokens[i].End]) }
	for i := 0; i+1 < len(tokens); i++ {
		if tokens[i].Kind != syntax.TokenIdent || word(i) != "override" || word(i+1) == "=" {
			continue
		}
		j := i + 1
		if word(j) == "rec" && j+1 < len(tokens) {
			j++
		}
		if tokens[j].Kind == syntax.TokenIdent {
			return true
		}
		for depth := 0; j < len(tokens); j++ {
			switch word(j) {
			case "(", "{", "[", "${":
				depth++
			case ")", "}", "]":
				depth--
			case name:
				return true
			}
			if depth <= 0 {
				break
			}
		}
		i = j - 1 // what is inside has been searched
	}
	return false
}
