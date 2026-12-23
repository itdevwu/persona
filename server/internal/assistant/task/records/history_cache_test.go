package records

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

// The history cache's readers: each record is one byte in the database, but "big", which is more than fits.
type cacheReads struct {
	*testing.T
	h     *historyCache[string]
	asked []string // of the last load, sorted
	loads int
}

func newCacheReads(t *testing.T, limit int) *cacheReads {
	return &cacheReads{T: t, h: &historyCache[string]{limit: limit}}
}

func (c *cacheReads) read(keep bool, ids ...string) map[string]*string {
	c.Helper()
	c.asked = nil
	got, err := c.h.fetch(c.Context(), ids, keep, func(_ context.Context, missing []string, keep keepRecord[string]) error {
		c.asked, c.loads = slices.Sorted(slices.Values(missing)), c.loads+1
		for _, id := range missing {
			size := 1
			if id == "big" {
				size = 100
			}
			value := id
			keep(id, &value, size)
		}
		return nil
	})
	if err != nil || len(got) != len(ids) {
		c.Fatalf("read %v: %v, %v", ids, got, err)
	}
	total := 0
	for _, k := range c.h.kept {
		total += k.bytes
	}
	if total != c.h.bytes || c.h.bytes > c.h.limit {
		c.Fatalf("%d bytes kept, %d counted, %d allowed", total, c.h.bytes, c.h.limit)
	}
	return got
}

func numbered(from, to int) []string {
	var ids []string
	for i := from; i < to; i++ {
		ids = append(ids, fmt.Sprintf("%03d", i))
	}
	return ids
}

func TestHistoryCacheKeepsWhatFitsOfALargerRead(t *testing.T) {
	c := newCacheReads(t, 200)
	all := numbered(0, 201) // one more than there is room for
	c.read(true, all...)
	first := maps.Clone(c.h.kept)
	if len(first) != 200 {
		t.Fatalf("kept %d of 201", len(first))
	}
	for range 5 { // the same large read asks for the rest alone, and does not turn the kept ones out
		got := c.read(true, all...)
		if len(c.asked) != 1 || len(c.h.kept) != 200 {
			t.Fatalf("asked for %d again, %d kept", len(c.asked), len(c.h.kept))
		}
		for id, k := range first {
			if got[id] != k.value {
				t.Fatalf("%s was read again", id)
			}
		}
	}
}

func TestHistoryCacheTurnsOutTheLongestUnused(t *testing.T) {
	c := newCacheReads(t, 3)
	c.read(true, "a")
	c.read(true, "b")
	c.read(true, "c")
	if c.h.cached("a") == nil || c.h.cached("none") != nil {
		t.Fatal("wrong hit")
	}
	c.read(true, "d")
	if kept := slices.Sorted(maps.Keys(c.h.kept)); !slices.Equal(kept, []string{"a", "c", "d"}) {
		t.Fatal("kept", kept)
	}
	c.read(true, "big") // fits nowhere: nothing makes room for it
	if kept := slices.Sorted(maps.Keys(c.h.kept)); !slices.Equal(kept, []string{"a", "c", "d"}) {
		t.Fatal("kept", kept)
	}
	c.h.drop("a")
	c.h.drop("a")
	if c.h.bytes != 2 || c.h.cached("a") != nil {
		t.Fatal("dropped record stays", c.h.bytes)
	}
}

func TestHistoryCacheKeepsNothingOfATransactionOrAFailure(t *testing.T) {
	c := newCacheReads(t, 10)
	c.read(false, "a")
	if len(c.h.kept) != 0 {
		t.Fatal("kept what may never be committed")
	}
	c.read(true, "b")
	c.read(false, "b") // it may use what is here
	if c.loads != 2 {
		t.Fatal("loads", c.loads)
	}
	failed := errors.New("storage")
	if _, err := c.h.fetch(t.Context(), []string{"b", "c"}, true, func(_ context.Context, _ []string, keep keepRecord[string]) error {
		value := "half"
		keep("c", &value, 1)
		return failed
	}); !errors.Is(err, failed) || c.h.cached("c") != nil {
		t.Fatal("kept a record of a failed read", err)
	}
}

func TestHistoryCacheCoalescesConcurrentKeepReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &historyCache[string]{limit: 100}
		const callers = 24
		gate := make(chan struct{})
		var loads atomic.Int64
		load := func(_ context.Context, missing []string, keep keepRecord[string]) error {
			loads.Add(1)
			<-gate
			for _, id := range missing {
				v := "val_" + id
				keep(id, &v, 1)
			}
			return nil
		}
		var wg sync.WaitGroup
		errs := make(chan error, callers)
		for range callers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				got, err := h.fetch(t.Context(), []string{"a", "b"}, true, load)
				if err != nil {
					errs <- err
					return
				}
				if got["a"] == nil || *got["a"] != "val_a" || got["b"] == nil || *got["b"] != "val_b" {
					errs <- fmt.Errorf("unexpected values: %+v", got)
				}
			}()
		}
		synctest.Wait()
		// A transaction read (keep=false) must not join the shared in-flight load.
		var txLoads atomic.Int64
		got, err := h.fetch(t.Context(), []string{"a"}, false, func(_ context.Context, missing []string, keep keepRecord[string]) error {
			txLoads.Add(1)
			v := "tx_a"
			keep("a", &v, 1)
			return nil
		})
		if err != nil || txLoads.Load() != 1 || got["a"] == nil || *got["a"] != "tx_a" {
			close(gate)
			t.Fatalf("tx read did not stay isolated: loads=%d got=%+v err=%v", txLoads.Load(), got, err)
		}
		close(gate)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
		if loads.Load() != 1 {
			t.Fatalf("concurrent keep=true cold loads = %d, want 1", loads.Load())
		}
	})
}
