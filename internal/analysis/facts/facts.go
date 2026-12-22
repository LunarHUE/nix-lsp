// Package facts wires production analysis queries onto the memo engine.
package facts

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	importedges "github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/static"
	"github.com/wesleybaldwin/nix-lsp/internal/memo"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const (
	QueryFileInput       = "FileInput"
	QueryWorkspace       = "Workspace"
	QueryParseTree       = "ParseTree"
	QuerySyntaxErrors    = "SyntaxErrors"
	QueryImportEdges     = "ImportEdges"
	QueryScopes          = "Scopes"
	QueryFileDiagnostics = "FileDiagnostics"
	QueryFlakeLock       = "FlakeLock"
	QueryFlakeModel      = "FlakeModel"
	QueryGitState        = "GitState"
	QueryDialect         = "Dialect"
)

const workspaceInputID = "current"

// flakeLockInputID keys the single current flake.lock input, mirroring the
// workspace singleton-input pattern.
const flakeLockInputID = "current"

// gitStateInputID keys the single current git-state version input, mirroring the
// workspace singleton-input pattern.
const gitStateInputID = "current"

// dialectInputID keys the single current dialect input.
const dialectInputID = "current"

// fileIDSeparator joins a file's path and content hash into a single memo key
// ID. Path is a genuine input to path-dependent queries (relative import
// resolution), so two files with identical content but different paths must not
// share one entry. The NUL byte cannot appear in a filesystem path, so the
// split is unambiguous.
const fileIDSeparator = "\x00"

// FileInput is the content and path data for one file identity.
type FileInput struct {
	Path    string
	Content []byte
}

// FileID returns the composite memo key ID for a file at path with the given
// content hash. All file-derived queries key on this so that identical content
// at different paths stays distinct.
func FileID(path, hash string) string {
	return path + fileIDSeparator + hash
}

// Register installs the production analysis queries.
func Register(engine *memo.Engine) {
	engine.Register(QueryParseTree, parseTree)
	engine.Register(QuerySyntaxErrors, syntaxErrors)
	engine.Register(QueryImportEdges, importEdges)
	engine.Register(QueryScopes, scopesQuery)
	engine.Register(QueryFlakeModel, flakeModel)
	engine.Register(QueryFileDiagnostics, fileDiagnostics)
	// An input rather than a query, because a scratch engine runs queries itself
	// and reads only inputs from its parent.
	SetDialect(engine, dialect.Dialect{})
}

// workspaceInput is the workspace with its set of git-tracked paths, which every
// file's import edges need. Building the set once per workspace rather than once
// per file keeps indexing linear.
type workspaceInput struct {
	project.Workspace
	tracked map[string]bool
}

// SetWorkspace stores the current workspace input.
func SetWorkspace(engine *memo.Engine, workspace project.Workspace) {
	engine.SetInput(WorkspaceKey(), workspaceInput{workspace, static.TrackedFiles(workspace)})
}

// SetFlakeLock stores the raw flake.lock bytes as the current lock input. An
// absent lock file is represented by nil content. The bytes are cloned so the
// DeepEqual input dedup keys on content.
func SetFlakeLock(engine *memo.Engine, content []byte) {
	engine.SetInput(FlakeLockKey(), cloneBytes(content))
}

// SetGitState stores the current git-state version token as the git-state input.
// The token is an opaque version string derived by the server from the workspace
// git index (see the server's index stat); a change to it invalidates every
// query that folds in the git-tracked set, which the import-edges query does. An
// empty token represents no git repository. This makes git state a first-class
// memo input so a terminal `git add`/commit — which mutates the index but touches
// no .nix file — can no longer serve a cached, stale GitTracked edge.
func SetGitState(engine *memo.Engine, token string) {
	engine.SetInput(GitStateKey(), token)
}

// SetDialect stores the Nix dialect files are analyzed in. Until it is called,
// they are analyzed as a guess that allows everything.
func SetDialect(engine *memo.Engine, d dialect.Dialect) {
	engine.SetInput(DialectKey(), d)
}

// SetFileInput stores the current file input for fileID. fileID must be a
// composite produced by FileID(path, hash). It never evicts: feature requests
// (hover/completion/symbols) register inputs from whatever snapshot they hold,
// which may be slightly older than the one the diagnostics writer registered,
// and an evicting registration here could tear down the newer FileID's entries
// out from under a mid-flight diagnostics compute (losing that edit's publish,
// with nothing to re-trigger it). Eviction belongs to SupersedeFileInput, which
// only the single writer per path calls.
func SetFileInput(engine *memo.Engine, fileID string, input FileInput) {
	input.Content = cloneBytes(input.Content)
	engine.SetInput(FileInputKey(fileID), input)
}

// FileInputFor registers the file identified by path, contentHash, and content
// as the current file input on the memo engine and returns its composite
// fileID. It is the single constructor for the {FileID, SetFileInput} tuple:
// every caller that needs a file analyzed goes through it (or through
// SupersedeFileInput, which wraps it), so registering a file's identity has
// exactly one spelling in the codebase.
func FileInputFor(engine *memo.Engine, path, contentHash string, content []byte) string {
	fileID := FileID(path, contentHash)
	SetFileInput(engine, fileID, FileInput{Path: path, Content: content})
	return fileID
}

// SupersedeFileInput registers the file input like FileInputFor and then evicts
// every entry left over from a superseded FileID of the same path. ONLY the
// single writer per path — the server's diagnostics coalescer, which computes
// exactly once per settled edit — may call it; that single-writer discipline is
// what makes eviction safe (no other writer can concurrently install an older
// hash for the path and evict this one's entries mid-compute; concurrent feature
// READS of an evicted key are safe per Engine.Forget's contract).
//
// Bounding the memo across an editing session. Every edit mints a fresh
// FileID(path, hash), so the input key and all derived keys (ParseTree,
// ImportEdges, Scopes, FlakeModel, FileDiagnostics) change ID on every
// keystroke; nothing else ever drops the old ones, so the entry map would grow
// without bound. Because every file-derived key stores the composite fileID in
// its ID field (path + NUL + hash), a stateless predicate identifies the whole
// superseded subgraph: keys whose ID belongs to this path (the exact
// "path\x00" prefix — NUL cannot appear in a path, so no sibling path matches)
// but is not the fileID just installed. Evicting them holds the map at roughly
// one live file's worth of entries per path, and the sweep is self-healing: any
// straggler a non-evicting feature registration left behind is dropped on the
// next edit's supersession. The new input is set first so a concurrent reader
// on a slightly older snapshot never observes the path with zero entries.
//
// Closing the file evicts its last FileID through ForgetPath.
func SupersedeFileInput(engine *memo.Engine, path, contentHash string, content []byte) string {
	fileID := FileInputFor(engine, path, contentHash, content)
	forgetPath(engine, path, fileID)
	return fileID
}

// ClosedFile registers a file that no editor has open on an engine of its own and
// returns that engine and the fileID. Whatever a caller computes there goes away
// with the engine, so a closed file keeps no content, tree or scopes. It leaves
// engine unchanged, so it may run while the same file is being opened. The content
// is not copied and must not change afterwards.
func ClosedFile(engine *memo.Engine, path, contentHash string, content []byte) (*memo.Engine, string) {
	scratch := engine.Scratch()
	fileID := FileID(path, contentHash)
	scratch.SetInput(FileInputKey(fileID), FileInput{Path: path, Content: content})
	return scratch, fileID
}

// ForgetPath evicts everything engine holds for path, for when its editor closes.
func ForgetPath(engine *memo.Engine, path string) {
	forgetPath(engine, path, "")
}

// forgetPath evicts the entries of every FileID of path except keep.
func forgetPath(engine *memo.Engine, path, keep string) {
	prefix := path + fileIDSeparator
	engine.Forget(func(key memo.Key) bool {
		return key.ID != keep && strings.HasPrefix(key.ID, prefix)
	})
}

// WorkspaceKey returns the current workspace input key.
func WorkspaceKey() memo.Key {
	return memo.Key{Kind: QueryWorkspace, ID: workspaceInputID}
}

// FlakeLockKey returns the current flake.lock input key.
func FlakeLockKey() memo.Key {
	return memo.Key{Kind: QueryFlakeLock, ID: flakeLockInputID}
}

// GitStateKey returns the current git-state input key.
func GitStateKey() memo.Key {
	return memo.Key{Kind: QueryGitState, ID: gitStateInputID}
}

// DialectKey returns the current dialect input key.
func DialectKey() memo.Key {
	return memo.Key{Kind: QueryDialect, ID: dialectInputID}
}

// FlakeModelKey returns the flake input-model query key for fileID.
func FlakeModelKey(fileID string) memo.Key {
	return memo.Key{Kind: QueryFlakeModel, ID: fileID}
}

// FileInputKey returns the file input key for fileID.
func FileInputKey(fileID string) memo.Key {
	return memo.Key{Kind: QueryFileInput, ID: fileID}
}

// ParseTreeKey returns the parse tree query key for fileID.
func ParseTreeKey(fileID string) memo.Key {
	return memo.Key{Kind: QueryParseTree, ID: fileID}
}

// SyntaxErrorsKey returns the syntax-errors query key for fileID.
func SyntaxErrorsKey(fileID string) memo.Key {
	return memo.Key{Kind: QuerySyntaxErrors, ID: fileID}
}

// ImportEdgesKey returns the import edge query key for fileID.
func ImportEdgesKey(fileID string) memo.Key {
	return memo.Key{Kind: QueryImportEdges, ID: fileID}
}

// ScopesKey returns the scope-analysis query key for fileID.
func ScopesKey(fileID string) memo.Key {
	return memo.Key{Kind: QueryScopes, ID: fileID}
}

// FileDiagnosticsKey returns the diagnostics query key for fileID.
func FileDiagnosticsKey(fileID string) memo.Key {
	return memo.Key{Kind: QueryFileDiagnostics, ID: fileID}
}

// FileDiagnostics reads typed diagnostics from the memo engine. fileID must be a
// composite produced by FileID(path, hash).
func FileDiagnostics(ctx context.Context, engine *memo.Engine, fileID string) ([]syntax.Diagnostic, error) {
	value, err := engine.Get(ctx, FileDiagnosticsKey(fileID))
	if err != nil {
		return nil, err
	}
	diagnostics, ok := value.([]syntax.Diagnostic)
	if !ok {
		return nil, fmt.Errorf("facts: FileDiagnostics returned %T", value)
	}
	return cloneDiagnostics(diagnostics), nil
}

// Scopes reads the scope analysis for fileID from the memo engine. fileID must
// be a composite produced by FileID(path, hash). The returned *scopes.File is
// immutable after analysis and safe to share across callers.
func Scopes(ctx context.Context, engine *memo.Engine, fileID string) (*scopes.File, error) {
	value, err := engine.Get(ctx, ScopesKey(fileID))
	if err != nil {
		return nil, err
	}
	file, ok := value.(*scopes.File)
	if !ok {
		return nil, fmt.Errorf("facts: Scopes returned %T", value)
	}
	return file, nil
}

// ImportEdges reads the resolved import edges for fileID from the memo engine.
// fileID must be a composite produced by FileID(path, hash). The returned edges
// are immutable after analysis and safe to share across callers.
func ImportEdges(ctx context.Context, engine *memo.Engine, fileID string) ([]importedges.Edge, error) {
	value, err := engine.Get(ctx, ImportEdgesKey(fileID))
	if err != nil {
		return nil, err
	}
	edges, ok := value.([]importedges.Edge)
	if !ok {
		return nil, fmt.Errorf("facts: ImportEdges returned %T", value)
	}
	return edges, nil
}

// ParseTree reads the parse tree for fileID from the memo engine. fileID must be
// a composite produced by FileID(path, hash).
func ParseTree(ctx context.Context, engine *memo.Engine, fileID string) (*syntax.Tree, error) {
	value, err := engine.Get(ctx, ParseTreeKey(fileID))
	if err != nil {
		return nil, err
	}
	tree, ok := value.(*syntax.Tree)
	if !ok {
		return nil, fmt.Errorf("facts: ParseTree returned %T", value)
	}
	return tree, nil
}

// SyntaxErrors reads the syntax errors of fileID from the memo engine, with every
// missing-';' message checked by repairing the file. A file without errors gives
// nil and costs nothing beyond its parse. fileID must be a composite produced by
// FileID(path, hash), and the result must not be changed.
func SyntaxErrors(ctx context.Context, engine *memo.Engine, fileID string) ([]scopes.SyntaxError, error) {
	value, err := engine.Get(ctx, SyntaxErrorsKey(fileID))
	if err != nil {
		return nil, err
	}
	result, ok := value.([]scopes.SyntaxError)
	if !ok {
		return nil, fmt.Errorf("facts: SyntaxErrors returned %T", value)
	}
	return result, nil
}

// FlakeModel reads the flake input model for fileID from the memo engine.
// fileID must be a composite produced by FileID(path, hash).
func FlakeModel(ctx context.Context, engine *memo.Engine, fileID string) (*flake.File, error) {
	value, err := engine.Get(ctx, FlakeModelKey(fileID))
	if err != nil {
		return nil, err
	}
	model, ok := value.(*flake.File)
	if !ok {
		return nil, fmt.Errorf("facts: FlakeModel returned %T", value)
	}
	return model, nil
}

// FlakeLock reads and parses the current flake.lock input from the memo engine.
// The lock input is a plain input key (raw bytes set via SetFlakeLock), so a
// direct engine.Get returns the stored value without a query. Absent or
// unparseable content yields (nil, false, nil), matching the tolerant parse the
// diagnostics query uses. The returned *flake.Lock is immutable after parsing.
func FlakeLock(ctx context.Context, engine *memo.Engine) (*flake.Lock, bool, error) {
	value, err := engine.Get(ctx, FlakeLockKey())
	if err != nil {
		return nil, false, err
	}
	if value == nil {
		return nil, false, nil
	}
	content, ok := value.([]byte)
	if !ok {
		return nil, false, fmt.Errorf("facts: FlakeLock returned %T", value)
	}
	lock, has := parseFlakeLock(content)
	return lock, has, nil
}

func parseTree(ctx context.Context, q *memo.Context, key memo.Key) (any, error) {
	input, err := getFileInput(ctx, q, key.ID)
	if err != nil {
		return nil, err
	}
	// Honor ctx: a compute superseded by a newer edit cancels its ctx, and a
	// large file's parse is the single longest step on the compute path. On
	// cancellation ParseCtx returns a context error (not cached by the memo
	// engine), so a fresh compute reparses the newest content.
	return syntax.ParseCtx(ctx, input.Content)
}

// syntaxErrors repairs the file, but keeps only what the repair found out. The
// repaired tree is freed here.
func syntaxErrors(ctx context.Context, q *memo.Context, key memo.Key) (any, error) {
	tree, err := getParseTree(ctx, q, key.ID)
	if err != nil {
		return nil, err
	}
	repair, err := syntax.Repair(ctx, tree)
	if err != nil {
		return nil, err
	}
	return scopes.SyntaxErrors(repair), nil
}

func importEdges(ctx context.Context, q *memo.Context, key memo.Key) (any, error) {
	input, err := getFileInput(ctx, q, key.ID)
	if err != nil {
		return nil, err
	}
	tree, err := getParseTree(ctx, q, key.ID)
	if err != nil {
		return nil, err
	}
	workspace, err := getWorkspace(ctx, q)
	if err != nil {
		return nil, err
	}
	// The git-tracked set folded into each edge derives from the workspace
	// snapshot, which only reflects git state as of the last discovery. Reading
	// the git-state input here records it as a dependency, so a terminal `git add`
	// (which bumps the token via the server's index stat) invalidates these cached
	// edges even when neither the file content nor the workspace value changed.
	if _, err := getGitState(ctx, q); err != nil {
		return nil, err
	}
	return importedges.Analyze(input.Path, tree, workspace.tracked)
}

func scopesQuery(ctx context.Context, q *memo.Context, key memo.Key) (any, error) {
	tree, err := getParseTree(ctx, q, key.ID)
	if err != nil {
		return nil, err
	}
	d, err := getDialect(ctx, q)
	if err != nil {
		return nil, err
	}
	return scopes.AnalyzeIn(d, tree), nil
}

func flakeModel(ctx context.Context, q *memo.Context, key memo.Key) (any, error) {
	tree, err := getParseTree(ctx, q, key.ID)
	if err != nil {
		return nil, err
	}
	return flake.AnalyzeInputs(tree), nil
}

func fileDiagnostics(ctx context.Context, q *memo.Context, key memo.Key) (any, error) {
	input, err := getFileInput(ctx, q, key.ID)
	if err != nil {
		return nil, err
	}
	tree, err := getParseTree(ctx, q, key.ID)
	if err != nil {
		return nil, err
	}
	edges, err := getImportEdges(ctx, q, key.ID)
	if err != nil {
		return nil, err
	}
	file, err := getScopes(ctx, q, key.ID)
	if err != nil {
		return nil, err
	}
	workspace, err := getWorkspace(ctx, q)
	if err != nil {
		return nil, err
	}

	diagnostics := []syntax.Diagnostic{}
	if tree.Root().HasError() {
		syntaxErrors, err := getSyntaxErrors(ctx, q, key.ID)
		if err != nil {
			return nil, err
		}
		for _, e := range syntaxErrors {
			diagnostics = append(diagnostics, e.Diagnostic)
		}
	}
	diagnostics = append(diagnostics, static.ImportDiagnostics(workspace.Workspace, tree, edges)...)
	diagnostics = append(diagnostics, static.BindingDiagnostics(file, tree)...)
	diagnostics = append(diagnostics, static.DialectDiagnostics(file, tree)...)

	// Only the workspace root flake.nix carries flake diagnostics.
	if workspace.Root != "" && input.Path == filepath.Join(workspace.Root, "flake.nix") {
		model, err := getFlakeModel(ctx, q, key.ID)
		if err != nil {
			return nil, err
		}
		lockBytes, err := getFlakeLock(ctx, q)
		if err != nil {
			return nil, err
		}
		lock, hasLock := parseFlakeLock(lockBytes)
		diagnostics = append(diagnostics, flake.Publish(tree, model, lock, hasLock)...)
		diagnostics = append(diagnostics, flake.DialectDiagnostics(file.Dialect, tree, model)...)
	}
	return diagnostics, nil
}

// parseFlakeLock parses raw lock bytes tolerantly: nil/empty content or a parse
// error yields no usable lock, which suppresses the lock-dependent diagnostics
// rather than reporting the lock itself as broken.
func parseFlakeLock(content []byte) (*flake.Lock, bool) {
	if len(content) == 0 {
		return nil, false
	}
	lock, err := flake.ParseLock(content)
	if err != nil {
		return nil, false
	}
	return lock, true
}

// getFileInput returns the stored input. Queries must not change its Content.
func getFileInput(ctx context.Context, q *memo.Context, fileID string) (FileInput, error) {
	value, err := q.Get(ctx, FileInputKey(fileID))
	if err != nil {
		return FileInput{}, err
	}
	input, ok := value.(FileInput)
	if !ok {
		return FileInput{}, fmt.Errorf("facts: FileInput returned %T", value)
	}
	return input, nil
}

func getWorkspace(ctx context.Context, q *memo.Context) (workspaceInput, error) {
	value, err := q.Get(ctx, WorkspaceKey())
	if err != nil {
		return workspaceInput{}, err
	}
	workspace, ok := value.(workspaceInput)
	if !ok {
		return workspaceInput{}, fmt.Errorf("facts: Workspace returned %T", value)
	}
	return workspace, nil
}

func getParseTree(ctx context.Context, q *memo.Context, fileID string) (*syntax.Tree, error) {
	value, err := q.Get(ctx, ParseTreeKey(fileID))
	if err != nil {
		return nil, err
	}
	tree, ok := value.(*syntax.Tree)
	if !ok {
		return nil, fmt.Errorf("facts: ParseTree returned %T", value)
	}
	return tree, nil
}

func getSyntaxErrors(ctx context.Context, q *memo.Context, fileID string) ([]scopes.SyntaxError, error) {
	value, err := q.Get(ctx, SyntaxErrorsKey(fileID))
	if err != nil {
		return nil, err
	}
	repaired, ok := value.([]scopes.SyntaxError)
	if !ok {
		return nil, fmt.Errorf("facts: SyntaxErrors returned %T", value)
	}
	return repaired, nil
}

func getScopes(ctx context.Context, q *memo.Context, fileID string) (*scopes.File, error) {
	value, err := q.Get(ctx, ScopesKey(fileID))
	if err != nil {
		return nil, err
	}
	file, ok := value.(*scopes.File)
	if !ok {
		return nil, fmt.Errorf("facts: Scopes returned %T", value)
	}
	return file, nil
}

func getFlakeModel(ctx context.Context, q *memo.Context, fileID string) (*flake.File, error) {
	value, err := q.Get(ctx, FlakeModelKey(fileID))
	if err != nil {
		return nil, err
	}
	model, ok := value.(*flake.File)
	if !ok {
		return nil, fmt.Errorf("facts: FlakeModel returned %T", value)
	}
	return model, nil
}

func getFlakeLock(ctx context.Context, q *memo.Context) ([]byte, error) {
	value, err := q.Get(ctx, FlakeLockKey())
	if err != nil {
		return nil, err
	}
	if value == nil {
		return nil, nil
	}
	content, ok := value.([]byte)
	if !ok {
		return nil, fmt.Errorf("facts: FlakeLock returned %T", value)
	}
	return content, nil
}

func getGitState(ctx context.Context, q *memo.Context) (string, error) {
	value, err := q.Get(ctx, GitStateKey())
	if err != nil {
		return "", err
	}
	if value == nil {
		return "", nil
	}
	token, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("facts: GitState returned %T", value)
	}
	return token, nil
}

func getDialect(ctx context.Context, q *memo.Context) (dialect.Dialect, error) {
	value, err := q.Get(ctx, DialectKey())
	if err != nil {
		return dialect.Dialect{}, err
	}
	d, _ := value.(dialect.Dialect)
	return d, nil
}

func getImportEdges(ctx context.Context, q *memo.Context, fileID string) ([]importedges.Edge, error) {
	value, err := q.Get(ctx, ImportEdgesKey(fileID))
	if err != nil {
		return nil, err
	}
	edges, ok := value.([]importedges.Edge)
	if !ok {
		return nil, fmt.Errorf("facts: ImportEdges returned %T", value)
	}
	return edges, nil
}

func cloneBytes(content []byte) []byte {
	if len(content) == 0 {
		return nil
	}
	cloned := make([]byte, len(content))
	copy(cloned, content)
	return cloned
}

func cloneDiagnostics(diagnostics []syntax.Diagnostic) []syntax.Diagnostic {
	if len(diagnostics) == 0 {
		return nil
	}
	cloned := make([]syntax.Diagnostic, len(diagnostics))
	copy(cloned, diagnostics)
	return cloned
}
