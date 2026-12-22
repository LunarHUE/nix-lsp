package static

import (
	"sort"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const (
	// CodeUnavailableBuiltin marks a builtin the current Nix does not have.
	CodeUnavailableBuiltin = "unavailable-builtin"
	// CodeUnavailableSyntax marks syntax the current Nix rejects.
	CodeUnavailableSyntax = "unavailable-syntax"
)

// DialectDiagnostics reports the builtins and the syntax in file that its dialect
// lacks. It reports nothing when the dialect is only a guess.
func DialectDiagnostics(file *scopes.File, tree *syntax.Tree) []syntax.Diagnostic {
	if file == nil || tree == nil || !file.Dialect.Known() {
		return nil
	}
	diagnostics := append(syntaxDiagnostics(file.Dialect, tree), builtinDiagnostics(file, tree)...)
	sort.SliceStable(diagnostics, func(i, j int) bool {
		return rangeLess(diagnostics[i].Range, diagnostics[j].Range)
	})
	return diagnostics
}

// builtinDiagnostics reports builtins the dialect lacks. Code that asks which
// builtins or which version it has is left alone.
func builtinDiagnostics(file *scopes.File, tree *syntax.Tree) []syntax.Diagnostic {
	type use struct {
		name string
		at   syntax.Range
	}
	var uses []use
	diagnostics := []syntax.Diagnostic{}
	asked := map[string]bool{}
	report := func(name string, at syntax.Range, lacks dialect.Verdict) {
		diagnostics = append(diagnostics, syntax.Diagnostic{
			Message: name + " " + lacks.Reason, Range: at,
			Code: CodeUnavailableBuiltin, Severity: syntax.SeverityWarning,
		})
	}
	// attribute notes the use of name from the set at from.
	attribute := func(from, name syntax.Node) {
		text, ok := syntax.StaticName(name)
		if !ok {
			return
		}
		b, ok := dialect.LookupBuiltin(text)
		if !ok || file.Dialect.Builtin(b).OK() {
			return
		}
		if file.IsBuiltins(from) {
			uses = append(uses, use{text, name.Range()})
		}
	}
	tree.Walk(func(n syntax.Node) bool {
		switch n.Kind() {
		case "select_expression":
			path := n.ChildByFieldName("attrpath").NamedChildren()
			if len(path) == 0 {
				break
			}
			if name, _ := syntax.StaticName(path[0]); name == "nixVersion" || name == "langVersion" {
				asked[""] = true
			}
			if n.ChildByFieldName("default").IsZero() {
				attribute(n.ChildByFieldName("expression"), path[0])
			}
		case "inherit_from":
			for _, attr := range n.ChildByFieldName("attrs").NamedChildren() {
				attribute(n.ChildByFieldName("expression"), attr)
			}
		case "has_attr_expression":
			for _, attr := range n.ChildByFieldName("attrpath").NamedChildren() {
				if name, ok := syntax.StaticName(attr); ok {
					asked[name] = true
				}
			}
		case "string_fragment":
			// Only a builtin's name matters, and those are short.
			if n.EndByte()-n.StartByte() < 64 {
				if name := n.Text(); isBuiltinName(name) {
					asked[name] = true
				}
			}
		}
		return true
	})
	if asked[""] {
		return nil
	}
	for _, u := range uses {
		if b, _ := dialect.LookupBuiltin(u.name); !asked[u.name] {
			report("builtins."+u.name, u.at, file.Dialect.Builtin(b))
		}
	}
	for _, ref := range file.References {
		if ref.Target != nil || ref.WithUncertain {
			continue
		}
		if b, lacks, ok := file.Dialect.Global(ref.Name); ok && !lacks.OK() && !asked[b.Name] {
			report(ref.Name, ref.Range, lacks)
		}
	}
	return diagnostics
}

func isBuiltinName(name string) bool {
	_, ok := dialect.LookupBuiltin(name)
	return ok
}

// syntaxDiagnostics reports syntax the dialect rejects.
func syntaxDiagnostics(d dialect.Dialect, tree *syntax.Tree) []syntax.Diagnostic {
	lacks := map[dialect.Syntax]string{}
	for kind, what := range map[dialect.Syntax]string{
		dialect.Pipe:              "the pipe operator",
		dialect.PipeMix:           "a mix of |> and <| without parentheses",
		dialect.PathInterpolation: "an interpolated path",
		dialect.URLLiteral:        "an unquoted URL",
		dialect.AncientLet:        "a let without in",
		dialect.Overrides:         "__overrides in a rec set",
		dialect.CRLFString:        "a CRLF line ending in a string",
	} {
		if v := d.Syntax(kind); !v.OK() {
			lacks[kind] = what + " " + v.Reason
		}
	}
	if _, ok := lacks[dialect.Pipe]; ok {
		delete(lacks, dialect.PipeMix)
	}
	if len(lacks) == 0 {
		return nil
	}

	var diagnostics []syntax.Diagnostic
	report := func(kind dialect.Syntax, at syntax.Range) {
		if message, ok := lacks[kind]; ok {
			diagnostics = append(diagnostics, syntax.Diagnostic{
				Message: message, Range: at, Code: CodeUnavailableSyntax, Severity: syntax.SeverityError,
			})
		}
	}
	tree.Walk(func(n syntax.Node) bool {
		switch n.Kind() {
		case "binary_expression":
			operator := pipeOperator(n)
			if operator == "" {
				break
			}
			// One report covers a whole chain.
			parent := pipeOperator(n.Parent())
			if parent == "" {
				first := n
				for left := n; pipeOperator(left) != ""; left = left.ChildByFieldName("left") {
					first = left
				}
				report(dialect.Pipe, first.ChildByFieldName("operator").Range())
			} else if parent != operator {
				report(dialect.PipeMix, n.ChildByFieldName("operator").Range())
			}
		case "uri_expression":
			report(dialect.URLLiteral, n.Range())
		case "let_attrset_expression":
			start := n.Range().Start
			end := start
			end.Character += len("let")
			report(dialect.AncientLet, syntax.Range{Start: start, End: end})
		case "path_expression", "hpath_expression":
			for _, child := range n.NamedChildren() {
				if child.Kind() == "interpolation" {
					report(dialect.PathInterpolation, child.Range())
					break
				}
			}
		case "binding":
			path := n.ChildByFieldName("attrpath").NamedChildren()
			if len(path) == 0 || n.Parent().Parent().Kind() != "rec_attrset_expression" {
				break
			}
			if name, _ := syntax.StaticName(path[0]); name == "__overrides" {
				report(dialect.Overrides, path[0].Range())
			}
		case "string_fragment":
			// A file with CRLF line endings has them in every such string.
			if _, ok := lacks[dialect.CRLFString]; !ok {
				break
			}
			if i := strings.Index(n.Text(), "\r\n"); i >= 0 {
				at := n.StartByte() + i
				report(dialect.CRLFString, syntax.Range{Start: tree.PositionAt(at), End: tree.PositionAt(at + 2)})
				delete(lacks, dialect.CRLFString)
			}
		}
		return true
	})
	return diagnostics
}

// pipeOperator returns the operator of a pipe, or "".
func pipeOperator(n syntax.Node) string {
	if n.Kind() != "binary_expression" {
		return ""
	}
	switch operator := n.ChildByFieldName("operator").Text(); operator {
	case "|>", "<|":
		return operator
	}
	return ""
}
