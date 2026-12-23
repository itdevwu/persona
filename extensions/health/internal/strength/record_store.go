package strength

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/recordio"
)

// Strength persists each aggregate as its own record. Collection partitioning
// and revisions belong to the host; keys, indexes and DTOs stay private here.
const (
	colExercises = "strength_exercises"
	colSets      = "strength_sets"
	colWorkouts  = "strength_workouts"
	colPlans     = "strength_plans"
	colDrafts    = "strength_drafts"
	colReceipts  = "strength_receipts"

	exerciseKeyPrefix = "ex_"
	nameIndexPrefix   = "name_"
	setKeyPrefix      = "set_"
	workoutKeyPrefix  = "workout_"
	planKeyPrefix     = "plan_"
	draftKeyPrefix    = "draft_"
	receiptKeyPrefix  = "receipt_"

	recordCASAttempts = 6
)

// RecordStore is the production Store backed by structured records. It never
// keeps a process-local copy: a restart reads the same committed aggregates.
type RecordStore struct{ hub *ext.Hub }

// NewRecordStore constructs a Strength store over an authorized Hub. Callers
// check storage_records and the six exact collection grants first.
func NewRecordStore(hub *ext.Hub) *RecordStore { return &RecordStore{hub: hub} }

var _ Store = (*RecordStore)(nil)

type exerciseDTO struct {
	ID               ExerciseID `json:"id"`
	Name             string     `json:"name"`
	Aliases          []string   `json:"aliases,omitempty"`
	PrimaryMuscles   []string   `json:"primary_muscles,omitempty"`
	SecondaryMuscles []string   `json:"secondary_muscles,omitempty"`
	Equipment        string     `json:"equipment"`
	WeightRule       string     `json:"weight_rule"`
	Setting          string     `json:"setting"`
	CatalogKey       CatalogKey `json:"catalog_key,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	DeletedAt        *time.Time `json:"deleted_at,omitempty"`
}

type setDTO struct {
	ID         SetID      `json:"id"`
	ExerciseID ExerciseID `json:"exercise_id"`
	WeightKg   float64    `json:"weight_kg"`
	// WeightHundredths is the exact numeric(6,2) source value for migrated
	// rows. It is omitted from ordinary writes, whose float is validated to
	// the same precision.
	WeightHundredths *int64     `json:"weight_hundredths,omitempty"`
	Reps             int        `json:"reps"`
	Warmup           bool       `json:"warmup"`
	At               time.Time  `json:"at"`
	WorkoutID        WorkoutID  `json:"workout_id,omitempty"`
	DraftID          DraftID    `json:"draft_id,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	DeletedAt        *time.Time `json:"deleted_at,omitempty"`
}

type workoutDTO struct {
	ID        WorkoutID `json:"id"`
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"`
	Note      string    `json:"note"`
	CreatedAt time.Time `json:"created_at"`
	// LegacyReport preserves the complete old health_strength_workouts.report
	// object. Large reports are content-addressed parts in the same collection.
	LegacyReport     json.RawMessage    `json:"legacy_report,omitempty"`
	LegacyReportPart *legacyReportParts `json:"legacy_report_part,omitempty"`
}

type planEntryDTO struct {
	ExerciseID ExerciseID `json:"exercise_id"`
	Sets       int        `json:"sets"`
	Reps       int        `json:"reps"`
}

type planDTO struct {
	ID        PlanID         `json:"id"`
	Day       time.Time      `json:"day"`
	Entries   []planEntryDTO `json:"entries"`
	Revision  int64          `json:"revision"`
	UpdatedAt time.Time      `json:"updated_at"`
}

type draftSetDTO struct {
	ExerciseID       ExerciseID `json:"exercise_id"`
	WeightKg         float64    `json:"weight_kg"`
	WeightHundredths *int64     `json:"weight_hundredths,omitempty"`
	Reps             int        `json:"reps"`
	Warmup           bool       `json:"warmup"`
	At               *time.Time `json:"at,omitempty"`
}

type draftBodyDTO struct {
	Sets        []draftSetDTO  `json:"sets,omitempty"`
	PlanEntries []planEntryDTO `json:"plan_entries,omitempty"`
	Note        string         `json:"note"`
}

type cardDTO struct {
	ID             CardID `json:"id"`
	ConversationID string `json:"conversation_id"`
	MachineID      string `json:"machine_id"`
	Version        int64  `json:"version"`
	Revision       int64  `json:"revision"`
}

type draftDTO struct {
	ID                DraftID      `json:"id"`
	Kind              DraftKind    `json:"kind"`
	Status            DraftStatus  `json:"status"`
	Revision          int64        `json:"revision"`
	Body              draftBodyDTO `json:"body"`
	PlanDay           *time.Time   `json:"plan_day,omitempty"`
	Card              cardDTO      `json:"card"`
	WorkoutID         WorkoutID    `json:"workout_id,omitempty"`
	CreatedAt         time.Time    `json:"created_at"`
	UpdatedAt         time.Time    `json:"updated_at"`
	SettledAt         *time.Time   `json:"settled_at,omitempty"`
	SettlementCommand CommandID    `json:"settlement_command,omitempty"`
	// Legacy is present only for rows converted from the old module. It keeps
	// the original kind, civil plan day and body for narrow compatibility.
	Legacy *LegacyDraft `json:"legacy,omitempty"`
}

// LegacyDraft is the restricted compatibility payload for an old card.
type LegacyDraft struct {
	Kind    string            `json:"kind"`
	PlanDay string            `json:"plan_day,omitempty"`
	Open    bool              `json:"open,omitempty"`
	Body    json.RawMessage   `json:"body,omitempty"`
	Settled *LegacySettlement `json:"settled,omitempty"`
}

// LegacySettlement is the old body.settled receipt facts.
type LegacySettlement struct {
	Action      string    `json:"action"`
	ClientMsgID string    `json:"client_msg_id"`
	Version     int64     `json:"version"`
	At          time.Time `json:"at"`
}

type receiptDTO struct {
	CommandID     CommandID        `json:"command_id"`
	DraftID       DraftID          `json:"draft_id"`
	Action        SettlementAction `json:"action"`
	CardID        CardID           `json:"card_id"`
	CardVersion   int64            `json:"card_version"`
	DraftRevision int64            `json:"draft_revision"`
	WorkoutID     WorkoutID        `json:"workout_id,omitempty"`
	PlanID        PlanID           `json:"plan_id,omitempty"`
	SetIDs        []SetID          `json:"set_ids,omitempty"`
	At            time.Time        `json:"at"`
	// Original card-action facts retained separately from the deterministic
	// migration command id.
	LegacyClientMsgID string `json:"legacy_client_msg_id,omitempty"`
	LegacyCardVersion int64  `json:"legacy_card_version,omitempty"`
}

func (s *RecordStore) ready() error {
	if s == nil || s.hub == nil {
		return ErrUnavailable
	}
	return nil
}

func exerciseRecordKey(id ExerciseID) string { return exerciseKeyPrefix + string(id) }
func setRecordKey(id SetID) string           { return setKeyPrefix + string(id) }
func workoutRecordKey(id WorkoutID) string   { return workoutKeyPrefix + string(id) }
func planRecordKey(id PlanID) string         { return planKeyPrefix + string(id) }
func draftRecordKey(id DraftID) string       { return draftKeyPrefix + string(id) }
func receiptRecordKey(id CommandID) string   { return receiptKeyPrefix + string(id) }

func exerciseNameKey(name string) string {
	normalized := strings.ToLower(strings.TrimSpace(name))
	sum := sha256.Sum256([]byte(normalized))
	return nameIndexPrefix + hex.EncodeToString(sum[:])
}

func decodeJSON[T any](record recordio.Record) (T, error) {
	var value T
	if err := json.Unmarshal(record.Data, &value); err != nil {
		return value, err
	}
	return value, nil
}

func exerciseToDTO(exercise Exercise) exerciseDTO {
	return exerciseDTO{
		ID: exercise.ID, Name: exercise.Name, Aliases: exercise.Aliases,
		PrimaryMuscles: exercise.PrimaryMuscles, SecondaryMuscles: exercise.SecondaryMuscles,
		Equipment: exercise.Equipment, WeightRule: exercise.WeightRule, Setting: exercise.Setting,
		CatalogKey: exercise.CatalogKey, CreatedAt: exercise.CreatedAt, UpdatedAt: exercise.UpdatedAt,
		DeletedAt: exercise.DeletedAt,
	}
}

func exerciseFromDTO(dto exerciseDTO) Exercise {
	return Exercise{
		ID: dto.ID, Name: dto.Name, Aliases: dto.Aliases,
		PrimaryMuscles: dto.PrimaryMuscles, SecondaryMuscles: dto.SecondaryMuscles,
		Equipment: dto.Equipment, WeightRule: dto.WeightRule, Setting: dto.Setting,
		CatalogKey: dto.CatalogKey, CreatedAt: dto.CreatedAt, UpdatedAt: dto.UpdatedAt,
		DeletedAt: dto.DeletedAt,
	}
}

func setToDTO(set Set) setDTO {
	return setDTO{
		ID: set.ID, ExerciseID: set.ExerciseID, WeightKg: set.WeightKg,
		WeightHundredths: set.WeightHundredths, Reps: set.Reps,
		Warmup: set.Warmup, At: set.At, WorkoutID: set.WorkoutID, DraftID: set.DraftID,
		CreatedAt: set.CreatedAt, DeletedAt: set.DeletedAt,
	}
}

func setFromDTO(dto setDTO, seq int64) Set {
	return Set{
		ID: dto.ID, ExerciseID: dto.ExerciseID, WeightKg: dto.WeightKg,
		WeightHundredths: dto.WeightHundredths, Reps: dto.Reps,
		Warmup: dto.Warmup, At: dto.At, WorkoutID: dto.WorkoutID, DraftID: dto.DraftID,
		Seq: seq, CreatedAt: dto.CreatedAt, DeletedAt: dto.DeletedAt,
	}
}

func planEntriesToDTO(entries []PlanEntry) []planEntryDTO {
	out := make([]planEntryDTO, len(entries))
	for i, entry := range entries {
		out[i] = planEntryDTO{ExerciseID: entry.ExerciseID, Sets: entry.Sets, Reps: entry.Reps}
	}
	return out
}

func planEntriesFromDTO(entries []planEntryDTO) []PlanEntry {
	out := make([]PlanEntry, len(entries))
	for i, entry := range entries {
		out[i] = PlanEntry{ExerciseID: entry.ExerciseID, Sets: entry.Sets, Reps: entry.Reps}
	}
	return out
}

func draftToDTO(draft Draft) draftDTO {
	body := draftBodyDTO{Note: draft.Body.Note, PlanEntries: planEntriesToDTO(draft.Body.PlanEntries)}
	body.Sets = make([]draftSetDTO, len(draft.Body.Sets))
	for i, row := range draft.Body.Sets {
		body.Sets[i] = draftSetDTO{
			ExerciseID: row.ExerciseID, WeightKg: row.WeightKg,
			WeightHundredths: row.WeightHundredths, Reps: row.Reps,
			Warmup: row.Warmup, At: row.At,
		}
	}
	return draftDTO{
		ID: draft.ID, Kind: draft.Kind, Status: draft.Status, Revision: draft.Revision,
		Body: body, PlanDay: draft.PlanDay,
		Card: cardDTO{
			ID: draft.Card.ID, ConversationID: draft.Card.ConversationID,
			MachineID: draft.Card.MachineID, Version: draft.Card.Version, Revision: draft.Card.Revision,
		},
		WorkoutID: draft.WorkoutID, CreatedAt: draft.CreatedAt, UpdatedAt: draft.UpdatedAt,
		SettledAt: draft.SettledAt, SettlementCommand: draft.SettlementCommand,
		Legacy: draft.Legacy,
	}
}

func draftFromDTO(dto draftDTO) Draft {
	draft := Draft{
		ID: dto.ID, Kind: dto.Kind, Status: dto.Status, Revision: dto.Revision,
		PlanDay: dto.PlanDay,
		Card: CardReference{
			ID: dto.Card.ID, ConversationID: dto.Card.ConversationID,
			MachineID: dto.Card.MachineID, Version: dto.Card.Version, Revision: dto.Card.Revision,
		},
		WorkoutID: dto.WorkoutID, CreatedAt: dto.CreatedAt, UpdatedAt: dto.UpdatedAt,
		SettledAt: dto.SettledAt, SettlementCommand: dto.SettlementCommand,
		Legacy: dto.Legacy,
	}
	draft.Body.Note = dto.Body.Note
	draft.Body.PlanEntries = planEntriesFromDTO(dto.Body.PlanEntries)
	draft.Body.Sets = make([]DraftSet, len(dto.Body.Sets))
	for i, row := range dto.Body.Sets {
		draft.Body.Sets[i] = DraftSet{
			ExerciseID: row.ExerciseID, WeightKg: row.WeightKg,
			WeightHundredths: row.WeightHundredths, Reps: row.Reps,
			Warmup: row.Warmup, At: row.At,
		}
	}
	return draft
}

func receiptToDTO(receipt Receipt) receiptDTO {
	return receiptDTO{
		CommandID: receipt.CommandID, DraftID: receipt.DraftID, Action: receipt.Action,
		CardID: receipt.CardID, CardVersion: receipt.CardVersion, DraftRevision: receipt.DraftRevision,
		WorkoutID: receipt.WorkoutID, PlanID: receipt.PlanID, SetIDs: receipt.SetIDs, At: receipt.At,
		LegacyClientMsgID: receipt.LegacyClientMsgID, LegacyCardVersion: receipt.LegacyCardVersion,
	}
}

func receiptFromDTO(dto receiptDTO) Receipt {
	return Receipt{
		CommandID: dto.CommandID, DraftID: dto.DraftID, Action: dto.Action,
		CardID: dto.CardID, CardVersion: dto.CardVersion, DraftRevision: dto.DraftRevision,
		WorkoutID: dto.WorkoutID, PlanID: dto.PlanID, SetIDs: dto.SetIDs, At: dto.At,
		LegacyClientMsgID: dto.LegacyClientMsgID, LegacyCardVersion: dto.LegacyCardVersion,
	}
}

func (s *RecordStore) exercise(ctx context.Context, id ExerciseID) (Exercise, recordio.Record, bool, error) {
	record, found, err := recordio.Get(ctx, s.hub, colExercises, exerciseRecordKey(id))
	if err != nil || !found {
		return Exercise{}, record, found, err
	}
	dto, err := decodeJSON[exerciseDTO](record)
	if err != nil {
		return Exercise{}, record, false, err
	}
	return exerciseFromDTO(dto), record, true, nil
}

func (s *RecordStore) ListExercises(ctx context.Context, includeDeleted bool) ([]Exercise, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	records, _, err := recordio.Scan(ctx, s.hub, wire.RecordsScanParams{Collection: colExercises, Order: "sort_asc"})
	if err != nil {
		return nil, err
	}
	out := make([]Exercise, 0, len(records))
	for _, record := range records {
		if !strings.HasPrefix(record.Key, exerciseKeyPrefix) {
			continue
		}
		dto, err := decodeJSON[exerciseDTO](record)
		if err != nil {
			return nil, err
		}
		exercise := exerciseFromDTO(dto)
		if !includeDeleted && exercise.DeletedAt != nil {
			continue
		}
		out = append(out, exercise)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.Before(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (s *RecordStore) Exercise(ctx context.Context, id ExerciseID) (*Exercise, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	exercise, _, found, err := s.exercise(ctx, id)
	if err != nil || !found {
		return nil, err
	}
	return &exercise, nil
}

func (s *RecordStore) CreateExercise(ctx context.Context, input ExerciseInput, at time.Time) (Exercise, error) {
	if err := s.ready(); err != nil {
		return Exercise{}, err
	}
	nameKey := exerciseNameKey(input.Name)
	for attempt := 0; attempt < recordCASAttempts; attempt++ {
		_, found, err := recordio.Get(ctx, s.hub, colExercises, nameKey)
		if err != nil {
			return Exercise{}, err
		}
		if found {
			return Exercise{}, ErrExerciseNameExists
		}
		exercise := Exercise{
			ID: ExerciseID(newOpaqueID("ex")), Name: input.Name, Aliases: input.Aliases,
			PrimaryMuscles: input.PrimaryMuscles, SecondaryMuscles: input.SecondaryMuscles,
			Equipment: input.Equipment, WeightRule: input.WeightRule, Setting: input.Setting,
			CreatedAt: at, UpdatedAt: at,
		}
		exerciseOp, err := recordio.PutJSON(colExercises, exerciseRecordKey(exercise.ID), 0, []byte(exerciseRecordKey(exercise.ID)), exerciseToDTO(exercise))
		if err != nil {
			return Exercise{}, err
		}
		indexOp, err := recordio.PutRaw(colExercises, nameKey, 0, []byte(nameKey), []byte(exercise.ID))
		if err != nil {
			return Exercise{}, err
		}
		if err := recordio.Commit(ctx, s.hub, []wire.RecordOperation{exerciseOp, indexOp}); err != nil {
			if recordio.IsConflict(err) {
				if _, found, readErr := recordio.Get(ctx, s.hub, colExercises, nameKey); readErr == nil && found {
					return Exercise{}, ErrExerciseNameExists
				}
				continue
			}
			return Exercise{}, err
		}
		return exercise, nil
	}
	return Exercise{}, ErrUnavailable
}

func (s *RecordStore) UpdateExercise(ctx context.Context, id ExerciseID, input ExerciseInput, at time.Time) (Exercise, error) {
	if err := s.ready(); err != nil {
		return Exercise{}, err
	}
	for attempt := 0; attempt < recordCASAttempts; attempt++ {
		current, record, found, err := s.exercise(ctx, id)
		if err != nil {
			return Exercise{}, err
		}
		if !found || current.DeletedAt != nil {
			return Exercise{}, ErrNotFound
		}
		oldNameKey := exerciseNameKey(current.Name)
		newNameKey := exerciseNameKey(input.Name)
		var newIndex recordio.Record
		var newIndexFound bool
		if newNameKey != oldNameKey {
			newIndex, newIndexFound, err = recordio.Get(ctx, s.hub, colExercises, newNameKey)
			if err != nil {
				return Exercise{}, err
			}
			if newIndexFound && string(newIndex.Data) != string(id) {
				return Exercise{}, ErrExerciseNameExists
			}
		}
		next := Exercise{
			ID: id, Name: input.Name, Aliases: input.Aliases,
			PrimaryMuscles: input.PrimaryMuscles, SecondaryMuscles: input.SecondaryMuscles,
			Equipment: input.Equipment, WeightRule: input.WeightRule, Setting: input.Setting,
			CatalogKey: current.CatalogKey, CreatedAt: current.CreatedAt, UpdatedAt: at,
		}
		exerciseOp, err := recordio.PutJSON(colExercises, exerciseRecordKey(id), record.Seq, []byte(exerciseRecordKey(id)), exerciseToDTO(next))
		if err != nil {
			return Exercise{}, err
		}
		ops := []wire.RecordOperation{exerciseOp}
		if newNameKey != oldNameKey {
			if !newIndexFound {
				indexOp, err := recordio.PutRaw(colExercises, newNameKey, 0, []byte(newNameKey), []byte(id))
				if err != nil {
					return Exercise{}, err
				}
				ops = append(ops, indexOp)
			}
			if oldIndex, oldFound, err := recordio.Get(ctx, s.hub, colExercises, oldNameKey); err != nil {
				return Exercise{}, err
			} else if oldFound && string(oldIndex.Data) == string(id) {
				ops = append(ops, recordio.Remove(colExercises, oldNameKey, oldIndex.Seq))
			}
		}
		if err := recordio.Commit(ctx, s.hub, ops); err != nil {
			if recordio.IsConflict(err) {
				continue
			}
			return Exercise{}, err
		}
		return next, nil
	}
	return Exercise{}, ErrUnavailable
}

func (s *RecordStore) DeleteExercise(ctx context.Context, id ExerciseID, at time.Time) (Exercise, error) {
	if err := s.ready(); err != nil {
		return Exercise{}, err
	}
	for attempt := 0; attempt < recordCASAttempts; attempt++ {
		current, record, found, err := s.exercise(ctx, id)
		if err != nil {
			return Exercise{}, err
		}
		if !found {
			return Exercise{}, ErrNotFound
		}
		if current.DeletedAt != nil {
			return current, nil
		}
		deleted := at
		current.DeletedAt = &deleted
		current.UpdatedAt = at
		exerciseOp, err := recordio.PutJSON(colExercises, exerciseRecordKey(id), record.Seq, []byte(exerciseRecordKey(id)), exerciseToDTO(current))
		if err != nil {
			return Exercise{}, err
		}
		ops := []wire.RecordOperation{exerciseOp}
		nameKey := exerciseNameKey(current.Name)
		if index, ok, err := recordio.Get(ctx, s.hub, colExercises, nameKey); err != nil {
			return Exercise{}, err
		} else if ok && string(index.Data) == string(id) {
			ops = append(ops, recordio.Remove(colExercises, nameKey, index.Seq))
		}
		if err := recordio.Commit(ctx, s.hub, ops); err != nil {
			if recordio.IsConflict(err) {
				continue
			}
			return Exercise{}, err
		}
		return current, nil
	}
	return Exercise{}, ErrUnavailable
}

func (s *RecordStore) LinkExerciseCatalog(ctx context.Context, id ExerciseID, expected, next CatalogKey, at time.Time) (bool, error) {
	if err := s.ready(); err != nil {
		return false, err
	}
	for attempt := 0; attempt < recordCASAttempts; attempt++ {
		current, record, found, err := s.exercise(ctx, id)
		if err != nil {
			return false, err
		}
		if !found || current.DeletedAt != nil {
			return false, ErrNotFound
		}
		if current.CatalogKey != expected {
			return false, nil
		}
		current.CatalogKey = next
		current.UpdatedAt = at
		op, err := recordio.PutJSON(colExercises, exerciseRecordKey(id), record.Seq, []byte(exerciseRecordKey(id)), exerciseToDTO(current))
		if err != nil {
			return false, err
		}
		if err := recordio.Commit(ctx, s.hub, []wire.RecordOperation{op}); err != nil {
			if recordio.IsConflict(err) {
				continue
			}
			return false, err
		}
		return true, nil
	}
	return false, ErrUnavailable
}

func (s *RecordStore) ListSets(ctx context.Context, filter SetFilter) ([]Set, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	records, _, err := recordio.Scan(ctx, s.hub, wire.RecordsScanParams{Collection: colSets, Order: "sort_asc"})
	if err != nil {
		return nil, err
	}
	out := make([]Set, 0, len(records))
	for _, record := range records {
		dto, err := decodeJSON[setDTO](record)
		if err != nil {
			return nil, err
		}
		set := setFromDTO(dto, record.Seq)
		if filter.ActiveOnly && set.DeletedAt != nil {
			continue
		}
		if filter.ExerciseID != "" && set.ExerciseID != filter.ExerciseID {
			continue
		}
		if filter.WorkoutID != "" && set.WorkoutID != filter.WorkoutID {
			continue
		}
		if filter.DraftID != "" && set.DraftID != filter.DraftID {
			continue
		}
		if !filter.From.IsZero() && set.At.Before(filter.From) {
			continue
		}
		if !filter.Until.IsZero() && !set.At.Before(filter.Until) {
			continue
		}
		out = append(out, set)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].At.Equal(out[j].At) {
			return out[i].Seq < out[j].Seq
		}
		return out[i].At.Before(out[j].At)
	})
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[len(out)-filter.Limit:]
	}
	return out, nil
}

func (s *RecordStore) WorkoutsBetween(ctx context.Context, from, until time.Time, limit int) ([]Workout, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	records, _, err := recordio.Scan(ctx, s.hub, wire.RecordsScanParams{Collection: colWorkouts, Order: "sort_asc"})
	if err != nil {
		return nil, err
	}
	out := []Workout{}
	for _, record := range records {
		if !strings.HasPrefix(record.Key, workoutKeyPrefix) {
			continue // legacy report part
		}
		dto, err := decodeJSON[workoutDTO](record)
		if err != nil {
			return nil, err
		}
		if !dto.Start.Before(from) && dto.Start.Before(until) {
			out = append(out, Workout{ID: dto.ID, Start: dto.Start, End: dto.End, Note: dto.Note, CreatedAt: dto.CreatedAt})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start.After(out[j].Start) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *RecordStore) Workout(ctx context.Context, id WorkoutID) (*Workout, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	record, found, err := recordio.Get(ctx, s.hub, colWorkouts, workoutRecordKey(id))
	if err != nil || !found {
		return nil, err
	}
	dto, err := decodeJSON[workoutDTO](record)
	if err != nil {
		return nil, err
	}
	return &Workout{ID: dto.ID, Start: dto.Start, End: dto.End, Note: dto.Note, CreatedAt: dto.CreatedAt}, nil
}

func (s *RecordStore) ListPlans(ctx context.Context) ([]Plan, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	records, _, err := recordio.Scan(ctx, s.hub, wire.RecordsScanParams{Collection: colPlans, Order: "sort_asc"})
	if err != nil {
		return nil, err
	}
	out := make([]Plan, 0, len(records))
	for _, record := range records {
		dto, err := decodeJSON[planDTO](record)
		if err != nil {
			return nil, err
		}
		out = append(out, Plan{
			ID: dto.ID, Day: dto.Day, Entries: planEntriesFromDTO(dto.Entries),
			Revision: dto.Revision, UpdatedAt: dto.UpdatedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Day.After(out[j].Day) })
	return out, nil
}

func (s *RecordStore) Summary(ctx context.Context, since time.Time) (Summary, error) {
	sets, err := s.ListSets(ctx, SetFilter{})
	if err != nil {
		return Summary{}, err
	}
	workouts := map[WorkoutID]bool{}
	summary := Summary{}
	for _, set := range sets {
		if set.DeletedAt != nil || set.At.Before(since) {
			continue
		}
		summary.Sets++
		if set.WorkoutID != "" {
			workouts[set.WorkoutID] = true
		}
	}
	summary.Workouts = len(workouts)
	return summary, nil
}

func (s *RecordStore) draft(ctx context.Context, id DraftID) (Draft, recordio.Record, bool, error) {
	record, found, err := recordio.Get(ctx, s.hub, colDrafts, draftRecordKey(id))
	if err != nil || !found {
		return Draft{}, record, found, err
	}
	dto, err := decodeJSON[draftDTO](record)
	if err != nil {
		return Draft{}, record, false, err
	}
	return draftFromDTO(dto), record, true, nil
}

func (s *RecordStore) Draft(ctx context.Context, id DraftID) (*Draft, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	draft, _, found, err := s.draft(ctx, id)
	if err != nil || !found {
		return nil, err
	}
	return recordDraftPtr(draft), nil
}

func (s *RecordStore) DraftByCard(ctx context.Context, cardID CardID) (*Draft, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	records, _, err := recordio.Scan(ctx, s.hub, wire.RecordsScanParams{Collection: colDrafts, Order: "sort_asc"})
	if err != nil {
		return nil, err
	}
	for _, record := range records {
		dto, err := decodeJSON[draftDTO](record)
		if err != nil {
			return nil, err
		}
		if dto.Card.ID == cardID {
			draft := draftFromDTO(dto)
			return &draft, nil
		}
	}
	return nil, nil
}

func (s *RecordStore) OpenDrafts(ctx context.Context) ([]Draft, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	records, _, err := recordio.Scan(ctx, s.hub, wire.RecordsScanParams{Collection: colDrafts, Order: "sort_asc"})
	if err != nil {
		return nil, err
	}
	out := []Draft{}
	for _, record := range records {
		dto, err := decodeJSON[draftDTO](record)
		if err != nil {
			return nil, err
		}
		if dto.Status == DraftOpen {
			out = append(out, draftFromDTO(dto))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, nil
}

func (s *RecordStore) CreateDraft(ctx context.Context, draft Draft) (Draft, error) {
	if err := s.ready(); err != nil {
		return Draft{}, err
	}
	if draft.ID == "" {
		draft.ID = DraftID(newOpaqueID("draft"))
	}
	if draft.Revision == 0 {
		draft.Revision = 1
	}
	if draft.Status == "" {
		draft.Status = DraftOpen
	}
	existing, _, err := recordio.Get(ctx, s.hub, colDrafts, draftRecordKey(draft.ID))
	if err != nil {
		return Draft{}, err
	}
	expected := existing.Seq
	op, err := recordio.PutJSON(colDrafts, draftRecordKey(draft.ID), expected, []byte(draftRecordKey(draft.ID)), draftToDTO(draft))
	if err != nil {
		return Draft{}, err
	}
	if err := recordio.Commit(ctx, s.hub, []wire.RecordOperation{op}); err != nil {
		return Draft{}, err
	}
	return cloneDraft(draft), nil
}

func (s *RecordStore) SaveDraft(ctx context.Context, id DraftID, expected int64, body DraftBody, at time.Time) (Draft, error) {
	if err := s.ready(); err != nil {
		return Draft{}, err
	}
	for attempt := 0; attempt < recordCASAttempts; attempt++ {
		draft, record, found, err := s.draft(ctx, id)
		if err != nil {
			return Draft{}, err
		}
		if !found {
			return Draft{}, ErrDraftNotFound
		}
		if draft.Status != DraftOpen {
			current := cloneDraft(draft)
			return current, &DraftConflictError{Current: current, Settled: true}
		}
		if draft.Revision != expected {
			current := cloneDraft(draft)
			return current, &DraftConflictError{Current: current}
		}
		draft.Body = cloneDraft(Draft{Body: body}).Body
		draft.Revision++
		draft.UpdatedAt = at
		op, err := recordio.PutJSON(colDrafts, draftRecordKey(id), record.Seq, []byte(draftRecordKey(id)), draftToDTO(draft))
		if err != nil {
			return Draft{}, err
		}
		if err := recordio.Commit(ctx, s.hub, []wire.RecordOperation{op}); err != nil {
			if recordio.IsConflict(err) {
				continue
			}
			return Draft{}, err
		}
		return cloneDraft(draft), nil
	}
	return Draft{}, ErrUnavailable
}

func (s *RecordStore) RemoveDraftSet(ctx context.Context, id DraftID, expected int64, index int, at time.Time) (Draft, error) {
	if err := s.ready(); err != nil {
		return Draft{}, err
	}
	for attempt := 0; attempt < recordCASAttempts; attempt++ {
		draft, record, found, err := s.draft(ctx, id)
		if err != nil {
			return Draft{}, err
		}
		if !found {
			return Draft{}, ErrDraftNotFound
		}
		if draft.Status != DraftOpen {
			current := cloneDraft(draft)
			return current, &DraftConflictError{Current: current, Settled: true}
		}
		if draft.Revision != expected {
			current := cloneDraft(draft)
			return current, &DraftConflictError{Current: current}
		}
		if draft.Kind != DraftWorkout || index < 0 || index >= len(draft.Body.Sets) {
			return Draft{}, ErrInvalidDraft
		}
		sets := append([]DraftSet(nil), draft.Body.Sets...)
		draft.Body.Sets = append(sets[:index], sets[index+1:]...)
		draft.Revision++
		draft.UpdatedAt = at
		op, err := recordio.PutJSON(colDrafts, draftRecordKey(id), record.Seq, []byte(draftRecordKey(id)), draftToDTO(draft))
		if err != nil {
			return Draft{}, err
		}
		if err := recordio.Commit(ctx, s.hub, []wire.RecordOperation{op}); err != nil {
			if recordio.IsConflict(err) {
				continue
			}
			return Draft{}, err
		}
		return cloneDraft(draft), nil
	}
	return Draft{}, ErrUnavailable
}

func (s *RecordStore) receipt(ctx context.Context, commandID CommandID) (Receipt, bool, error) {
	if commandID == "" {
		return Receipt{}, false, nil
	}
	record, found, err := recordio.Get(ctx, s.hub, colReceipts, receiptRecordKey(commandID))
	if err != nil || !found {
		return Receipt{}, found, err
	}
	dto, err := decodeJSON[receiptDTO](record)
	if err != nil {
		return Receipt{}, false, err
	}
	return receiptFromDTO(dto), true, nil
}

func (s *RecordStore) Receipt(ctx context.Context, commandID CommandID) (*Receipt, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	receipt, found, err := s.receipt(ctx, commandID)
	if err != nil || !found {
		return nil, err
	}
	return cloneReceipt(&receipt), nil
}

func (s *RecordStore) setsForReceipt(ctx context.Context, receipt Receipt) ([]Set, error) {
	if len(receipt.SetIDs) == 0 {
		return []Set{}, nil
	}
	keys := make([]string, len(receipt.SetIDs))
	for i, id := range receipt.SetIDs {
		keys[i] = setRecordKey(id)
	}
	records, err := recordio.GetMany(ctx, s.hub, colSets, keys)
	if err != nil {
		return nil, err
	}
	out := make([]Set, 0, len(receipt.SetIDs))
	for _, id := range receipt.SetIDs {
		record, ok := records[setRecordKey(id)]
		if !ok {
			continue
		}
		dto, err := decodeJSON[setDTO](record)
		if err != nil {
			return nil, err
		}
		out = append(out, setFromDTO(dto, record.Seq))
	}
	return out, nil
}

func (s *RecordStore) receiptOutcome(ctx context.Context, command SettlementCommand, receipt Receipt) (SettlementResult, error) {
	draft, _, _, err := s.draft(ctx, receipt.DraftID)
	if err != nil {
		return SettlementResult{}, err
	}
	if receipt.DraftID == command.DraftID && receipt.Action == command.Action && receipt.CardVersion == command.ExpectedCardVersion {
		sets, err := s.setsForReceipt(ctx, receipt)
		if err != nil {
			return SettlementResult{}, err
		}
		return SettlementResult{
			Outcome: SettlementReplayed, Receipt: cloneReceipt(&receipt),
			Draft: recordDraftPtr(draft), Sets: sets,
		}, nil
	}
	return SettlementResult{
		Outcome: SettlementCommandConflict, Receipt: cloneReceipt(&receipt), Draft: recordDraftPtr(draft),
	}, nil
}

func (s *RecordStore) SettleDraft(ctx context.Context, command SettlementCommand) (SettlementResult, error) {
	if err := s.ready(); err != nil {
		return SettlementResult{}, err
	}
	if command.LegacyClientMsgID != "" {
		if len(command.LegacyClientMsgID) > 256 {
			return SettlementResult{}, ErrInvalidCommand
		}
		command.CommandID = legacyReceiptCommandID(string(command.DraftID), command.LegacyClientMsgID)
	}

	// The durable command receipt wins over every card/draft version check.
	if prior, found, err := s.receipt(ctx, command.CommandID); err != nil {
		return SettlementResult{}, err
	} else if found {
		return s.receiptOutcome(ctx, command, prior)
	}

	draft, draftRecord, found, err := s.draft(ctx, command.DraftID)
	if err != nil {
		return SettlementResult{}, err
	}
	if !found {
		return SettlementResult{Outcome: SettlementNotFound}, nil
	}
	if command.ConversationID != "" && draft.Card.ConversationID != command.ConversationID {
		return SettlementResult{Outcome: SettlementNotFound}, nil
	}
	if draft.Status.Settled() {
		receipt, _, _ := s.receipt(ctx, draft.SettlementCommand)
		return SettlementResult{
			Outcome: SettlementAlreadySettled, Receipt: cloneReceipt(&receipt), Draft: recordDraftPtr(draft),
		}, nil
	}
	if draft.Revision != command.ExpectedRevision || draft.Card.Version != command.ExpectedCardVersion || draft.Card.ID != command.CardID {
		return SettlementResult{Outcome: SettlementVersionMismatch, Draft: recordDraftPtr(draft)}, nil
	}

	now := command.At
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if draft.IsLegacyOpenDraft() {
		return s.settleLegacyDraft(ctx, command, draft, draftRecord, now)
	}
	receipt := Receipt{
		CommandID: command.CommandID, DraftID: draft.ID, Action: command.Action,
		CardID: draft.Card.ID, CardVersion: draft.Card.Version, DraftRevision: draft.Revision, At: now,
	}
	ops := make([]wire.RecordOperation, 0, len(draft.Body.Sets)+4)
	created := make([]Set, 0, len(draft.Body.Sets))

	if command.Action == SettleSave {
		exercises, err := s.ListExercises(ctx, true)
		if err != nil {
			return SettlementResult{}, err
		}
		byID := make(map[ExerciseID]Exercise, len(exercises))
		for _, exercise := range exercises {
			byID[exercise.ID] = exercise
		}
		if err := validateSettlementBody(draft.Kind, draft.Body, byID, now); err != nil {
			return SettlementResult{}, err
		}
		switch draft.Kind {
		case DraftWorkout:
			workoutID := draft.WorkoutID
			if workoutID == "" {
				workoutID = WorkoutID("workout-" + string(draft.ID))
			}
			start := now
			for i, row := range draft.Body.Sets {
				at := now
				if row.At != nil {
					at = *row.At
				}
				if at.Before(start) {
					start = at
				}
				set := Set{
					ID: SetID(fmt.Sprintf("set-%s-%d", draft.ID, i)), ExerciseID: row.ExerciseID,
					WeightKg: row.WeightKg, WeightHundredths: row.WeightHundredths,
					Reps: row.Reps, Warmup: row.Warmup, At: at,
					WorkoutID: workoutID, DraftID: draft.ID, CreatedAt: now,
				}
				created = append(created, set)
				receipt.SetIDs = append(receipt.SetIDs, set.ID)
				op, err := recordio.PutJSON(colSets, setRecordKey(set.ID), 0, []byte(setRecordKey(set.ID)), setToDTO(set))
				if err != nil {
					return SettlementResult{}, err
				}
				ops = append(ops, op)
			}
			workout := Workout{ID: workoutID, Start: start, End: now, Note: draft.Body.Note, CreatedAt: now}
			op, err := recordio.PutJSON(colWorkouts, workoutRecordKey(workoutID), 0, []byte(workoutRecordKey(workoutID)), workoutDTO{
				ID: workout.ID, Start: workout.Start, End: workout.End, Note: workout.Note, CreatedAt: workout.CreatedAt,
			})
			if err != nil {
				return SettlementResult{}, err
			}
			ops = append(ops, op)
			receipt.WorkoutID = workoutID
		case DraftPlan:
			planID := PlanID("plan-" + string(draft.ID))
			day := now
			if draft.PlanDay != nil {
				day = *draft.PlanDay
			}
			plan := Plan{ID: planID, Day: day, Entries: append([]PlanEntry(nil), draft.Body.PlanEntries...), Revision: 1, UpdatedAt: now}
			op, err := recordio.PutJSON(colPlans, planRecordKey(planID), 0, []byte(planRecordKey(planID)), planDTO{
				ID: plan.ID, Day: plan.Day, Entries: planEntriesToDTO(plan.Entries), Revision: plan.Revision, UpdatedAt: plan.UpdatedAt,
			})
			if err != nil {
				return SettlementResult{}, err
			}
			ops = append(ops, op)
			receipt.PlanID = planID
		}
		draft.Status = DraftSaved
	} else {
		draft.Status = DraftDiscarded
	}

	draft.Revision++
	draft.UpdatedAt = now
	draft.SettledAt = &now
	draft.SettlementCommand = command.CommandID
	draftOp, err := recordio.PutJSON(colDrafts, draftRecordKey(draft.ID), draftRecord.Seq, []byte(draftRecordKey(draft.ID)), draftToDTO(draft))
	if err != nil {
		return SettlementResult{}, err
	}
	receiptOp, err := recordio.PutJSON(colReceipts, receiptRecordKey(command.CommandID), 0, []byte(receiptRecordKey(command.CommandID)), receiptToDTO(receipt))
	if err != nil {
		return SettlementResult{}, err
	}
	ops = append(ops, draftOp, receiptOp)

	if err := recordio.Commit(ctx, s.hub, ops); err != nil {
		if prior, found, readErr := s.receipt(ctx, command.CommandID); readErr == nil && found {
			return s.receiptOutcome(ctx, command, prior)
		}
		if recordio.IsConflict(err) {
			return s.settleConflict(ctx, command)
		}
		return SettlementResult{}, err
	}

	storedSets, err := s.setsForReceipt(ctx, receipt)
	if err != nil {
		return SettlementResult{}, err
	}
	if len(storedSets) == 0 {
		storedSets = created
	}
	return SettlementResult{
		Outcome: SettlementApplied, Receipt: cloneReceipt(&receipt), Draft: recordDraftPtr(draft), Sets: storedSets,
	}, nil
}

func (s *RecordStore) settleConflict(ctx context.Context, command SettlementCommand) (SettlementResult, error) {
	if prior, found, err := s.receipt(ctx, command.CommandID); err != nil {
		return SettlementResult{}, err
	} else if found {
		return s.receiptOutcome(ctx, command, prior)
	}
	draft, _, found, err := s.draft(ctx, command.DraftID)
	if err != nil {
		return SettlementResult{}, err
	}
	if !found {
		return SettlementResult{Outcome: SettlementNotFound}, nil
	}
	if draft.Status.Settled() {
		receipt, _, _ := s.receipt(ctx, draft.SettlementCommand)
		return SettlementResult{
			Outcome: SettlementAlreadySettled, Receipt: cloneReceipt(&receipt), Draft: recordDraftPtr(draft),
		}, nil
	}
	return SettlementResult{Outcome: SettlementVersionMismatch, Draft: recordDraftPtr(draft)}, nil
}

func recordDraftPtr(draft Draft) *Draft {
	cloned := cloneDraft(draft)
	return &cloned
}
