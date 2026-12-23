package traytell

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type cacheTestPlan struct {
	ID      string
	Created time.Time
	Value   string
}

func TestMapCachesHitsAndMissingIDsUntilInvalidated(t *testing.T) {
	owner := new(int)
	var reads atomic.Int64
	current := "first"
	loader := func(_ context.Context, ids []string) (map[string]*cacheTestPlan, error) {
		reads.Add(1)
		out := map[string]*cacheTestPlan{}
		for _, id := range ids {
			if id != "missing" {
				out[id] = &cacheTestPlan{ID: id, Value: current}
			}
		}
		return out, nil
	}
	for i := 0; i < 2; i++ {
		got, err := Map(t.Context(), owner, []string{"a", "missing"}, loader)
		if err != nil || got["a"].Value != "first" || got["missing"] != nil {
			t.Fatalf("cached read = %#v, %v", got, err)
		}
	}
	if reads.Load() != 1 {
		t.Fatalf("loads = %d, want 1", reads.Load())
	}
	current = "second"
	Invalidate()
	got, err := Map(t.Context(), owner, []string{"a", "missing"}, loader)
	if err != nil || got["a"].Value != "second" || reads.Load() != 2 {
		t.Fatalf("read after invalidation = %#v, loads %d, err %v", got, reads.Load(), err)
	}
}

func TestMapRetriesFailuresAndDeduplicatesIDs(t *testing.T) {
	owner := new(int)
	calls := 0
	loader := func(_ context.Context, ids []string) (map[string]*cacheTestPlan, error) {
		calls++
		if len(ids) != 1 {
			t.Fatalf("loader ids = %v, want one unique id", ids)
		}
		if calls == 1 {
			return nil, fmt.Errorf("temporary failure")
		}
		return map[string]*cacheTestPlan{"a": {ID: "a"}}, nil
	}
	if _, err := Map(t.Context(), owner, []string{"a", "a"}, loader); err == nil {
		t.Fatal("first failure was lost")
	}
	if _, err := Map(t.Context(), owner, []string{"a", "a"}, loader); err != nil || calls != 2 {
		t.Fatalf("retry calls = %d, err %v", calls, err)
	}
}

func TestMapConcurrentReadsAndInvalidation(t *testing.T) {
	owner := new(int)
	var value atomic.Int64
	value.Store(1)
	loader := func(_ context.Context, ids []string) (map[string]*cacheTestPlan, error) {
		out := map[string]*cacheTestPlan{}
		for _, id := range ids {
			out[id] = &cacheTestPlan{ID: id, Value: fmt.Sprint(value.Load())}
		}
		return out, nil
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if _, err := Map(context.Background(), owner, []string{"a", "b"}, loader); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	value.Store(2)
	Invalidate()
	got, err := Map(t.Context(), owner, []string{"a"}, loader)
	if err != nil || got["a"].Value != "2" {
		t.Fatalf("read after writers = %#v, %v", got, err)
	}
}

func TestMapDoesNotMixGenerationsDuringLoad(t *testing.T) {
	owner := new(int)
	current := "old"
	calls := 0
	loader := func(_ context.Context, ids []string) (map[string]*cacheTestPlan, error) {
		calls++
		if calls == 2 {
			current = "new"
			Invalidate()
		}
		out := map[string]*cacheTestPlan{}
		for _, id := range ids {
			out[id] = &cacheTestPlan{ID: id, Value: current}
		}
		return out, nil
	}
	if _, err := Map(t.Context(), owner, []string{"a"}, loader); err != nil {
		t.Fatal(err)
	}
	got, err := Map(t.Context(), owner, []string{"a", "b"}, loader)
	if err != nil || got["a"].Value != "new" || got["b"].Value != "new" || calls != 3 {
		t.Fatalf("mixed-generation read = %#v, calls %d, err %v", got, calls, err)
	}
}

func TestHistoryAdvancesWindowWithoutReloading(t *testing.T) {
	owner := new(int)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var reads atomic.Int64
	loader := func(_ context.Context, since time.Time) ([]*cacheTestPlan, error) {
		reads.Add(1)
		out := make([]*cacheTestPlan, 0, 6000)
		for i := 5999; i >= 0; i-- {
			created := base.Add(time.Duration(i) * time.Hour)
			if !created.Before(since) {
				out = append(out, &cacheTestPlan{ID: fmt.Sprintf("%04d", i), Created: created})
			}
		}
		return out, nil
	}
	created := func(p *cacheTestPlan) time.Time { return p.Created }
	id := func(p *cacheTestPlan) string { return p.ID }
	first, err := History(t.Context(), owner, base.Add(500*time.Hour), 5000, loader, created, id)
	if err != nil || len(first) != 5000 || first[0].ID != "1000" || first[len(first)-1].ID != "5999" {
		t.Fatalf("first history len=%d endpoints=%s/%s err=%v", len(first), first[0].ID, first[len(first)-1].ID, err)
	}
	later, err := History(t.Context(), owner, base.Add(1500*time.Hour), 5000, loader, created, id)
	if err != nil || len(later) != 4500 || later[0].ID != "1500" || reads.Load() != 1 {
		t.Fatalf("advanced history len=%d first=%s loads=%d err=%v", len(later), later[0].ID, reads.Load(), err)
	}
	if _, err := History(t.Context(), owner, base, 5000, loader, created, id); err != nil || reads.Load() != 2 {
		t.Fatalf("earlier cutoff loads=%d err=%v, want a fresh read", reads.Load(), err)
	}
}

func TestHistoryInvalidatesAndUsesRoundZeroBoundary(t *testing.T) {
	owner := new(int)
	now := time.Now()
	cutoff := now.Round(0)
	plan := &cacheTestPlan{ID: "boundary", Created: cutoff}
	reads := 0
	loader := func(context.Context, time.Time) ([]*cacheTestPlan, error) {
		reads++
		return []*cacheTestPlan{plan}, nil
	}
	created := func(p *cacheTestPlan) time.Time { return p.Created }
	id := func(p *cacheTestPlan) string { return p.ID }
	got, err := History(t.Context(), owner, cutoff, 10, loader, created, id)
	if err != nil || len(got) != 1 {
		t.Fatalf("boundary history = %v, %v", got, err)
	}
	Invalidate()
	if _, err := History(t.Context(), owner, cutoff, 10, loader, created, id); err != nil || reads != 2 {
		t.Fatalf("invalidated history reads=%d err=%v", reads, err)
	}
}

func benchmarkPlans(n int) map[string]*cacheTestPlan {
	out := make(map[string]*cacheTestPlan, n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("plan-%04d", i)
		out[id] = &cacheTestPlan{ID: id, Created: time.Unix(int64(i), 0), Value: "read-only projection"}
	}
	return out
}

func benchmarkIDs(n int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("plan-%04d", i)
	}
	return ids
}

func BenchmarkMap5000Cached(b *testing.B) {
	owner, ids, plans := new(int), benchmarkIDs(5000), benchmarkPlans(5000)
	loader := func(context.Context, []string) (map[string]*cacheTestPlan, error) { return plans, nil }
	if _, err := Map(b.Context(), owner, ids, loader); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := Map(b.Context(), owner, ids, loader); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkMap5000Invalidated(b *testing.B) {
	owner, ids, plans := new(int), benchmarkIDs(5000), benchmarkPlans(5000)
	loader := func(context.Context, []string) (map[string]*cacheTestPlan, error) { return plans, nil }
	b.ReportAllocs()
	for b.Loop() {
		Invalidate()
		if _, err := Map(b.Context(), owner, ids, loader); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkHistory5000Cached(b *testing.B) {
	owner, since := new(int), time.Unix(0, 0)
	plans := make([]*cacheTestPlan, 0, 5000)
	for _, plan := range benchmarkPlans(5000) {
		plans = append(plans, plan)
	}
	loader := func(context.Context, time.Time) ([]*cacheTestPlan, error) { return plans, nil }
	created := func(p *cacheTestPlan) time.Time { return p.Created }
	id := func(p *cacheTestPlan) string { return p.ID }
	b.ReportAllocs()
	for b.Loop() {
		if _, err := History(b.Context(), owner, since, 5000, loader, created, id); err != nil {
			b.Fatal(err)
		}
	}
}

func TestEntriesExpireAfterMaxAgeWithoutInvalidate(t *testing.T) {
	clock := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	saved := now
	now = func() time.Time { return clock }
	t.Cleanup(func() { now = saved })
	Invalidate()
	owner := new(int)
	reads := 0
	loader := func(_ context.Context, ids []string) (map[string]*cacheTestPlan, error) {
		reads++
		return map[string]*cacheTestPlan{"a": {ID: "a", Value: fmt.Sprint(reads)}}, nil
	}
	read := func() string {
		got, err := Map(t.Context(), owner, []string{"a"}, loader)
		if err != nil {
			t.Fatal(err)
		}
		return got["a"].Value
	}
	if read() != "1" || read() != "1" {
		t.Fatalf("fresh entry was not reused, reads %d", reads)
	}
	clock = clock.Add(maxAge + time.Second)
	if got := read(); got != "2" {
		t.Fatalf("entry older than maxAge served %q, want a fresh read", got)
	}
}

func TestHistoryIgnoresEntryReadWithAnotherLimit(t *testing.T) {
	owner := new(int)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	reads := 0
	loader := func(context.Context, time.Time) ([]*cacheTestPlan, error) {
		reads++
		out := make([]*cacheTestPlan, 0, 10)
		for i := 0; i < 10; i++ {
			out = append(out, &cacheTestPlan{ID: fmt.Sprintf("%02d", i), Created: base.Add(time.Duration(i) * time.Hour)})
		}
		return out, nil
	}
	created := func(p *cacheTestPlan) time.Time { return p.Created }
	id := func(p *cacheTestPlan) string { return p.ID }
	Invalidate()
	small, err := History(t.Context(), owner, base, 3, loader, created, id)
	if err != nil || len(small) != 3 {
		t.Fatalf("small = %d, %v", len(small), err)
	}
	large, err := History(t.Context(), owner, base, 8, loader, created, id)
	if err != nil || len(large) != 8 || reads != 2 {
		t.Fatalf("large = %d rows after %d reads, err %v; a truncated entry must not answer a larger limit", len(large), reads, err)
	}
}

func TestMapHistoryAndBindingsCoalesceConcurrentColdReads(t *testing.T) {
	owner := new(int)
	const callers = 24

	t.Run("Map", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			gate := make(chan struct{})
			var reads atomic.Int64
			loader := func(_ context.Context, ids []string) (map[string]*cacheTestPlan, error) {
				reads.Add(1)
				<-gate
				out := make(map[string]*cacheTestPlan, len(ids))
				for _, id := range ids {
					out[id] = &cacheTestPlan{ID: id, Value: "v1"}
				}
				return out, nil
			}
			var wg sync.WaitGroup
			errs := make(chan error, callers)
			for range callers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					got, err := Map(t.Context(), owner, []string{"p1", "p2"}, loader)
					if err != nil {
						errs <- err
						return
					}
					if got["p1"] == nil || got["p2"] == nil || got["p1"].Value != "v1" {
						errs <- fmt.Errorf("unexpected map result: %+v", got)
					}
				}()
			}
			synctest.Wait()
			close(gate)
			wg.Wait()
			close(errs)
			for err := range errs {
				t.Fatal(err)
			}
			if reads.Load() != 1 {
				t.Fatalf("Map concurrent cold loads = %d, want 1", reads.Load())
			}
		})
	})

	t.Run("History", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			gate := make(chan struct{})
			var reads atomic.Int64
			loader := func(context.Context, time.Time) ([]*cacheTestPlan, error) {
				reads.Add(1)
				<-gate
				return []*cacheTestPlan{{ID: "h1", Created: base}}, nil
			}
			var wg sync.WaitGroup
			errs := make(chan error, callers)
			for range callers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					got, err := History(t.Context(), owner, base, 5000, loader,
						func(p *cacheTestPlan) time.Time { return p.Created },
						func(p *cacheTestPlan) string { return p.ID })
					if err != nil || len(got) != 1 || got[0].ID != "h1" {
						errs <- fmt.Errorf("unexpected history result: %v, %v", got, err)
					}
				}()
			}
			synctest.Wait()
			close(gate)
			wg.Wait()
			close(errs)
			for err := range errs {
				t.Fatal(err)
			}
			if reads.Load() != 1 {
				t.Fatalf("History concurrent cold loads = %d, want 1", reads.Load())
			}
		})
	})

	t.Run("Bindings", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			gate := make(chan struct{})
			var reads atomic.Int64
			loader := func(_ context.Context, ids []string) (map[string][]*cacheTestPlan, error) {
				reads.Add(1)
				<-gate
				out := make(map[string][]*cacheTestPlan, len(ids))
				for _, id := range ids {
					out[id] = []*cacheTestPlan{{ID: "plan_" + id}}
				}
				return out, nil
			}
			var wg sync.WaitGroup
			errs := make(chan error, callers)
			for range callers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					got, err := Bindings(t.Context(), owner, []string{"t1", "t2"}, loader)
					if err != nil || len(got["t1"]) != 1 || got["t1"][0].ID != "plan_t1" {
						errs <- fmt.Errorf("unexpected bindings: %v, %v", got, err)
					}
				}()
			}
			synctest.Wait()
			close(gate)
			wg.Wait()
			close(errs)
			for err := range errs {
				t.Fatal(err)
			}
			if reads.Load() != 1 {
				t.Fatalf("Bindings concurrent cold loads = %d, want 1", reads.Load())
			}
		})
	})
}

func TestMapWaiterCancelDoesNotAbortPeer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		owner := new(int)
		gate := make(chan struct{})
		loader := func(ctx context.Context, ids []string) (map[string]*cacheTestPlan, error) {
			<-gate
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return map[string]*cacheTestPlan{"x": {ID: "x", Value: "ok"}}, nil
		}
		c1, cancel1 := context.WithCancel(t.Context())
		defer cancel1()
		done1 := make(chan error, 1)
		go func() {
			_, err := Map(c1, owner, []string{"x"}, loader)
			done1 <- err
		}()
		synctest.Wait()
		done2 := make(chan error, 1)
		go func() {
			got, err := Map(t.Context(), owner, []string{"x"}, loader)
			if err == nil && (got["x"] == nil || got["x"].Value != "ok") {
				err = fmt.Errorf("got %+v", got)
			}
			done2 <- err
		}()
		synctest.Wait()
		cancel1()
		close(gate)
		if err := <-done2; err != nil {
			t.Fatalf("peer failed after first caller cancelled: %v", err)
		}
		<-done1
	})
}

func TestResolveAssignmentsBatchesDirectHotAndCold(t *testing.T) {
	type item struct {
		id, planID string
		cold       bool
	}
	type plan struct {
		id      string
		started bool
		todos   []string
	}
	items := []item{
		{id: "t_direct", planID: "p_direct"},
		{id: "t_hot", planID: ""},
		{id: "t_cold", planID: "", cold: true},
		{id: "t_ambiguous", planID: "", cold: true},
	}
	var directCalls, histCalls, bindCalls int
	matched := map[string]string{}
	err := ResolveAssignments(t.Context(), items,
		func(it item) string { return it.planID },
		func(it item) string { return it.id },
		func(it item) bool { return it.cold },
		func(it item, p *plan) int {
			for i, tid := range p.todos {
				if tid == it.id {
					return i
				}
			}
			return -1
		},
		func(_ context.Context, ids []string) (map[string]*plan, error) {
			directCalls++
			return map[string]*plan{"p_direct": {id: "p_direct", started: true, todos: []string{"t_direct"}}}, nil
		},
		func(context.Context) ([]*plan, error) {
			histCalls++
			return []*plan{{id: "p_hot", started: true, todos: []string{"t_hot"}}}, nil
		},
		5000,
		func(_ context.Context, ids []string) (map[string][]*plan, error) {
			bindCalls++
			return map[string][]*plan{
				"t_cold":      {{id: "p_cold", started: true, todos: []string{"t_cold"}}},
				"t_ambiguous": {{id: "p_a1", started: true, todos: []string{"t_ambiguous"}}, {id: "p_a2", started: true, todos: []string{"t_ambiguous"}}},
			}, nil
		},
		func(p *plan) bool { return p.started },
		func(p *plan, fn func(int, string)) {
			for i, tid := range p.todos {
				fn(i, tid)
			}
		},
		func(i int, p *plan, _ int) { matched[items[i].id] = p.id },
	)
	if err != nil {
		t.Fatal(err)
	}
	if directCalls != 1 || histCalls != 1 || bindCalls != 1 {
		t.Fatalf("calls = (direct:%d hist:%d bind:%d), want (1,1,1)", directCalls, histCalls, bindCalls)
	}
	if matched["t_direct"] != "p_direct" || matched["t_hot"] != "p_hot" || matched["t_cold"] != "p_cold" || matched["t_ambiguous"] != "" {
		t.Fatalf("matched = %+v", matched)
	}
}
