package durablehistory

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type countingSweepHost struct {
	*platformtest.FakeBase
	mu              sync.Mutex
	sessions        map[string][]proto.Session
	devices         []assistantwire.Device
	devicesExplicit bool
	deviceListCalls atomic.Int32
	listedCalls     atomic.Int32
	logicalCalls    atomic.Int32
}

func newCountingSweepHost(t *testing.T) (*countingSweepHost, *countingPageStore) {
	t.Helper()
	base := platformtest.NewBase(t)
	st := &countingPageStore{
		MemStore:  base.MemStore(),
		histories: map[searchKey]*db.ConversationHistory{},
		items:     map[searchKey][]logwire.Item{},
	}
	base.SetStore(st)
	return &countingSweepHost{
		FakeBase: base,
		sessions: map[string][]proto.Session{},
	}, st
}

func (h *countingSweepHost) setSessions(machine string, list []proto.Session) {
	h.mu.Lock()
	h.sessions[machine] = slices.Clone(list)
	h.mu.Unlock()
}

func (h *countingSweepHost) setDevices(devs []assistantwire.Device) {
	h.mu.Lock()
	h.devices = slices.Clone(devs)
	h.devicesExplicit = true
	h.mu.Unlock()
}

func (h *countingSweepHost) DeviceList(context.Context) []assistantwire.Device {
	h.deviceListCalls.Add(1)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.devicesExplicit {
		return slices.Clone(h.devices)
	}
	out := make([]assistantwire.Device, 0, len(h.sessions))
	for m := range h.sessions {
		out = append(out, assistantwire.Device{ID: m, Online: true, Reachable: true})
	}
	return out
}

func (h *countingSweepHost) ConversationAvailable(context.Context, string, string) error { return nil }
func (h *countingSweepHost) Eligible(context.Context, string, string) bool               { return true }
func (h *countingSweepHost) ListedSession(_ context.Context, machine, sid string) (proto.Session, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, c := range h.sessions[machine] {
		if c.SessionID == sid {
			return c, true
		}
	}
	return proto.Session{}, false
}
func (h *countingSweepHost) ListedSessions(_ context.Context, machine string) ([]proto.Session, bool) {
	h.listedCalls.Add(1)
	h.mu.Lock()
	defer h.mu.Unlock()
	list, ok := h.sessions[machine]
	return slices.Clone(list), ok
}
func (h *countingSweepHost) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	h.logicalCalls.Add(1)
	return nil, nil
}
func (h *countingSweepHost) ObserveLogical(context.Context, string, string, string, string, int, int64) error {
	return nil
}
func (h *countingSweepHost) PhysicalAliases(machine string) []string { return []string{machine} }
func (h *countingSweepHost) SameMachine(a, b string) bool            { return a == b }
func (h *countingSweepHost) Shadows(context.Context) func(string, string) bool {
	return func(string, string) bool { return false }
}

type countingPageStore struct {
	*platformtest.MemStore
	mu           sync.Mutex
	histories    map[searchKey]*db.ConversationHistory
	items        map[searchKey][]logwire.Item
	historyReads atomic.Int32
	pageWrites   atomic.Int32
	summaryWrite atomic.Int32
}

func (s *countingPageStore) ConversationHistory(_ context.Context, machine, sid string) (*db.ConversationHistory, error) {
	s.historyReads.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.histories[searchKey{machine, sid}]
	if h == nil {
		return nil, nil
	}
	cp := *h
	cp.Coverage = slices.Clone(h.Coverage)
	if h.TailSeq != nil {
		v := *h.TailSeq
		cp.TailSeq = &v
	}
	return &cp, nil
}

func (s *countingPageStore) PutConversationPage(_ context.Context, p db.ConversationPage) error {
	s.pageWrites.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	k := searchKey{p.MachineID, p.SessionID}
	h := s.histories[k]
	if h == nil || h.History != p.History {
		h = &db.ConversationHistory{MachineID: p.MachineID, SessionID: p.SessionID, History: p.History}
		s.histories[k] = h
	}
	h.Revision = p.Revision
	h.Coverage = []logwire.Range{{From: 0, Through: p.ThroughSeq}}
	if p.Tail {
		v := p.ThroughSeq
		h.TailSeq = &v
	}
	return nil
}

func (s *countingPageStore) ConversationItems(context.Context, string, string, string, int, int, int, bool) ([]logwire.Item, error) {
	return nil, nil
}

func (s *countingPageStore) ConversationItem(context.Context, string, string, string, string) (*logwire.Item, error) {
	return nil, nil
}

func (s *countingPageStore) PutConversationSummary(_ context.Context, machine, sid, history string, rev int64, summary string) error {
	s.summaryWrite.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.histories[searchKey{machine, sid}]; h != nil && h.History == history {
		h.SummaryKnown = true
		h.Summary = summary
		h.Revision = rev
	}
	return nil
}

func (s *countingPageStore) ConversationHistoryStats(context.Context) (db.ConversationHistoryStats, error) {
	return db.ConversationHistoryStats{}, nil
}

func drainHistoryWake(c *Component) bool {
	w := c.Wakes()
	if w == nil {
		return false
	}
	select {
	case <-w:
		return true
	default:
		return false
	}
}

func TestHistoryObserveSessionsSkipsStatusJitterAndWakesOnChanges(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	c := New(fakeHost{platformtest.NewBase(t)})

	s1 := proto.Session{
		MachineID: "pc",
		SessionID: "chat-1",
		Assistant: true,
		Status:    proto.StatusIdle,
		State:     proto.StateIdle,
		Rev:       50,
		UpdatedAt: t0,
	}

	// Empty Signal payloads must not spuriously wake.
	c.Signal("pc", "sessions.revs", json.RawMessage(`{"revs":{}}`))
	c.Signal("pc", "session.items", json.RawMessage(`{}`))
	if drainHistoryWake(c) {
		t.Fatal("empty Signal payload unexpectedly woke history")
	}

	// First non-empty observation wakes.
	if !c.ObserveSessions("pc", []proto.Session{s1}) || !drainHistoryWake(c) {
		t.Fatal("initial ObserveSessions must wake")
	}

	// Status-only jitter and coding-agent pane churn must not wake.
	for i := range 20 {
		j := s1
		j.State = proto.StateWorking
		j.Activity = fmt.Sprintf("tool %d", i)
		j.ContextTokens = int32(2000 + i)
		j.BackgroundWorking = i%2 == 0
		pane := proto.Session{MachineID: "pc", SessionID: "pane-1", PaneID: "w1:p1", Status: proto.StatusWorking, Rev: int64(i + 1)}
		if c.ObserveSessions("pc", []proto.Session{j, pane}) {
			t.Fatalf("status jitter %d woke history", i)
		}
	}
	if drainHistoryWake(c) {
		t.Fatal("status jitter queued a wake")
	}

	// Rev increase wakes.
	s1Rev := s1
	s1Rev.Rev = 51
	if !c.ObserveSessions("pc", []proto.Session{s1Rev}) || !drainHistoryWake(c) {
		t.Fatal("Rev increase must wake history")
	}

	// Tail UpdatedAt advance at same Rev wakes.
	s1Time := s1Rev
	s1Time.UpdatedAt = t0.Add(2 * time.Second)
	if !c.ObserveSessions("pc", []proto.Session{s1Time}) || !drainHistoryWake(c) {
		t.Fatal("tail UpdatedAt advance must wake history")
	}

	// Turn end (Working -> Done) wakes; Idle -> Working does not wake.
	s1Working := s1Time
	s1Working.Status = proto.StatusWorking
	if c.ObserveSessions("pc", []proto.Session{s1Working}) || drainHistoryWake(c) {
		t.Fatal("idle -> working at same Rev must not wake history")
	}
	s1Done := s1Working
	s1Done.Status = proto.StatusDone
	if !c.ObserveSessions("pc", []proto.Session{s1Done}) || !drainHistoryWake(c) {
		t.Fatal("working -> done turn end must wake history")
	}

	// Add and remove sessions wake.
	s2 := proto.Session{MachineID: "pc", SessionID: "chat-2", Assistant: true, Status: proto.StatusIdle, Rev: 1, UpdatedAt: t0}
	if !c.ObserveSessions("pc", []proto.Session{s1Done, s2}) || !drainHistoryWake(c) {
		t.Fatal("session add must wake history")
	}
	if !c.ObserveSessions("pc", []proto.Session{s1Done}) || !drainHistoryWake(c) {
		t.Fatal("session remove must wake history")
	}

	// Targeted session.items / sessions.revs Signal still marks dirty and wakes.
	c.Signal("pc", "sessions.revs", json.RawMessage(`{"revs":{"chat-1":52}}`))
	if !c.Dirty("pc", "chat-1") || !drainHistoryWake(c) {
		t.Fatal("sessions.revs Signal must mark dirty and wake history")
	}
}

func TestHistoryUnchangedListNearZeroScansAndSQL(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	h, st := newCountingSweepHost(t)
	c := New(h)
	now := t0
	UseClock(c, func() time.Time { return now })

	// Prevent quietScan from failing on a fake node without sessions.history.
	c.history.mu.Lock()
	c.history.quiet.next = map[string]time.Time{"pc": t0.Add(time.Hour)}
	c.history.mu.Unlock()

	var nodeMu sync.Mutex
	nodeItems := map[string][]proto.Item{
		"chat-1": {
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello"},
			{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "world"},
		},
	}
	h.HandleCalls(func(_ context.Context, _ string, method string, params any) (any, error) {
		switch method {
		case assistantwire.DeviceSessionItems:
			m := params.(map[string]any)
			sid := m["session_id"].(string)
			after := 0
			if v, ok := m["after_seq"].(int); ok {
				after = v
			}
			nodeMu.Lock()
			all := slices.Clone(nodeItems[sid])
			nodeMu.Unlock()
			var out []proto.Item
			toSeq := after
			for _, it := range all {
				if it.Seq > after {
					out = append(out, it)
				}
				toSeq = max(toSeq, it.Seq)
			}
			return map[string]any{
				"items":      out,
				"history":    "h-" + sid,
				"from_seq":   after,
				"to_seq":     toSeq,
				"more_after": false,
			}, nil
		case assistantwire.DeviceAssistantHandoff:
			return map[string]any{"summary": "summary ok"}, nil
		default:
			return nil, fmt.Errorf("unexpected method %s", method)
		}
	})

	sweepIfWoken := func() int {
		sweeps := 0
		for drainHistoryWake(c) {
			c.Sweep(t.Context(), st)
			sweeps++
		}
		return sweeps
	}

	s1 := proto.Session{MachineID: "pc", SessionID: "chat-1", Assistant: true, Status: proto.StatusIdle, Rev: 100, UpdatedAt: t0}
	h.setSessions("pc", []proto.Session{s1})
	if !c.ObserveSessions("pc", []proto.Session{s1}) {
		t.Fatal("initial list must wake")
	}
	if sweeps := sweepIfWoken(); sweeps != 1 {
		t.Fatalf("initial sweeps = %d, want 1", sweeps)
	}
	gotH, err := st.ConversationHistory(t.Context(), "pc", "chat-1")
	if err != nil || gotH == nil || gotH.Revision != 100 || gotH.TailSeq == nil || *gotH.TailSeq != 2 {
		t.Fatalf("initial synced history = %+v, err=%v", gotH, err)
	}

	devBefore := h.deviceListCalls.Load()
	listedBefore := h.listedCalls.Load()
	logicalBefore := h.logicalCalls.Load()
	sqlReadsBefore := st.historyReads.Load()
	sqlWritesBefore := st.pageWrites.Load()

	// Feed 50 unchanged / status-jitter session list updates -> must cause 0 wakes, 0 machine scans, 0 SQL queries.
	for i := range 50 {
		j := s1
		j.State = proto.StateWorking
		j.Activity = fmt.Sprintf("polling %d", i)
		j.ContextTokens = int32(5000 + i)
		h.setSessions("pc", []proto.Session{j})
		if c.ObserveSessions("pc", []proto.Session{j}) {
			t.Fatalf("unchanged list iteration %d unexpectedly woke history", i)
		}
		if sweeps := sweepIfWoken(); sweeps != 0 {
			t.Fatalf("unchanged list iteration %d ran %d sweeps", i, sweeps)
		}
	}
	if d := h.deviceListCalls.Load() - devBefore; d != 0 {
		t.Fatalf("DeviceList scans on unchanged lists = %d, want 0", d)
	}
	if d := h.listedCalls.Load() - listedBefore; d != 0 {
		t.Fatalf("ListedSessions scans on unchanged lists = %d, want 0", d)
	}
	if d := h.logicalCalls.Load() - logicalBefore; d != 0 {
		t.Fatalf("LogicalConversation SQL lookups on unchanged lists = %d, want 0", d)
	}
	if d := st.historyReads.Load() - sqlReadsBefore; d != 0 {
		t.Fatalf("ConversationHistory SQL reads on unchanged lists = %d, want 0", d)
	}
	if d := st.pageWrites.Load() - sqlWritesBefore; d != 0 {
		t.Fatalf("PutConversationPage SQL writes on unchanged lists = %d, want 0", d)
	}

	// Rev bump must wake and persist the new item into the store.
	nodeMu.Lock()
	nodeItems["chat-1"] = append(nodeItems["chat-1"], proto.Item{ID: "u2", Seq: 3, Role: "user", Kind: proto.KindText, Text: "next turn"})
	nodeMu.Unlock()
	s1Next := s1
	s1Next.Rev = 101
	s1Next.UpdatedAt = t0.Add(time.Second)
	h.setSessions("pc", []proto.Session{s1Next})
	if !c.ObserveSessions("pc", []proto.Session{s1Next}) {
		t.Fatal("Rev bump must wake")
	}
	if sweeps := sweepIfWoken(); sweeps != 1 {
		t.Fatalf("Rev bump sweeps = %d, want 1", sweeps)
	}
	gotH, err = st.ConversationHistory(t.Context(), "pc", "chat-1")
	if err != nil || gotH == nil || gotH.Revision != 101 || gotH.TailSeq == nil || *gotH.TailSeq != 3 {
		t.Fatalf("post-rev history = %+v, err=%v", gotH, err)
	}
}

func TestHistorySweepPrunesRemovedMachineKeepsOfflineMachine(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	h, st := newCountingSweepHost(t)
	c := New(h)
	UseClock(c, func() time.Time { return t0 })
	c.history.mu.Lock()
	c.history.quiet.next = map[string]time.Time{
		"online-box":    t0.Add(time.Hour),
		"offline-box":   t0.Add(time.Hour),
		"other-mgr-box": t0.Add(time.Hour),
		"removed-box":   t0.Add(time.Hour),
	}
	c.history.mu.Unlock()

	sOnline := proto.Session{MachineID: "online-box", SessionID: "c-on", Assistant: true, Status: proto.StatusIdle, Rev: 10, UpdatedAt: t0}
	sOffline := proto.Session{MachineID: "offline-box", SessionID: "c-off", Assistant: true, Status: proto.StatusOffline, Rev: 20, UpdatedAt: t0}
	sOther := proto.Session{MachineID: "other-mgr-box", SessionID: "c-oth", Assistant: true, Status: proto.StatusIdle, Rev: 25, UpdatedAt: t0}
	sRemoved := proto.Session{MachineID: "removed-box", SessionID: "c-rem", Assistant: true, Status: proto.StatusIdle, Rev: 30, UpdatedAt: t0}

	if !c.ObserveSessions("online-box", []proto.Session{sOnline}) {
		t.Fatal("initial online-box observe must wake")
	}
	if !c.ObserveSessions("offline-box", []proto.Session{sOffline}) {
		t.Fatal("initial offline-box observe must wake")
	}
	if !c.ObserveSessions("other-mgr-box", []proto.Session{sOther}) {
		t.Fatal("initial other-mgr-box observe must wake")
	}
	if !c.ObserveSessions("removed-box", []proto.Session{sRemoved}) {
		t.Fatal("initial removed-box observe must wake")
	}
	drainHistoryWake(c)

	h.setDevices([]assistantwire.Device{
		{ID: "online-box", Online: true, Reachable: true},
		{ID: "offline-box", Online: false, Reachable: false},
	})

	// Non-empty DeviceList paired with a non-empty but incomplete (complete=false) DeviceDevicesList reply
	// must never prune any tracked machine snapshot.
	h.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		if target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList {
			return map[string]any{
				"devices":  []assistantwire.Device{{ID: "online-box", Online: true}, {ID: "offline-box", Online: false}},
				"complete": false,
				"others":   []string{},
			}, nil
		}
		return nil, fmt.Errorf("unexpected call %s %s", target, method)
	})
	c.Sweep(t.Context(), st)
	for _, m := range []string{"online-box", "offline-box", "other-mgr-box", "removed-box"} {
		if !c.history.wakeDiff.HasMachine(m) {
			t.Fatalf("incomplete inventory (complete=false) mistakenly pruned %s", m)
		}
	}

	// A complete=true inventory prunes removed-box while keeping online-box, offline-box, and others.
	h.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		if target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList {
			return map[string]any{
				"devices":  []assistantwire.Device{{ID: "online-box", Online: true}, {ID: "offline-box", Online: false}},
				"complete": true,
				"others":   []string{"other-mgr-box"},
			}, nil
		}
		return nil, fmt.Errorf("unexpected call %s %s", target, method)
	})
	c.Sweep(t.Context(), st)

	if c.history.wakeDiff.HasMachine("removed-box") {
		t.Fatal("formally removed machine snapshot was not pruned from durablehistory wake tracker")
	}
	if !c.history.wakeDiff.HasMachine("online-box") {
		t.Fatal("online machine snapshot was unexpectedly pruned")
	}
	if !c.history.wakeDiff.HasMachine("offline-box") {
		t.Fatal("ordinary offline machine snapshot was mistakenly pruned")
	}
	if !c.history.wakeDiff.HasMachine("other-mgr-box") {
		t.Fatal("machine listed in others was mistakenly pruned")
	}

	// Unchanged list for offline-box must stay quiet (snapshot intact).
	if c.ObserveSessions("offline-box", []proto.Session{sOffline}) {
		t.Fatal("unchanged offline-box list woke after sweep; offline snapshot was lost")
	}
	// If removed-box is later re-added, its first observation must wake cleanly.
	if !c.ObserveSessions("removed-box", []proto.Session{sRemoved}) {
		t.Fatal("re-added removed-box did not wake after being pruned")
	}
	drainHistoryWake(c)

	// Unavailable hub inventory (RPC error) must not prune snapshots.
	h.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		return nil, fmt.Errorf("hub unavailable for %s %s", target, method)
	})
	h.setDevices(nil)
	c.Sweep(t.Context(), st)
	if !c.history.wakeDiff.HasMachine("online-box") || !c.history.wakeDiff.HasMachine("offline-box") {
		t.Fatal("unavailable hub inventory must not prune snapshots")
	}

	// Complete empty hub inventory prunes all remaining removed machines.
	h.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		if target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList {
			return map[string]any{"devices": []any{}, "complete": true, "others": []string{}}, nil
		}
		return nil, fmt.Errorf("unexpected call %s %s", target, method)
	})
	c.Sweep(t.Context(), st)
	if c.history.wakeDiff.HasMachines() {
		t.Fatal("complete empty hub inventory should prune all formally removed machines")
	}
}

func BenchmarkHistoryObserveSessionsStatusJitter(b *testing.B) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	c := New(fakeHost{platformtest.NewBase(b)})
	list := make([]proto.Session, 64)
	for i := range list {
		list[i] = proto.Session{
			MachineID: "pc",
			SessionID: fmt.Sprintf("chat-%02d", i),
			Assistant: i%2 == 0,
			Status:    proto.StatusWorking,
			Rev:       int64(100 + i),
			UpdatedAt: t0,
		}
		if i%2 == 1 {
			list[i].PaneID = "w1:p1"
		}
	}
	c.ObserveSessions("pc", list)
	drainHistoryWake(c)
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		list[0].ContextTokens = int32(i)
		if c.ObserveSessions("pc", list) {
			b.Fatal("unexpected wake on status jitter")
		}
	}
}
