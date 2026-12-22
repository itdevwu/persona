package cardledger

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// jsonStore keeps settings as JSON bytes so tests exercise the same persistence round-trip as the real store.
type jsonStore struct {
	mu   sync.Mutex
	vals map[string][]byte
}

func newJSONStore() *jsonStore { return &jsonStore{vals: map[string][]byte{}} }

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
	s.vals[key] = raw
	s.mu.Unlock()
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
