package fetchers

import (
	"bytes"
	"testing"
)

// The same hash in every form, as Nix 2.35 prints it.
const (
	inSRI    = "sha256-gzTw/v1vj4dOVbpBSJX4J0DwUR6LIyXo7/SuuTJp1kM="
	inNix32  = "0hynd4rbkbplxzl2a8wb3r8z0h17z2alhhdsam78g3vgzpzg0d43"
	inBase16 = "8334f0fefd6f8f874e55ba414895f82740f0511e8b2325e8eff4aeb93269d643"
	inBase64 = "gzTw/v1vj4dOVbpBSJX4J0DwUR6LIyXo7/SuuTJp1kM="
)

func TestHashForms(t *testing.T) {
	want, ok := ParseDigest(SHA256, inSRI)
	if !ok {
		t.Fatal("cannot parse SRI")
	}
	for _, text := range []string{inSRI, inNix32, inBase16, inBase64, "sha256:" + inNix32, "sha256:" + inBase16} {
		got, ok := ParseDigest(SHA256, text)
		if !ok || !bytes.Equal(got, want) {
			t.Errorf("%s: got %x, %v", text, got, ok)
		}
		_, form, prefix, _ := parseDigest(SHA256, text)
		field := HashField{Algo: SHA256, form: form, prefix: prefix, value: text}
		if back, ok := field.Replacement(want); !ok || back != `"`+text+`"` {
			t.Errorf("%s came back as %s, %v", text, back, ok)
		}
		if !field.Holds(want) {
			t.Errorf("%s does not hold its own hash", text)
		}
	}
	for _, text := range []string{
		"", "sha256-", "sha1-gzTw", "sha512-" + inBase64, inNix32[1:], "e" + inNix32[1:], "z" + inNix32[1:],
		"z" + inBase16[1:], inSRI + "?x", "sha256:" + inSRI,
	} {
		if got, ok := ParseDigest(SHA256, text); ok {
			t.Errorf("%q parsed as %x", text, got)
		}
	}
	if _, ok := (HashField{Algo: SHA512}).Replacement(want); ok {
		t.Error("a sha512 field took a sha256 hash")
	}
	long := bytes.Repeat([]byte{0xa7, 1, 0xff}, 22)[:64]
	if got, ok := ParseDigest(SHA512, encodeNix32(long)); !ok || !bytes.Equal(got, long) {
		t.Errorf("sha512 came back as %x, %v", got, ok)
	}
}
