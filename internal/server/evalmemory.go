package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/wesleybaldwin/nix-lsp/internal/eval"
)

// evalMemory is what nixls remembers about a workspace between two starts. It
// holds names only, no values of the configuration.
type evalMemory struct {
	// Host is the configuration the user picked.
	Host eval.Host `json:"host"`
	// Announced is set after the message that lists the configurations.
	Announced bool `json:"announced,omitempty"`
	// Hinted is set after the hint that this feature exists.
	Hinted bool `json:"hinted,omitempty"`
}

// evalMemoryPath names a file about the workspace at root, one per topic.
func evalMemoryPath(cache, root, topic string) string {
	return filepath.Join(cache, "workspaces", hashName(root)+"."+topic+".json")
}

// hashName makes any text fit for a file name.
func hashName(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:16])
}

func readEvalMemory(cache, root string) evalMemory {
	var m evalMemory
	if !readJSON(evalMemoryPath(cache, root, "choice"), &m) {
		return evalMemory{}
	}
	return m
}

func (m evalMemory) write(cache, root string) {
	writeJSON(evalMemoryPath(cache, root, "choice"), m)
}

func readJSON(path string, value any) bool {
	text, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(text, value) == nil
}

// writeJSON replaces the file in one step. What it holds can be made again, so a
// failure is only logged.
func writeJSON(path string, value any) {
	err := func() error {
		text, err := json.Marshal(value)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		tmp, err := os.CreateTemp(filepath.Dir(path), "new-*")
		if err != nil {
			return err
		}
		defer os.Remove(tmp.Name())
		_, err = tmp.Write(text)
		if closed := tmp.Close(); err == nil {
			err = closed
		}
		if err != nil {
			return err
		}
		return os.Rename(tmp.Name(), path)
	}()
	if err != nil {
		fmt.Fprintf(os.Stderr, "nixls: evaluation state is not kept: %v\n", err)
	}
}
