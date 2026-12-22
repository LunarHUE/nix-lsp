package fetchers

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Algo is a hash algorithm by the name Nix gives it.
type Algo string

const (
	SHA256 Algo = "sha256"
	SHA512 Algo = "sha512"
)

func (a Algo) size() int {
	switch a {
	case SHA256:
		return sha256.Size
	case SHA512:
		return sha512.Size
	}
	return 0
}

// form is a way to write a hash.
type form int

const (
	sri form = iota
	nix32
	base16
	base64Form
)

// HashField is a hash in the source, ready to be replaced.
type HashField struct {
	Attr  string
	Algo  Algo
	Range syntax.Range

	form form
	// prefix is "sha256:" when the hash is written that way.
	prefix string
	value  string
}

// Replacement returns the source text for digest in the form the field uses now.
// It reports false when digest is not a hash of the field's algorithm.
func (h HashField) Replacement(digest []byte) (string, bool) {
	text, ok := h.encode(digest)
	return `"` + text + `"`, ok
}

// Holds reports whether the field already has digest.
func (h HashField) Holds(digest []byte) bool {
	text, ok := h.encode(digest)
	return ok && text == h.value
}

func (h HashField) encode(digest []byte) (string, bool) {
	if len(digest) == 0 || len(digest) != h.Algo.size() {
		return "", false
	}
	switch h.form {
	case sri:
		return string(h.Algo) + "-" + base64.StdEncoding.EncodeToString(digest), true
	case base16:
		return h.prefix + hex.EncodeToString(digest), true
	case base64Form:
		return h.prefix + base64.StdEncoding.EncodeToString(digest), true
	}
	return h.prefix + encodeNix32(digest), true
}

// ParseDigest decodes a hash in any form Nix prints: SRI, or base 16, 32 or 64
// with or without "sha256:" in front.
func ParseDigest(algo Algo, text string) ([]byte, bool) {
	digest, _, _, ok := parseDigest(algo, text)
	return digest, ok
}

func parseDigest(algo Algo, text string) (digest []byte, f form, prefix string, ok bool) {
	size := algo.size()
	if size == 0 {
		return nil, 0, "", false
	}
	if rest, found := strings.CutPrefix(text, string(algo)+"-"); found {
		digest, err := base64.StdEncoding.Strict().DecodeString(rest)
		return digest, sri, "", err == nil && len(digest) == size
	}
	if rest, found := strings.CutPrefix(text, string(algo)+":"); found {
		text, prefix = rest, string(algo)+":"
	}
	var err error
	switch len(text) {
	case hex.EncodedLen(size):
		digest, err = hex.DecodeString(text)
		return digest, base16, prefix, err == nil
	case base64.StdEncoding.EncodedLen(size):
		digest, err = base64.StdEncoding.Strict().DecodeString(text)
		return digest, base64Form, prefix, err == nil
	case nix32Len(size):
		digest, ok = decodeNix32(text, size)
		return digest, nix32, prefix, ok
	}
	return nil, 0, "", false
}

// nix32Digits leaves out e, o, t and u. Nix writes the last digit first.
const nix32Digits = "0123456789abcdfghijklmnpqrsvwxyz"

func nix32Len(size int) int { return (size*8-1)/5 + 1 }

func encodeNix32(digest []byte) string {
	text := make([]byte, nix32Len(len(digest)))
	for i := range text {
		bit := (len(text) - 1 - i) * 5
		b := uint16(digest[bit/8])
		if bit/8+1 < len(digest) {
			b |= uint16(digest[bit/8+1]) << 8
		}
		text[i] = nix32Digits[b>>(bit%8)&31]
	}
	return string(text)
}

func decodeNix32(text string, size int) ([]byte, bool) {
	digest := make([]byte, size+1)
	for i := range len(text) {
		digit := strings.IndexByte(nix32Digits, text[i])
		if digit < 0 {
			return nil, false
		}
		bit := (len(text) - 1 - i) * 5
		b := uint16(digit) << (bit % 8)
		digest[bit/8] |= byte(b)
		if b>>8 != 0 {
			digest[bit/8+1] |= byte(b >> 8)
		}
	}
	return digest[:size], digest[size] == 0
}
