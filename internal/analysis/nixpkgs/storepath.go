package nixpkgs

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
)

// storeDir is part of what Nix hashes, so another store has other paths.
const storeDir = "/nix/store"

// StorePath returns where Nix puts a source tree with the given SRI hash, the
// narHash of a flake.lock node. Flake inputs have the name "source". It reports
// false when narHash is not a sha256 SRI hash or name cannot be in a store path.
// The path need not exist.
func StorePath(narHash, name string) (string, bool) {
	encoded, ok := strings.CutPrefix(narHash, "sha256-")
	if !ok || !validName(name) {
		return "", false
	}
	digest, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(digest) != sha256.Size {
		return "", false
	}
	sum := sha256.Sum256([]byte("source:sha256:" + hex.EncodeToString(digest) + ":" + storeDir + ":" + name))
	var folded [20]byte
	for i, b := range sum {
		folded[i%len(folded)] ^= b
	}
	return storeDir + "/" + base32(folded[:]) + "-" + name, true
}

// base32 encodes data the way Nix does: its own alphabet, last digit first.
func base32(data []byte) string {
	const alphabet = "0123456789abcdfghijklmnpqrsvwxyz"
	out := make([]byte, 0, (len(data)*8+4)/5)
	for n := cap(out) - 1; n >= 0; n-- {
		i, shift := n*5/8, n*5%8
		digit := data[i] >> shift
		if i+1 < len(data) {
			digit |= data[i+1] << (8 - shift)
		}
		out = append(out, alphabet[digit&31])
	}
	return string(out)
}

func validName(name string) bool {
	if name == "" || len(name) > 211 || name[0] == '.' {
		return false
	}
	return strings.IndexFunc(name, func(r rune) bool {
		alnum := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
		return !alnum && !strings.ContainsRune("+-._?=", r)
	}) < 0
}
