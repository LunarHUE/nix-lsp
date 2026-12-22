package options

import (
	"slices"
	"testing"
)

func TestAccepts(t *testing.T) {
	str := func(s string) Literal { return Literal{Kind: String, Text: s} }
	yes, num, list, attrs, null := Literal{Kind: Bool, Text: "true"}, Literal{Kind: Int, Text: "4"}, Literal{Kind: List}, Literal{Kind: Attrs}, Literal{Kind: Null}
	for _, tc := range []struct {
		desc string
		lit  Literal
		want Verdict
	}{
		// Any member of a union is enough.
		{`signed integer or value "auto" (singular enum)`, str("auto"), Valid},
		{`signed integer or value "auto" (singular enum)`, num, Valid},
		{`signed integer or value "auto" (singular enum)`, str("atuo"), Invalid},
		{`boolean or value "relaxed" (singular enum)`, str("relaxed"), Valid},
		{`string or signed integer or boolean`, yes, Valid},
		{`string or signed integer or boolean`, list, Invalid},
		{`(list of string) or string convertible to it`, str("weekly"), Valid},
		{`(list of string) or string convertible to it`, yes, Invalid},
		{`boolean or null or (one of "a", "b")`, null, Valid},
		{`one of "a", "b" or signed integer`, num, Valid},
		// A container of integers is not an integer.
		{`attribute set of (signed integer)`, attrs, Valid},
		{`attribute set of (signed integer)`, num, Invalid},
		{`list of (signed integer or floating point number)`, list, Valid},
		{`non-empty (list of string)`, list, Valid},
		// Plain kinds.
		{`boolean`, str("yes"), Invalid},
		{`boolean`, null, Invalid},
		{`null or boolean`, null, Valid},
		{`string`, num, Invalid},
		{`strings concatenated with "\n or "`, str("x"), Valid},
		{`(optionally newline-terminated) single-line string`, str("x"), Valid},
		{`16 bit unsigned integer; between 0 and 65535 (both inclusive)`, num, Valid},
		{`16 bit unsigned integer; between 0 and 65535 (both inclusive)`, str("22"), Invalid},
		{`integer between 1 and 5 (both inclusive)`, yes, Invalid},
		{`positive integer, meaning >0`, num, Valid},
		{`integer or floating point number between 0 and 1 (both inclusive)`, Literal{Kind: Float}, Valid},
		{`floating point number`, num, Undecidable},
		// Enums.
		{`one of "yes", "no"`, str("yess"), Invalid},
		{`one of "a or b", "(c"`, str("a or b"), Valid},
		{`one of "a", 4, true, <null>`, num, Valid},
		{`one of "a", 5, true, <null>`, num, Invalid},
		{`one of "a", 4, true, <null>`, null, Valid},
		{`one of "a", 4, true, <null>`, yes, Valid},
		{`one of "a", 4, false`, yes, Invalid},
		{`one of "a", "b"`, Literal{Kind: String, Opaque: true}, Undecidable},
		{`one of "a", "b"`, Literal{Kind: Int, Opaque: true}, Invalid},
		// Regexes match end to end, and are given up on once they may have
		// swallowed the rest of a union.
		{`string matching the pattern [a-z]+`, str("abc"), Valid},
		{`string matching the pattern [a-z]+`, str("abc1"), Invalid},
		{`string matching the pattern a|b`, str("ab"), Invalid},
		{`string matching the pattern a|b`, num, Invalid},
		{`null or string matching the pattern [a-z]+`, str("1"), Invalid},
		{`string matching the pattern [a-z]+ or list of string`, str("1"), Undecidable},
		{`string matching the pattern [a-z]+ or list of string`, list, Undecidable},
		{`list of string matching the pattern a or b`, str("1"), Undecidable},
		{`(list of string matching the pattern a) or string`, num, Undecidable},
		{`string matching the pattern (?=a)b`, str("q"), Undecidable},
		{`string matching the pattern [\w]+`, str("a"), Undecidable},
		{`string without spaces`, str("a b"), Invalid},
		{`string without spaces`, str("ab"), Valid},
		// One unknown member leaves everything but a match open.
		{`null or package`, str("x"), Undecidable},
		{`null or package`, null, Valid},
		{`submodule`, num, Undecidable},
		{`libconfig configuration. integer, string or list`, str("x"), Undecidable},
		{`string, not containing newlines or colons`, num, Undecidable},
		{`string (with check: is email)`, str("x"), Undecidable},
		{`JSON value`, list, Undecidable},
		// Malformed text.
		{``, num, Undecidable},
		{`one of `, num, Undecidable},
		{`one of "a`, str("b"), Undecidable},
		{`one of "a" "b"`, str("c"), Undecidable},
		{`((`, num, Undecidable},
		{`)) or (`, num, Undecidable},
		{`(boolean) or (string)`, num, Invalid},
		{`boolean`, Literal{}, Undecidable},
	} {
		if got := ParseType(tc.desc).Accepts(tc.lit); got != tc.want {
			t.Errorf("ParseType(%q).Accepts(%+v) = %v, want %v", tc.desc, tc.lit, got, tc.want)
		}
	}
	if got := (Type{}).Accepts(num); got != Undecidable {
		t.Errorf("zero Type = %v, want Undecidable", got)
	}
}

func TestTypeKind(t *testing.T) {
	for desc, want := range map[string]Kind{
		`boolean`:         Bool,
		`null or boolean`: Bool,
		`null`:            0,
		`16 bit unsigned integer; between 0 and 65535 (both inclusive)`:         Int,
		`list of 16 bit unsigned integer; between 0 and 65535 (both inclusive)`: List,
		`null or string without spaces`:                                         String,
		`one of "yes", "no"`:                                                    String,
		`open submodule of attribute set of (string)`:                           Attrs,
		`boolean or value "relaxed" (singular enum)`:                            0,
		`null or package`:                                                       0,
		`submodule`:                                                             0,
	} {
		if got := ParseType(desc).Kind(); got != want {
			t.Errorf("Kind(%q) = %v, want %v", desc, got, want)
		}
	}
}

func TestTypeEnumValues(t *testing.T) {
	for desc, want := range map[string][]string{
		`one of "a", "b"`:                            {"a", "b"},
		`null or one of "a", "b"`:                    {"a", "b"},
		`boolean or value "relaxed" (singular enum)`: {"relaxed"},
		`one of 1, "b"`:                              {"b"},
		`one of "a\"b"`:                              {`a"b`},
		`string`:                                     nil,
		`list of (one of "a", "b")`:                  nil,
	} {
		if got := ParseType(desc).EnumValues(); !slices.Equal(got, want) {
			t.Errorf("EnumValues(%q) = %q, want %q", desc, got, want)
		}
	}
}

func FuzzParseType(f *testing.F) {
	f.Add(`null or (one of "a", 1) or string matching the pattern [a-z]+ or list of string`)
	f.Add(`"\`)
	f.Fuzz(func(_ *testing.T, desc string) {
		typ := ParseType(desc)
		typ.EnumValues()
		for k := Kind(0); k <= Attrs; k++ {
			typ.Accepts(Literal{Kind: k, Text: desc})
		}
	})
}
