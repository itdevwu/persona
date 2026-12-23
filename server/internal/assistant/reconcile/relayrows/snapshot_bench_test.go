package relayrows

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"
)

type benchHeadDoc struct {
	SupervisePending map[string]testMsg              `json:"supervise_pending,omitempty"`
	Queue            map[string][]testMsg            `json:"queue,omitempty"`
	Hops             map[string]testHop              `json:"hops,omitempty"`
	Spawned          map[string]testSpawned          `json:"spawned,omitempty"`
	Spoke            map[string]time.Time            `json:"spoke,omitempty"`
	Fanout           map[string]map[string]time.Time `json:"fanout,omitempty"`
}

func seedBenchDoc(unrelated int) benchHeadDoc {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	doc := benchHeadDoc{
		SupervisePending: map[string]testMsg{"sig-keep": {OnceID: "sig-keep", Text: "pending signal"}},
		Queue:            make(map[string][]testMsg, unrelated+1),
		Hops:             make(map[string]testHop, unrelated+1),
		Spawned:          make(map[string]testSpawned, unrelated+1),
		Spoke:            make(map[string]time.Time, unrelated+1),
		Fanout:           make(map[string]map[string]time.Time, unrelated+1),
	}
	doc.Queue["target"] = []testMsg{{OnceID: "t-0", Text: "initial target payload"}}
	doc.Hops["target"] = testHop{Hop: 1}
	doc.Spoke["target"] = now
	for i := range unrelated {
		id := fmt.Sprintf("conv-%04d", i)
		doc.Queue[id] = []testMsg{
			{OnceID: fmt.Sprintf("u-%04d-0", i), Text: "unrelated conversation message body zero for realistic size"},
			{OnceID: fmt.Sprintf("u-%04d-1", i), Text: "unrelated conversation message body one for realistic size"},
		}
		doc.Hops[id] = testHop{Hop: 2}
		doc.Spawned[id] = testSpawned{By: "parent-conv"}
		doc.Spoke[id] = now.Add(time.Duration(i) * time.Second)
	}
	return doc
}

func cloneBenchDocJSON(in benchHeadDoc) benchHeadDoc {
	var out benchHeadDoc
	raw := canonicalMust(in)
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(err)
	}
	return out
}

func mergeBenchDocDelta(base, target, fresh benchHeadDoc) benchHeadDoc {
	tdBase := testDoc{Queue: base.Queue, Hops: base.Hops, Spawned: base.Spawned, Spoke: base.Spoke}
	tdTarget := testDoc{Queue: target.Queue, Hops: target.Hops, Spawned: target.Spawned, Spoke: target.Spoke}
	tdFresh := testDoc{Queue: fresh.Queue, Hops: fresh.Hops, Spawned: fresh.Spawned, Spoke: fresh.Spoke}
	merged := mergeTestDocDelta(tdBase, tdTarget, tdFresh)
	out := benchHeadDoc{
		SupervisePending: cloneTestMsgMap(fresh.SupervisePending),
		Queue:            merged.Queue,
		Hops:             merged.Hops,
		Spawned:          merged.Spawned,
		Spoke:            merged.Spoke,
		Fanout:           CloneState(fresh.Fanout),
	}
	mergeMap(&out.SupervisePending, base.SupervisePending, target.SupervisePending)
	return out
}

func cloneTestMsgMap(in map[string]testMsg) map[string]testMsg {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]testMsg, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func openBenchBook(tb testing.TB, st *fakeStore, initial benchHeadDoc) (*Book, benchHeadDoc) {
	tb.Helper()
	tb.Setenv("PERSONA_RELAY_ROW_WRITES", "1")
	st.putDirect("assistant.relay", initial)
	book := &Book{}
	var loaded benchHeadDoc
	rev, engaged, err := book.Open(context.Background(), st, "assistant.relay", &loaded)
	if err != nil || !engaged {
		tb.Fatalf("Open: engaged=%v err=%v", engaged, err)
	}
	if _, saved, err := book.CompareSettingRevision(context.Background(), "assistant.relay", rev, loaded); err != nil || !saved {
		tb.Fatalf("migrate CompareSettingRevision: saved=%v err=%v", saved, err)
	}
	if !book.Ready() {
		tb.Fatal("expected Book to be Ready after migration")
	}
	return book, loaded
}

func measurePerOp(tb testing.TB, iters int, fn func(i int)) (bytesPerOp, allocsPerOp float64) {
	tb.Helper()
	fn(-1) // warm up caches
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for i := range iters {
		fn(i)
	}
	runtime.ReadMemStats(&after)
	return float64(after.TotalAlloc-before.TotalAlloc) / float64(iters),
		float64(after.Mallocs-before.Mallocs) / float64(iters)
}

func measureAdmitUnlocked(tb testing.TB, unrelated, iters int) (bytesPerOp, allocsPerOp float64) {
	tb.Helper()
	st := newFakeStore()
	book, live := openBenchBook(tb, st, seedBenchDoc(unrelated))
	persisted := CloneState(live)
	var mu sync.Mutex
	loaded := true
	return measurePerOp(tb, iters, func(i int) {
		onceID := fmt.Sprintf("msg-%d", i)
		mu.Lock()
		err := AdmitUnlocked(context.Background(), book, &mu, &live, &persisted, &loaded, "target", true,
			cloneBenchDocJSON,
			func(cand *benchHeadDoc) {
				cand.Queue["target"] = []testMsg{{OnceID: onceID, Text: "payload"}}
			}, mergeBenchDocDelta, nil, nil)
		mu.Unlock()
		if err != nil {
			tb.Fatalf("AdmitUnlocked iter %d: %v", i, err)
		}
	})
}

func measureRetireUnlocked(tb testing.TB, unrelated, iters int) (bytesPerOp, allocsPerOp float64) {
	tb.Helper()
	st := newFakeStore()
	book, live := openBenchBook(tb, st, seedBenchDoc(unrelated))
	persisted := CloneState(live)
	var mu sync.Mutex
	loaded := true
	return measurePerOp(tb, iters, func(i int) {
		onceID := fmt.Sprintf("ret-%d", i)
		mu.Lock()
		live.Queue["target"] = []testMsg{{OnceID: onceID, Text: "payload"}, {OnceID: "next", Text: "tail"}}
		persisted.Queue["target"] = slices.Clone(live.Queue["target"])
		taken, err := RetireOrFallback(context.Background(), book, &mu, &live, &persisted, &loaded, "target", false,
			func(cand *benchHeadDoc) bool {
				q := cand.Queue["target"]
				if len(q) == 0 || q[0].OnceID != onceID {
					return false
				}
				cand.Queue["target"] = slices.Clone(q[1:])
				return true
			}, mergeBenchDocDelta, nil, nil, nil, nil)
		mu.Unlock()
		if err != nil || !taken {
			tb.Fatalf("RetireOrFallback iter %d: taken=%v err=%v", i, taken, err)
		}
	})
}

func measureSuperviseWithHeadUnlocked(tb testing.TB, unrelated, iters int) (bytesPerOp, allocsPerOp float64) {
	tb.Helper()
	st := newFakeStore()
	book, live := openBenchBook(tb, st, seedBenchDoc(unrelated))
	persisted := CloneState(live)
	var mu sync.Mutex
	loaded := true
	return measurePerOp(tb, iters, func(i int) {
		sigID := fmt.Sprintf("sig-%d", i)
		mu.Lock()
		if live.SupervisePending == nil {
			live.SupervisePending = map[string]testMsg{}
		}
		live.SupervisePending[sigID] = testMsg{OnceID: sigID, Text: "digest"}
		committed, err := CommitScopedUnlocked(context.Background(), book, &mu, &live, &persisted, &loaded, "target", true, true,
			func(cand *benchHeadDoc) bool {
				cand.Queue["target"] = []testMsg{{OnceID: sigID, Text: "digest"}}
				delete(cand.SupervisePending, sigID)
				return true
			}, mergeBenchDocDelta, nil, nil)
		mu.Unlock()
		if err != nil || !committed {
			tb.Fatalf("CommitScopedUnlocked iter %d: committed=%v err=%v", i, committed, err)
		}
	})
}

func BenchmarkAdmitUnlocked(b *testing.B) {
	for _, unrelated := range []int{1, 100, 1000} {
		b.Run(fmt.Sprintf("unrelated=%d", unrelated), func(b *testing.B) {
			st := newFakeStore()
			book, live := openBenchBook(b, st, seedBenchDoc(unrelated))
			persisted := CloneState(live)
			var mu sync.Mutex
			loaded := true
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				onceID := fmt.Sprintf("msg-%d", i)
				mu.Lock()
				err := AdmitUnlocked(context.Background(), book, &mu, &live, &persisted, &loaded, "target", true,
					cloneBenchDocJSON,
					func(cand *benchHeadDoc) {
						cand.Queue["target"] = []testMsg{{OnceID: onceID, Text: "payload"}}
					}, mergeBenchDocDelta, nil, nil)
				mu.Unlock()
				if err != nil {
					b.Fatalf("AdmitUnlocked: %v", err)
				}
			}
		})
	}
}

func BenchmarkSuperviseAdmitWithHeadUnlocked(b *testing.B) {
	for _, unrelated := range []int{1, 100, 1000} {
		b.Run(fmt.Sprintf("unrelated=%d", unrelated), func(b *testing.B) {
			st := newFakeStore()
			book, live := openBenchBook(b, st, seedBenchDoc(unrelated))
			persisted := CloneState(live)
			var mu sync.Mutex
			loaded := true
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				sigID := fmt.Sprintf("sig-%d", i)
				mu.Lock()
				if live.SupervisePending == nil {
					live.SupervisePending = map[string]testMsg{}
				}
				live.SupervisePending[sigID] = testMsg{OnceID: sigID, Text: "digest"}
				committed, err := CommitScopedUnlocked(context.Background(), book, &mu, &live, &persisted, &loaded, "target", true, true,
					func(cand *benchHeadDoc) bool {
						cand.Queue["target"] = []testMsg{{OnceID: sigID, Text: "digest"}}
						delete(cand.SupervisePending, sigID)
						return true
					}, mergeBenchDocDelta, nil, nil)
				mu.Unlock()
				if err != nil || !committed {
					b.Fatalf("CommitScopedUnlocked: committed=%v err=%v", committed, err)
				}
			}
		})
	}
}

func BenchmarkRetireUnlocked(b *testing.B) {
	for _, unrelated := range []int{1, 100, 1000} {
		b.Run(fmt.Sprintf("unrelated=%d", unrelated), func(b *testing.B) {
			st := newFakeStore()
			book, live := openBenchBook(b, st, seedBenchDoc(unrelated))
			persisted := CloneState(live)
			var mu sync.Mutex
			loaded := true
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				onceID := fmt.Sprintf("ret-%d", i)
				mu.Lock()
				live.Queue["target"] = []testMsg{{OnceID: onceID, Text: "payload"}, {OnceID: "next", Text: "tail"}}
				persisted.Queue["target"] = slices.Clone(live.Queue["target"])
				taken, err := RetireOrFallback(context.Background(), book, &mu, &live, &persisted, &loaded, "target", false,
					func(cand *benchHeadDoc) bool {
						q := cand.Queue["target"]
						if len(q) == 0 || q[0].OnceID != onceID {
							return false
						}
						cand.Queue["target"] = slices.Clone(q[1:])
						return true
					}, mergeBenchDocDelta, nil, nil, nil, nil)
				mu.Unlock()
				if err != nil || !taken {
					b.Fatalf("RetireOrFallback: taken=%v err=%v", taken, err)
				}
			}
		})
	}
}

func BenchmarkCloneStateVsJSON(b *testing.B) {
	for _, unrelated := range []int{1, 100, 1000} {
		doc := seedBenchDoc(unrelated)
		b.Run(fmt.Sprintf("structural/unrelated=%d", unrelated), func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				_ = CloneState(doc)
			}
		})
		b.Run(fmt.Sprintf("json/unrelated=%d", unrelated), func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				_ = cloneBenchDocJSON(doc)
			}
		})
	}
}

func TestAdmitUnlockedConstantCostAcrossUnrelatedConversations(t *testing.T) {
	b1, a1 := measureAdmitUnlocked(t, 1, 20)
	b100, a100 := measureAdmitUnlocked(t, 100, 20)
	b1000, a1000 := measureAdmitUnlocked(t, 1000, 20)
	t.Logf("admit: n=1 (%.0f B/op, %.0f allocs/op) n=100 (%.0f B/op, %.0f allocs/op) n=1000 (%.0f B/op, %.0f allocs/op)", b1, a1, b100, a100, b1000, a1000)
	if b1000 > b1*2.0 || a1000 > a1*2.0 {
		t.Fatalf("AdmitUnlocked scaled with unrelated conversations: n=1(%.0f B, %.0f allocs) n=1000(%.0f B, %.0f allocs)", b1, a1, b1000, a1000)
	}
}

func TestRetireUnlockedConstantCostAcrossUnrelatedConversations(t *testing.T) {
	b1, a1 := measureRetireUnlocked(t, 1, 20)
	b100, a100 := measureRetireUnlocked(t, 100, 20)
	b1000, a1000 := measureRetireUnlocked(t, 1000, 20)
	t.Logf("retire: n=1 (%.0f B/op, %.0f allocs/op) n=100 (%.0f B/op, %.0f allocs/op) n=1000 (%.0f B/op, %.0f allocs/op)", b1, a1, b100, a100, b1000, a1000)
	if b1000 > b1*2.0 || a1000 > a1*2.0 {
		t.Fatalf("RetireOrFallback scaled with unrelated conversations: n=1(%.0f B, %.0f allocs) n=1000(%.0f B, %.0f allocs)", b1, a1, b1000, a1000)
	}
}

func TestSuperviseAdmitWithHeadConstantCostAcrossUnrelatedConversations(t *testing.T) {
	b1, a1 := measureSuperviseWithHeadUnlocked(t, 1, 20)
	b100, a100 := measureSuperviseWithHeadUnlocked(t, 100, 20)
	b1000, a1000 := measureSuperviseWithHeadUnlocked(t, 1000, 20)
	t.Logf("supervise+head: n=1 (%.0f B/op, %.0f allocs/op) n=100 (%.0f B/op, %.0f allocs/op) n=1000 (%.0f B/op, %.0f allocs/op)", b1, a1, b100, a100, b1000, a1000)
	if b1000 > b1*2.0 || a1000 > a1*2.0 {
		t.Fatalf("CommitScopedUnlocked(head) scaled with unrelated conversations: n=1(%.0f B, %.0f allocs) n=1000(%.0f B, %.0f allocs)", b1, a1, b1000, a1000)
	}
}
