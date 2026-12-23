package strength

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestLegacyOpenPlanSettlesOnceInOwnerCalendarDay proves the narrow old-card
// semantics: an open migrated plan writes real sets at the latest workout of
// its civil plan day, and retrying the original client message is a replay.
func TestLegacyOpenPlanSettlesOnceInOwnerCalendarDay(t *testing.T) {
	store, hub, _ := newStrengthRecordStore(t)
	ctx := context.Background()
	exercise := recordTestExercise(t, store, "Legacy Bench")
	draftID := DraftID("11111111-1111-5111-8111-111111111111")
	planDay := "2026-12-24"
	created := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	dto := draftDTO{
		ID: draftID, Kind: DraftPlan, Status: DraftOpen, Revision: 2,
		Body: draftBodyDTO{Sets: []draftSetDTO{{
			ExerciseID: exercise.ID, WeightKg: 40, Reps: 5,
		}}},
		Card:      cardDTO{ID: "card-1", ConversationID: "conv", MachineID: "machine", Version: 3, Revision: 2},
		CreatedAt: created, UpdatedAt: created,
		Legacy: &LegacyDraft{Kind: "plan", PlanDay: planDay, Open: true},
	}
	seedRecord(t, hub, colDrafts, draftRecordKey(draftID), dto)

	// 01:00 on Dec 24 in Shanghai, but Dec 23 in UTC. Treating the plan day as
	// a UTC date would miss this workout.
	workoutStart := time.Date(2026, 12, 23, 17, 0, 0, 0, time.UTC)
	workout := workoutDTO{
		ID: "aaaaaaaa-aaaa-5aaa-8aaa-aaaaaaaaaaaa", Start: workoutStart,
		End: workoutStart.Add(time.Hour), CreatedAt: workoutStart,
	}
	seedRecord(t, hub, colWorkouts, workoutRecordKey(workout.ID), workout)

	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	command := SettlementCommand{
		DraftID: draftID, CardID: "card-1", ConversationID: "conv",
		Action: SettleSave, ExpectedRevision: 2, ExpectedCardVersion: 3,
		At:       time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC),
		Location: loc, LegacyClientMsgID: "old-client-message-1",
	}
	first, err := store.SettleDraft(ctx, command)
	if err != nil {
		t.Fatal(err)
	}
	if first.Outcome != SettlementApplied || len(first.Sets) != 1 {
		t.Fatalf("first outcome = %s sets=%d", first.Outcome, len(first.Sets))
	}
	set := first.Sets[0]
	if !set.At.Equal(workoutStart) {
		t.Fatalf("set at = %s, want latest plan-day workout %s", set.At, workoutStart)
	}
	wantID := legacySettledSetID(draftID, 2, 0)
	if set.ID != wantID {
		t.Fatalf("set id = %s, want %s", set.ID, wantID)
	}
	if first.Receipt == nil || first.Receipt.LegacyClientMsgID != "old-client-message-1" {
		t.Fatalf("unexpected receipt: %+v", first.Receipt)
	}

	second, err := store.SettleDraft(ctx, command)
	if err != nil {
		t.Fatal(err)
	}
	if second.Outcome != SettlementReplayed || second.Receipt == nil {
		t.Fatalf("retry outcome = %s receipt=%+v", second.Outcome, second.Receipt)
	}
	hub.mu.Lock()
	setCount := len(hub.records[colSets])
	hub.mu.Unlock()
	if setCount != 1 {
		t.Fatalf("sets after retry = %d, want 1", setCount)
	}
	current, err := store.Draft(ctx, draftID)
	if err != nil || current == nil {
		t.Fatal(err)
	}
	if current.Status != DraftSaved || current.IsLegacyOpenPlan() {
		t.Fatalf("settled draft still treated as open legacy plan: %+v", current)
	}
}

func seedRecord(t *testing.T, hub *strengthRecordHub, collection, key string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if hub.records[collection] == nil {
		hub.records[collection] = map[string]wire.StorageRecord{}
	}
	hub.seq[collection] = 1
	hub.records[collection][key] = wire.StorageRecord{
		Key: key, Revision: "1", Seq: "1",
		SortKeyB64: base64.StdEncoding.EncodeToString([]byte(key)),
		DataB64:    base64.StdEncoding.EncodeToString(raw),
	}
	_ = ext.RecordValueBytes
}
