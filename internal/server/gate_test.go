package server

import (
	"context"
	"testing"
	"testing/synctest"
)

func TestGate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate(3)
		enter := func(ctx context.Context, size int) (entered *bool, leave func()) {
			entered = new(bool)
			release := make(chan struct{})
			go func() {
				done, err := g.enter(ctx, size)
				if err != nil {
					return
				}
				*entered = true
				<-release
				done()
			}()
			synctest.Wait()
			return entered, func() { close(release); synctest.Wait() }
		}
		ctx := t.Context()

		var leaves []func()
		for range 3 {
			entered, leave := enter(ctx, 1)
			if !*entered {
				t.Fatal("a file waits while there are turns")
			}
			leaves = append(leaves, leave)
		}
		fourth, leaveFourth := enter(ctx, 1)
		if *fourth {
			t.Error("4 files at once, want 3")
		}
		leaves[0]()
		if !*fourth {
			t.Error("a file still waits after another left")
		}

		// A large file waits for all others, and one that gives up holds nothing.
		cancelled, cancel := context.WithCancel(ctx)
		if entered, _ := enter(cancelled, largeFile); *entered {
			t.Error("a large file runs beside others")
		}
		cancel()
		synctest.Wait()
		large, leaveLarge := enter(ctx, largeFile)
		second, leaveSecond := enter(ctx, largeFile)
		leaves[1]()
		leaves[2]()
		if *large {
			t.Error("a large file runs beside another file")
		}
		leaveFourth()
		if !*large || *second {
			t.Errorf("first large file runs = %v, second = %v, want true, false", *large, *second)
		}
		small, leaveSmall := enter(ctx, 1)
		if *small {
			t.Error("a file runs beside a large one")
		}
		leaveLarge()
		leaveSmall()
		leaveSecond()
		if !*small || !*second || len(g.turns) != 0 {
			t.Errorf("small ran = %v, second large ran = %v, %d turns still taken", *small, *second, len(g.turns))
		}
	})
}
