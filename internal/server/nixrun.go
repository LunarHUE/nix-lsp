package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/nixcmd"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// nixrun.go runs the commands that need Nix. This happens only in
// workspace/executeCommand, so only after a click. The arguments say what was
// clicked, and everything that reaches a command line is read again from the
// workspace.

const (
	commandUpdateInput  = "nix-lsp.updateFlakeInput"
	commandUpdateInputs = "nix-lsp.updateFlakeInputs"
	commandUpdateHash   = "nix-lsp.updateHash"
)

var nixCommands = []string{commandUpdateInput, commandUpdateInputs, commandUpdateHash}

// Kinds of window/showMessage.
const (
	messageError   = 1
	messageWarning = 2
	messageInfo    = 3
)

// nixState is what the Nix commands need to run and to report.
type nixState struct {
	runner nixcmd.Runner
	now    func() time.Time
	// builds computes the hashes that need a build. It is nil when the server cannot
	// evaluate, and then none is offered.
	builds buildHasher

	mu sync.Mutex
	// cancel stops the command that runs now, and token names its progress.
	cancel context.CancelFunc
	token  string
	// lock is the hash of the flake.lock the lenses were last drawn from.
	lock [sha256.Size]byte
	// What the editor can do.
	versionedEdits, applyEdit, refreshLenses, refreshHints, progress bool
	// offerInstall is set when the editor can offer to install Nix.
	offerInstall bool
}

// configureNix reads the client capabilities in the initialize parameters.
func (h *Handler) configureNix(params json.RawMessage) {
	var decoded struct {
		Capabilities struct {
			Workspace struct {
				ApplyEdit     bool `json:"applyEdit"`
				WorkspaceEdit struct {
					DocumentChanges bool `json:"documentChanges"`
				} `json:"workspaceEdit"`
				CodeLens struct {
					RefreshSupport bool `json:"refreshSupport"`
				} `json:"codeLens"`
				InlayHint struct {
					RefreshSupport bool `json:"refreshSupport"`
				} `json:"inlayHint"`
			} `json:"workspace"`
			Window windowClientCapabilities `json:"window"`
		} `json:"capabilities"`
		InitializationOptions struct {
			InstallNix bool `json:"installNix"`
		} `json:"initializationOptions"`
	}
	_ = json.Unmarshal(params, &decoded)
	client := decoded.Capabilities.Workspace
	h.nix.mu.Lock()
	defer h.nix.mu.Unlock()
	h.nix.versionedEdits = client.WorkspaceEdit.DocumentChanges
	h.nix.applyEdit = client.ApplyEdit
	h.nix.refreshLenses = client.CodeLens.RefreshSupport
	h.nix.progress = decoded.Capabilities.Window.WorkDoneProgress
	h.nix.refreshHints = client.InlayHint.RefreshSupport
	h.nix.offerInstall = decoded.InitializationOptions.InstallNix
}

// nixMissing has the editor offer to install Nix. message says what failed
// without it, or is empty when the user has not asked for anything yet. It
// reports whether the editor can do that.
func (h *Handler) nixMissing(message string) bool {
	h.nix.mu.Lock()
	offer := h.nix.offerInstall
	h.nix.mu.Unlock()
	if offer {
		h.session.Go(func(ctx context.Context) {
			h.notify(ctx, "nixls/nixMissing", map[string]string{"message": message})
		})
	}
	return offer
}

// lockRefreshed has the editor ask for the lenses and hints again when the lock
// file they are made from is another one. nested says that of the lock of a nested flake.
func (h *Handler) lockRefreshed(content []byte, nested bool) {
	sum := sha256.Sum256(content)
	h.nix.mu.Lock()
	changed := nested || h.nix.lock != sum
	h.nix.lock = sum
	lenses, hints := h.nix.refreshLenses, h.nix.refreshHints
	h.nix.mu.Unlock()
	if changed && lenses {
		h.session.Go(func(ctx context.Context) { h.callClient(ctx, lsp.MethodWorkspaceCodeLensRefresh, nil, nil) })
	}
	if changed && hints {
		h.session.Go(func(ctx context.Context) { h.callClient(ctx, lsp.MethodWorkspaceInlayHintRefresh, nil, nil) })
	}
}

// cancelProgress handles the cancel button. It runs on the read loop.
func (h *Handler) cancelProgress(params json.RawMessage) error {
	var decoded struct {
		Token any `json:"token"`
	}
	if err := json.Unmarshal(params, &decoded); err != nil {
		return fmt.Errorf("decode workDoneProgress/cancel params: %w", err)
	}
	h.nix.mu.Lock()
	defer h.nix.mu.Unlock()
	if h.nix.cancel != nil && decoded.Token == h.nix.token {
		h.nix.cancel()
	}
	return nil
}

func badArguments(command, format string, args ...any) error {
	return &lsp.ResponseError{Code: errInvalidParams, Message: command + ": " + fmt.Sprintf(format, args...)}
}

// executeNixCommand runs one of nixCommands. Arguments no lens or action would
// send are an error. What goes wrong later is a message to the user.
func (h *Handler) executeNixCommand(ctx context.Context, params executeCommandParams) (any, error) {
	if len(params.Arguments) != 1 {
		return nil, badArguments(params.Command, "expects one argument, got %d", len(params.Arguments))
	}
	argument := params.Arguments[0]
	if params.Command == commandUpdateHash {
		return nil, h.updateHash(ctx, argument)
	}
	return nil, h.updateFlake(ctx, params.Command, argument)
}

// updateArguments are the argument of both update commands.
type updateArguments struct {
	URI  string `json:"uri"`
	Name string `json:"name,omitempty"`
}

func (h *Handler) updateFlake(ctx context.Context, command string, argument json.RawMessage) error {
	var decoded updateArguments
	if err := json.Unmarshal(argument, &decoded); err != nil {
		return badArguments(command, "%v", err)
	}
	doc, err := h.document(ctx, decoded.URI)
	if err != nil {
		return err
	}
	if doc == nil || !doc.state.OwnsLock(doc.path) {
		return badArguments(command, "not a flake.nix with its own lock: %s", decoded.URI)
	}
	what, title := "all inputs", "Updating all inputs"
	if command == commandUpdateInput {
		if !canUpdate(ctx, doc, decoded.Name) {
			return badArguments(command, "flake.nix has no input %q to update", decoded.Name)
		}
		what, title = decoded.Name, "Updating "+decoded.Name
	}
	// Nix reads the file on disk.
	if saved, err := vfs.ReadRegular(doc.path); err != nil || !bytes.Equal(saved, doc.file.Content()) {
		h.notifyClient("window/showMessage", messageWarning, "Save flake.nix first. Nix updates the inputs of the saved file.")
		return nil
	}

	root := filepath.Dir(doc.path)
	h.runNix(ctx, title, func(ctx context.Context) (string, error) {
		update, err := nixcmd.UpdateInputs(root)
		if command == commandUpdateInput {
			update, err = nixcmd.UpdateInput(root, decoded.Name, h.installedNix(ctx).UpdatesByName())
		}
		if err != nil {
			return "", err
		}
		lockPath := filepath.Join(root, "flake.lock")
		before, _ := vfs.ReadRegular(lockPath)
		if _, err := h.nix.runner.Run(ctx, update); err != nil {
			return "", err
		}
		after, err := vfs.ReadRegular(lockPath)
		if err != nil {
			return "", err
		}
		if bytes.Equal(before, after) {
			return "flake.lock is already up to date for " + what + ".", nil
		}
		// The editor may not watch the file.
		h.keeper.Touch(lockPath)
		return "Updated " + what + " in flake.lock.", nil
	})
	return nil
}

// canUpdate reports whether name is an input of the flake doc with a lock entry of
// its own to update.
func canUpdate(ctx context.Context, doc *document, name string) bool {
	if !syntax.IsPlainAttr(name) {
		return false
	}
	model, err := doc.file.FlakeModel(ctx)
	if err != nil {
		return false
	}
	for _, input := range model.Inputs {
		if input.Name == name {
			return !input.HasTopFollows
		}
	}
	return false
}

// installedNix returns what nix is on the PATH, asking it when that is not known
// yet. The nixVersion setting does not count: it is about the files.
func (h *Handler) installedNix(ctx context.Context) dialect.Dialect {
	h.dialect.mu.Lock()
	detected := h.dialect.detected
	h.dialect.mu.Unlock()
	if detected.Known() {
		return detected
	}
	ctx, cancel := context.WithTimeout(ctx, nixTimeout)
	defer cancel()
	out, err := h.nix.runner.Run(ctx, nixcmd.Command{Name: "nix", Args: []string{"--version"}, Dir: "/"})
	if err != nil {
		return dialect.Dialect{}
	}
	detected, _ = dialect.ParseVersionOutput(out)
	return detected
}

type cancellableBegin struct {
	workDoneProgressBegin
	Cancellable bool `json:"cancellable"`
}

// runNix calls run with a progress the user can cancel, and shows its message or
// its error. It returns when run does. Only one runs at a time.
func (h *Handler) runNix(ctx context.Context, title string, run func(context.Context) (message string, err error)) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(h.session.ctx, cancel)()

	token := fmt.Sprintf("nix-lsp/run/%d", h.progressSeq.Add(1))
	h.nix.mu.Lock()
	busy, progress := h.nix.cancel != nil, h.nix.progress
	if !busy {
		h.nix.cancel, h.nix.token = cancel, token
	}
	h.nix.mu.Unlock()
	if busy {
		h.notifyClient("window/showMessage", messageWarning, "Another Nix command is still running. Wait for it or cancel it.")
		return
	}
	defer func() {
		h.nix.mu.Lock()
		h.nix.cancel, h.nix.token = nil, ""
		h.nix.mu.Unlock()
	}()

	if progress && h.callClient(ctx, lsp.MethodWindowWorkDoneProgressCreate, workDoneProgressCreateParams{Token: token}, nil) {
		// The end has to go out even if the user cancels ctx.
		report := func(value any) {
			h.notify(h.session.ctx, lsp.MethodProgress, progressParams{Token: token, Value: value})
		}
		report(cancellableBegin{workDoneProgressBegin{Kind: "begin", Title: title}, true})
		defer report(workDoneProgressEnd{Kind: "end"})
	}
	message, err := run(ctx)
	switch {
	case ctx.Err() != nil:
		// The user knows, or the server is stopping.
	case errors.Is(err, nixcmd.ErrNotInstalled) && h.nixMissing(title+" failed: "+err.Error()):
	case err != nil:
		h.notifyClient("window/showMessage", messageError, title+" failed: "+err.Error())
	case message != "":
		h.notifyClient("window/showMessage", messageInfo, message)
	}
}
