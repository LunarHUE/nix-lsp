package dataset

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestPoolDropsWhatNobodyUses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		src.serve(goodBody)
		inUse, dropped := true, 0
		pool := NewPool(testSpec(), src.fetch, t.TempDir(), time.Minute, PoolHooks{
			Changed: func() {},
			InUse:   func(channel string) bool { return inUse && channel == "a" },
			Dropped: func() { dropped++ },
		})
		defer pool.Close()
		if pool.Loaded("a") != nil || src.calls.Load() != 0 {
			t.Fatal("the pool loaded something that nobody asked for")
		}
		pool.Snapshot("a")
		pool.Snapshot("b")
		pool.Snapshot("a")
		synctest.Wait()
		if pool.Loaded("a") == nil || pool.Loaded("b") == nil || src.calls.Load() != 2 {
			t.Fatalf("want both channels after two downloads, not %d", src.calls.Load())
		}

		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if pool.Loaded("a") == nil || pool.Loaded("b") != nil || dropped != 1 {
			t.Errorf("want only the channel in use, dropped %d", dropped)
		}
		inUse = false
		time.Sleep(30 * time.Second)
		if pool.Loaded("a") == nil {
			t.Error("dropped at once")
		}
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if pool.Loaded("a") != nil || dropped != 2 || pool.timer != nil {
			t.Errorf("want an empty pool without a timer, dropped %d", dropped)
		}

		// The cache makes the next use cheap.
		if pool.Snapshot("a") == nil || src.calls.Load() != 2 {
			t.Error("the data did not come back from the cache")
		}
	})
}
