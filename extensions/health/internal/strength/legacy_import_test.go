package strength

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/health/internal/legacyio"
)

func TestLegacyConvertGoldenAndExactWeights(t *testing.T) {
	created := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	deleted := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	workoutID := "aaaaaaaa-aaaa-5aaa-8aaa-aaaaaaaaaaaa"
	settledDraftID := "22222222-2222-5222-8222-222222222222"
	input := LegacyInput{
		Exercises: []LegacyExercise{
			{
				ID: "bbbbbbbb-bbbb-5bbb-8bbb-bbbbbbbbbbbb", Name: "Bench Press",
				Aliases: []string{"bench"}, PrimaryMuscles: []string{"chest"},
				Equipment: "barbell", WeightRule: "with_bar", CatalogKey: "catalog.bench",
				CreatedAt: created, UpdatedAt: created,
			},
			{
				ID: "cccccccc-cccc-5ccc-8ccc-cccccccccccc", Name: "Deleted Row",
				CreatedAt: created, UpdatedAt: deleted, DeletedAt: &deleted,
			},
		},
		Sets: []LegacySet{
			{
				ID:         "dddddddd-dddd-5ddd-8ddd-dddddddddddd",
				ExerciseID: "bbbbbbbb-bbbb-5bbb-8bbb-bbbbbbbbbbbb",
				Weight:     json.RawMessage(`"42.37"`), Reps: 8, At: created,
				WorkoutID: &workoutID, Seq: 77, CreatedAt: created,
			},
			{
				ID:         "eeeeeeee-eeee-5eee-8eee-eeeeeeeeeeee",
				ExerciseID: "cccccccc-cccc-5ccc-8ccc-cccccccccccc",
				Weight:     json.RawMessage(`10`), Reps: 5, Warmup: true, At: created,
				Seq: 78, CreatedAt: created, DeletedAt: &deleted,
			},
			{
				ID:         "ffffffff-ffff-5fff-8fff-ffffffffffff",
				ExerciseID: "bbbbbbbb-bbbb-5bbb-8bbb-bbbbbbbbbbbb",
				Weight:     json.RawMessage(`40`), Reps: 5, At: created, DraftID: &settledDraftID,
				Seq: 79, CreatedAt: created,
			},
		},
		Workouts: []LegacyWorkout{{
			ID: workoutID, StartAt: created, EndAt: created.Add(time.Hour),
			Report:    json.RawMessage(`{"id":"` + workoutID + `","heart_rate":[{"minute":0,"bpm":121}],"splits":[{"km":1,"seconds":310.5}]}`),
			CreatedAt: created,
		}},
		Drafts: []LegacyDraftRow{
			legacyOpenPlanDraft(),
			legacySettledDraft(),
		},
	}
	raw, _ := json.Marshal(input)
	result, err := ConvertLegacy(raw)
	if err != nil {
		t.Fatal(err)
	}
	if result.MaxSeq != 79 {
		t.Fatalf("max seq = %d", result.MaxSeq)
	}
	byKey := opsByKey(result.Ops)
	set := decodeRecord[setDTO](t, byKey["set_dddddddd-dddd-5ddd-8ddd-dddddddddddd"])
	if set.WeightHundredths == nil || *set.WeightHundredths != 4237 || set.WeightKg != 42.37 {
		t.Fatalf("weight = %+v", set)
	}
	nameKey := exerciseNameKey("Bench Press")
	if string(byKey[nameKey].Value) != "bbbbbbbb-bbbb-5bbb-8bbb-bbbbbbbbbbbb" {
		t.Fatalf("active name index = %q", byKey[nameKey].Value)
	}
	for key, op := range byKey {
		if strings.HasPrefix(key, nameIndexPrefix) && strings.Contains(string(op.Value), "cccccccc") {
			t.Fatalf("deleted exercise received a name index: %s", key)
		}
	}
	workout := decodeRecord[workoutDTO](t, byKey["workout_"+workoutID])
	if !json.Valid(workout.LegacyReport) || !strings.Contains(string(workout.LegacyReport), `"heart_rate"`) {
		t.Fatalf("report not preserved: %s", workout.LegacyReport)
	}
	open := decodeRecord[draftDTO](t, byKey["draft_11111111-1111-5111-8111-111111111111"])
	if !open.Legacy.Open || open.Legacy.PlanDay != "2026-12-24" || len(open.Body.Sets) != 1 {
		t.Fatalf("open legacy plan = %+v", open)
	}
	settled := decodeRecord[draftDTO](t, byKey["draft_22222222-2222-5222-8222-222222222222"])
	if settled.Legacy.Open || settled.SettlementCommand == "" {
		t.Fatalf("settled draft = %+v", settled)
	}
	receipt := decodeRecord[receiptDTO](t, byKey["receipt_"+string(settled.SettlementCommand)])
	if receipt.LegacyClientMsgID != "client-msg-1" || receipt.LegacyCardVersion != 4 ||
		len(receipt.SetIDs) != 1 || receipt.DraftRevision != 3 {
		t.Fatalf("receipt = %+v", receipt)
	}

	reordered := input
	reordered.Sets = []LegacySet{input.Sets[2], input.Sets[1], input.Sets[0]}
	reordered.Exercises = []LegacyExercise{input.Exercises[1], input.Exercises[0]}
	secondRaw, _ := json.Marshal(reordered)
	second, err := ConvertLegacy(secondRaw)
	if err != nil {
		t.Fatal(err)
	}
	if second.Digest != result.Digest {
		first := opsByKey(result.Ops)
		other := opsByKey(second.Ops)
		for key, op := range first {
			if string(op.Value) != string(other[key].Value) || op.SourceSeq != other[key].SourceSeq {
				t.Fatalf("input order changed op %s:\n%s\n%s", key, op.Value, other[key].Value)
			}
		}
		t.Fatalf("input order changed digest with identical op values")
	}
	legacyio.CheckGolden(t, "strength", result)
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

func TestLegacyLargeReportIsShardedWithoutLoss(t *testing.T) {
	large := `{"heart_rate":[` + strings.Repeat(`{"minute":1,"bpm":140},`, 3000) + `{"minute":2,"bpm":141}]}`
	input := LegacyInput{Workouts: []LegacyWorkout{{
		ID:      "aaaaaaaa-aaaa-5aaa-8aaa-aaaaaaaaaaaa",
		StartAt: time.Now().UTC(), EndAt: time.Now().UTC().Add(time.Hour),
		Report: json.RawMessage(large), CreatedAt: time.Now().UTC(),
	}}}
	raw, _ := json.Marshal(input)
	result, err := ConvertLegacy(raw)
	if err != nil {
		t.Fatal(err)
	}
	byKey := opsByKey(result.Ops)
	workout := decodeRecord[workoutDTO](t, byKey["workout_aaaaaaaa-aaaa-5aaa-8aaa-aaaaaaaaaaaa"])
	if workout.LegacyReportPart == nil || len(workout.LegacyReportPart.Keys) < 2 {
		t.Fatalf("large report was not sharded: %+v", workout.LegacyReportPart)
	}
	var rebuilt []byte
	for _, key := range workout.LegacyReportPart.Keys {
		op, ok := byKey[key]
		if !ok {
			t.Fatalf("missing part %s", key)
		}
		rebuilt = append(rebuilt, op.Value...)
	}
	if string(rebuilt) != large {
		t.Fatalf("report changed: got %d bytes want %d", len(rebuilt), len(large))
	}
}

func TestLegacyWeightRejectsImprecision(t *testing.T) {
	for _, weight := range []string{`42.371`, `"1e2"`, `-1`} {
		input := LegacyInput{Sets: []LegacySet{{
			ID: "dddddddd-dddd-5ddd-8ddd-dddddddddddd", ExerciseID: "e",
			Weight: json.RawMessage(weight), Reps: 3, At: time.Now().UTC(),
			Seq: 1, CreatedAt: time.Now().UTC(),
		}}}
		raw, _ := json.Marshal(input)
		if _, err := ConvertLegacy(raw); err == nil {
			t.Fatalf("weight %s accepted", weight)
		}
	}
}

func TestCardReceiptOutcomeUsesLegacyFactsForMigratedRetry(t *testing.T) {
	receipt := Receipt{
		CommandID: "legacyact_migrated", DraftID: "draft-1",
		Action: SettleSave, CardVersion: 9,
		LegacyClientMsgID: "client-msg-1", LegacyCardVersion: 4,
	}
	exactClick := CardAction{
		CommandID: "client-msg-1", Action: SettleSave, Version: 4, Declared: true,
	}
	if got := cardReceiptOutcome(receipt, exactClick); got.Outcome != CardOutcomeDone {
		t.Fatalf("exact pre-migration click = %q, want %q (result %+v)",
			got.Outcome, CardOutcomeDone, got)
	}
	wrongVersion := exactClick
	wrongVersion.Version = 9
	if got := cardReceiptOutcome(receipt, wrongVersion); got.Outcome != CardOutcomeAnswered {
		t.Fatalf("different card version = %q, want %q", got.Outcome, CardOutcomeAnswered)
	}
	wrongClient := exactClick
	wrongClient.CommandID = "client-msg-2"
	if got := cardReceiptOutcome(receipt, wrongClient); got.Outcome != CardOutcomeAnswered {
		t.Fatalf("different client message = %q, want %q", got.Outcome, CardOutcomeAnswered)
	}
	wrongAction := exactClick
	wrongAction.Action = SettleDiscard
	if got := cardReceiptOutcome(receipt, wrongAction); got.Outcome != CardOutcomeAnswered {
		t.Fatalf("different action = %q, want %q", got.Outcome, CardOutcomeAnswered)
	}
}

func TestLegacyReceiptCommandIDsAreDraftScoped(t *testing.T) {
	first := legacySettledDraft()
	second := legacySettledDraft()
	second.ID = "33333333-3333-5333-8333-333333333333"
	second.CardID = "health-strength-33333333-3333-5333-8333-333333333333"
	if first.Body == nil || second.Body == nil {
		t.Fatal("test drafts need settled bodies")
	}
	result, err := ConvertLegacy(mustLegacyJSON(t, LegacyInput{Drafts: []LegacyDraftRow{first, second}}))
	if err != nil {
		t.Fatalf("two drafts sharing client_msg_id collided: %v", err)
	}
	byKey := opsByKey(result.Ops)
	firstDraft := decodeRecord[draftDTO](t, byKey[draftRecordKey(DraftID(first.ID))])
	secondDraft := decodeRecord[draftDTO](t, byKey[draftRecordKey(DraftID(second.ID))])
	if firstDraft.SettlementCommand == "" || secondDraft.SettlementCommand == "" ||
		firstDraft.SettlementCommand == secondDraft.SettlementCommand {
		t.Fatalf("settlement commands not draft-scoped: %q / %q",
			firstDraft.SettlementCommand, secondDraft.SettlementCommand)
	}
	firstReceipt := decodeRecord[receiptDTO](t, byKey[receiptRecordKey(firstDraft.SettlementCommand)])
	secondReceipt := decodeRecord[receiptDTO](t, byKey[receiptRecordKey(secondDraft.SettlementCommand)])
	if firstReceipt.DraftID != firstDraft.ID || secondReceipt.DraftID != secondDraft.ID {
		t.Fatalf("receipts resolved to wrong drafts: %q/%q want %q/%q",
			firstReceipt.DraftID, secondReceipt.DraftID, firstDraft.ID, secondDraft.ID)
	}
	if firstReceipt.LegacyClientMsgID != "client-msg-1" || secondReceipt.LegacyClientMsgID != "client-msg-1" {
		t.Fatalf("original client ids not preserved: %q / %q",
			firstReceipt.LegacyClientMsgID, secondReceipt.LegacyClientMsgID)
	}
}

func mustLegacyJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func legacyOpenPlanDraft() LegacyDraftRow {
	created := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	return LegacyDraftRow{
		ID: "11111111-1111-5111-8111-111111111111", Kind: "plan", Status: "open", Revision: 2,
		Body:    json.RawMessage(`{"sets":[{"exercise":"bbbbbbbb-bbbb-5bbb-8bbb-bbbbbbbbbbbb","weight":40,"reps":5,"warmup":false}]}`),
		PlanDay: "2026-12-24", Conversation: "conv", MachineID: "machine",
		CardID: "health-strength-11111111-1111-5111-8111-111111111111", CardVersion: 2,
		CreatedAt: created, UpdatedAt: created,
	}
}

func legacySettledDraft() LegacyDraftRow {
	created := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	settled := time.Date(2026, 12, 20, 2, 0, 0, 0, time.UTC)
	return LegacyDraftRow{
		ID: "22222222-2222-5222-8222-222222222222", Kind: "sets", Status: "saved", Revision: 3,
		Body:         json.RawMessage(`{"sets":[{"exercise":"bbbbbbbb-bbbb-5bbb-8bbb-bbbbbbbbbbbb","weight":40,"reps":5}],"settled":{"action":"save","client_msg_id":"client-msg-1","version":4,"at":"2026-12-20T02:00:00Z"}}`),
		Conversation: "conv", MachineID: "machine", CardID: "health-strength-22222222-2222-5222-8222-222222222222",
		CardVersion: 4, CreatedAt: created, UpdatedAt: settled, SettledAt: &settled,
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
