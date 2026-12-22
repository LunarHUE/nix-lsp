package facts

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

func TestCellComputesOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cell Cell[int]
		var calls atomic.Int32
		release := make(chan struct{})
		for range 8 {
			go func() {
				got, err := cell.Get(t.Context(), func(context.Context) (int, error) {
					calls.Add(1)
					<-release
					return 7, nil
				})
				if got != 7 || err != nil {
					t.Errorf("Get() = %d, %v, want 7", got, err)
				}
			}()
		}
		synctest.Wait()
		close(release)
		synctest.Wait()
		if calls.Load() != 1 {
			t.Fatalf("compute ran %d times, want 1", calls.Load())
		}
	})
}

func TestCellFailedLeaderHandsOver(t *testing.T) {
	for name, fail := range map[string]func(context.Context) (int, error){
		"cancelled": func(ctx context.Context) (int, error) { return 0, ctx.Err() },
		"panicked":  func(context.Context) (int, error) { panic("boom") },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var cell Cell[int]
				ctx, cancel := context.WithCancel(t.Context())
				go func() {
					defer func() { _ = recover() }()
					_, err := cell.Get(ctx, func(ctx context.Context) (int, error) {
						<-ctx.Done()
						return fail(ctx)
					})
					if !errors.Is(err, context.Canceled) {
						t.Errorf("leader error = %v, want context.Canceled", err)
					}
				}()
				synctest.Wait()
				got := make(chan int, 1)
				go func() {
					value, err := cell.Get(t.Context(), func(context.Context) (int, error) { return 7, nil })
					if err != nil {
						t.Errorf("waiter error = %v", err)
					}
					got <- value
				}()
				synctest.Wait()
				cancel()
				if value := <-got; value != 7 {
					t.Fatalf("waiter got %d, want 7", value)
				}
			})
		})
	}
}

func TestCellWaiterStopsWithItsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cell Cell[int]
		release := make(chan struct{})
		go cell.Get(t.Context(), func(context.Context) (int, error) { <-release; return 7, nil })
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := cell.Get(ctx, func(context.Context) (int, error) { return 0, nil })
			done <- err
		}()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter error = %v, want context.Canceled", err)
		}
		close(release)
	})
}
