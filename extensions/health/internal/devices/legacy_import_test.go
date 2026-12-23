package devices

import (
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/health/internal/legacyio"
)

func TestLegacyConvertGoldenTellStatesAndOrder(t *testing.T) {
	base := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	accepted := true
	input := LegacyInput{
		InstallationID: "install-target",
		Tells: []LegacyTell{
			{
				ID: "tell-delivered", ClientID: "client-b", CreatedAt: base.Add(time.Minute),
				Source: "shortcut", Text: "", Status: "delivered", Attempts: 1,
				MachineID: "machine-old", SessionID: "session-old", UpdatedAt: base.Add(2 * time.Minute),
			},
			{
				ID: "tell-failed", ClientID: "client-c", CreatedAt: base.Add(2 * time.Minute),
				Source: "shortcut", Text: "failed text", Status: "failed", Attempts: 3,
				Error: "expired", UpdatedAt: base.Add(3 * time.Minute),
			},
			{
				ID: "tell-received", ClientID: "client-a", CreatedAt: base,
				Source: "watch", Text: "pending text", Status: "received", Attempts: 2,
				MachineID: "reserved-machine", SessionID: "reserved-session", UpdatedAt: base,
			},
			{
				ID: "tell-unknown", ClientID: "client-d", CreatedAt: base.Add(3 * time.Minute),
				Source: "shortcut", Text: "uncertain", Status: "received", Uncertain: true,
				NewSessionID: "new-session", UpdatedAt: base.Add(4 * time.Minute),
			},
		},
		Workouts: []LegacyWorkoutReceipt{
			{WorkoutID: "AAAAAAAA-aaaa-5aaa-8aaa-aaaaaaaaaaaa", Accepted: &accepted, AcceptedAt: &base},
			{WorkoutID: "bbbbbbbb-bbbb-5bbb-8bbb-bbbbbbbbbbbb", TaskExists: true, TaskID: "workout-bbbbbbbb-bbbb-5bbb-8bbb-bbbbbbbbbbbb"},
			{WorkoutID: "cccccccc-cccc-5ccc-8ccc-cccccccccccc"},
		},
	}
	raw, _ := json.Marshal(input)
	result, err := ConvertLegacy(raw)
	if err != nil {
		t.Fatal(err)
	}
	byKey := opsByKey(result.Ops)
	order := decodeRecord[tellOrderDTO](t, byKey[tellOrderKey])
	if order.Next != 4 {
		t.Fatalf("order next = %d", order.Next)
	}
	received := decodeRecord[legacyTellDTO](t, byKey["tell-received"])
	failed := decodeRecord[legacyTellDTO](t, byKey["tell-failed"])
	delivered := decodeRecord[legacyTellDTO](t, byKey["tell-delivered"])
	unknown := decodeRecord[legacyTellDTO](t, byKey["tell-unknown"])
	if received.Order != 1 || failed.Order != 3 || delivered.Order != 2 || unknown.Order != 4 {
		t.Fatalf("orders = %d/%d/%d/%d", received.Order, delivered.Order, failed.Order, unknown.Order)
	}
	if received.Legacy.MachineID != "reserved-machine" ||
		received.Legacy.SessionID != "reserved-session" || received.DeviceID != "" {
		t.Fatalf("reservation/device identity not preserved: %+v", received)
	}
	if failed.State != TellFailed || failed.LastFailure != "expired" {
		t.Fatalf("failed tell = %+v", failed)
	}
	if delivered.State != TellDelivered || delivered.ExecutedAt != (time.Time{}) || delivered.Text != "" {
		t.Fatalf("delivered tell = %+v", delivered)
	}
	if unknown.State != TellReceived || !unknown.ReconcileRequired || unknown.Legacy.NewSessionID != "new-session" {
		t.Fatalf("uncertain tell = %+v", unknown)
	}
	clientKey := tellIdempotencyKey("install-target", "client-a")
	if _, ok := byKey[clientKey]; !ok {
		t.Fatalf("missing client idempotency index %s", clientKey)
	}
	workout := decodeRecord[legacyWorkoutReceiptDTO](t, byKey["workout:aaaaaaaa-aaaa-5aaa-8aaa-aaaaaaaaaaaa"])
	if !workout.Accepted || workout.TaskID != "workout-aaaaaaaa-aaaa-5aaa-8aaa-aaaaaaaaaaaa" {
		t.Fatalf("workout receipt = %+v", workout)
	}
	if _, ok := byKey["workout:cccccccc-cccc-5ccc-8ccc-cccccccccccc"]; ok {
		t.Fatal("missing acceptance evidence produced a receipt")
	}

	reordered := input
	reordered.Tells = []LegacyTell{input.Tells[3], input.Tells[2], input.Tells[1], input.Tells[0]}
	secondRaw, _ := json.Marshal(reordered)
	second, err := ConvertLegacy(secondRaw)
	if err != nil {
		t.Fatal(err)
	}
	if second.Digest != result.Digest {
		t.Fatal("tell input order changed digest")
	}
	legacyio.CheckGolden(t, "devices", result)
	assertFactsRoundTrip(t, result)
}

func assertFactsRoundTrip(t *testing.T, result legacyio.DomainResult) {
	t.Helper()
	stored := make(map[string]map[string][]byte)
	for _, op := range result.Ops {
		if stored[op.Collection] == nil {
			stored[op.Collection] = make(map[string][]byte)
		}
		stored[op.Collection][op.Key] = op.Value
	}
	facts, err := legacyio.NormalizeFacts(stored)
	if err != nil {
		t.Fatal(err)
	}
	want := legacyio.FromOps(result.Ops)
	if len(facts) != len(want) {
		t.Fatalf("facts = %d, want %d", len(facts), len(want))
	}
	for i := range want {
		if facts[i].Collection != want[i].Collection || facts[i].Key != want[i].Key ||
			!legacyio.JSONEqual(facts[i].Value, want[i].Value) {
			t.Fatalf("fact %d changed on reverse normalization", i)
		}
	}
}

func TestLegacyTellSortKeyMatchesRuntimeOrdering(t *testing.T) {
	base := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	raw, _ := json.Marshal(LegacyInput{
		InstallationID: "install-target",
		Tells: []LegacyTell{
			{ID: "b", ClientID: "cb", CreatedAt: base, UpdatedAt: base, Status: "received"},
			{ID: "a", ClientID: "ca", CreatedAt: base, UpdatedAt: base, Status: "received"},
		},
	})
	result, err := ConvertLegacy(raw)
	if err != nil {
		t.Fatal(err)
	}
	byKey := opsByKey(result.Ops)
	if string(byKey["a"].SortKey) >= string(byKey["b"].SortKey) {
		t.Fatal("equal created_at must order by id")
	}
	if got := base64.StdEncoding.EncodeToString(byKey["a"].SortKey); got == "" {
		t.Fatal("missing sort key")
	}
}

func TestMigratedFailedAndUncertainTellsNeverAutoResend(t *testing.T) {
	store := NewMemoryStore()
	delivery := &fakeTellDelivery{}
	teller := NewHealthTell(store, delivery, nil)
	for _, tell := range []Tell{
		{ID: "failed", State: TellFailed, Text: "x", Source: SourceShortcut},
		{ID: "unknown", State: TellReceived, ReconcileRequired: true, Text: "y", Source: SourceShortcut},
	} {
		store.mu.Lock()
		store.tells[tell.ID] = tell
		store.tellOrder = append(store.tellOrder, tell.ID)
		store.mu.Unlock()
	}
	round, err := teller.DeliverPending(t.Context(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if round.Attempted != 0 || delivery.callCount() != 0 {
		t.Fatalf("blocked tells were attempted: round=%+v calls=%d", round, delivery.callCount())
	}
	if _, err := teller.DeliverOne(t.Context(), "unknown"); err != nil {
		t.Fatal(err)
	}
	if delivery.callCount() != 0 {
		t.Fatal("uncertain legacy send was blindly resent")
	}
}

func opsByKey(ops []legacyio.Op) map[string]legacyio.Op {
	out := make(map[string]legacyio.Op, len(ops))
	for _, op := range ops {
		out[op.Key] = op
	}
	return out
}

func decodeRecord[T any](t *testing.T, op legacyio.Op) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(op.Value, &value); err != nil {
		t.Fatal(err)
	}
	return value
}
