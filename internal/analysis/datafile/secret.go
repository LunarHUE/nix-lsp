package datafile

import (
	"path/filepath"
	"strings"
)

// secretWords make a name one of a file with secrets wherever they are in it.
var secretWords = []string{"secret", "credential", "token", "password", "passwd", "passphrase", "sops", "privatekey", "private-key", "private_key", "id_rsa", "id_ed25519"}

// secretParts do so only as a whole word, since they are parts of other words.
var secretParts = map[string]bool{"env": true, "age": true, "enc": true, "gpg": true, "pgp": true, "auth": true, "netrc": true}

// SecretName reports whether a file or one of its folders has a name that secrets have.
// path is relative to the workspace, because the folders above it say nothing.
func SecretName(path string) bool {
	path = strings.ToLower(filepath.ToSlash(path))
	for _, word := range secretWords {
		if strings.Contains(path, word) {
			return true
		}
	}
	for _, part := range strings.FieldsFunc(path, func(r rune) bool { return strings.ContainsRune("/.-_ ", r) }) {
		if secretParts[part] {
			return true
		}
	}
	return false
}
