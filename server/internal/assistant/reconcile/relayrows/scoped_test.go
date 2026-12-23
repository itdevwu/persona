package relayrows

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestCommitScopedUnlockedSuperviseHeadChangedVsUnchanged(t *testing.T) {
	st := newFakeStore()
	initial := benchHeadDoc{
		SupervisePending: map[string]testMsg{
			"sig-1": {OnceID: "sig-1", Text: "ack me"},
			"sig-2": {OnceID: "sig-2", Text: "keep me"},
		},
		Queue: map[string][]testMsg{
			"conv-a": {{OnceID: "a0", Text: "existing"}},
			"conv-b": {{OnceID: "b0", Text: "untouched"}},
		},
	}
	book, live := openBenchBook(t, st, initial)
	persisted := CloneState(live)

	var singleWrites, multiWrites atomic.Int64
	var lastMultiKeys []string
	var keyMu sync.Mutex
	st.onCompare = func(key string, expected int64, value any) (bool, int64, bool, error) {
		singleWrites.Add(1)
		return false, 0, false, nil
	}

	// Wrap store to also observe multi-key CompareSettingsRevisions.
	obs := &observingStore{
		fakeStore: st,
		onMulti: func(expected map[string]int64, values map[string]any) {
			multiWrites.Add(1)
			keyMu.Lock()
			lastMultiKeys = slices.Sorted(maps.Keys(values))
			keyMu.Unlock()
		},
	}
	book.mu.Lock()
	book.store = obs
	book.mu.Unlock()

	var mu sync.Mutex
	loaded := true

	// Case 1: includeHead=true, but apply does NOT mutate SupervisePending -> single-row write only.
	mu.Lock()
	committed, err := CommitScopedUnlocked(context.Background(), book, &mu, &live, &persisted, &loaded, "conv-a", true, true,
		func(cand *benchHeadDoc) bool {
			cand.Queue["conv-a"] = append(cand.Queue["conv-a"], testMsg{OnceID: "sup-1", Text: "no head change"})
			return true
		}, mergeBenchDocDelta, nil, nil)
	mu.Unlock()
	if err != nil || !committed {
		t.Fatalf("unchanged head commit: committed=%v err=%v", committed, err)
	}
	if singleWrites.Load() != 1 || multiWrites.Load() != 0 {
		t.Fatalf("expected 1 single-row write and 0 multi-row writes, got single=%d multi=%d", singleWrites.Load(), multiWrites.Load())
	}

	// Case 2: includeHead=true and apply acks sig-1 -> atomic 2-row write (head + conv-a only, never conv-b).
	mu.Lock()
	committed, err = CommitScopedUnlocked(context.Background(), book, &mu, &live, &persisted, &loaded, "conv-a", true, true,
		func(cand *benchHeadDoc) bool {
			cand.Queue["conv-a"] = append(cand.Queue["conv-a"], testMsg{OnceID: "sup-2", Text: "acks sig-1"})
			delete(cand.SupervisePending, "sig-1")
			return true
		}, mergeBenchDocDelta, nil, nil)
	mu.Unlock()
	if err != nil || !committed {
		t.Fatalf("changed head commit: committed=%v err=%v", committed, err)
	}
	if multiWrites.Load() != 1 {
		t.Fatalf("expected 1 atomic multi-row write, got %d", multiWrites.Load())
	}
	keyMu.Lock()
	gotKeys := slices.Clone(lastMultiKeys)
	keyMu.Unlock()
	wantKeys := []string{"assistant.relay", "assistant.relay.conv:conv-a"}
	if !slices.Equal(gotKeys, wantKeys) {
		t.Fatalf("atomic multi-row write keys = %v, want %v", gotKeys, wantKeys)
	}
	if _, still := live.SupervisePending["sig-1"]; still {
		t.Fatalf("sig-1 still in live.SupervisePending: %+v", live.SupervisePending)
	}
	if _, kept := live.SupervisePending["sig-2"]; !kept {
		t.Fatalf("sig-2 missing from live.SupervisePending: %+v", live.SupervisePending)
	}
	if len(live.Queue["conv-b"]) != 1 || live.Queue["conv-b"][0].OnceID != "b0" {
		t.Fatalf("unrelated conv-b corrupted: %+v", live.Queue["conv-b"])
	}
}

func TestCommitScopedUnlockedConcurrentHeadAndConversations(t *testing.T) {
	st := newFakeStore()
	initial := benchHeadDoc{
		SupervisePending: map[string]testMsg{},
		Queue:            map[string][]testMsg{},
	}
	const workers = 12
	for i := range workers {
		id := fmt.Sprintf("conv-%02d", i)
		initial.Queue[id] = []testMsg{{OnceID: "base-" + id, Text: "base"}}
		initial.SupervisePending["sig-"+id] = testMsg{OnceID: "sig-" + id, Text: "pending"}
	}
	book, live := openBenchBook(t, st, initial)
	persisted := CloneState(live)

	var mu sync.Mutex
	loaded := true
	var wg sync.WaitGroup
	errs := make(chan error, workers*2)
	for i := range workers {
		id := fmt.Sprintf("conv-%02d", i)
		wg.Add(2)
		go func() {
			defer wg.Done()
			mu.Lock()
			defer mu.Unlock()
			_, err := CommitScopedUnlocked(context.Background(), book, &mu, &live, &persisted, &loaded, id, true, true,
				func(cand *benchHeadDoc) bool {
					cand.Queue[id] = append(cand.Queue[id], testMsg{OnceID: "sup-" + id, Text: "supervise"})
					delete(cand.SupervisePending, "sig-"+id)
					return true
				}, mergeBenchDocDelta, nil, nil)
			if err != nil {
				errs <- fmt.Errorf("supervise %s: %w", id, err)
			}
		}()
		go func() {
			defer wg.Done()
			mu.Lock()
			defer mu.Unlock()
			err := AdmitUnlocked(context.Background(), book, &mu, &live, &persisted, &loaded, id, true,
				cloneBenchDocJSON,
				func(cand *benchHeadDoc) {
					cand.Queue[id] = append(cand.Queue[id], testMsg{OnceID: "send-" + id, Text: "send"})
				}, mergeBenchDocDelta, nil, nil)
			if err != nil {
				errs <- fmt.Errorf("send %s: %w", id, err)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	if len(live.SupervisePending) != 0 {
		t.Fatalf("expected all SupervisePending acked, left: %+v", live.SupervisePending)
	}
	for i := range workers {
		id := fmt.Sprintf("conv-%02d", i)
		if len(live.Queue[id]) != 3 {
			t.Fatalf("%s queue len = %d, want 3: %+v", id, len(live.Queue[id]), live.Queue[id])
		}
	}
	// Reload into a fresh Book and verify durable state matches live state.
	reloadedBook := &Book{}
	var reloaded benchHeadDoc
	if _, err := reloadedBook.Load(context.Background(), st, "assistant.relay", &reloaded); err != nil {
		t.Fatalf("reload Load: %v", err)
	}
	if len(reloaded.SupervisePending) != 0 {
		t.Fatalf("reloaded SupervisePending = %+v, want empty", reloaded.SupervisePending)
	}
	for i := range workers {
		id := fmt.Sprintf("conv-%02d", i)
		if len(reloaded.Queue[id]) != 3 {
			t.Fatalf("reloaded %s queue len = %d, want 3: %+v", id, len(reloaded.Queue[id]), reloaded.Queue[id])
		}
	}
}

func TestRetireOrFallbackRowsOnAndOffConflictAndRecovery(t *testing.T) {
	t.Run("row writes on: single-row retirement preserves concurrent admit and skips noop", func(t *testing.T) {
		st := newFakeStore()
		initial := benchHeadDoc{
			Queue: map[string][]testMsg{
				"conv-a": {{OnceID: "m0", Text: "head"}, {OnceID: "m1", Text: "second"}},
				"conv-b": {{OnceID: "b0", Text: "untouched"}},
			},
		}
		book, live := openBenchBook(t, st, initial)
		persisted := CloneState(live)

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		st.onCompare = func(key string, expected int64, value any) (bool, int64, bool, error) {
			if key == "assistant.relay.conv:conv-a" {
				once.Do(func() {
					close(entered)
					<-release
				})
			}
			return false, 0, false, nil
		}

		var mu sync.Mutex
		loaded := true
		done := make(chan error, 1)
		var taken bool
		go func() {
			mu.Lock()
			defer mu.Unlock()
			var err error
			taken, err = RetireOrFallback(context.Background(), book, &mu, &live, &persisted, &loaded, "conv-a", false,
				func(cand *benchHeadDoc) bool {
					q := cand.Queue["conv-a"]
					if len(q) == 0 || q[0].OnceID != "m0" {
						return false
					}
					cand.Queue["conv-a"] = slices.Clone(q[1:])
					return true
				}, mergeBenchDocDelta, nil, nil, nil, nil)
			done <- err
		}()

		<-entered
		// External writer appends m2 concurrently to conv-a in DB, forcing a CAS conflict & reread.
		st.putDirect("assistant.relay.conv:conv-a", map[string]any{
			"queue": []testMsg{{OnceID: "m0", Text: "head"}, {OnceID: "m1", Text: "second"}, {OnceID: "m2", Text: "concurrent"}},
		})
		close(release)
		if err := <-done; err != nil {
			t.Fatalf("RetireOrFallback: %v", err)
		}
		if !taken {
			t.Fatal("expected retirement taken=true")
		}
		if len(live.Queue["conv-a"]) != 2 || live.Queue["conv-a"][0].OnceID != "m1" || live.Queue["conv-a"][1].OnceID != "m2" {
			t.Fatalf("conv-a after conflict retirement = %+v, want [m1 m2]", live.Queue["conv-a"])
		}

		// Retrying retirement for already-removed m0 must be a clean no-op with zero store writes.
		var noopWrites atomic.Int64
		st.onCompare = func(key string, expected int64, value any) (bool, int64, bool, error) {
			noopWrites.Add(1)
			return false, 0, false, nil
		}
		mu.Lock()
		takenAgain, err := RetireOrFallback(context.Background(), book, &mu, &live, &persisted, &loaded, "conv-a", false,
			func(cand *benchHeadDoc) bool {
				q := cand.Queue["conv-a"]
				return len(q) > 0 && q[0].OnceID == "m0"
			}, mergeBenchDocDelta, nil, nil, nil, nil)
		mu.Unlock()
		if err != nil || takenAgain || noopWrites.Load() != 0 {
			t.Fatalf("noop retire: taken=%v err=%v writes=%d", takenAgain, err, noopWrites.Load())
		}
	})

	t.Run("row writes on: retirement error leaves live intact and marks loaded false", func(t *testing.T) {
		st := newFakeStore()
		book, live := openBenchBook(t, st, benchHeadDoc{
			Queue: map[string][]testMsg{"conv-a": {{OnceID: "m0", Text: "head"}}},
		})
		persisted := CloneState(live)
		st.onCompare = func(key string, expected int64, value any) (bool, int64, bool, error) {
			return true, 0, false, io.ErrUnexpectedEOF
		}
		var mu sync.Mutex
		loaded := true
		mu.Lock()
		taken, err := RetireOrFallback(context.Background(), book, &mu, &live, &persisted, &loaded, "conv-a", false,
			func(cand *benchHeadDoc) bool {
				delete(cand.Queue, "conv-a")
				return true
			}, mergeBenchDocDelta, nil, nil, nil, nil)
		mu.Unlock()
		if !errors.Is(err, io.ErrUnexpectedEOF) || taken {
			t.Fatalf("expected EOF error and taken=false, got taken=%v err=%v", taken, err)
		}
		if loaded {
			t.Fatal("expected loaded=false after retirement write error")
		}
		if len(live.Queue["conv-a"]) != 1 || live.Queue["conv-a"][0].OnceID != "m0" {
			t.Fatalf("live was mutated despite failed commit: %+v", live.Queue["conv-a"])
		}
	})

	t.Run("row writes off: whole-doc fallback restores scoped state on save failure", func(t *testing.T) {
		t.Setenv("PERSONA_RELAY_ROW_WRITES", "")
		book := &Book{} // not engaged / not ready
		live := benchHeadDoc{
			SupervisePending: map[string]testMsg{"sig-1": {OnceID: "sig-1", Text: "keep"}},
			Queue: map[string][]testMsg{
				"conv-a": {{OnceID: "m0", Text: "head"}},
				"conv-b": {{OnceID: "b0", Text: "other"}},
			},
		}
		persisted := CloneState(live)
		var mu sync.Mutex
		loaded := true
		beforeCalled := false
		mu.Lock()
		taken, err := RetireOrFallback(context.Background(), book, &mu, &live, &persisted, &loaded, "conv-a", true,
			func(cand *benchHeadDoc) bool {
				delete(cand.Queue, "conv-a")
				delete(cand.SupervisePending, "sig-1")
				return true
			}, mergeBenchDocDelta,
			func() { beforeCalled = true },
			func() error { return db.ErrWriterLeaseLost },
			nil, nil)
		mu.Unlock()
		if !errors.Is(err, db.ErrWriterLeaseLost) || taken || !beforeCalled {
			t.Fatalf("expected writer lease error, got taken=%v beforeCalled=%v err=%v", taken, beforeCalled, err)
		}
		if loaded {
			t.Fatal("expected loaded=false after failed whole-doc retirement")
		}
		if len(live.Queue["conv-a"]) != 1 || live.Queue["conv-a"][0].OnceID != "m0" {
			t.Fatalf("conv-a not restored after whole-doc failure: %+v", live.Queue["conv-a"])
		}
		if _, ok := live.SupervisePending["sig-1"]; !ok {
			t.Fatalf("SupervisePending not restored after whole-doc failure: %+v", live.SupervisePending)
		}
	})
}

func TestCommitScopedUnlockedHeadPostInvalidateKeepInFlight(t *testing.T) {
	st := newFakeStore()
	initial := benchHeadDoc{
		SupervisePending: map[string]testMsg{
			"sig-1": {OnceID: "sig-1", Text: "ack by t1"},
			"sig-2": {OnceID: "sig-2", Text: "keep"},
		},
		Queue: map[string][]testMsg{
			"conv-a": {{OnceID: "m0", Text: "base"}},
			"conv-b": {{OnceID: "b0", Text: "other"}},
		},
	}
	book, live := openBenchBook(t, st, initial)
	persisted := CloneState(live)

	committed := make(chan struct{})
	releaseCommit := make(chan struct{})
	followUpPaused := make(chan struct{})
	releaseFollowUp := make(chan struct{})
	var callCount atomic.Int64
	obs := &observingStore{
		fakeStore: st,
		onMultiHook: func(expected map[string]int64, values map[string]any) (bool, map[string]int64, bool, error) {
			c := callCount.Add(1)
			switch c {
			case 1:
				revs, saved, err := st.CompareSettingsRevisions(context.Background(), expected, values)
				close(committed)
				<-releaseCommit
				return true, revs, saved, err
			case 2:
				close(followUpPaused)
				<-releaseFollowUp
				return false, nil, false, nil
			}
			return false, nil, false, nil
		},
	}
	book.mu.Lock()
	book.store = obs
	book.mu.Unlock()

	var mu sync.Mutex
	loaded := true
	done := make(chan error, 1)
	go func() {
		mu.Lock()
		defer mu.Unlock()
		_, err := CommitScopedUnlocked(context.Background(), book, &mu, &live, &persisted, &loaded, "conv-a", true, true,
			func(cand *benchHeadDoc) bool {
				cand.Queue["conv-a"] = append(cand.Queue["conv-a"], testMsg{OnceID: "sup-1", Text: "digest"})
				delete(cand.SupervisePending, "sig-1")
				return true
			}, mergeBenchDocDelta, nil, nil)
		done <- err
	}()

	<-committed
	// Out-of-band update adds sig-3 to head and ans to conv-a, then calls Invalidate.
	mu.Lock()
	ansQueue := []testMsg{{OnceID: "m0", Text: "base"}, {OnceID: "ans", Text: "answer"}}
	st.putDirect("assistant.relay.conv:conv-a", map[string]any{"queue": ansQueue})
	st.putDirect("assistant.relay", map[string]any{
		"supervise_pending": map[string]testMsg{
			"sig-1": {OnceID: "sig-1", Text: "ack by t1"},
			"sig-2": {OnceID: "sig-2", Text: "keep"},
			"sig-3": {OnceID: "sig-3", Text: "external"},
		},
	})
	live.Queue["conv-a"] = slices.Clone(ansQueue)
	live.SupervisePending["sig-3"] = testMsg{OnceID: "sig-3", Text: "external"}
	persisted = CloneState(live)
	book.Invalidate()
	mu.Unlock()
	close(releaseCommit)

	<-followUpPaused
	// Concurrent whole-state reread + KeepInFlight must preserve BOTH conv-a (sup-1) and head (sig-1 deleted, sig-3 kept).
	mu.Lock()
	base := CloneState(persisted)
	live.Queue["conv-b"] = append(live.Queue["conv-b"], testMsg{OnceID: "b1", Text: "concurrent"})
	target := CloneState(live)
	var fresh benchHeadDoc
	rereadVer, _, err := book.SettingWithRevision(context.Background(), "assistant.relay", &fresh)
	if err != nil {
		mu.Unlock()
		t.Fatalf("SettingWithRevision: %v", err)
	}
	fresh = KeepInFlight(book, fresh, live, mergeBenchDocDelta)
	merged := mergeBenchDocDelta(base, target, fresh)
	if _, saved, err := book.CompareSettingRevision(context.Background(), "assistant.relay", rereadVer, merged); err != nil || !saved {
		mu.Unlock()
		t.Fatalf("whole-state save: saved=%v err=%v", saved, err)
	}
	persisted = CloneState(merged)
	book.SyncInFlight(&persisted)
	live = CloneState(merged)
	mu.Unlock()

	close(releaseFollowUp)
	if err := <-done; err != nil {
		t.Fatalf("CommitScopedUnlocked: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if book.flyingHead != nil || len(book.flying) != 0 {
		t.Fatalf("expected flying and flyingHead cleared, got flying=%d flyingHead=%v", len(book.flying), book.flyingHead)
	}
	if _, still := live.SupervisePending["sig-1"]; still {
		t.Fatalf("sig-1 revived after post-Invalidate merge: %+v", live.SupervisePending)
	}
	if _, ok := live.SupervisePending["sig-3"]; !ok {
		t.Fatalf("sig-3 lost after post-Invalidate merge: %+v", live.SupervisePending)
	}
	if !slices.ContainsFunc(live.Queue["conv-a"], func(m testMsg) bool { return m.OnceID == "sup-1" }) {
		t.Fatalf("sup-1 lost from conv-a: %+v", live.Queue["conv-a"])
	}
	if !slices.ContainsFunc(live.Queue["conv-a"], func(m testMsg) bool { return m.OnceID == "ans" }) {
		t.Fatalf("ans lost from conv-a: %+v", live.Queue["conv-a"])
	}
}

func TestSyncSenderFanoutIsolatedAndExact(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	persisted := map[string]map[string]time.Time{
		"s1": {"t1": t0},
		"s2": {"t2": t0},
	}
	dst := map[string]map[string]time.Time{
		"s1": {"t1": t0},
		"s2": {"t2": t0},
	}
	SyncSenderFanout(&dst, persisted, "s1", map[string]time.Time{"t1": t0, "t3": t1})
	if !dst["s1"]["t3"].Equal(t1) || !dst["s1"]["t1"].Equal(t0) {
		t.Fatalf("s1 fanout = %+v, want t1+t3", dst["s1"])
	}
	if !dst["s2"]["t2"].Equal(t0) || len(dst["s2"]) != 1 {
		t.Fatalf("unrelated sender s2 mutated: %+v", dst["s2"])
	}
	// Clearing window when t3 is not yet in persisted deletes t1 while preserving concurrent t3.
	SyncSenderFanout(&dst, persisted, "s1", nil)
	if _, hasT1 := dst["s1"]["t1"]; hasT1 {
		t.Fatalf("expected t1 deleted, got %+v", dst["s1"])
	}
	if !dst["s1"]["t3"].Equal(t1) {
		t.Fatalf("expected concurrent t3 preserved, got %+v", dst["s1"])
	}
	// Once persisted includes t3, clearing window removes s1 completely without touching s2.
	persisted["s1"] = map[string]time.Time{"t1": t0, "t3": t1}
	SyncSenderFanout(&dst, persisted, "s1", nil)
	if _, ok := dst["s1"]; ok {
		t.Fatalf("expected s1 deleted once persisted matched, got %+v", dst["s1"])
	}
	if _, ok := dst["s2"]; !ok {
		t.Fatalf("unrelated sender s2 deleted")
	}
}

func TestCommitScopedUnlockedRollbackAndWriterLeaseLeaveLiveUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "writer_lease_lost", err: db.ErrWriterLeaseLost},
		{name: "settings_rollback", err: &db.SettingsRollbackError{Err: errors.New("rolled back")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newFakeStore()
			book, live := openBenchBook(t, st, benchHeadDoc{
				SupervisePending: map[string]testMsg{"sig-1": {OnceID: "sig-1", Text: "p"}},
				Queue:            map[string][]testMsg{"conv-a": {{OnceID: "m0", Text: "base"}}},
			})
			persisted := CloneState(live)
			obs := &observingStore{
				fakeStore: st,
				onMultiHook: func(expected map[string]int64, values map[string]any) (bool, map[string]int64, bool, error) {
					return true, nil, false, tc.err
				},
			}
			book.mu.Lock()
			book.store = obs
			book.mu.Unlock()

			var mu sync.Mutex
			loaded := true
			mu.Lock()
			committed, err := CommitScopedUnlocked(context.Background(), book, &mu, &live, &persisted, &loaded, "conv-a", true, true,
				func(cand *benchHeadDoc) bool {
					cand.Queue["conv-a"] = append(cand.Queue["conv-a"], testMsg{OnceID: "m1", Text: "new"})
					delete(cand.SupervisePending, "sig-1")
					return true
				}, mergeBenchDocDelta, nil, nil)
			mu.Unlock()
			if !errors.Is(err, tc.err) || committed {
				t.Fatalf("expected %v, got committed=%v err=%v", tc.err, committed, err)
			}
			if !loaded {
				t.Fatalf("definite error %v must not clear loaded", tc.err)
			}
			if len(live.Queue["conv-a"]) != 1 || len(live.SupervisePending) != 1 {
				t.Fatalf("definite error mutated live: queue=%+v pending=%+v", live.Queue["conv-a"], live.SupervisePending)
			}
		})
	}
}

func TestStatesEqualMatchesCanonicalJSON(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	a := benchHeadDoc{
		Queue: map[string][]testMsg{"c1": {{OnceID: "1", Text: "hi"}}},
		Spoke: map[string]time.Time{"c1": t0},
	}
	b := CloneState(a)
	if !StatesEqual(&a, &b) {
		t.Fatal("cloned states must be equal")
	}
	// Empty non-nil map equals nil map under omitempty.
	b.Hops = map[string]testHop{}
	if !StatesEqual(&a, &b) {
		t.Fatal("empty non-nil map should equal nil map")
	}
	// Different map length rejects immediately.
	b.Hops["c1"] = testHop{Hop: 1}
	if StatesEqual(&a, &b) {
		t.Fatal("different map lengths must not be equal")
	}
	// Different value at same length rejects.
	a.Hops = map[string]testHop{"c1": {Hop: 2}}
	if StatesEqual(&a, &b) {
		t.Fatal("different map values must not be equal")
	}
}

type observingStore struct {
	*fakeStore
	onMulti     func(expected map[string]int64, values map[string]any)
	onMultiHook func(expected map[string]int64, values map[string]any) (handled bool, revs map[string]int64, saved bool, err error)
}

func (o *observingStore) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	if o.onMulti != nil {
		o.onMulti(expected, values)
	}
	if o.onMultiHook != nil {
		if handled, revs, saved, err := o.onMultiHook(expected, values); handled {
			return revs, saved, err
		}
	}
	return o.fakeStore.CompareSettingsRevisions(ctx, expected, values)
}

var _ = json.RawMessage(nil)

type testNote struct {
	Why     string    `json:"why"`
	To      string    `json:"to"`
	From    string    `json:"from"`
	At      time.Time `json:"at"`
	Excerpt string    `json:"excerpt,omitempty"`
}

type excludedHeadDoc struct {
	Queue            map[string][]testMsg `json:"queue,omitempty"`
	SupervisePending map[string]testMsg   `json:"supervise_pending,omitempty"`
	Later            map[string][]testMsg `json:"later,omitempty"`
	LaterSends       map[string]testMsg   `json:"later_sends,omitempty"`
	KeptNotes        []testNote           `json:"kept_notes,omitempty"`
}

func mergeExcludedHeadDoc(base, target, fresh excludedHeadDoc) excludedHeadDoc {
	mergedQ := mergeTestDocDelta(
		testDoc{Queue: base.Queue},
		testDoc{Queue: target.Queue},
		testDoc{Queue: fresh.Queue},
	)
	mergedLater := mergeTestDocDelta(
		testDoc{Queue: base.Later},
		testDoc{Queue: target.Later},
		testDoc{Queue: fresh.Later},
	)
	out := excludedHeadDoc{
		Queue:            mergedQ.Queue,
		SupervisePending: CloneState(fresh.SupervisePending),
		Later:            mergedLater.Queue,
		LaterSends:       CloneState(fresh.LaterSends),
		KeptNotes:        MergeSliceDelta(base.KeptNotes, target.KeptNotes, fresh.KeptNotes),
	}
	mergeMap(&out.SupervisePending, base.SupervisePending, target.SupervisePending)
	mergeMap(&out.LaterSends, base.LaterSends, target.LaterSends)
	return out
}

func TestMergeSliceDelta(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	n1 := testNote{Why: "expired", To: "c1", From: "s1", At: t0, Excerpt: "first"}
	n2 := testNote{Why: "expired", To: "c2", From: "s2", At: t0.Add(time.Minute), Excerpt: "second"}
	n3 := testNote{Why: "overflow", To: "c3", From: "s3", At: t0.Add(2 * time.Minute), Excerpt: "third"}

	// Unchanged local preserves fresh verbatim.
	got := MergeSliceDelta([]testNote{n1}, []testNote{n1}, []testNote{n1, n2})
	if len(got) != 2 || got[0].Excerpt != "first" || got[1].Excerpt != "second" {
		t.Fatalf("unchanged local should keep fresh: %+v", got)
	}
	// Empty base/target fast path preserves fresh.
	got = MergeSliceDelta(nil, nil, []testNote{n1})
	if len(got) != 1 || got[0].Excerpt != "first" {
		t.Fatalf("nil base/target should keep fresh: %+v", got)
	}
	// Local sweep removes swept base note while keeping concurrently added remote note.
	got = MergeSliceDelta([]testNote{n1}, nil, []testNote{n1, n2})
	if len(got) != 1 || got[0].Excerpt != "second" {
		t.Fatalf("local sweep should preserve concurrent remote add: %+v", got)
	}
	// Concurrent distinct appends keep both.
	got = MergeSliceDelta([]testNote{n1}, []testNote{n1, n2}, []testNote{n1, n3})
	if len(got) != 3 || got[0].Excerpt != "first" || got[1].Excerpt != "third" || got[2].Excerpt != "second" {
		t.Fatalf("concurrent distinct appends mismatch: %+v", got)
	}
	// Identical concurrent append does not duplicate.
	got = MergeSliceDelta([]testNote{n1}, []testNote{n1, n2}, []testNote{n1, n2})
	if len(got) != 2 || got[0].Excerpt != "first" || got[1].Excerpt != "second" {
		t.Fatalf("identical concurrent append duplicated: %+v", got)
	}
	// Remote sweep plus local append keeps only the new local note.
	got = MergeSliceDelta([]testNote{n1}, []testNote{n1, n2}, nil)
	if len(got) != 1 || got[0].Excerpt != "second" {
		t.Fatalf("remote sweep + local append mismatch: %+v", got)
	}
	// Overlapping single deletion of a duplicate element on both sides preserves the remaining copy.
	got = MergeSliceDelta([]testNote{n1, n1}, []testNote{n1}, []testNote{n1})
	if len(got) != 1 || got[0].Excerpt != "first" {
		t.Fatalf("overlapping duplicate delete over-deleted: %+v", got)
	}
	// Concurrent capacity eviction of one duplicate old note with identical append preserves the remaining copy.
	got = MergeSliceDelta([]testNote{n1, n1, n2}, []testNote{n1, n2, n3}, []testNote{n1, n2, n3})
	if len(got) != 3 || got[0].Excerpt != "first" || got[1].Excerpt != "second" || got[2].Excerpt != "third" {
		t.Fatalf("concurrent capacity eviction over-deleted duplicate old note: %+v", got)
	}
}

func TestExcludedHeadFieldsNeverWrittenOrClobbered(t *testing.T) {
	t.Setenv("PERSONA_RELAY_ROW_WRITES", "1")
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	note1 := testNote{Why: "expired", To: "c1", From: "s1", At: t0, Excerpt: "keep-me"}
	noteRemote := testNote{Why: "overflow", To: "c2", From: "s2", At: t0.Add(time.Minute), Excerpt: "remote-note"}

	st := newFakeStore()
	seed := excludedHeadDoc{
		Queue: map[string][]testMsg{
			"conv-a": {{OnceID: "a0", Text: "base"}},
			"conv-b": {{OnceID: "b0", Text: "other"}},
		},
		SupervisePending: map[string]testMsg{
			"sig-1": {OnceID: "sig-1", Text: "ack-1"},
			"sig-2": {OnceID: "sig-2", Text: "ack-2"},
		},
		KeptNotes: []testNote{note1},
	}
	st.putDirect("assistant.relay", seed)

	var book Book
	var live excludedHeadDoc
	rev, engaged, err := book.Open(context.Background(), st, "assistant.relay", &live)
	if err != nil || !engaged {
		t.Fatalf("Open: engaged=%v err=%v", engaged, err)
	}
	// Complete initial split migration.
	if _, saved, err := book.CompareSettingRevision(context.Background(), "assistant.relay", rev, live); err != nil || !saved {
		t.Fatalf("migrate: saved=%v err=%v", saved, err)
	}
	// Hydrate live Later/LaterSends from external tables while persisted keeps them nil.
	persisted := CloneState(live)
	live.Later = map[string][]testMsg{"conv-q": {{OnceID: "l1", Text: "live-later"}}}
	live.LaterSends = map[string]testMsg{"carry-1": {OnceID: "c1", Text: "live-carry"}}
	book.SetExcludedHead(true, "later", "later_sends")

	var mu sync.Mutex
	loaded := true

	// 1. CAS success with headChanged=true: head JSON excludes later/later_sends, keeps kept_notes,
	// and live Later/LaterSends stay intact in memory.
	mu.Lock()
	committed, err := CommitScopedUnlocked(context.Background(), &book, &mu, &live, &persisted, &loaded, "conv-a", true, true,
		func(cand *excludedHeadDoc) bool {
			cand.Queue["conv-a"] = append(cand.Queue["conv-a"], testMsg{OnceID: "sup-1", Text: "acks sig-1"})
			delete(cand.SupervisePending, "sig-1")
			return true
		}, mergeExcludedHeadDoc, nil, nil)
	mu.Unlock()
	if err != nil || !committed {
		t.Fatalf("CAS success commit: committed=%v err=%v", committed, err)
	}
	assertHeadJSONExcludesLater(t, st, []string{"keep-me"})
	if len(live.Later["conv-q"]) != 1 || live.Later["conv-q"][0].Text != "live-later" {
		t.Fatalf("live.Later clobbered after CAS success: %+v", live.Later)
	}
	if live.LaterSends["carry-1"].Text != "live-carry" {
		t.Fatalf("live.LaterSends clobbered after CAS success: %+v", live.LaterSends)
	}
	if len(persisted.Later) != 0 || len(persisted.LaterSends) != 0 {
		t.Fatalf("persisted gained excluded fields: later=%+v sends=%+v", persisted.Later, persisted.LaterSends)
	}

	// 2. CAS conflict retry: concurrent remote head adds sig-3 and noteRemote.
	conflictOnce := atomic.Bool{}
	obs := &observingStore{
		fakeStore: st,
		onMultiHook: func(expected map[string]int64, values map[string]any) (bool, map[string]int64, bool, error) {
			if conflictOnce.CompareAndSwap(false, true) {
				var cur excludedHeadDoc
				st.mu.Lock()
				_ = json.Unmarshal(st.entries["assistant.relay"].raw, &cur)
				st.mu.Unlock()
				if cur.SupervisePending == nil {
					cur.SupervisePending = map[string]testMsg{}
				}
				cur.SupervisePending["sig-3"] = testMsg{OnceID: "sig-3", Text: "remote-sig"}
				cur.KeptNotes = append(cur.KeptNotes, noteRemote)
				st.putDirect("assistant.relay", cur)
				return true, nil, false, nil
			}
			return false, nil, false, nil
		},
	}
	book.mu.Lock()
	book.store = obs
	book.mu.Unlock()

	mu.Lock()
	committed, err = CommitScopedUnlocked(context.Background(), &book, &mu, &live, &persisted, &loaded, "conv-a", true, true,
		func(cand *excludedHeadDoc) bool {
			cand.Queue["conv-a"] = append(cand.Queue["conv-a"], testMsg{OnceID: "sup-2", Text: "acks sig-2"})
			delete(cand.SupervisePending, "sig-2")
			return true
		}, mergeExcludedHeadDoc, nil, nil)
	mu.Unlock()
	if err != nil || !committed {
		t.Fatalf("CAS conflict commit: committed=%v err=%v", committed, err)
	}
	assertHeadJSONExcludesLater(t, st, []string{"keep-me", "remote-note"})
	if _, ok := live.SupervisePending["sig-3"]; !ok {
		t.Fatalf("remote sig-3 lost during head conflict merge: %+v", live.SupervisePending)
	}
	if len(live.Later["conv-q"]) != 1 || live.LaterSends["carry-1"].Text != "live-carry" {
		t.Fatalf("live Later/LaterSends clobbered after CAS conflict: later=%+v sends=%+v", live.Later, live.LaterSends)
	}

	// 3. KeepInFlight with active flyingHead must not inject live.Later/LaterSends into fresh.
	book.flyingHead = &inFlight{count: 1, before: mustHeadJSON(t, &persisted, []string{"later", "later_sends"})}
	fresh := CloneState(persisted)
	kept := KeepInFlight(&book, fresh, live, mergeExcludedHeadDoc)
	book.flyingHead = nil
	if len(kept.Later) != 0 || len(kept.LaterSends) != 0 {
		t.Fatalf("KeepInFlight leaked excluded head fields into fresh: later=%+v sends=%+v", kept.Later, kept.LaterSends)
	}

	// 4. Conflict reread seeing legacy non-empty excluded key in DB head falls back to whole-doc CAS.
	legacyOnce := atomic.Bool{}
	obs.onMultiHook = func(expected map[string]int64, values map[string]any) (bool, map[string]int64, bool, error) {
		if legacyOnce.CompareAndSwap(false, true) {
			st.putDirect("assistant.relay", json.RawMessage(`{"supervise_pending":{"sig-3":{"once_id":"sig-3","text":"remote-sig"}},"later":{"conv-legacy":[{"once_id":"leg-1","text":"from-old-node"}]}}`))
			return true, nil, false, nil
		}
		return false, nil, false, nil
	}
	fallbackCalled := false
	mu.Lock()
	committed, err = CommitScopedUnlocked(context.Background(), &book, &mu, &live, &persisted, &loaded, "conv-a", true, true,
		func(cand *excludedHeadDoc) bool {
			delete(cand.SupervisePending, "sig-3")
			return true
		}, mergeExcludedHeadDoc, func(context.Context) (bool, error) {
			fallbackCalled = true
			return true, nil
		}, nil)
	mu.Unlock()
	if err != nil || !committed || !fallbackCalled {
		t.Fatalf("legacy excluded head conflict should fall back: committed=%v fallback=%v err=%v", committed, fallbackCalled, err)
	}
}

func mustHeadJSON(t *testing.T, state any, exclude []string) json.RawMessage {
	t.Helper()
	raw, err := headSectionExcluding(state, exclude)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func assertHeadJSONExcludesLater(t *testing.T, st *fakeStore, wantExcerpts []string) {
	t.Helper()
	st.mu.Lock()
	raw := slices.Clone(st.entries["assistant.relay"].raw)
	st.mu.Unlock()
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("unmarshal head JSON %s: %v", string(raw), err)
	}
	if _, hasLater := top["later"]; hasLater {
		t.Fatalf("head JSON must not contain later: %s", string(raw))
	}
	if _, hasLaterSends := top["later_sends"]; hasLaterSends {
		t.Fatalf("head JSON must not contain later_sends: %s", string(raw))
	}
	var doc excludedHeadDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal head doc: %v", err)
	}
	got := make([]string, 0, len(doc.KeptNotes))
	for _, n := range doc.KeptNotes {
		got = append(got, n.Excerpt)
	}
	if !slices.Equal(got, wantExcerpts) {
		t.Fatalf("head kept_notes excerpts = %v, want %v (raw=%s)", got, wantExcerpts, string(raw))
	}
}
