package cardledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// jsonStore keeps settings as JSON bytes so tests exercise the same persistence round-trip as the real store.
type jsonStore struct {
	mu          sync.Mutex
	vals        map[string][]byte
	putErr      error
	batchErr    error
	putCalls    int
	batchHits   int
	beforeBatch func()
}

func newJSONStore() *jsonStore { return &jsonStore{vals: map[string][]byte{}} }

func (s *jsonStore) SetRaw(key string, raw []byte) {
	s.mu.Lock()
	s.vals[key] = append([]byte(nil), raw...)
	s.mu.Unlock()
}

func (s *jsonStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	raw, ok := s.vals[key]
	raw = append([]byte(nil), raw...)
	s.mu.Unlock()
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (s *jsonStore) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.putCalls++
	if s.putErr != nil {
		return s.putErr
	}
	s.vals[key] = raw
	return nil
}

func (s *jsonStore) PutSettings(_ context.Context, values map[string]any) error {
	encoded := make(map[string][]byte, len(values))
	for key, v := range values {
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		encoded[key] = raw
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.batchHits++
	if s.beforeBatch != nil {
		s.beforeBatch()
	}
	if s.batchErr != nil {
		return s.batchErr
	}
	for key, raw := range encoded {
		s.vals[key] = raw
	}
	return nil
}

func devices(n int) *int { return &n }

func rowOf(t *testing.T, l *Ledger, st Store, day, source, owner string) cardpolicy.LedgerCount {
	t.Helper()
	rows, ok := l.CardsOn(context.Background(), st, day, nil)
	if !ok {
		t.Fatal("ledger failed to load")
	}
	for _, r := range rows {
		if r.Source == source && r.Owner == owner {
			return r
		}
	}
	return cardpolicy.LedgerCount{}
}

func TestRecordResultCountsOnlyActualDeviceDispatch(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	day := now.Format(time.DateOnly)
	st := newJSONStore()
	l := &Ledger{}

	// Actual dispatch and the old hub compatibility branch (Devices == nil, not held/queued).
	l.RecordResult(ctx, st, now, "notify_user", "owner-a", "ntf_100", assistantwire.NotifyResult{OK: true, Devices: devices(2)}, nil)
	l.RecordResult(ctx, st, now, "notify_scheduled", "owner-b", "ntf_101", assistantwire.NotifyResult{OK: true}, nil)
	// Held goes to noteCardHeld, not Pushed.
	l.RecordResult(ctx, st, now, "notify_user", "owner-a", "ntf_102", assistantwire.NotifyResult{OK: true, Held: true, Reason: "ln_p1_held", Devices: devices(0)}, nil)
	// Every missed/dropped outcome must not inflate Pushed.
	for i, res := range []assistantwire.NotifyResult{
		{OK: true, Devices: devices(0), Reason: "no_device"},
		{OK: true, Devices: devices(0), Reason: "filtered"},
		{OK: true, Devices: devices(0), Kept: 1, Reason: "no_device"},
		{OK: true, Devices: devices(0), Reason: "muted"},
		{OK: true, Devices: devices(0), Reason: "ln_notify_cooldown_10m"},
	} {
		id := "ntf_miss_" + string(rune('a'+i))
		l.RecordResult(ctx, st, now, "notify_user", "owner-a", id, res, nil)
	}
	// Queued is neither pushed nor held until its replay settles.
	l.RecordResult(ctx, st, now, "notify_user", "owner-a", "ntf_queued", assistantwire.NotifyResult{OK: true, Queued: true}, nil)

	got := rowOf(t, l, st, day, "notify_user", "owner-a")
	if got.N != 1 || got.Held != 1 {
		t.Fatalf("notify_user row = %+v, want N=1 Held=1", got)
	}
	if sched := rowOf(t, l, st, day, "notify_scheduled", "owner-b"); sched.N != 1 || sched.Category != cardpolicy.LedgerCatSubscribed {
		t.Fatalf("notify_scheduled row = %+v, want subscribed N=1", sched)
	}
}

func TestSettleOutboxIsIdempotentAndDistinguishesHeldFromDispatch(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	day := now.Format(time.DateOnly)
	st := newJSONStore()
	l := &Ledger{}
	queue := func(id, source string) {
		l.RecordResult(ctx, st, now, source, "owner-a", id, assistantwire.NotifyResult{OK: true, Queued: true}, nil)
	}
	settle := func(l *Ledger, st Store, results ...assistantwire.OutboxNotificationResult) {
		l.SettleOutbox(ctx, st, now, results, nil)
	}
	entry := func(id string, res assistantwire.NotifyResult) assistantwire.OutboxNotificationResult {
		return assistantwire.OutboxNotificationResult{ID: assistantwire.NotificationID(id), Result: res}
	}

	queue("ntf_ok", "notify_user")
	queue("ntf_held", "notify_scheduled")
	queue("ntf_missed", "notify_user")
	queue("ntf_unknown", "notify_user")

	// Before settlement nothing is counted.
	if r := rowOf(t, l, st, day, "notify_user", "owner-a"); r.N != 0 || r.Held != 0 {
		t.Fatalf("before settlement: %+v, want zero", r)
	}
	// Unknown or unacknowledged replay outcomes leave the pending card for the final answer.
	settle(l, st, entry("ntf_unknown", assistantwire.NotifyResult{OK: true, Unknown: true}))
	if r := rowOf(t, l, st, day, "notify_user", "owner-a"); r.N != 0 || r.Held != 0 {
		t.Fatalf("unknown replay counted: %+v", r)
	}

	final := []assistantwire.OutboxNotificationResult{
		entry("ntf_ok", assistantwire.NotifyResult{OK: true, Devices: devices(1)}),
		entry("ntf_held", assistantwire.NotifyResult{OK: true, Held: true, Reason: "ln_p1_held", Devices: devices(0)}),
		entry("ntf_missed", assistantwire.NotifyResult{OK: true, Devices: devices(0), Reason: "no_device"}),
	}
	settle(l, st, final...)
	// Replaying the exact same final outcomes must not double count.
	settle(l, st, final...)

	if r := rowOf(t, l, st, day, "notify_user", "owner-a"); r.N != 1 || r.Held != 0 {
		t.Fatalf("notify_user row = %+v, want one dispatched push", r)
	}
	if r := rowOf(t, l, st, day, "notify_scheduled", "owner-a"); r.N != 0 || r.Held != 1 || r.Category != cardpolicy.LedgerCatSubscribed {
		t.Fatalf("notify_scheduled row = %+v, want one held subscribed notice", r)
	}

	// A restart reads the settled state and never counts a duplicate again.
	restarted := &Ledger{}
	settle(restarted, st, final...)
	if r := rowOf(t, restarted, st, day, "notify_user", "owner-a"); r.N != 1 {
		t.Fatalf("after restart duplicate settle: %+v, want N=1", r)
	}
	// The pending unknown card still settles once after a restart.
	settle(restarted, st, entry("ntf_unknown", assistantwire.NotifyResult{OK: true, Devices: devices(3)}))
	restarted2 := &Ledger{}
	settle(restarted2, st, entry("ntf_unknown", assistantwire.NotifyResult{OK: true, Devices: devices(3)}))
	if r := rowOf(t, restarted2, st, day, "notify_user", "owner-a"); r.N != 2 {
		t.Fatalf("unknown replay after restart: %+v, want N=2", r)
	}
}

func TestPendingCardSurvivesRestartBeforeReplay(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	day := now.Format(time.DateOnly)
	st := newJSONStore()
	before := &Ledger{}
	before.RecordResult(ctx, st, now, "notify_owner_asked", "owner-a", "ntf_restart", assistantwire.NotifyResult{OK: true, Queued: true}, nil)

	after := &Ledger{}
	after.SettleOutbox(ctx, st, now, []assistantwire.OutboxNotificationResult{{
		ID: "ntf_restart", Result: assistantwire.NotifyResult{OK: true, Devices: devices(1)},
	}}, nil)
	if r := rowOf(t, after, st, day, "notify_owner_asked", "owner-a"); r.N != 1 || r.Category != cardpolicy.LedgerCatSubscribed {
		t.Fatalf("restart replay row = %+v, want subscribed N=1", r)
	}
}

func TestMissedReplayOutcomesClearPendingWithoutCounting(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 13, 0, 0, 0, time.UTC)
	day := now.Format(time.DateOnly)
	st := newJSONStore()
	l := &Ledger{}
	for i, res := range []assistantwire.NotifyResult{
		{OK: true, Devices: devices(0), Reason: "no_device"},
		{OK: true, Devices: devices(0), Reason: "filtered"},
		{OK: true, Devices: devices(0), Kept: 1, Reason: "no_device"},
		{OK: true, Devices: devices(0), Reason: "muted"},
		{OK: true, Devices: devices(0), Reason: "ln_notify_cooldown_10m"},
	} {
		id := "ntf_miss_" + string(rune('a'+i))
		l.RecordResult(ctx, st, now, "notify_user", "owner-a", id, assistantwire.NotifyResult{OK: true, Queued: true}, nil)
		l.SettleOutbox(ctx, st, now, []assistantwire.OutboxNotificationResult{{ID: assistantwire.NotificationID(id), Result: res}}, nil)
	}
	// Settling them again with a delivered outcome must not revive a cleared pending entry.
	for i := range 5 {
		id := "ntf_miss_" + string(rune('a'+i))
		l.SettleOutbox(ctx, st, now, []assistantwire.OutboxNotificationResult{{ID: assistantwire.NotificationID(id), Result: assistantwire.NotifyResult{OK: true, Devices: devices(1)}}}, nil)
	}
	if rows, _ := l.CardsOn(ctx, st, day, nil); len(rows) != 0 {
		t.Fatalf("missed replay outcomes counted rows: %+v", rows)
	}
}

func storedPending(t *testing.T, st *jsonStore) map[string]pendingEntry {
	t.Helper()
	st.mu.Lock()
	raw, ok := st.vals[PendingKey]
	st.mu.Unlock()
	if !ok {
		return map[string]pendingEntry{}
	}
	var out map[string]pendingEntry
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("stored pending: %v", err)
	}
	return out
}

func storedDays(t *testing.T, st *jsonStore) map[string][]cardpolicy.LedgerCount {
	t.Helper()
	st.mu.Lock()
	raw, ok := st.vals[DaysKey]
	st.mu.Unlock()
	if !ok {
		return map[string][]cardpolicy.LedgerCount{}
	}
	var out map[string][]cardpolicy.LedgerCount
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("stored days: %v", err)
	}
	return out
}

// A settlement write failure leaves storage and memory unchanged, returns the error, and a retry commits the
// settled ID atomically once without under- or over-counting. Once settled, neither a late queued result nor a
// duplicate replay can revive or count the ID again.
func TestSettleOutboxWriteFailureRollsBackAndRetriesAtomically(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 14, 0, 0, 0, time.UTC)
	day := now.Format(time.DateOnly)
	st := newJSONStore()
	l := &Ledger{}
	if _, err := l.RegisterPending(ctx, st, now, "ntf_retry", "notify_scheduled", "owner-a", nil); err != nil {
		t.Fatal(err)
	}
	res := []assistantwire.OutboxNotificationResult{{
		ID: "ntf_retry", Result: assistantwire.NotifyResult{OK: true, Devices: devices(1)},
	}}
	putsBefore := st.putCalls
	st.mu.Lock()
	st.batchErr = errors.New("settings transaction failed")
	st.mu.Unlock()
	if err := l.SettleOutbox(ctx, st, now, res, nil); err == nil {
		t.Fatal("settlement with failing batch store returned nil, want error")
	}
	if st.putCalls != putsBefore {
		t.Fatalf("failed settlement fell back to sequential PutSetting: calls %d -> %d", putsBefore, st.putCalls)
	}
	if got := rowOf(t, l, st, day, "notify_scheduled", "owner-a"); got.N != 0 || got.Held != 0 {
		t.Fatalf("in-memory row after failed settlement = %+v, want zero", got)
	}
	if rows := storedDays(t, st); len(rows) != 0 {
		t.Fatalf("stored days after failed settlement = %+v, want none", rows)
	}
	if p := storedPending(t, st); len(p) != 1 || p["ntf_retry"].Source != "notify_scheduled" {
		t.Fatalf("stored pending after failed settlement = %+v, want ntf_retry preserved", p)
	}

	st.mu.Lock()
	st.batchErr = nil
	st.mu.Unlock()
	if err := l.SettleOutbox(ctx, st, now, res, nil); err != nil {
		t.Fatalf("retry settlement: %v", err)
	}
	if got := rowOf(t, l, st, day, "notify_scheduled", "owner-a"); got.N != 1 || got.Held != 0 {
		t.Fatalf("row after retry = %+v, want N=1", got)
	}
	if p := storedPending(t, st); len(p) != 0 {
		t.Fatalf("stored pending after retry = %+v, want empty", p)
	}
	batchAfter := st.batchHits
	if err := l.SettleOutbox(ctx, st, now, res, nil); err != nil {
		t.Fatalf("duplicate settlement: %v", err)
	}
	if st.batchHits != batchAfter {
		t.Fatalf("duplicate settlement wrote again: batch hits %d -> %d", batchAfter, st.batchHits)
	}
	created, err := l.RegisterPending(ctx, st, now, "ntf_retry", "notify_scheduled", "owner-a", nil)
	if err != nil || created {
		t.Fatalf("late queued registration after settlement: created=%v err=%v, want no-op", created, err)
	}
	if p := storedPending(t, st); len(p) != 0 {
		t.Fatalf("late queued registration revived pending: %+v", p)
	}

	restarted := &Ledger{}
	if err := restarted.SettleOutbox(ctx, st, now, res, nil); err != nil {
		t.Fatalf("replayed settlement after restart: %v", err)
	}
	if got := rowOf(t, restarted, st, day, "notify_scheduled", "owner-a"); got.N != 1 {
		t.Fatalf("row after restart duplicate replay = %+v, want N=1", got)
	}
}

func TestRegisterPendingWriteFailureLeavesNoEntryAndCanRetry(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 15, 0, 0, 0, time.UTC)
	st := newJSONStore()
	l := &Ledger{}
	st.mu.Lock()
	st.putErr = errors.New("pending write failed")
	st.mu.Unlock()
	if created, err := l.RegisterPending(ctx, st, now, "ntf_fail", "notify_user", "owner-a", nil); err == nil || created {
		t.Fatalf("RegisterPending under write failure = created=%v err=%v, want false/error", created, err)
	}
	if p := storedPending(t, st); len(p) != 0 {
		t.Fatalf("failed registration persisted pending: %+v", p)
	}
	st.mu.Lock()
	st.putErr = nil
	st.mu.Unlock()
	if created, err := l.RegisterPending(ctx, st, now, "ntf_fail", "notify_user", "owner-a", nil); err != nil || !created {
		t.Fatalf("retry RegisterPending = created=%v err=%v, want true/nil", created, err)
	}
	if p := storedPending(t, st); len(p) != 1 {
		t.Fatalf("retry pending = %+v, want one entry", p)
	}
	if err := l.UnregisterPending(ctx, st, "ntf_fail", nil); err != nil {
		t.Fatalf("UnregisterPending: %v", err)
	}
	if p := storedPending(t, st); len(p) != 0 {
		t.Fatalf("pending after rollback = %+v, want empty", p)
	}
}

// Pending capacity matches the outbox's 1000-push capacity: the 1000th queued notification stays tracked and the
// 1001st evicts the oldest entry.
func TestPendingCapacityCoversFullOutbox(t *testing.T) {
	if PendingMax < 1000 {
		t.Fatalf("PendingMax = %d, want at least the outbox capacity 1000", PendingMax)
	}
	ctx := context.Background()
	base := time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)
	st := newJSONStore()
	seeded := map[string]pendingEntry{}
	for i := 0; i < PendingMax-1; i++ {
		seeded[fmt.Sprintf("ntf_%04d", i)] = pendingEntry{Source: "notify_user", Owner: "owner-a", At: base.Add(time.Duration(i) * time.Second)}
	}
	raw, err := json.Marshal(seeded)
	if err != nil {
		t.Fatal(err)
	}
	st.SetRaw(PendingKey, raw)
	l := &Ledger{}
	last := base.Add(time.Duration(PendingMax) * time.Second)
	if created, err := l.RegisterPending(ctx, st, last, "ntf_last", "notify_scheduled", "owner-a", nil); err != nil || !created {
		t.Fatalf("register at capacity = created=%v err=%v", created, err)
	}
	p := storedPending(t, st)
	if len(p) != PendingMax {
		t.Fatalf("pending at exact capacity = %d, want %d", len(p), PendingMax)
	}
	if _, ok := p["ntf_0000"]; !ok {
		t.Fatal("oldest pending entry was evicted before capacity was exceeded")
	}
	if _, ok := p["ntf_last"]; !ok {
		t.Fatal("new pending entry missing at exact capacity")
	}
	if created, err := l.RegisterPending(ctx, st, last.Add(time.Second), "ntf_over", "notify_scheduled", "owner-a", nil); err != nil || !created {
		t.Fatalf("register over capacity = created=%v err=%v", created, err)
	}
	p = storedPending(t, st)
	if len(p) != PendingMax {
		t.Fatalf("pending over capacity = %d, want %d", len(p), PendingMax)
	}
	if _, ok := p["ntf_0000"]; ok {
		t.Fatal("oldest pending entry was not evicted over capacity")
	}
	if _, ok := p["ntf_over"]; !ok {
		t.Fatal("newest pending entry missing over capacity")
	}
}
