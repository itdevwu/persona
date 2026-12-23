package strength

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

var recordNow = time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

type strengthRecordHub struct {
	mu      sync.Mutex
	seq     map[string]int64
	records map[string]map[string]wire.StorageRecord
	request uint64
}

func newStrengthRecordStore(t *testing.T) (*RecordStore, *strengthRecordHub, *ext.Hub) {
	t.Helper()
	hub := &strengthRecordHub{seq: map[string]int64{}, records: map[string]map[string]wire.StorageRecord{}}
	var sdkHub *ext.Hub
	program := ext.Program{
		ID: "strength-record-test", Version: "1.0.0",
		Init: func(_ context.Context, _ *ext.Init, h *ext.Hub) (map[string]any, error) {
			sdkHub = h
			return nil, nil
		},
	}
	manifest := []byte(`{"manifest_version":1,"id":"strength-record-test","name":"Strength record test","version":"1.0.0","engines":{"extension_protocol":1},"permissions":{"storage":{"records":["strength_exercises","strength_sets","strength_workouts","strength_plans","strength_drafts","strength_receipts"]}}}`)
	host := exttest.Start(t, manifest, exttest.Serve(t, program))
	host.Answer("storage.request", func(json.RawMessage) (any, error) {
		n := atomic.AddUint64(&hub.request, 1)
		return wire.StorageRequestResult{RequestID: fmt.Sprintf("%d:%020d", time.Now().UnixMilli(), n)}, nil
	})
	host.Answer("storage.records.get", hub.get)
	host.Answer("storage.records.scan", hub.scan)
	host.Answer("storage.records.commit", hub.commit)
	if sdkHub == nil {
		t.Fatal("initialize did not capture Hub")
	}
	return NewRecordStore(sdkHub), hub, sdkHub
}

func (h *strengthRecordHub) get(raw json.RawMessage) (any, error) {
	var p wire.RecordsGetParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	result := wire.RecordsGetResult{HighSeq: ext.RecordSequence(h.seq[p.Collection])}
	for _, key := range p.Keys {
		lookup := wire.RecordLookup{Key: key}
		if record, ok := h.records[p.Collection][key]; ok {
			lookup.Found = true
			copy := record
			lookup.Record = &copy
		}
		result.Results = append(result.Results, lookup)
	}
	result.Consumed = min(len(p.Keys), 2)
	return result, nil
}

func (h *strengthRecordHub) scan(raw json.RawMessage) (any, error) {
	var p wire.RecordsScanParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	type item struct {
		sortKey []byte
		record  wire.StorageRecord
	}
	items := make([]item, 0, len(h.records[p.Collection]))
	after, _ := strconv.ParseInt(p.AfterSeq, 10, 64)
	for key, record := range h.records[p.Collection] {
		seq, _ := strconv.ParseInt(record.Seq, 10, 64)
		if p.Order == "seq_asc" && seq <= after {
			continue
		}
		sortKey, _ := base64.StdEncoding.DecodeString(record.SortKeyB64)
		items = append(items, item{sortKey: append(append(sortKey, 0), key...), record: record})
	}
	sort.Slice(items, func(i, j int) bool {
		if p.Order == "seq_asc" {
			left, _ := strconv.ParseInt(items[i].record.Seq, 10, 64)
			right, _ := strconv.ParseInt(items[j].record.Seq, 10, 64)
			if left != right {
				return left < right
			}
		}
		return string(items[i].sortKey) < string(items[j].sortKey)
	})
	start := 0
	if p.Cursor != "" {
		start, _ = strconv.Atoi(p.Cursor)
	}
	if start > len(items) {
		start = len(items)
	}
	end := len(items)
	if p.Limit > 0 && start+p.Limit < end {
		end = start + p.Limit
	}
	if end-start > 2 {
		end = start + 2
	}
	result := wire.RecordsScanResult{HighSeq: ext.RecordSequence(h.seq[p.Collection]), HasMore: end < len(items)}
	for _, item := range items[start:end] {
		result.Records = append(result.Records, item.record)
	}
	if result.HasMore {
		result.NextCursor = strconv.Itoa(end)
	}
	return result, nil
}

func (h *strengthRecordHub) commit(raw json.RawMessage) (any, error) {
	var p wire.RecordsCommitParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, op := range p.Ops {
		expected, err := strconv.ParseInt(op.ExpectedRevision, 10, 64)
		if err != nil {
			return nil, err
		}
		current := int64(0)
		if record, ok := h.records[op.Collection][op.Key]; ok {
			current, _ = strconv.ParseInt(record.Seq, 10, 64)
		}
		if current != expected {
			return nil, &ext.Error{Code: "storage_conflict", Message: "revision mismatch"}
		}
	}
	for _, op := range p.Ops {
		if h.records[op.Collection] == nil {
			h.records[op.Collection] = map[string]wire.StorageRecord{}
		}
		h.seq[op.Collection]++
		seq := h.seq[op.Collection]
		switch op.Op {
		case "put":
			sortKey, data := "", ""
			if op.SortKeyB64 != nil {
				sortKey = *op.SortKeyB64
			}
			if op.DataB64 != nil {
				data = *op.DataB64
			}
			h.records[op.Collection][op.Key] = wire.StorageRecord{
				Key: op.Key, Revision: ext.RecordSequence(seq), Seq: ext.RecordSequence(seq),
				SortKeyB64: sortKey, DataB64: data,
			}
		case "remove":
			delete(h.records[op.Collection], op.Key)
		}
	}
	return wire.RecordsCommitResult{RequestID: p.RequestID, State: "committed", NextPart: p.PartCount}, nil
}

func recordTestExercise(t *testing.T, store *RecordStore, name string) Exercise {
	t.Helper()
	created, err := store.CreateExercise(context.Background(), ExerciseInput{
		Name: name, Aliases: []string{name + " alias"}, PrimaryMuscles: []string{"chest"},
		SecondaryMuscles: []string{"triceps"}, Equipment: "barbell", WeightRule: "add 2.5",
		Setting: "flat",
	}, recordNow)
	if err != nil {
		t.Fatalf("CreateExercise(%s): %v", name, err)
	}
	return created
}

func recordTestDraft(id string, kind DraftKind, card CardReference, body DraftBody) Draft {
	return Draft{
		ID: DraftID(id), Kind: kind, Status: DraftOpen, Revision: 1, Body: body, Card: card,
		CreatedAt: recordNow.Add(-time.Hour), UpdatedAt: recordNow.Add(-time.Hour),
	}
}

func TestRecordStoreExercisesAndDraftEditing(t *testing.T) {
	store, _, _ := newStrengthRecordStore(t)
	ctx := context.Background()
	created := recordTestExercise(t, store, "Bench Press")
	if created.ID == "" || !created.CreatedAt.Equal(recordNow) {
		t.Fatalf("unexpected created exercise: %+v", created)
	}
	if _, err := store.CreateExercise(ctx, ExerciseInput{Name: "bench press"}, recordNow); !errors.Is(err, ErrExerciseNameExists) {
		t.Fatalf("duplicate name error = %v", err)
	}
	got, err := store.Exercise(ctx, created.ID)
	if err != nil || got == nil {
		t.Fatalf("Exercise: %v %+v", err, got)
	}
	if got.Name != created.Name || len(got.Aliases) != 1 || len(got.PrimaryMuscles) != 1 ||
		len(got.SecondaryMuscles) != 1 || got.Equipment != "barbell" || got.WeightRule != "add 2.5" || got.Setting != "flat" {
		t.Fatalf("exercise DTO lost fields: %+v", got)
	}
	linked, err := store.LinkExerciseCatalog(ctx, created.ID, "", CatalogKey("bench"), recordNow)
	if err != nil || !linked {
		t.Fatalf("LinkExerciseCatalog: %v %v", linked, err)
	}
	if linked, err := store.LinkExerciseCatalog(ctx, created.ID, CatalogKey("other"), CatalogKey("x"), recordNow); err != nil || linked {
		t.Fatalf("CAS mismatch = %v %v", linked, err)
	}
	updated, err := store.UpdateExercise(ctx, created.ID, ExerciseInput{Name: "Flat Bench", Equipment: "dumbbell"}, recordNow.Add(time.Minute))
	if err != nil {
		t.Fatalf("UpdateExercise: %v", err)
	}
	if updated.CatalogKey != "bench" || !updated.CreatedAt.Equal(recordNow) {
		t.Fatalf("update lost catalog/created: %+v", updated)
	}
	if _, err := store.CreateExercise(ctx, ExerciseInput{Name: "Bench Press"}, recordNow); err != nil {
		t.Fatalf("old name should be free after rename: %v", err)
	}
	deleted, err := store.DeleteExercise(ctx, created.ID, recordNow.Add(2*time.Minute))
	if err != nil || deleted.DeletedAt == nil {
		t.Fatalf("DeleteExercise: %+v %v", deleted, err)
	}
	list, err := store.ListExercises(ctx, false)
	if err != nil || len(list) != 1 {
		t.Fatalf("active list = %+v, %v", list, err)
	}
	all, err := store.ListExercises(ctx, true)
	if err != nil || len(all) != 2 {
		t.Fatalf("all list = %+v, %v", all, err)
	}
	for _, exercise := range all {
		if exercise.ID == created.ID && exercise.CatalogKey != "bench" {
			t.Fatalf("deleted row lost catalog key: %+v", exercise)
		}
	}

	card := CardReference{ID: CardID("card-1"), ConversationID: "conv-1", MachineID: "mac-1", Version: 7, Revision: 1}
	draft := recordTestDraft("draft-edit", DraftWorkout, card, DraftBody{Sets: []DraftSet{
		{ExerciseID: created.ID, WeightKg: 80, Reps: 5},
		{ExerciseID: created.ID, WeightKg: 82.5, Reps: 3},
	}, Note: "first"})
	if _, err := store.CreateDraft(ctx, draft); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if found, err := store.DraftByCard(ctx, card.ID); err != nil || found == nil || found.ID != draft.ID {
		t.Fatalf("DraftByCard: %+v %v", found, err)
	}
	open, err := store.OpenDrafts(ctx)
	if err != nil || len(open) != 1 {
		t.Fatalf("OpenDrafts: %+v %v", open, err)
	}
	saved, err := store.SaveDraft(ctx, draft.ID, 1, DraftBody{Note: "second"}, recordNow.Add(time.Minute))
	if err != nil || saved.Revision != 2 || saved.Body.Note != "second" {
		t.Fatalf("SaveDraft: %+v %v", saved, err)
	}
	_, err = store.SaveDraft(ctx, draft.ID, 1, DraftBody{Note: "stale"}, recordNow)
	var conflict *DraftConflictError
	if !errors.As(err, &conflict) || conflict.Current.Revision != 2 || conflict.Settled {
		t.Fatalf("stale SaveDraft error = %v", err)
	}

	editDraft := recordTestDraft("draft-remove", DraftWorkout, card, DraftBody{Sets: []DraftSet{
		{ExerciseID: created.ID, Reps: 5}, {ExerciseID: created.ID, Reps: 4},
	}})
	if _, err := store.CreateDraft(ctx, editDraft); err != nil {
		t.Fatal(err)
	}
	removed, err := store.RemoveDraftSet(ctx, editDraft.ID, 1, 0, recordNow)
	if err != nil || removed.Revision != 2 || len(removed.Body.Sets) != 1 || removed.Body.Sets[0].Reps != 4 {
		t.Fatalf("RemoveDraftSet: %+v %v", removed, err)
	}
}

func TestRecordStoreSettlementReplayQueriesAndRestart(t *testing.T) {
	store, _, sdkHub := newStrengthRecordStore(t)
	ctx := context.Background()
	exercise := recordTestExercise(t, store, "Squat")
	at := recordNow.Add(-30 * time.Minute)
	card := CardReference{ID: CardID("card-settle"), ConversationID: "conv", MachineID: "machine", Version: 3, Revision: 1}
	draft := recordTestDraft("draft-settle", DraftWorkout, card, DraftBody{
		Sets: []DraftSet{{ExerciseID: exercise.ID, WeightKg: 100, Reps: 5, At: &at}}, Note: "leg day",
	})
	if _, err := store.CreateDraft(ctx, draft); err != nil {
		t.Fatal(err)
	}
	command := SettlementCommand{
		DraftID: draft.ID, CardID: card.ID, ConversationID: "conv", CommandID: CommandID("command-1"),
		Action: SettleSave, ExpectedRevision: 1, ExpectedCardVersion: 3, At: recordNow,
	}
	result, err := store.SettleDraft(ctx, command)
	if err != nil || result.Outcome != SettlementApplied || result.Receipt == nil {
		t.Fatalf("SettleDraft = %+v, %v", result, err)
	}
	if result.Receipt.WorkoutID == "" || len(result.Receipt.SetIDs) != 1 || len(result.Sets) != 1 || result.Sets[0].Seq <= 0 {
		t.Fatalf("settlement did not return records: %+v", result)
	}
	receipt, err := store.Receipt(ctx, command.CommandID)
	if err != nil || receipt == nil || receipt.DraftID != draft.ID || len(receipt.SetIDs) != 1 {
		t.Fatalf("Receipt = %+v, %v", receipt, err)
	}
	workout, err := store.Workout(ctx, receipt.WorkoutID)
	if err != nil || workout == nil || workout.Note != "leg day" {
		t.Fatalf("Workout = %+v, %v", workout, err)
	}
	between, err := store.WorkoutsBetween(ctx, recordNow.Add(-time.Hour), recordNow.Add(time.Hour), 10)
	if err != nil || len(between) != 1 {
		t.Fatalf("WorkoutsBetween = %+v, %v", between, err)
	}
	sets, err := store.ListSets(ctx, SetFilter{WorkoutID: receipt.WorkoutID, ActiveOnly: true, Limit: 1})
	if err != nil || len(sets) != 1 || sets[0].ID != receipt.SetIDs[0] {
		t.Fatalf("ListSets = %+v, %v", sets, err)
	}
	summary, err := store.Summary(ctx, recordNow.Add(-7*24*time.Hour))
	if err != nil || summary.Sets != 1 || summary.Workouts != 1 {
		t.Fatalf("Summary = %+v, %v", summary, err)
	}

	// A new adapter over the same hub is a process restart: all state is read
	// back from records, including the receipt and card fields.
	restarted := NewRecordStore(sdkHub)
	replayCommand := command
	replayCommand.ExpectedRevision = 999
	replay, err := restarted.SettleDraft(ctx, replayCommand)
	if err != nil || replay.Outcome != SettlementReplayed || replay.Receipt == nil || replay.Receipt.CommandID != command.CommandID {
		t.Fatalf("replay before version check = %+v, %v", replay, err)
	}
	if len(replay.Sets) != 1 || replay.Sets[0].Seq != result.Sets[0].Seq {
		t.Fatalf("replay sets = %+v, original %+v", replay.Sets, result.Sets)
	}
	conflictCommand := command
	conflictCommand.Action = SettleDiscard
	conflict, err := restarted.SettleDraft(ctx, conflictCommand)
	if err != nil || conflict.Outcome != SettlementCommandConflict || conflict.Receipt == nil {
		t.Fatalf("command conflict = %+v, %v", conflict, err)
	}

	planDay := recordNow.Add(24 * time.Hour)
	planDraft := recordTestDraft("draft-plan", DraftPlan, CardReference{ID: "card-plan"}, DraftBody{
		PlanEntries: []PlanEntry{{ExerciseID: exercise.ID, Sets: 3, Reps: 8}},
	})
	planDraft.PlanDay = &planDay
	if _, err := restarted.CreateDraft(ctx, planDraft); err != nil {
		t.Fatal(err)
	}
	planResult, err := restarted.SettleDraft(ctx, SettlementCommand{
		DraftID: planDraft.ID, CardID: "card-plan", CommandID: "command-plan", Action: SettleSave,
		ExpectedRevision: 1, At: recordNow,
	})
	if err != nil || planResult.Outcome != SettlementApplied || planResult.Receipt.PlanID == "" {
		t.Fatalf("plan settlement = %+v, %v", planResult, err)
	}
	plans, err := restarted.ListPlans(ctx)
	if err != nil || len(plans) != 1 || len(plans[0].Entries) != 1 || !plans[0].Day.Equal(planDay) {
		t.Fatalf("ListPlans = %+v, %v", plans, err)
	}

	staleDraft := recordTestDraft("draft-stale", DraftWorkout, CardReference{ID: "card-stale", Version: 9}, DraftBody{
		Sets: []DraftSet{{ExerciseID: exercise.ID, Reps: 5}},
	})
	if _, err := restarted.CreateDraft(ctx, staleDraft); err != nil {
		t.Fatal(err)
	}
	stale, err := restarted.SettleDraft(ctx, SettlementCommand{
		DraftID: staleDraft.ID, CardID: "card-stale", CommandID: "command-stale", Action: SettleDiscard,
		ExpectedRevision: 1, ExpectedCardVersion: 8, At: recordNow,
	})
	if err != nil || stale.Outcome != SettlementVersionMismatch || stale.Draft == nil {
		t.Fatalf("stale card version = %+v, %v", stale, err)
	}
	missing, err := restarted.SettleDraft(ctx, SettlementCommand{DraftID: "missing", CommandID: "missing-command"})
	if err != nil || missing.Outcome != SettlementNotFound {
		t.Fatalf("missing settlement = %+v, %v", missing, err)
	}
}

func TestRecordStoreSettleSaveDiscardRaceHasOneTerminal(t *testing.T) {
	store, _, _ := newStrengthRecordStore(t)
	ctx := context.Background()
	exercise := recordTestExercise(t, store, "Deadlift")
	draft := recordTestDraft("draft-race", DraftWorkout, CardReference{ID: "card-race"}, DraftBody{
		Sets: []DraftSet{{ExerciseID: exercise.ID, WeightKg: 140, Reps: 1}},
	})
	if _, err := store.CreateDraft(ctx, draft); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make([]SettlementResult, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, action := range []SettlementAction{SettleSave, SettleDiscard} {
		wg.Add(1)
		go func(i int, action SettlementAction) {
			defer wg.Done()
			<-start
			results[i], errs[i] = store.SettleDraft(ctx, SettlementCommand{
				DraftID: draft.ID, CardID: "card-race", CommandID: CommandID(fmt.Sprintf("race-%s", action)),
				Action: action, ExpectedRevision: 1, At: recordNow,
			})
		}(i, action)
	}
	close(start)
	wg.Wait()
	for i := range errs {
		if errs[i] != nil {
			t.Fatalf("settle %d: %v", i, errs[i])
		}
	}
	current, err := store.Draft(ctx, draft.ID)
	if err != nil || current == nil || !current.Status.Settled() || current.SettlementCommand == "" {
		t.Fatalf("terminal draft = %+v, %v", current, err)
	}
	receipt, err := store.Receipt(ctx, current.SettlementCommand)
	if err != nil || receipt == nil || receipt.Action == "" {
		t.Fatalf("winner receipt = %+v, %v", receipt, err)
	}
	sets, err := store.ListSets(ctx, SetFilter{DraftID: draft.ID})
	if err != nil {
		t.Fatal(err)
	}
	workout, err := store.WorkoutsBetween(ctx, recordNow.Add(-time.Hour), recordNow.Add(time.Hour), 0)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.Action == SettleSave {
		if current.Status != DraftSaved || len(sets) != 1 || len(workout) != 1 {
			t.Fatalf("save winner left inconsistent state: draft=%+v sets=%+v workouts=%+v", current, sets, workout)
		}
	} else {
		if current.Status != DraftDiscarded || len(sets) != 0 || len(workout) != 0 {
			t.Fatalf("discard winner left training records: draft=%+v sets=%+v workouts=%+v", current, sets, workout)
		}
	}
	for _, result := range results {
		if result.Receipt == nil {
			t.Fatalf("both racing outcomes should carry the winning receipt: %+v", result)
		}
		if result.Outcome != SettlementApplied && result.Outcome != SettlementAlreadySettled && result.Outcome != SettlementReplayed {
			t.Fatalf("unexpected race outcome %q", result.Outcome)
		}
	}
}

func TestRecordStoreNilHubUnavailable(t *testing.T) {
	var store *RecordStore
	if _, err := store.ListExercises(context.Background(), false); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nil store error = %v", err)
	}
	if _, err := store.SettleDraft(context.Background(), SettlementCommand{}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nil settle error = %v", err)
	}
}
