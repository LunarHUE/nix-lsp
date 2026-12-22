package flake

import (
	"testing"
	"time"
)

func TestLockedSummary(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	ago := func(d time.Duration) int64 { return now.Add(-d).Unix() }
	const day = 24 * time.Hour
	const rev = "1a2b3c4d5e6f"
	for _, tc := range []struct {
		name   string
		locked *SourceRef
		want   string
	}{
		{"days", &SourceRef{Rev: rev, LastModified: ago(43*day + time.Hour)}, "1a2b3c4 from 43 days ago"},
		{"one day", &SourceRef{Rev: rev, LastModified: ago(day)}, "1a2b3c4 from 1 day ago"},
		{"today", &SourceRef{Rev: rev, LastModified: ago(time.Hour)}, "1a2b3c4 from today"},
		{"future", &SourceRef{Rev: rev, LastModified: ago(-9 * day)}, "1a2b3c4 from today"},
		{"no rev", &SourceRef{LastModified: ago(2 * day)}, "from 2 days ago"},
		{"no date", &SourceRef{Rev: rev}, "1a2b3c4"},
		{"short rev", &SourceRef{Rev: "ab"}, "ab"},
		{"nothing known", &SourceRef{}, ""},
		{"no locked entry", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lock := &Lock{Root: "root", Nodes: map[string]Node{
				"root": {Inputs: map[string]Ref{"a": {Key: "a_2"}, "b": {Follows: []string{"a"}}}},
				"a_2":  {Locked: tc.locked},
			}}
			if got := lock.LockedSummary("a", now); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			for _, name := range []string{"b", "missing"} {
				if got := lock.LockedSummary(name, now); got != "" {
					t.Errorf("%s: got %q, want nothing", name, got)
				}
			}
		})
	}
	if got := (*Lock)(nil).LockedSummary("a", now); got != "" {
		t.Errorf("nil lock: got %q", got)
	}
}
