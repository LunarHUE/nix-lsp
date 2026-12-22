package signature

import (
	"bytes"
	"context"
	"sort"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Help is a call whose function is known.
type Help struct {
	Function *Function
	// Param is the index of the current argument, and Formal of the current
	// attribute in it, or -1.
	Param, Formal int
	// Set is the attribute set the cursor is in, if that is the argument.
	Set *Set
}

// Argument returns the current argument.
func (h *Help) Argument() *Param { return &h.Function.Params[h.Param] }

// Sources gives access to functions outside the file. A nil field has none.
type Sources struct {
	// Load returns the file that the path literal in from names, or nil.
	Load func(from *scopes.File, path syntax.Node) *scopes.File
	// Lib returns a function of nixpkgs' lib and Package one of its package set.
	Lib, Package func(path []string) *Function
}

// maxHops bounds the files one question may read.
const maxHops = 8

// maxCalls bounds the calls around the cursor that At looks at. Each can have a
// function that is as far away as the start of the file.
const maxCalls = 8

// maxParses bounds the completions of half-typed code that At tries.
const maxParses = 3

// At returns the innermost call at offset with a known function. The tree is of
// the whole source, and file is its scopes.
func At(ctx context.Context, tree *syntax.Tree, file *scopes.File, offset int, sources Sources) (Help, bool) {
	src := tree.Content()
	calls := CallsAt(src, offset)
	if len(calls) == 0 {
		return Help{}, false
	}
	shift := func(at int) int { return at }
	if tree.Root().HasError() {
		var ok bool
		if tree, shift, ok = complete(ctx, syntax.Around(src, offset), offset); !ok {
			return Help{}, false
		}
		file = scopes.AnalyzeIn(file.Dialect, tree)
	}
	for _, call := range calls[:min(len(calls), maxCalls)] {
		if h, ok := call.resolve(src, tree, file, shift, sources); ok {
			return h, true
		}
	}
	return Help{}, false
}

// functionName returns the source of a function, or a word for a long one.
func functionName(source []byte) string {
	if len(source) > 60 || bytes.ContainsRune(source, '\n') {
		return "function"
	}
	return string(source)
}

func (c Call) resolve(src []byte, tree *syntax.Tree, file *scopes.File, shift func(int) int, sources Sources) (Help, bool) {
	active := len(c.Args)
	for k := 0; k <= active; {
		end := c.Func.End
		if k > 0 {
			end = c.Args[k-1].End
		}
		node := tree.ExpressionSpanning(shift(c.Func.Start), shift(end-1)+1)
		if node.IsZero() {
			return Help{}, false
		}
		f, params := sources.function(file, node)
		if params == 0 {
			return Help{}, false
		}
		if active-k >= params {
			k += params
			continue
		}
		if f == nil {
			return Help{}, false
		}
		f.Name = functionName(src[c.Func.Start:end])
		h := Help{Function: f, Param: active - k, Formal: -1, Set: c.Set}
		p := h.Argument()
		if s := c.Set; s != nil && s.Lambda && !p.Fixpoint {
			h.Set = nil
		} else if s != nil && s.Attr != "" {
			for i := range p.Formals {
				if p.Formals[i].Name == s.Attr {
					h.Formal = i
				}
			}
		}
		if c.Inside && (h.Set == nil || !p.Pattern) {
			return Help{}, false
		}
		return h, true
	}
	return Help{}, false
}

// function returns the function that is the value of node, and how many arguments
// it takes. The count alone is known for `import` and callPackage.
func (s Sources) function(file *scopes.File, node syntax.Node) (*Function, int) {
	found := func(f *Function) (*Function, int) {
		if f == nil {
			return nil, 0
		}
		return f, len(f.Params)
	}
	o := file.Origin(node)
	called := o.Kind == scopes.OriginImport && isCallPackage(file, node)
	for range maxHops {
		switch o.Kind {
		case scopes.OriginValue:
			f := FromNode(o.Expr)
			if f != nil && called {
				f.Params[0].Filled = true
			}
			return found(f)
		case scopes.OriginGlobal:
			return found(Builtin(file.Dialect, o.Name))
		case scopes.OriginImport:
			if s.Load == nil {
				return nil, 0
			}
			next := s.Load(file, o.Expr)
			if next == nil {
				return nil, 0
			}
			file, o = next, next.TopOrigin(o.Rest, o.Args)
			continue
		case scopes.OriginPackages:
			if len(o.Rest) == 1 && o.Rest[0] == "callPackage" {
				return callPackage(), 1
			}
		}
		if path, ok := file.LibPath(node); ok && s.Lib != nil && len(path) > 0 {
			return found(s.Lib(path))
		}
		if path, ok := file.PackagePath(node); ok && s.Package != nil && len(path) > 0 {
			return found(s.Package(path))
		}
		return nil, 0
	}
	return nil, 0
}

func isCallPackage(file *scopes.File, node syntax.Node) bool {
	function, _, ok := syntax.Application(syntax.Unwrap(node))
	if !ok {
		return false
	}
	o := file.Origin(function)
	return o.Kind == scopes.OriginPackages && len(o.Rest) > 0 && o.Rest[len(o.Rest)-1] == "callPackage"
}

func callPackage() *Function {
	return &Function{Params: []Param{
		{Name: "path", Doc: "The file with the package, a function that takes its dependencies."},
	}}
}

// Builtin returns the signature of a builtin, or nil when the dialect lacks it or
// it is no function.
func Builtin(d dialect.Dialect, name string) *Function {
	b, ok := dialect.LookupBuiltin(name)
	if !ok || b.Arity == 0 || !d.Builtin(b).OK() {
		return nil
	}
	f := &Function{Doc: b.Doc()}
	for i := range b.Arity {
		p := Param{Name: "arg"}
		if i < len(b.Args) {
			p.Name = b.Args[i]
		}
		f.Params = append(f.Params, p)
	}
	return f
}

// complete parses src with the text that is missing at offset, and returns where
// an offset before that text ends up. Later code keeps its place in the file, so
// that names it defines stay known.
func complete(ctx context.Context, src []byte, offset int) (*syntax.Tree, func(int) int, bool) {
	var best *syntax.Tree
	fewest := 0
	for i, text := range completions(src, offset) {
		if i == maxParses {
			break
		}
		content := make([]byte, 0, len(src)+len(text))
		content = append(append(append(content, src[:offset]...), text...), src[offset:]...)
		tree, err := syntax.ParseCtx(ctx, content)
		if err != nil {
			return nil, nil, false
		}
		if !tree.Root().HasError() {
			return tree, func(at int) int { return at }, true
		}
		if n := tree.ErrorCount(); best == nil || n < fewest {
			best, fewest = tree, n
		}
	}
	repair, err := syntax.Repair(ctx, best)
	if err != nil {
		return nil, nil, false
	}
	return repair.Tree, func(at int) int {
		return at + sort.SearchInts(repair.Inserted, at+1)
	}, true
}

// completions returns texts that may turn src into valid code when inserted at
// offset, the most likely first.
func completions(src []byte, offset int) []string {
	s := scan(src, offset)
	next, closers := after(src, offset)
	open := s.stack[1:]

	// The code after the cursor closes the outer constructs, so the inner ones are
	// the ones left open.
	unclosed := 0
	for _, f := range open {
		if f.kind != 'B' {
			unclosed++
		}
	}
	unclosed = max(0, unclosed-closers)

	var b strings.Builder
	b.WriteString(s.operandText(src, offset))
	i := len(open) - 1
	for ; i >= 0 && unclosed > 0; i-- {
		b.WriteString(open[i].endText())
		if open[i].kind != 'B' {
			unclosed--
		}
	}
	text := b.String()
	for i >= 0 && open[i].kind == 'B' {
		i--
	}
	texts := []string{text}
	if i >= 0 && open[i].binds() {
		if ending := open[i].bindingText(); ending != "" && next != ";" && next != "=" {
			texts = []string{text + ending, text}
		}
	}
	// A keyword such as `then` may be missing too.
	if f := s.top(); f.rest() != "" && next != "then" && next != "else" && next != ";" {
		texts = append(texts, s.operandText(src, offset)+f.rest()+strings.TrimPrefix(texts[0], s.operandText(src, offset)))
	}
	return texts
}

// after returns the first token at or after offset, and how many constructs that
// are open at offset the code after it closes.
func after(src []byte, offset int) (next string, closers int) {
	depth := 0
	for _, tok := range syntax.Lex(src) {
		if tok.Start < offset || tok.Kind == syntax.TokenComment {
			continue
		}
		text := string(src[tok.Start:tok.End])
		if next == "" {
			next = text
		}
		opens, closes := false, false
		switch tok.Kind {
		case syntax.TokenStringOpen, syntax.TokenInterpOpen:
			opens = true
		case syntax.TokenStringClose, syntax.TokenInterpClose:
			closes = true
		case syntax.TokenPunct:
			opens = text == "{" || text == "(" || text == "["
			closes = text == "}" || text == ")" || text == "]"
		case syntax.TokenIdent:
			opens, closes = text == "let", text == "in"
		}
		switch {
		case opens:
			depth++
		case closes && depth > 0:
			depth--
		case closes:
			closers++
		}
	}
	return next, closers
}
