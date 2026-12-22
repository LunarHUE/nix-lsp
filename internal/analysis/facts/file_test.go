package facts

import (
	"context"
	"errors"
	"testing"
)

func TestFileCancelledFactIsNotKept(t *testing.T) {
	file := NewFile([]byte("let x = 1; in x"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if scopes, err := file.Scopes(ctx); scopes != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("Scopes(cancelled) = %v, %v, want context.Canceled", scopes, err)
	}
	if scopes, err := file.Scopes(t.Context()); scopes == nil || err != nil {
		t.Fatalf("Scopes() after a cancelled call = %v, %v", scopes, err)
	}
}
