// Package server connects LSP protocol events to the analysis foundations.
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datadiag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/nixpkgs"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/shellcode"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/lockfile"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/nixcmd"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/textpos"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

const (
	errMethodNotFound = -32601
	errInvalidParams  = -32602
)

const (
	// closeTimeout bounds how long Close waits for running work.
	closeTimeout = 5 * time.Second
	// progressCreateTimeout keeps a client that never answers the create request
	// from delaying the progress reports for ever.
	progressCreateTimeout = 5 * time.Second
	progressInterval      = 200 * time.Millisecond
)

// commandGitAdd is the workspace/executeCommand command that stages an
// untracked flake import target with git add.
const commandGitAdd = "nix-lsp.gitAdd"

// Handler is the main LSP handler for nixls. It turns notifications into state
// changes and answers requests from the state. The Keeper owns what is on disk,
// the stores own the nixpkgs data, and both report into the Session, which owns
// the diagnostics.
type Handler struct {
	session  *Session
	keeper   *project.Keeper
	options  *dataset.Store[*options.Index]
	packages *dataset.Store[*packages.Index]
	// The data of nested flakes that cannot use the two above (see flakeof.go).
	nestedOptions  *dataset.Pool[*options.Index]
	nestedPackages *dataset.Pool[*packages.Index]
	download       bool // set before initialize, then read-only

	progressSeq atomic.Uint64
	dialect     dialectState
	formatter   formatterSetting
	eval        evalState
	symbols     symbolSearch
	own         ownOptions
	passed      passedArguments
	modules     keptModules
	files       fileCache
	nix         nixState // runs the Nix commands the user clicks (see nixrun.go)
	shell       shellState

	// storePath says where Nix keeps a source. Tests point it at a directory.
	storePath func(narHash, name string) (string, bool)

	mu       sync.Mutex
	notifier lsp.Notifier
	caller   lsp.Caller

	// datasetMu guards the fields below and orders channel selections.
	datasetMu                 sync.Mutex
	autoOptions, autoPackages bool // follow the project's channel
	selected                  bool // the Keeper has said which lock counts
}

// NewHandler creates a handler with empty in-memory state.
func NewHandler() *Handler {
	h := &Handler{nix: nixState{runner: nixcmd.Exec{}, now: time.Now}, storePath: nixpkgs.StorePath}
	h.openDatasets(nil, "")
	h.session = NewSession(h.compute, h.publishDiagnostics)
	h.keeper = project.NewKeeper(h.diskChanged)
	h.shell = newShellState(h)
	h.dialect.ctx, h.dialect.stop = context.WithCancel(context.Background())
	return h
}

// SetNotifier attaches the LSP notification sink.
func (h *Handler) SetNotifier(notifier lsp.Notifier) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.notifier = notifier
}

// SetCaller attaches the server-to-client request sink.
func (h *Handler) SetCaller(caller lsp.Caller) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.caller = caller
}

// notify sends a notification. The client is gone when that fails, so there is
// nobody to tell.
func (h *Handler) notify(ctx context.Context, method string, params any) {
	h.mu.Lock()
	notifier := h.notifier
	h.mu.Unlock()
	if notifier != nil {
		_ = notifier.Notify(ctx, method, params)
	}
}

func (h *Handler) publishDiagnostics(ctx context.Context, params publishDiagnosticsParams) {
	h.notify(ctx, "textDocument/publishDiagnostics", params)
}

// WaitIdle returns once the client has been sent the diagnostics for everything
// the handler knows. For tests.
func (h *Handler) WaitIdle(ctx context.Context) error {
	for runs := -1; ; {
		if err := h.keeper.WaitIdle(ctx); err != nil {
			return err
		}
		if err := h.session.WaitIdle(ctx); err != nil {
			return err
		}
		// Diagnostics can ask for a look at the lock files, which can change them.
		now, err := h.keeper.WaitLocks(ctx)
		if err != nil || now == runs {
			return err
		}
		runs = now
	}
}

// Close stops all background work. The question to the installed nix and the
// stores go first, because the others may be waiting for them.
func (h *Handler) Close() {
	h.dialect.stop()
	h.closeEval()
	h.nestedOptions.Close()
	h.nestedPackages.Close()
	h.options.Close()
	h.packages.Close()
	h.keeper.Close()
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	if err := h.session.Close(ctx); err != nil {
		log.Printf("nixls: %v", err)
	}
}

// diskChanged brings a Keeper change into the session.
func (h *Handler) diskChanged(change project.Change) {
	h.files.start(change.State.Root)
	h.settleDialect(change.State)
	nested := false
	h.session.Update(func(next *Snapshot) []string {
		before := next.Flakes
		next.Flakes = h.fillFlakes(nestedFlakes(change.State, next.Disk, before))
		nested = len(before) != len(next.Flakes) || len(before) > 0 && before[0] != next.Flakes[0]
		next.Disk, next.Releases = change.State, releasesOf(change.State)
		return slices.Concat(change.Affected, change.Removed)
	})
	h.ownFilesChanged(true, change.Affected...)
	h.ownFilesChanged(true, change.Removed...)
	h.selectChannels(change.State.Lock)
	h.lockRefreshed(change.State.Lock, nested)
}

// handledMethods lists every LSP method the dispatch switch in Handle answers
// (i.e. every method that does not fall through to the method-not-found default).
// It is the runtime handle on the switch that lets methods_test.go assert the
// capability<->handler correspondence exhaustively: keep it in lockstep with the
// switch below, since a case added here without a table update (or vice versa)
// is exactly the drift those tests exist to catch.
var handledMethods = []string{
	lsp.MethodInitialize,
	lsp.MethodTextDocumentDidOpen,
	lsp.MethodTextDocumentDidChange,
	lsp.MethodTextDocumentDidClose,
	lsp.MethodTextDocumentDocumentSymbol,
	lsp.MethodTextDocumentDefinition,
	lsp.MethodTextDocumentHover,
	lsp.MethodTextDocumentCompletion,
	lsp.MethodTextDocumentSignatureHelp,
	lsp.MethodCompletionItemResolve,
	lsp.MethodTextDocumentDocumentHighlight,
	lsp.MethodTextDocumentReferences,
	lsp.MethodTextDocumentFoldingRange,
	lsp.MethodTextDocumentCodeAction,
	lsp.MethodTextDocumentFormatting,
	lsp.MethodTextDocumentDocumentLink,
	lsp.MethodTextDocumentPrepareRename,
	lsp.MethodTextDocumentRename,
	lsp.MethodTextDocumentSelectionRange,
	lsp.MethodTextDocumentCodeLens,
	lsp.MethodTextDocumentInlayHint,
	lsp.MethodWindowWorkDoneProgressCancel,
	lsp.MethodWorkspaceSymbol,
	lsp.MethodWorkspaceExecuteCommand,
	lsp.MethodWorkspaceDidChangeWatchedFiles,
	lsp.MethodTextDocumentDidSave,
	lsp.MethodWorkspaceDidChangeConfiguration,
}

// arrived is the context key of the Snapshot a request is answered from.
type arrived struct{}

// Arrive implements lsp.ArrivalHandler. It fixes the state a request sees at the
// moment the request is read, so notifications that follow it on the wire cannot
// change the answer.
func (h *Handler) Arrive(ctx context.Context) context.Context {
	return context.WithValue(ctx, arrived{}, h.session.Snapshot())
}

// snapshot returns the state ctx's request arrived in.
func (h *Handler) snapshot(ctx context.Context) *Snapshot {
	if snap, ok := ctx.Value(arrived{}).(*Snapshot); ok {
		return snap
	}
	return h.session.Snapshot()
}

func invalidParams(format string, args ...any) error {
	return &lsp.ResponseError{Code: errInvalidParams, Message: fmt.Sprintf(format, args...)}
}

// decode reads the params of method.
func decode[T any](method string, params json.RawMessage) (T, error) {
	var decoded T
	if err := json.Unmarshal(params, &decoded); err != nil {
		return decoded, invalidParams("decode %s params: %v", method, err)
	}
	return decoded, nil
}

// uriPath returns the path of a client's document URI.
func uriPath(uri string) (string, error) {
	path, err := vfs.URIToPath(uri)
	if err != nil {
		return "", invalidParams("invalid document URI %q: %v", uri, err)
	}
	return path, nil
}

// Handle implements lsp.Handler.
func (h *Handler) Handle(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	switch method {
	case lsp.MethodInitialize:
		return h.initialize(params)
	case lsp.MethodTextDocumentDidOpen:
		return nil, h.didOpen(params)
	case lsp.MethodTextDocumentDidChange:
		return nil, h.didChange(params)
	case lsp.MethodTextDocumentDidClose:
		return nil, h.didClose(params)
	case lsp.MethodTextDocumentDocumentSymbol:
		return h.documentSymbol(ctx, params)
	case lsp.MethodTextDocumentDefinition:
		return h.definition(ctx, params)
	case lsp.MethodTextDocumentHover:
		return h.hover(ctx, params)
	case lsp.MethodTextDocumentCompletion:
		return h.completion(ctx, params)
	case lsp.MethodTextDocumentSignatureHelp:
		return h.signatureHelp(ctx, params)
	case lsp.MethodCompletionItemResolve:
		return h.completionResolve(ctx, params)
	case lsp.MethodTextDocumentDocumentHighlight:
		return h.documentHighlight(ctx, params)
	case lsp.MethodTextDocumentReferences:
		return h.references(ctx, params)
	case lsp.MethodTextDocumentFoldingRange:
		return h.foldingRange(ctx, params)
	case lsp.MethodTextDocumentCodeAction:
		return h.codeAction(ctx, params)
	case lsp.MethodTextDocumentFormatting:
		return h.formatting(ctx, params)
	case lsp.MethodTextDocumentDocumentLink:
		return h.documentLink(ctx, params)
	case lsp.MethodTextDocumentPrepareRename:
		return h.prepareRename(ctx, params)
	case lsp.MethodTextDocumentRename:
		return h.rename(ctx, params)
	case lsp.MethodTextDocumentSelectionRange:
		return h.selectionRange(ctx, params)
	case lsp.MethodTextDocumentCodeLens:
		return h.codeLens(ctx, params)
	case lsp.MethodTextDocumentInlayHint:
		return h.inlayHint(ctx, params)
	case lsp.MethodWindowWorkDoneProgressCancel:
		return nil, h.cancelProgress(params)
	case lsp.MethodWorkspaceSymbol:
		return h.workspaceSymbol(ctx, params)
	case lsp.MethodWorkspaceExecuteCommand:
		return h.executeCommand(ctx, params)
	case lsp.MethodWorkspaceDidChangeWatchedFiles:
		return nil, h.didChangeWatchedFiles(params)
	case lsp.MethodWorkspaceDidChangeConfiguration:
		return nil, h.didChangeConfiguration(params)
	case lsp.MethodTextDocumentDidSave:
		h.evalFilesChanged()
		h.ownFileSaved(params)
		h.goFilesChanged() // for clients that do not watch Go files
		h.goTestsChanged()
		return nil, nil
	default:
		return nil, &lsp.ResponseError{Code: errMethodNotFound, Message: fmt.Sprintf("method not found: %s", method)}
	}
}

func (h *Handler) initialize(params json.RawMessage) (any, error) {
	if len(params) == 0 {
		params = json.RawMessage("{}")
	}
	decoded, err := decode[initializeParams](lsp.MethodInitialize, params)
	if err != nil {
		return nil, err
	}
	h.configureDatasets(params)
	h.configureNix(params)
	h.startDialect(params)
	h.keeper.Start(decoded.startPath())
	h.session.Go(func(context.Context) { h.loadEarly(decoded.startPath()) })
	h.startEval(params)
	h.session.Go(func(ctx context.Context) {
		h.index(ctx, decoded.Capabilities.Window.WorkDoneProgress)
	})
	return lsp.InitializeResult{
		Capabilities: lsp.ServerCapabilities{
			TextDocumentSync:          1,
			DocumentSymbolProvider:    true,
			DefinitionProvider:        true,
			HoverProvider:             true,
			DocumentHighlightProvider: true,
			ReferencesProvider:        true,
			FoldingRangeProvider:      true,
			WorkspaceSymbolProvider:   true,
			CodeActionProvider:        true,
			CompletionProvider:        &lsp.CompletionOptions{TriggerCharacters: []string{"\"", ".", "/"}, ResolveProvider: true},
			SignatureHelpProvider:     &lsp.SignatureHelpOptions{TriggerCharacters: []string{" ", "{"}, RetriggerCharacters: []string{"=", ";"}},

			DocumentFormattingProvider: true,
			DocumentLinkProvider:       &lsp.DocumentLinkOptions{},
			RenameProvider:             &lsp.RenameOptions{PrepareProvider: true},
			SelectionRangeProvider:     true,
			CodeLensProvider:           &lsp.CodeLensOptions{},
			InlayHintProvider:          true,
			ExecuteCommandProvider:     &lsp.ExecuteCommandOptions{Commands: slices.Concat([]string{commandGitAdd}, nixCommands, evalCommands)},
		},
		ServerInfo: &lsp.ServerInfo{Name: "nix-lsp"},
	}, nil
}

// index follows the first pass over the workspace and shows its progress. The
// pass itself does not depend on it.
func (h *Handler) index(ctx context.Context, wanted bool) {
	report, end := func(done, total int) {}, func(message string) {}
	if wanted {
		report, end = h.startProgress(ctx)
	}
	if h.keeper.WaitIdle(ctx) != nil {
		return
	}
	state := h.keeper.State()
	if state == nil {
		h.selectChannels(nil)
		h.files.finish()
		end("Indexing failed")
		return
	}
	idle := make(chan struct{})
	h.session.Go(func(ctx context.Context) {
		defer close(idle)
		_ = h.session.WaitIdle(ctx)
	})
	ticker := time.NewTicker(progressInterval)
	defer ticker.Stop()
	for total := len(state.Files); ; {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			report(max(0, total-h.session.Pending()), total)
		case <-idle:
			report(total, total)
			end(fmt.Sprintf("Indexed %d files", total))
			// The pass leaves a heap of garbage that an idle server would keep.
			h.keeper.Compact()
			h.symbols.names.Compact(state.Files)
			h.files.finish()
			freeMemory()
			return
		}
	}
}

// startProgress opens a progress report at the client. Both functions do nothing
// if the client does not want it.
func (h *Handler) startProgress(ctx context.Context) (report func(done, total int), end func(message string)) {
	none := func(int, int) {}
	h.mu.Lock()
	caller := h.caller
	h.mu.Unlock()
	if caller == nil {
		return none, func(string) {}
	}
	token := fmt.Sprintf("nix-lsp/indexing/%d", h.progressSeq.Add(1))
	create, cancel := context.WithTimeout(ctx, progressCreateTimeout)
	defer cancel()
	if caller.Call(create, "window/workDoneProgress/create", workDoneProgressCreateParams{Token: token}, nil) != nil {
		return none, func(string) {}
	}
	send := func(value any) { h.notify(ctx, "$/progress", progressParams{Token: token, Value: value}) }
	// A client may ignore percentages unless the first message has one.
	send(workDoneProgressBegin{Kind: "begin", Title: "Indexing Nix workspace"})
	last := 0
	report = func(done, total int) {
		if percentage := 100 * done / max(total, 1); percentage > last {
			last = percentage
			send(workDoneProgressReport{Kind: "report", Message: fmt.Sprintf("%d/%d files", done, total), Percentage: percentage})
		}
	}
	return report, func(message string) { send(workDoneProgressEnd{Kind: "end", Message: message}) }
}

func (h *Handler) didOpen(params json.RawMessage) error {
	decoded, err := decode[didOpenTextDocumentParams](lsp.MethodTextDocumentDidOpen, params)
	if err != nil {
		return err
	}
	item := decoded.TextDocument
	path, err := uriPath(item.URI)
	if err != nil {
		return err
	}
	h.setDocument(path, &Document{URI: item.URI, Version: item.Version, File: facts.NewFile([]byte(item.Text))})
	return nil
}

func (h *Handler) setDocument(path string, doc *Document) {
	h.session.Update(func(next *Snapshot) []string {
		next.Open[path] = doc
		return nil
	})
	h.ownFilesChanged(false, path)
}

// didChange applies a client's edits. The server asks for whole documents, but a
// client that sends ranges anyway must not lose the rest of its text.
func (h *Handler) didChange(params json.RawMessage) error {
	decoded, err := decode[didChangeTextDocumentParams](lsp.MethodTextDocumentDidChange, params)
	if err != nil {
		return err
	}
	item := decoded.TextDocument
	path, err := uriPath(item.URI)
	if err != nil {
		return err
	}
	if len(decoded.ContentChanges) == 0 {
		return nil
	}
	// The read loop is the only writer of Open, so this document is current until
	// setDocument replaces it.
	doc := h.session.Snapshot().Open[path]
	var content []byte
	if doc != nil {
		content = doc.File.Content()
	}
	for _, change := range decoded.ContentChanges {
		if change.Range == nil {
			content = []byte(change.Text)
			continue
		}
		if doc == nil {
			return invalidParams("%s is not open", item.URI)
		}
		content = splice(content, *change.Range, change.Text)
	}
	h.setDocument(path, &Document{URI: item.URI, Version: item.Version, File: facts.NewFile(content)})
	return nil
}

// splice returns content with r replaced by text. Positions outside the content
// clamp to its lines and its end, as the specification asks.
func splice(content []byte, r protocolRange, text string) []byte {
	index := textpos.NewIndex(content)
	start := index.OffsetAt(textpos.Position(r.Start))
	end := max(start, index.OffsetAt(textpos.Position(r.End)))
	return slices.Concat(content[:start], []byte(text), content[end:])
}

func (h *Handler) didClose(params json.RawMessage) error {
	decoded, err := decode[textDocumentParams](lsp.MethodTextDocumentDidClose, params)
	if err != nil {
		return err
	}
	path, err := uriPath(decoded.TextDocument.URI)
	if err != nil {
		return err
	}
	h.session.Update(func(next *Snapshot) []string {
		delete(next.Open, path)
		return nil
	})
	h.ownFilesChanged(false, path)
	return nil
}

// didChangeWatchedFiles passes on that files may have changed. The Keeper works
// out what did, and collects events that come while it is busy.
func (h *Handler) didChangeWatchedFiles(params json.RawMessage) error {
	decoded, err := decode[didChangeWatchedFilesParams](lsp.MethodWorkspaceDidChangeWatchedFiles, params)
	if err != nil {
		return err
	}
	var paths []string
	goChanged, testsChanged := false, false
	locks := false
	for _, change := range decoded.Changes {
		path, err := vfs.URIToPath(change.URI)
		if err != nil {
			continue
		}
		dir, name := filepath.Split(path)
		if filepath.Ext(name) == ".nix" || name == "flake.lock" || name == "index" && filepath.Base(dir) == ".git" {
			paths = append(paths, path)
		}
		goChanged = goChanged || isGoInput(name)
		testsChanged = testsChanged || strings.HasSuffix(name, "_test.go")
		locks = locks || lockfile.IsLock(name)
	}
	if locks {
		h.keeper.CheckLocks()
	}
	if len(paths) > 0 {
		h.keeper.Touch(paths...)
		h.evalFilesChanged()
	}
	if goChanged {
		h.goFilesChanged()
	}
	if testsChanged {
		h.goTestsChanged()
	}
	return nil
}

// executeCommand handles workspace/executeCommand. commandGitAdd stages an
// untracked import target, and the refresh that follows clears its warnings.
// nixrun.go and evalcmd.go have the other commands.
func (h *Handler) executeCommand(ctx context.Context, params json.RawMessage) (any, error) {
	decoded, err := decode[executeCommandParams]("executeCommand", params)
	if err != nil {
		return nil, err
	}
	if slices.Contains(nixCommands, decoded.Command) {
		return h.executeNixCommand(ctx, decoded)
	}
	if isEvalCommand(decoded.Command) {
		return h.evalCommand(ctx, decoded.Command, decoded.Arguments)
	}
	if decoded.Command != commandGitAdd {
		return nil, invalidParams("unknown command %q", decoded.Command)
	}
	if len(decoded.Arguments) != 1 {
		return nil, invalidParams("%s expects exactly one argument, got %d", commandGitAdd, len(decoded.Arguments))
	}
	var arg string
	if err := json.Unmarshal(decoded.Arguments[0], &arg); err != nil || arg == "" {
		return nil, invalidParams("%s argument must be a non-empty path string", commandGitAdd)
	}
	path, err := vfs.NormalizePath(arg)
	if err != nil {
		return nil, invalidParams("%s: invalid path: %v", commandGitAdd, err)
	}
	// Guard against a broken or malicious client asking the server to git-add an
	// arbitrary path: the target must be inside the workspace, and a .nix
	// file or one that the code reads.
	state := h.keeper.State()
	if state == nil || state.Root == "" {
		return nil, invalidParams("%s: no workspace", commandGitAdd)
	}
	if filepath.Ext(path) != ".nix" && !h.keeper.Refers(path) {
		return nil, invalidParams("%s: not a .nix file or one that Nix code reads: %s", commandGitAdd, path)
	}
	if _, inside := state.Rel(path); !inside {
		return nil, invalidParams("%s: path outside workspace: %s", commandGitAdd, path)
	}
	return nil, h.keeper.GitAdd(ctx, path)
}

type textDocumentItem struct {
	URI        string `json:"uri"`
	LanguageID string `json:"languageId,omitempty"`
	// Version is required, but some clients leave it out or send null.
	Version *int   `json:"version"`
	Text    string `json:"text"`
}

type versionedTextDocumentIdentifier struct {
	URI string `json:"uri"`
	// Version is null or missing in some clients, as in textDocumentItem.
	Version *int `json:"version"`
}

type textDocumentIdentifier struct {
	URI string `json:"uri"`
}

type didOpenTextDocumentParams struct {
	TextDocument textDocumentItem `json:"textDocument"`
}

type didChangeTextDocumentParams struct {
	TextDocument   versionedTextDocumentIdentifier  `json:"textDocument"`
	ContentChanges []textDocumentContentChangeEvent `json:"contentChanges"`
}

type textDocumentContentChangeEvent struct {
	// Range is the replaced part, nil for the whole document.
	Range *protocolRange `json:"range"`
	Text  string         `json:"text"`
}

// textDocumentParams holds the params of the methods that name only a document.
type textDocumentParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
}

type didChangeWatchedFilesParams struct {
	Changes []fileEvent `json:"changes"`
}

type fileEvent struct {
	URI string `json:"uri"`
}

type executeCommandParams struct {
	Command string `json:"command"`
	// Arguments stays raw so the single string argument can be decoded and
	// validated explicitly rather than through a loose any conversion.
	Arguments []json.RawMessage `json:"arguments"`
}

type publishDiagnosticsParams struct {
	URI string `json:"uri"`
	// Version is absent for a file that is not open.
	Version     *int                 `json:"version,omitempty"`
	Diagnostics []protocolDiagnostic `json:"diagnostics"`
}

type protocolDiagnostic struct {
	Range    protocolRange `json:"range"`
	Severity int           `json:"severity,omitempty"`
	Code     string        `json:"code,omitempty"`
	Source   string        `json:"source,omitempty"`
	Message  string        `json:"message"`
	Tags     []int         `json:"tags,omitempty"`
	// CodeDescription links to a page about the code.
	CodeDescription *codeDescription `json:"codeDescription,omitempty"`
}

type codeDescription struct {
	Href string `json:"href"`
}

// tagDeprecated is DiagnosticTag.Deprecated, which editors show struck through.
const tagDeprecated = 2

type protocolRange struct {
	Start protocolPosition `json:"start"`
	End   protocolPosition `json:"end"`
}

type protocolPosition struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type initializeParams struct {
	RootURI          string             `json:"rootUri"`
	RootPath         string             `json:"rootPath"`
	WorkspaceFolders []workspaceFolder  `json:"workspaceFolders"`
	Capabilities     clientCapabilities `json:"capabilities"`
}

type clientCapabilities struct {
	Window windowClientCapabilities `json:"window"`
}

type windowClientCapabilities struct {
	WorkDoneProgress bool `json:"workDoneProgress"`
}

// workDoneProgressCreateParams is the payload of the
// window/workDoneProgress/create request.
type workDoneProgressCreateParams struct {
	Token string `json:"token"`
}

type progressParams struct {
	Token string `json:"token"`
	Value any    `json:"value"`
}

type workDoneProgressBegin struct {
	Kind       string `json:"kind"`
	Title      string `json:"title"`
	Percentage int    `json:"percentage"`
}

type workDoneProgressReport struct {
	Kind       string `json:"kind"`
	Message    string `json:"message,omitempty"`
	Percentage int    `json:"percentage"`
}

type workDoneProgressEnd struct {
	Kind    string `json:"kind"`
	Message string `json:"message,omitempty"`
}

type workspaceFolder struct {
	URI  string `json:"uri"`
	Name string `json:"name,omitempty"`
}

// startPath returns the path or URI of the folder to serve, or "".
func (p initializeParams) startPath() string {
	if len(p.WorkspaceFolders) > 0 && p.WorkspaceFolders[0].URI != "" {
		return p.WorkspaceFolders[0].URI
	}
	if p.RootURI != "" {
		return p.RootURI
	}
	return p.RootPath
}

func toProtocolDiagnostics(diagnostics []syntax.Diagnostic) []protocolDiagnostic {
	if len(diagnostics) == 0 {
		return nil
	}

	protocolDiagnostics := make([]protocolDiagnostic, 0, len(diagnostics))
	for _, diagnostic := range diagnostics {
		var tags []int
		source, link := "nix-lsp", (*codeDescription)(nil)
		if shellcode.IsCode(diagnostic.Code) {
			source, link = "shellcheck", &codeDescription{Href: shellcode.Link(diagnostic.Code)}
		}
		if diagnostic.Code == datadiag.CodeRenamedOption {
			tags = []int{tagDeprecated}
		}
		protocolDiagnostics = append(protocolDiagnostics, protocolDiagnostic{
			Range: protocolRange{
				Start: toProtocolPosition(diagnostic.Range.Start),
				End:   toProtocolPosition(diagnostic.Range.End),
			},
			Severity: lspSeverity(diagnostic.Severity),
			Code:     diagnostic.Code,
			Source:   source,
			Message:  diagnostic.Message,
			Tags:     tags,

			CodeDescription: link,
		})
	}
	return protocolDiagnostics
}

// lspSeverity maps a syntax severity to its LSP DiagnosticSeverity integer
// (Error=1, Warning=2, Information=3, Hint=4).
func lspSeverity(severity syntax.Severity) int {
	switch severity {
	case syntax.SeverityWarning:
		return 2
	case syntax.SeverityInformation:
		return 3
	case syntax.SeverityHint:
		return 4
	default:
		return 1
	}
}

func toProtocolPosition(position syntax.Position) protocolPosition {
	return protocolPosition{Line: position.Line, Character: position.Character}
}
