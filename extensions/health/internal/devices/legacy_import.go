package devices

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nwverse/persona-extensions/extensions/health/internal/legacyio"
)

// LegacyDomain is the root migration registry name for Devices.
const LegacyDomain = "devices"

// LegacyTell is one health_tells row.
type LegacyTell struct {
	ID           string    `json:"id"`
	ClientID     string    `json:"client_id"`
	CreatedAt    time.Time `json:"created_at"`
	Source       string    `json:"source"`
	Text         string    `json:"text"`
	Status       string    `json:"status"`
	Attempts     int       `json:"attempts"`
	Error        string    `json:"error"`
	NewSessionID string    `json:"new_session_id"`
	MachineID    string    `json:"machine_id"`
	SessionID    string    `json:"session_id"`
	UpdatedAt    time.Time `json:"updated_at"`
	// Uncertain records a send whose outcome was never reconciled. They are
	// preserved with their target/proof and must not be redelivered.
	Uncertain bool `json:"uncertain,omitempty"`
}

// LegacyWorkoutReceipt is one health.workout.receipt.<id> setting. Accepted is
// the original boolean; false means no accepted fact and produces no record.
// TaskExists records assistant.tasks evidence when the boolean is absent.
type LegacyWorkoutReceipt struct {
	WorkoutID  string     `json:"workout_id"`
	Accepted   *bool      `json:"accepted,omitempty"`
	TaskID     string     `json:"task_id,omitempty"`
	TaskExists bool       `json:"task_exists,omitempty"`
	AcceptedAt *time.Time `json:"accepted_at,omitempty"`
	// Report is the complete original workout report when the Manager can
	// supply it from task evidence. It is never synthesized from a boolean.
	Report json.RawMessage `json:"report,omitempty"`
}

// LegacyInput is the complete frozen Devices source slice. InstallationID is
// supplied by the Manager from the verified target binding; this codec never
// derives or invents one.
type LegacyInput struct {
	InstallationID string                 `json:"installation_id"`
	Tells          []LegacyTell           `json:"tells"`
	Workouts       []LegacyWorkoutReceipt `json:"workouts"`
	// HostPointers are the Health-related portions of health.training_chat,
	// health.main_chat, assistant.tasks and assistant.runs. They remain owned
	// by the Manager and are not copied into plugin records or granted as
	// conversation choices; their canonical hashes bind the reconciliation
	// digest to the frozen host-side facts.
	HostPointers *LegacyHostPointers `json:"host_pointers,omitempty"`
}

// LegacyHostPointers contains raw, already-scoped host JSON.
type LegacyHostPointers struct {
	TrainingChat json.RawMessage `json:"training_chat,omitempty"`
	MainChat     json.RawMessage `json:"main_chat,omitempty"`
	Tasks        json.RawMessage `json:"tasks,omitempty"`
	Runs         json.RawMessage `json:"runs,omitempty"`
}

// legacyTellCompatibility retains the old failure and reservation facts that
// tellDTO's delivery-only model does not expose.
type legacyTellCompatibility struct {
	Status           string    `json:"legacy_status,omitempty"`
	SourceRaw        string    `json:"source_raw,omitempty"`
	Error            string    `json:"error,omitempty"`
	NewSessionID     string    `json:"new_session_id,omitempty"`
	MachineID        string    `json:"machine_id,omitempty"`
	SessionID        string    `json:"session_id,omitempty"`
	UpdatedAt        time.Time `json:"updated_at"`
	Uncertain        bool      `json:"uncertain,omitempty"`
	RecoveryRequired bool      `json:"recovery_required,omitempty"`
}

type legacyTellDTO struct {
	tellDTO
	Legacy *legacyTellCompatibility `json:"legacy,omitempty"`
}

// ConvertLegacy encodes tells and workout acceptance facts. Client indexes and
// the __tell_order__ counter are rebuilt from created_at,id order. No device
// id is fabricated: migrated legacy rows carry an empty DeviceID and remain
// readable only through the owner/trusted migration context.
func ConvertLegacy(raw json.RawMessage) (legacyio.DomainResult, error) {
	var in LegacyInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return legacyio.DomainResult{}, fmt.Errorf("%w: devices input: %v", legacyio.ErrInvalidSource, err)
	}
	if in.InstallationID == "" {
		return legacyio.DomainResult{}, fmt.Errorf("%w: devices requires the manager-supplied installation id", legacyio.ErrInvalidSource)
	}
	ops := make([]legacyio.Op, 0, len(in.Tells)*2+len(in.Workouts)+1)
	ordered := append([]LegacyTell(nil), in.Tells...)
	sortLegacyTells(ordered)
	for index, row := range ordered {
		tellOps, err := convertLegacyTell(row, in.InstallationID, int64(index+1))
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		ops = append(ops, tellOps...)
	}
	order := tellOrderDTO{Next: int64(len(ordered))}
	orderData, err := json.Marshal(order)
	if err != nil {
		return legacyio.DomainResult{}, err
	}
	orderOp, err := legacyio.RawPut(LegacyDomain, recordCollectionTells, tellOrderKey,
		[]byte(tellOrderKey), orderData, 0)
	if err != nil {
		return legacyio.DomainResult{}, err
	}
	ops = append(ops, orderOp)

	seenWorkouts := make(map[string]bool)
	for _, row := range in.Workouts {
		key := IdempotencyKey(row.WorkoutID)
		if seenWorkouts[key] {
			return legacyio.DomainResult{}, fmt.Errorf("%w: duplicate workout %q", legacyio.ErrInvalidSource, row.WorkoutID)
		}
		seenWorkouts[key] = true
		if row.Accepted != nil && !*row.Accepted && !row.TaskExists {
			// A false receipt explicitly records that no task was accepted.
			continue
		}
		if row.Accepted == nil && !row.TaskExists {
			continue
		}
		acceptedAt := time.Time{}
		if row.AcceptedAt != nil {
			acceptedAt = row.AcceptedAt.UTC()
		}
		taskID := row.TaskID
		if taskID == "" {
			taskID = TaskID(row.WorkoutID)
		}
		dto := legacyWorkoutReceiptDTO{
			workoutReceiptDTO: workoutReceiptDTO{
				Key: key, WorkoutID: row.WorkoutID, TaskID: taskID,
				AcceptedAt: acceptedAt,
			},
			Accepted:     row.Accepted != nil && *row.Accepted,
			TaskEvidence: row.TaskExists,
		}
		if len(row.Report) > 0 && string(row.Report) != "null" {
			if !json.Valid(row.Report) {
				return legacyio.DomainResult{}, fmt.Errorf("%w: workout %q report is not JSON", legacyio.ErrInvalidSource, row.WorkoutID)
			}
			dto.LegacyReport = append(json.RawMessage(nil), row.Report...)
		}
		op, err := legacyio.Put(LegacyDomain, recordCollectionWorkouts, key, []byte(key), dto, 0)
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		ops = append(ops, op)
	}
	if in.HostPointers != nil {
		evidence, err := hostPointerEvidence(*in.HostPointers)
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		result, err := legacyio.Finalize(LegacyDomain, ops, nil)
		if err != nil {
			return legacyio.DomainResult{}, err
		}
		if err := legacyio.SealEvidence(&result, evidence); err != nil {
			return legacyio.DomainResult{}, err
		}
		return result, nil
	}
	return legacyio.Finalize(LegacyDomain, ops, nil)
}

func hostPointerEvidence(pointers LegacyHostPointers) (map[string]string, error) {
	out := make(map[string]string, 4)
	for name, raw := range map[string]json.RawMessage{
		"health.training_chat": pointers.TrainingChat,
		"health.main_chat":     pointers.MainChat,
		"assistant.tasks":      pointers.Tasks,
		"assistant.runs":       pointers.Runs,
	} {
		if len(raw) == 0 {
			continue
		}
		if !json.Valid(raw) {
			return nil, fmt.Errorf("%w: host pointer %s is not JSON", legacyio.ErrInvalidSource, name)
		}
		sum := sha256.Sum256(raw)
		out[name] = hex.EncodeToString(sum[:])
	}
	return out, nil
}

type legacyWorkoutReceiptDTO struct {
	workoutReceiptDTO
	// Accepted distinguishes a true boolean receipt from task-only evidence.
	Accepted     bool            `json:"legacy_accepted"`
	TaskEvidence bool            `json:"task_evidence,omitempty"`
	LegacyReport json.RawMessage `json:"legacy_report,omitempty"`
}

func convertLegacyTell(row LegacyTell, installationID string, order int64) ([]legacyio.Op, error) {
	if row.ID == "" || row.ClientID == "" || row.CreatedAt.IsZero() || row.UpdatedAt.IsZero() {
		return nil, fmt.Errorf("%w: tell %q missing client/time", legacyio.ErrInvalidSource, row.ID)
	}
	if row.Attempts < 0 {
		return nil, fmt.Errorf("%w: tell %q negative attempts", legacyio.ErrInvalidSource, row.ID)
	}
	source := CallerSource(row.Source)
	sourceRaw := ""
	if source == "" {
		source = SourceShortcut
	}
	if !source.valid() {
		// The old column had no source check. Keep an unknown value as
		// evidence and use the original shortcut default for presentation;
		// it must never grant a new caller identity.
		sourceRaw = row.Source
		source = SourceShortcut
	}
	dto := legacyTellDTO{
		tellDTO: tellDTO{
			ID: row.ID, InstallationID: installationID, ClientID: row.ClientID,
			// Legacy rows have no equivalent trusted device identity.
			DeviceID: "", Text: row.Text, Source: source, ReceivedAt: row.CreatedAt.UTC(),
			Attempts: row.Attempts, LastFailure: row.Error, Order: order,
		},
		Legacy: &legacyTellCompatibility{
			Status: row.Status, SourceRaw: sourceRaw, Error: row.Error, NewSessionID: row.NewSessionID,
			MachineID: row.MachineID, SessionID: row.SessionID, UpdatedAt: row.UpdatedAt.UTC(),
			Uncertain: row.Uncertain,
		},
	}
	switch row.Status {
	case "received":
		dto.State = TellReceived
		if row.Uncertain {
			dto.ReconcileRequired = true
			dto.Legacy.RecoveryRequired = true
		}
	case "delivered":
		// Delivered is not executed.
		dto.State = TellDelivered
		dto.DeliveredAt = row.UpdatedAt.UTC()
		dto.Text = "" // the old writer cleared delivered text
	case "failed":
		// Terminal failure: never automatically redelivered.
		dto.State = TellFailed
		dto.LastFailure = row.Error
		dto.Text = row.Text
	default:
		return nil, fmt.Errorf("%w: tell %q status %q", legacyio.ErrInvalidSource, row.ID, row.Status)
	}

	tellKey := row.ID
	tellOp, err := legacyio.Put(LegacyDomain, recordCollectionTells, tellKey,
		tellSortKey(order, row.ID), dto, 0)
	if err != nil {
		return nil, err
	}
	clientKey := tellIdempotencyKey(installationID, row.ClientID)
	clientOp, err := legacyio.Put(LegacyDomain, recordCollectionClients, clientKey,
		[]byte(clientKey), tellClientDTO{TellID: row.ID}, 0)
	if err != nil {
		return nil, err
	}
	return []legacyio.Op{tellOp, clientOp}, nil
}

func sortLegacyTells(rows []LegacyTell) {
	// created_at,id is the old pending/order rule; stable sorting also keeps
	// duplicate ids deterministic before Finalize rejects target collisions.
	for i := 1; i < len(rows); i++ {
		for j := i; j > 0; j-- {
			left, right := rows[j-1], rows[j]
			if left.CreatedAt.Before(right.CreatedAt) ||
				left.CreatedAt.Equal(right.CreatedAt) && left.ID <= right.ID {
				break
			}
			rows[j-1], rows[j] = rows[j], rows[j-1]
		}
	}
}
