package options

import (
	"reflect"
	"strings"
	"testing"
)

func docsOf(entries ...string) []Doc {
	var docs []Doc
	for _, entry := range entries {
		path, typ, _ := strings.Cut(entry, ":")
		docs = append(docs, Doc{Loc: strings.Split(path, "."), Type: typ})
	}
	return docs
}

// An Index with changes has to answer like one that is built from the result.
func TestWith(t *testing.T) {
	old := New(docsOf("a.b:int", "a.c.d:int", "a.gone:int", "group.x:int", "s:attrs", "s.<name>.p:int", "s.<name>.q:int", "z:int"))
	changed := map[string]bool{}
	for _, path := range []string{"a.b", "a.c.e", "a.gone", "group.x", "s.<name>.p", "new.x", "a.never"} {
		changed[Key(strings.Split(path, "."))] = true
	}
	got := old.With(docsOf("a.b:bool", "a.c.e:int", "s.<name>.p:str", "new.x:int"), changed)
	want := New(docsOf("a.b:bool", "a.c.d:int", "a.c.e:int", "s:attrs", "s.<name>.p:str", "s.<name>.q:int", "new.x:int", "z:int"))
	if got.Len() != want.Len() {
		t.Errorf("%d options, want %d", got.Len(), want.Len())
	}
	for _, text := range []string{"", "a", "a.b", "a.c", "a.c.d", "a.c.e", "a.gone", "group", "group.x", "s", "s.one", "s.one.p", "s.one.q", "new", "new.x", "z"} {
		var path []string
		if text != "" {
			path = strings.Split(text, ".")
		}
		if got, want := got.Children(path), want.Children(path); !reflect.DeepEqual(got, want) {
			t.Errorf("children of %q: got %v, want %v", text, got, want)
		}
		gotType, gotOK := got.Type(path)
		if wantType, wantOK := want.Type(path); gotType != wantType || gotOK != wantOK {
			t.Errorf("type of %q: got %q %v, want %q %v", text, gotType, gotOK, wantType, wantOK)
		}
	}
	if got := (*Index)(nil).With(docsOf("a:int"), nil); got.Len() != 1 {
		t.Errorf("changes to no index: %d options, want 1", got.Len())
	}
}
