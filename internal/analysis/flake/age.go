package flake

import (
	"fmt"
	"strings"
	"time"
)

// shortRevLength is how much of a revision to show, as git does.
const shortRevLength = 7

// LockedSummary says which revision the root input name is locked to and how old
// that is, such as "1a2b3c4 from 43 days ago". The lock does not record when it was
// written. The summary is "" for an input that is not in the lock, that follows
// another one, or whose entry has neither a date nor a revision.
func (l *Lock) LockedSummary(name string, now time.Time) string {
	ref, ok := l.RootInputs()[name]
	if !ok || ref.Key == "" {
		return ""
	}
	locked := l.Nodes[ref.Key].Locked
	if locked == nil {
		return ""
	}
	var parts []string
	if rev := locked.Rev; rev != "" {
		parts = append(parts, rev[:min(len(rev), shortRevLength)])
	}
	if locked.LastModified > 0 {
		parts = append(parts, "from "+age(now.Sub(time.Unix(locked.LastModified, 0))))
	}
	return strings.Join(parts, " ")
}

// age renders a duration in days. A clock that is behind counts as today.
func age(d time.Duration) string {
	switch days := int(d.Hours() / 24); {
	case days < 1:
		return "today"
	case days == 1:
		return "1 day ago"
	default:
		return fmt.Sprintf("%d days ago", days)
	}
}
