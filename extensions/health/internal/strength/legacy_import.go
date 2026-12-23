package strength

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/legacyio"
	"github.com/nwverse/persona-extensions/extensions/health/internal/recordio"
)

// LegacyDomain is the root migration registry name for Strength.
const LegacyDomain = "strength"

// legacyReportInlineBytes keeps ordinary reports in the workout record. Larger
// reports use bounded content-addressed parts in the same collection; nothing
// is truncated.
const (
	legacyReportInlineBytes = 32 << 10
	legacyReportChunkBytes  = 48 << 10
)

// LegacyExercise is one health_strength_exercises row.
type LegacyExercise struct {
	ID               string     `json:"id"`
	Name             string     `json:"name"`
	Aliases          []string   `json:"aliases"`
	PrimaryMuscles   []string   `json:"primary_muscles"`
	SecondaryMuscles []string   `json:"secondary_muscles"`
	Equipment        string     `json:"equipment"`
	WeightRule       string     `json:"weight_rule"`
	Setting          string     `json:"setting"`
	CatalogKey       string     `json:"catalog_key"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	DeletedAt        *time.Time `json:"deleted_at,omitempty"`
}

// LegacySet is one health_strength_sets row. Weight is the exact numeric(6,2)
// literal as text or a JSON number; it is never routed through float64 for
// reconciliation.
type LegacySet struct {
	ID         string          `json:"id"`
	ExerciseID string          `json:"exercise_id"`
	Weight     json.RawMessage `json:"weight"`
	Reps       int             `json:"reps"`
	Warmup     bool            `json:"warmup"`
	At         time.Time       `json:"at"`
	WorkoutID  *string         `json:"workout_id,omitempty"`
	DraftID    *string         `json:"draft_id,omitempty"`
	Seq        int64           `json:"seq"`
	CreatedAt  time.Time       `json:"created_at"`
	DeletedAt  *time.Time      `json:"deleted_at,omitempty"`
}

// LegacyWorkout is one health_strength_workouts row. Report is the complete
// original JSON object, including heart-rate series and splits.
type LegacyWorkout struct {
	ID        string          `json:"id"`
	StartAt   time.Time       `json:"start_at"`
	EndAt     time.Time       `json:"end_at"`
	Report    json.RawMessage `json:"report"`
	CreatedAt time.Time       `json:"created_at"`
}

// LegacyDraftRow is one health_strength_drafts row. PlanDay is the original
// SQL date as YYYY-MM-DD; keeping the civil text avoids UTC offset drift.
type LegacyDraftRow struct {
	ID           string          `json:"id"`
	Kind         string          `json:"kind"`
	Status       string          `json:"status"`
	Revision     int64           `json:"revision"`
	Body         json.RawMessage `json:"body"`
	PlanDay      string          `json:"plan_day,omitempty"`
	Conversation string          `json:"conversation"`
	MachineID    string          `json:"machine_id"`
	CardID       string          `json:"card_id"`
	CardVersion  int64           `json:"card_version"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
	SettledAt    *time.Time      `json:"settled_at,omitempty"`
}

// LegacyInput is the complete frozen Strength source slice.
type LegacyInput struct {
	Exercises []LegacyExercise `json:"exercises"`
	Sets      []LegacySet      `json:"sets"`
	Workouts  []LegacyWorkout  `json:"workouts"`
	Drafts    []LegacyDraftRow `json:"drafts"`
}

type legacyDraftBody struct {
	Sets    []legacyDraftSet  `json:"sets"`
	Settled *LegacySettlement `json:"settled,omitempty"`
}

type legacyDraftSet struct {
	Exercise string          `json:"exercise"`
	Weight   json.RawMessage `json:"weight"`
	Reps     int             `json:"reps"`
	Warmup   bool            `json:"warmup"`
	At       *time.Time      `json:"at,omitempty"`
}

// ConvertLegacy encodes frozen Strength rows into canonical records. The
// returned ops retain original set seq values for the ordered host import.
func ConvertLegacy(raw json.RawMessage) (legacyio.DomainResult, error) {
	var in LegacyInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return legacyio.DomainResult{}, fmt.Errorf("%w: strength input: %v", legacyio.ErrInvalidSource, err)
	}
	ops := make([]legacyio.Op, 0, len(in.Exercises)*2+len(in.Sets)+len(in.Workouts)+len(in.Drafts))
	activeNames := make(map[string]string)
	for _, row := range in.Exercises {
		exerciseOp, nameKey, err := convertLegacyExercise(row)
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		ops = append(ops, exerciseOp)
		if nameKey != "" {
			if prior := activeNames[nameKey]; prior != "" && prior != row.ID {
				return legacyio.DomainResult{}, fmt.Errorf("%w: duplicate active exercise name %q", legacyio.ErrInvalidSource, row.Name)
			}
			activeNames[nameKey] = row.ID
			indexOp, err := legacyio.RawPut(LegacyDomain, colExercises, nameKey, []byte(nameKey), []byte(row.ID), 0)
			if err != nil {
				return legacyio.DomainResult{}, err
			}
			ops = append(ops, indexOp)
		}
	}
	for _, row := range in.Sets {
		op, err := convertLegacySet(row)
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		ops = append(ops, op)
	}
	for _, row := range in.Workouts {
		workoutOps, err := convertLegacyWorkout(row)
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		ops = append(ops, workoutOps...)
	}

	setsByDraft := make(map[string][]LegacySet)
	for _, row := range in.Sets {
		if row.DraftID != nil && *row.DraftID != "" {
			setsByDraft[*row.DraftID] = append(setsByDraft[*row.DraftID], row)
		}
	}
	for key := range setsByDraft {
		sort.Slice(setsByDraft[key], func(i, j int) bool {
			if setsByDraft[key][i].Seq != setsByDraft[key][j].Seq {
				return setsByDraft[key][i].Seq < setsByDraft[key][j].Seq
			}
			return setsByDraft[key][i].ID < setsByDraft[key][j].ID
		})
	}
	drafts := append([]LegacyDraftRow(nil), in.Drafts...)
	sort.Slice(drafts, func(i, j int) bool { return drafts[i].ID < drafts[j].ID })
	for _, row := range drafts {
		draftOps, err := convertLegacyDraft(row, setsByDraft[row.ID])
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		ops = append(ops, draftOps...)
	}
	return legacyio.Finalize(LegacyDomain, ops, nil)
}

func convertLegacyExercise(row LegacyExercise) (legacyio.Op, string, error) {
	if row.ID == "" || row.Name == "" || row.CreatedAt.IsZero() || row.UpdatedAt.IsZero() {
		return legacyio.Op{}, "", fmt.Errorf("%w: exercise %q missing name/time", legacyio.ErrInvalidSource, row.ID)
	}
	dto := exerciseDTO{
		ID: ExerciseID(row.ID), Name: row.Name,
		Aliases:          append([]string(nil), row.Aliases...),
		PrimaryMuscles:   append([]string(nil), row.PrimaryMuscles...),
		SecondaryMuscles: append([]string(nil), row.SecondaryMuscles...),
		Equipment:        row.Equipment, WeightRule: row.WeightRule, Setting: row.Setting,
		CatalogKey: CatalogKey(row.CatalogKey),
		CreatedAt:  row.CreatedAt.UTC(), UpdatedAt: row.UpdatedAt.UTC(),
	}
	if row.DeletedAt != nil {
		deleted := row.DeletedAt.UTC()
		dto.DeletedAt = &deleted
	}
	key := exerciseRecordKey(dto.ID)
	op, err := legacyio.Put(LegacyDomain, colExercises, key, []byte(key), dto, 0)
	if err != nil {
		return legacyio.Op{}, "", err
	}
	nameKey := ""
	if dto.DeletedAt == nil {
		nameKey = exerciseNameKey(dto.Name)
	}
	return op, nameKey, nil
}

func convertLegacySet(row LegacySet) (legacyio.Op, error) {
	if row.ID == "" || row.ExerciseID == "" || row.At.IsZero() || row.CreatedAt.IsZero() || row.Seq <= 0 {
		return legacyio.Op{}, fmt.Errorf("%w: strength set %q missing association/time/seq", legacyio.ErrInvalidSource, row.ID)
	}
	hundredths, err := legacyio.ScaledDecimal(row.Weight, 100)
	if err != nil || hundredths < 0 || hundredths > 100000 {
		return legacyio.Op{}, fmt.Errorf("%w: strength set %q weight: %v", legacyio.ErrInvalidSource, row.ID, err)
	}
	if row.Reps < 1 || row.Reps > 1000 {
		return legacyio.Op{}, fmt.Errorf("%w: strength set %q reps %d", legacyio.ErrInvalidSource, row.ID, row.Reps)
	}
	dto := setDTO{
		ID: SetID(row.ID), ExerciseID: ExerciseID(row.ExerciseID),
		WeightKg: float64(hundredths) / 100, WeightHundredths: &hundredths,
		Reps: row.Reps, Warmup: row.Warmup, At: row.At.UTC(), CreatedAt: row.CreatedAt.UTC(),
	}
	if row.WorkoutID != nil && *row.WorkoutID != "" {
		dto.WorkoutID = WorkoutID(*row.WorkoutID)
	}
	if row.DraftID != nil && *row.DraftID != "" {
		dto.DraftID = DraftID(*row.DraftID)
	}
	if row.DeletedAt != nil {
		deleted := row.DeletedAt.UTC()
		dto.DeletedAt = &deleted
	}
	key := setRecordKey(dto.ID)
	return legacyio.Put(LegacyDomain, colSets, key, []byte(key), dto, row.Seq)
}

func convertLegacyWorkout(row LegacyWorkout) ([]legacyio.Op, error) {
	if row.ID == "" || row.StartAt.IsZero() || row.EndAt.IsZero() || row.CreatedAt.IsZero() {
		return nil, fmt.Errorf("%w: workout %q missing time", legacyio.ErrInvalidSource, row.ID)
	}
	report := row.Report
	if len(report) > 0 && !json.Valid(report) {
		return nil, fmt.Errorf("%w: workout %q report is not JSON", legacyio.ErrInvalidSource, row.ID)
	}
	dto := workoutDTO{
		ID: WorkoutID(row.ID), Start: row.StartAt.UTC(), End: row.EndAt.UTC(),
		CreatedAt: row.CreatedAt.UTC(),
	}
	key := workoutRecordKey(dto.ID)
	ops := make([]legacyio.Op, 0, 2)
	if len(report) > 0 && string(report) != "null" && string(report) != "{}" {
		if len(report) <= legacyReportInlineBytes {
			dto.LegacyReport = append(json.RawMessage(nil), report...)
		} else {
			parts := chunkLegacyReport(report)
			dto.LegacyReportPart = parts.pointer()
			for index, part := range parts.chunks {
				partKey := legacyReportPartKey(parts.Digest, index)
				op, err := legacyio.RawPut(LegacyDomain, colWorkouts, partKey, []byte(partKey), part, 0)
				if err != nil {
					return nil, err
				}
				ops = append(ops, op)
			}
		}
	}
	workoutOp, err := legacyio.Put(LegacyDomain, colWorkouts, key, []byte(key), dto, 0)
	if err != nil {
		return nil, err
	}
	return append(ops, workoutOp), nil
}

type legacyReportParts struct {
	Digest string   `json:"digest"`
	Size   int      `json:"size"`
	Keys   []string `json:"keys"`

	chunks [][]byte
}

func chunkLegacyReport(raw []byte) *legacyReportParts {
	digest := sha256.Sum256(raw)
	parts := &legacyReportParts{Digest: hex.EncodeToString(digest[:]), Size: len(raw)}
	for start, index := 0, 0; start < len(raw); start, index = start+legacyReportChunkBytes, index+1 {
		end := min(start+legacyReportChunkBytes, len(raw))
		key := legacyReportPartKey(parts.Digest, index)
		parts.Keys = append(parts.Keys, key)
		parts.chunks = append(parts.chunks, append([]byte(nil), raw[start:end]...))
	}
	return parts
}

func (p *legacyReportParts) pointer() *legacyReportParts {
	copy := *p
	copy.chunks = nil
	return &copy
}

func legacyReportPartKey(digest string, index int) string {
	return fmt.Sprintf("reportpart_%s_%06d", digest, index)
}

func convertLegacyDraft(row LegacyDraftRow, sets []LegacySet) ([]legacyio.Op, error) {
	if row.ID == "" || row.Revision <= 0 || row.CardID == "" || row.CardVersion <= 0 ||
		row.CreatedAt.IsZero() || row.UpdatedAt.IsZero() || len(row.Body) == 0 || !json.Valid(row.Body) {
		return nil, fmt.Errorf("%w: draft %q missing revision/card/body", legacyio.ErrInvalidSource, row.ID)
	}
	var body legacyDraftBody
	if err := json.Unmarshal(row.Body, &body); err != nil {
		return nil, fmt.Errorf("%w: draft %q body: %v", legacyio.ErrInvalidSource, row.ID, err)
	}
	if row.Kind != "sets" && row.Kind != "plan" {
		return nil, fmt.Errorf("%w: draft %q kind %q", legacyio.ErrInvalidSource, row.ID, row.Kind)
	}
	if row.Status != "open" && row.Status != "saved" && row.Status != "discarded" {
		return nil, fmt.Errorf("%w: draft %q status %q", legacyio.ErrInvalidSource, row.ID, row.Status)
	}
	kind := DraftWorkout
	if row.Kind == "plan" {
		kind = DraftPlan
		if _, err := parseLegacyPlanDay(row.PlanDay); err != nil {
			return nil, fmt.Errorf("%w: draft %q plan day: %v", legacyio.ErrInvalidSource, row.ID, err)
		}
	}
	status := DraftStatus(row.Status)
	dto := draftDTO{
		ID: DraftID(row.ID), Kind: kind, Status: status, Revision: row.Revision,
		Body: draftBodyDTO{Note: ""},
		Card: cardDTO{
			ID: CardID(row.CardID), ConversationID: row.Conversation, MachineID: row.MachineID,
			Version: row.CardVersion, Revision: row.Revision,
		},
		CreatedAt: row.CreatedAt.UTC(), UpdatedAt: row.UpdatedAt.UTC(),
		Legacy: &LegacyDraft{
			Kind: row.Kind, PlanDay: row.PlanDay, Body: append(json.RawMessage(nil), row.Body...),
			Open: status == DraftOpen,
		},
	}
	if row.SettledAt != nil {
		settled := row.SettledAt.UTC()
		dto.SettledAt = &settled
	}
	for _, source := range body.Sets {
		hundredths, err := legacyio.ScaledDecimal(source.Weight, 100)
		if err != nil {
			return nil, fmt.Errorf("%w: draft %q set weight: %v", legacyio.ErrInvalidSource, row.ID, err)
		}
		set := draftSetDTO{
			ExerciseID: ExerciseID(source.Exercise), WeightKg: float64(hundredths) / 100,
			WeightHundredths: &hundredths, Reps: source.Reps, Warmup: source.Warmup,
		}
		if source.At != nil {
			at := source.At.UTC()
			set.At = &at
		}
		dto.Body.Sets = append(dto.Body.Sets, set)
	}
	if row.Kind == "plan" {
		// Preserve the prescribed rows for the narrow legacy settlement. The
		// formal plan-entry list stays empty: an old plan is not rewritten into
		// the new plan semantics during migration.
	}

	ops := make([]legacyio.Op, 0, 2)
	key := draftRecordKey(dto.ID)
	if body.Settled != nil {
		dto.Legacy.Settled = body.Settled
		if body.Settled.ClientMsgID == "" && status != DraftOpen {
			return nil, fmt.Errorf("%w: settled draft %q has no client_msg_id", legacyio.ErrInvalidSource, row.ID)
		}
	}
	if status.Settled() {
		commandID := legacyReceiptCommandID(row.ID, legacyClientMessage(body.Settled))
		dto.SettlementCommand = commandID
		receipt := receiptDTO{
			CommandID: CommandID(commandID), DraftID: dto.ID,
			Action: SettleSave, CardID: dto.Card.ID, CardVersion: row.CardVersion,
			DraftRevision: row.Revision, At: time.Time{},
			LegacyClientMsgID: "", LegacyCardVersion: 0,
		}
		if status == DraftDiscarded {
			receipt.Action = SettleDiscard
		}
		if body.Settled != nil {
			if body.Settled.Action == string(SettleDiscard) {
				receipt.Action = SettleDiscard
			} else if body.Settled.Action == string(SettleSave) {
				receipt.Action = SettleSave
			} else {
				return nil, fmt.Errorf("%w: draft %q unknown settled action %q", legacyio.ErrInvalidSource, row.ID, body.Settled.Action)
			}
			receipt.At = body.Settled.At.UTC()
			receipt.LegacyClientMsgID = body.Settled.ClientMsgID
			receipt.LegacyCardVersion = body.Settled.Version
		}
		if receipt.At.IsZero() && row.SettledAt != nil {
			receipt.At = row.SettledAt.UTC()
		}
		if receipt.Action == SettleSave {
			seen := make(map[string]bool, len(sets))
			for _, set := range sets {
				if seen[set.ID] {
					continue
				}
				seen[set.ID] = true
				receipt.SetIDs = append(receipt.SetIDs, SetID(set.ID))
				if receipt.WorkoutID == "" && set.WorkoutID != nil {
					receipt.WorkoutID = WorkoutID(*set.WorkoutID)
				}
			}
		}
		receiptKey := receiptRecordKey(receipt.CommandID)
		receiptOp, err := legacyio.Put(LegacyDomain, colReceipts, receiptKey, []byte(receiptKey), receipt, 0)
		if err != nil {
			return nil, err
		}
		ops = append(ops, receiptOp)
	}
	draftOp, err := legacyio.Put(LegacyDomain, colDrafts, key, []byte(key), dto, 0)
	if err != nil {
		return nil, err
	}
	return append(ops, draftOp), nil
}

func legacyClientMessage(settled *LegacySettlement) string {
	if settled == nil {
		return ""
	}
	return settled.ClientMsgID
}

// LegacyCommandID returns the stable receipt key for an original card-action
// client message. Hashing keeps arbitrary client identifiers within the
// command-id contract; the original value is retained on the receipt.
func LegacyCommandID(clientMsgID string) CommandID {
	sum := sha256.Sum256([]byte("health-strength-card-action\x00" + clientMsgID))
	return CommandID("legacyact_" + hex.EncodeToString(sum[:16]))
}

// legacyReceiptCommandID scopes an original client message to its draft. The
// old module stored and compared settlement facts per draft and did not
// require client_msg_id to be globally unique.
func legacyReceiptCommandID(draftID, clientMsgID string) CommandID {
	if clientMsgID != "" {
		return LegacyCommandID("draft\x00" + draftID + "\x00" + clientMsgID)
	}
	return CommandID("legacy-" + draftID)
}

// parseLegacyPlanDay accepts exactly the PostgreSQL date form and returns the
// civil components. It never converts through a timestamp or the host zone.
func parseLegacyPlanDay(value string) (time.Time, error) {
	if len(value) != 10 {
		return time.Time{}, fmt.Errorf("expected YYYY-MM-DD, got %q", value)
	}
	day, err := time.Parse("2006-01-02", value)
	if err != nil || day.Format("2006-01-02") != value {
		return time.Time{}, fmt.Errorf("invalid date %q", value)
	}
	return day, nil
}

// LegacyPlanDay returns the preserved civil date for an old plan draft.
func (d Draft) LegacyPlanDay() (year int, month time.Month, day int, ok bool) {
	if d.Legacy == nil || d.Legacy.PlanDay == "" {
		return 0, 0, 0, false
	}
	parsed, err := parseLegacyPlanDay(d.Legacy.PlanDay)
	if err != nil {
		return 0, 0, 0, false
	}
	y, m, num := parsed.Date()
	return y, m, num, true
}

// IsLegacyOpenDraft reports whether this row still needs the old card
// settlement behavior. Only open migrated cards qualify; settled history
// never replays.
func (d Draft) IsLegacyOpenDraft() bool {
	return d.Status == DraftOpen && d.Legacy != nil && d.Legacy.Open
}

// IsLegacyOpenPlan reports whether the one-shot old plan settlement semantics
// apply. Saved historical plans deliberately return false: their real sets are
// authoritative and must never be generated again.
func (d Draft) IsLegacyOpenPlan() bool {
	return d.IsLegacyOpenDraft() && d.Legacy.Kind == "plan"
}

var legacyIntakeNamespace = [16]byte{0x6b, 0xa7, 0xb8, 0x11, 0x9d, 0xad, 0x11, 0xd1, 0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8}

// legacySettledSetID reproduces healthIntakeUUID("strength:<draft>:<revision>:<index>").
func legacySettledSetID(draftID DraftID, revision int64, index int) SetID {
	h := sha1.New() // UUIDv5, matching the old module's deterministic ids.
	h.Write(legacyIntakeNamespace[:])
	fmt.Fprintf(h, "strength:%s:%d:%d", draftID, revision, index)
	b := h.Sum(nil)[:16]
	b[6], b[8] = b[6]&0x0f|0x50, b[8]&0x3f|0x80
	return SetID(fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]))
}

// settleLegacyDraft implements the old card confirmation exactly once. Unlike
// a new plan, an old plan writes real sets; unlike a new workout, those sets
// carry the original deterministic ids and the plan-day attribution rule.
func (s *RecordStore) settleLegacyDraft(
	ctx context.Context, command SettlementCommand, draft Draft, draftRecord recordio.Record, now time.Time,
) (SettlementResult, error) {
	originalClientMsg := command.LegacyClientMsgID
	if originalClientMsg == "" {
		originalClientMsg = string(command.CommandID)
	}
	if draft.Revision != command.ExpectedRevision || draft.Card.Version != command.ExpectedCardVersion || draft.Card.ID != command.CardID {
		return SettlementResult{Outcome: SettlementVersionMismatch, Draft: recordDraftPtr(draft)}, nil
	}
	receipt := Receipt{
		CommandID: command.CommandID, DraftID: draft.ID, Action: command.Action,
		CardID: draft.Card.ID, CardVersion: draft.Card.Version, DraftRevision: draft.Revision, At: now,
		LegacyClientMsgID: originalClientMsg,
		LegacyCardVersion: command.ExpectedCardVersion,
	}
	ops := make([]wire.RecordOperation, 0, len(draft.Body.Sets)+2)
	created := make([]Set, 0, len(draft.Body.Sets))
	planAt := now
	if command.Action == SettleSave {
		if draft.IsLegacyOpenPlan() {
			year, month, day, ok := draft.LegacyPlanDay()
			if !ok {
				return SettlementResult{}, ErrInvalidPlan
			}
			loc := command.Location
			if loc == nil {
				loc = time.UTC
			}
			dayStart := legacyDayStart(year, month, day, loc)
			nextDay := legacyDayStart(year, month, day+1, loc)
			if latest, err := s.latestWorkoutBetween(ctx, dayStart, nextDay); err != nil {
				return SettlementResult{}, err
			} else if latest != nil {
				planAt = latest.Start
			}
		}
		exercises, err := s.ListExercises(ctx, true)
		if err != nil {
			return SettlementResult{}, err
		}
		byID := make(map[ExerciseID]Exercise, len(exercises))
		for _, exercise := range exercises {
			byID[exercise.ID] = exercise
		}
		for i, row := range draft.Body.Sets {
			// The old card's body is authoritative only for the exercise and
			// values it displayed; validate against active catalog state just
			// as the old confirmation did.
			exercise, ok := byID[row.ExerciseID]
			if !ok || exercise.DeletedAt != nil {
				return SettlementResult{}, ErrInvalidSet
			}
			if row.WeightHundredths != nil && (*row.WeightHundredths < 0 || *row.WeightHundredths > 100000) {
				return SettlementResult{}, ErrInvalidSet
			}
			if row.Reps < 1 || row.Reps > 1000 {
				return SettlementResult{}, ErrInvalidSet
			}
			at := planAt
			if !draft.IsLegacyOpenPlan() && row.At != nil {
				at = *row.At
			}
			set := Set{
				ID: legacySettledSetID(draft.ID, draft.Revision, i), ExerciseID: row.ExerciseID,
				WeightKg: row.WeightKg, WeightHundredths: row.WeightHundredths,
				Reps: row.Reps, Warmup: row.Warmup, At: at,
				DraftID: draft.ID, CreatedAt: now,
			}
			created = append(created, set)
			receipt.SetIDs = append(receipt.SetIDs, set.ID)
			op, err := recordio.PutJSON(colSets, setRecordKey(set.ID), 0, []byte(setRecordKey(set.ID)), setToDTO(set))
			if err != nil {
				return SettlementResult{}, err
			}
			ops = append(ops, op)
		}
	}
	draft.Status = DraftSaved
	if command.Action == SettleDiscard {
		draft.Status = DraftDiscarded
	}
	draft.Revision++
	draft.UpdatedAt = now
	draft.SettledAt = &now
	draft.SettlementCommand = command.CommandID
	if draft.Legacy != nil {
		draft.Legacy.Open = false
		draft.Legacy.Settled = &LegacySettlement{
			Action: string(command.Action), ClientMsgID: originalClientMsg,
			Version: command.ExpectedCardVersion, At: now,
		}
	}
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
	return SettlementResult{Outcome: SettlementApplied, Receipt: &receipt, Draft: recordDraftPtr(draft), Sets: created}, nil
}

// legacyDayStart mirrors the old module's DST-midnight rule.
func legacyDayStart(year int, month time.Month, day int, loc *time.Location) time.Time {
	cal := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	y, m, d := cal.Date()
	at := time.Date(y, m, d, 0, 0, 0, 0, loc)
	if at.Year() != y || at.Month() != m || at.Day() != d {
		if _, end := at.ZoneBounds(); !end.IsZero() {
			return end.In(loc)
		}
	}
	return at
}

func (s *RecordStore) latestWorkoutBetween(ctx context.Context, from, until time.Time) (*Workout, error) {
	workouts, err := s.WorkoutsBetween(ctx, from, until, 1)
	if err != nil || len(workouts) == 0 {
		return nil, err
	}
	return &workouts[0], nil
}
