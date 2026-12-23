package devices

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/recordio"
)

// RecordStore persists tells, their private client-idempotency index and workout
// receipts in three exact-grant collections. The host owns installation
// partitioning; all identity fields below still come from the trusted caller
// binding and are persisted explicitly.
type RecordStore struct{ hub *ext.Hub }

// NewRecordStore constructs the production Devices store. Callers should only
// use it after checking storage_records and the three collection grants.
func NewRecordStore(hub *ext.Hub) *RecordStore { return &RecordStore{hub: hub} }

var (
	_ TellStore    = (*RecordStore)(nil)
	_ WorkoutStore = (*RecordStore)(nil)
)

const (
	recordCollectionTells    = "devices_tells"
	recordCollectionClients  = "devices_clients"
	recordCollectionWorkouts = "devices_workouts"

	// tellOrderKey shares the tell collection but is never returned as an inbox
	// row. Its compare-and-set allocates the stable oldest-first order.
	tellOrderKey = "__tell_order__"

	recordCreateAttempts = 12
)

type tellDTO struct {
	ID             string       `json:"id"`
	InstallationID string       `json:"installation_id"`
	ClientID       string       `json:"client_id"`
	DeviceID       string       `json:"device_id"`
	Text           string       `json:"text"`
	Source         CallerSource `json:"source"`
	State          TellState    `json:"state"`
	ReceivedAt     time.Time    `json:"received_at"`
	DeliveredAt    time.Time    `json:"delivered_at,omitempty"`
	ExecutedAt     time.Time    `json:"executed_at,omitempty"`
	Attempts       int          `json:"attempts"`
	LastFailure    string       `json:"last_failure,omitempty"`
	DeliveryID     string       `json:"delivery_id,omitempty"`
	ExecutionID    string       `json:"execution_id,omitempty"`
	Order          int64        `json:"order"`
	// ReconcileRequired blocks automatic delivery of an uncertain legacy send.
	ReconcileRequired bool `json:"reconcile_required,omitempty"`
}

type tellClientDTO struct {
	TellID string `json:"tell_id"`
}

type tellOrderDTO struct {
	Next int64 `json:"next"`
}

type workoutReceiptDTO struct {
	Key         string      `json:"key"`
	WorkoutID   string      `json:"workout_id"`
	TaskID      string      `json:"task_id"`
	TrainingDay TrainingDay `json:"training_day"`
	AcceptedAt  time.Time   `json:"accepted_at"`
}

func tellToDTO(tell Tell, order int64) tellDTO {
	return tellDTO{
		ID: tell.ID, InstallationID: tell.InstallationID, ClientID: tell.ClientID,
		DeviceID: tell.DeviceID, Text: tell.Text, Source: tell.Source, State: tell.State,
		ReceivedAt: tell.ReceivedAt, DeliveredAt: tell.DeliveredAt, ExecutedAt: tell.ExecutedAt,
		Attempts: tell.Attempts, LastFailure: tell.LastFailure, DeliveryID: tell.DeliveryID,
		ExecutionID: tell.ExecutionID, Order: order, ReconcileRequired: tell.ReconcileRequired,
	}
}

func (d tellDTO) tell() Tell {
	return Tell{
		ID: d.ID, InstallationID: d.InstallationID, ClientID: d.ClientID, DeviceID: d.DeviceID,
		Text: d.Text, Source: d.Source, State: d.State, ReceivedAt: d.ReceivedAt,
		DeliveredAt: d.DeliveredAt, ExecutedAt: d.ExecutedAt, Attempts: d.Attempts,
		LastFailure: d.LastFailure, DeliveryID: d.DeliveryID, ExecutionID: d.ExecutionID,
		ReconcileRequired: d.ReconcileRequired,
	}
}

func tellSortKey(order int64, id string) []byte {
	key := make([]byte, 8, 8+len(id))
	binary.BigEndian.PutUint64(key, uint64(order))
	return append(key, id...)
}

func (s *RecordStore) available() error {
	if s == nil || s.hub == nil {
		return ErrUnavailable
	}
	return nil
}

func (s *RecordStore) CreateTell(ctx context.Context, tell Tell) (Tell, bool, error) {
	if err := s.available(); err != nil {
		return Tell{}, false, err
	}
	clientKey := tellIdempotencyKey(tell.InstallationID, tell.ClientID)
	for attempt := 0; attempt < recordCreateAttempts; attempt++ {
		if existing, found, err := s.tellByClientKey(ctx, clientKey); err != nil {
			return Tell{}, false, err
		} else if found {
			if existing.Text != tell.Text || existing.Source != tell.Source {
				return Tell{}, false, ErrConflict
			}
			return existing, false, nil
		}

		_, tellExists, err := recordio.Get(ctx, s.hub, recordCollectionTells, tell.ID)
		if err != nil {
			return Tell{}, false, err
		}
		if tellExists {
			// A concurrent identical creator can commit the tell and its
			// client index between our two point reads. Re-read the index
			// before treating the pre-existing tell as a conflict; without
			// this reconciliation a loser fails instead of replaying the
			// winner.
			if existing, found, readErr := s.tellByClientKey(ctx, clientKey); readErr != nil {
				return Tell{}, false, readErr
			} else if found {
				if existing.Text != tell.Text || existing.Source != tell.Source {
					return Tell{}, false, ErrConflict
				}
				return existing, false, nil
			}
			return Tell{}, false, ErrConflict
		}
		orderRecord, orderExists, err := recordio.Get(ctx, s.hub, recordCollectionTells, tellOrderKey)
		if err != nil {
			return Tell{}, false, err
		}
		var order tellOrderDTO
		if orderExists {
			if err := json.Unmarshal(orderRecord.Data, &order); err != nil {
				return Tell{}, false, err
			}
		}
		order.Next++
		expectedOrder := int64(0)
		if orderExists {
			expectedOrder = orderRecord.Seq
		}

		tell.State = TellReceived
		data, err := json.Marshal(tellToDTO(tell, order.Next))
		if err != nil {
			return Tell{}, false, err
		}
		tellOp, err := ext.RecordPut(recordCollectionTells, tell.ID, 0, tellSortKey(order.Next, tell.ID), data)
		if err != nil {
			return Tell{}, false, err
		}
		clientOp, err := recordio.PutJSON(recordCollectionClients, clientKey, 0, []byte(clientKey), tellClientDTO{TellID: tell.ID})
		if err != nil {
			return Tell{}, false, err
		}
		orderOp, err := recordio.PutJSON(recordCollectionTells, tellOrderKey, expectedOrder, []byte(tellOrderKey), order)
		if err != nil {
			return Tell{}, false, err
		}
		if err := recordio.Commit(ctx, s.hub, []wire.RecordOperation{tellOp, clientOp, orderOp}); err != nil {
			if recordio.IsConflict(err) {
				continue
			}
			// A lost response may already have committed this exact tell.
			if existing, found, readErr := s.tellByClientKey(ctx, clientKey); readErr == nil && found {
				if existing.Text != tell.Text || existing.Source != tell.Source {
					return Tell{}, false, ErrConflict
				}
				return existing, false, nil
			}
			return Tell{}, false, err
		}
		return tell, true, nil
	}
	// Under sustained contention the CAS loop can exhaust its attempts even
	// though the winner committed the client index. Reconcile once before
	// surfacing a conflict; a genuinely different payload still conflicts.
	if existing, found, readErr := s.tellByClientKey(ctx, clientKey); readErr != nil {
		return Tell{}, false, readErr
	} else if found {
		if existing.Text != tell.Text || existing.Source != tell.Source {
			return Tell{}, false, ErrConflict
		}
		return existing, false, nil
	}
	return Tell{}, false, ErrConflict
}

func (s *RecordStore) GetTell(ctx context.Context, id string) (Tell, bool, error) {
	if err := s.available(); err != nil {
		return Tell{}, false, err
	}
	if id == tellOrderKey {
		return Tell{}, false, nil
	}
	record, found, err := recordio.Get(ctx, s.hub, recordCollectionTells, id)
	if err != nil || !found {
		return Tell{}, false, err
	}
	var dto tellDTO
	if err := json.Unmarshal(record.Data, &dto); err != nil {
		return Tell{}, false, err
	}
	return dto.tell(), true, nil
}

func (s *RecordStore) GetTellByClient(ctx context.Context, installationID, clientID string) (Tell, bool, error) {
	if err := s.available(); err != nil {
		return Tell{}, false, err
	}
	return s.tellByClientKey(ctx, tellIdempotencyKey(installationID, clientID))
}

func (s *RecordStore) tellByClientKey(ctx context.Context, clientKey string) (Tell, bool, error) {
	record, found, err := recordio.Get(ctx, s.hub, recordCollectionClients, clientKey)
	if err != nil || !found {
		return Tell{}, false, err
	}
	var index tellClientDTO
	if err := json.Unmarshal(record.Data, &index); err != nil {
		return Tell{}, false, err
	}
	return s.GetTell(ctx, index.TellID)
}

func (s *RecordStore) allTells(ctx context.Context) ([]tellDTO, error) {
	records, _, err := recordio.Scan(ctx, s.hub, wire.RecordsScanParams{
		Collection: recordCollectionTells, Order: "sort_asc", Limit: ext.RecordScanLimit,
	})
	if err != nil {
		return nil, err
	}
	out := make([]tellDTO, 0, len(records))
	for _, record := range records {
		if record.Key == tellOrderKey {
			continue
		}
		var dto tellDTO
		if err := json.Unmarshal(record.Data, &dto); err != nil {
			return nil, err
		}
		out = append(out, dto)
	}
	return out, nil
}

func (s *RecordStore) ListTells(ctx context.Context, q TellQuery) (TellPage, error) {
	if err := s.available(); err != nil {
		return TellPage{}, err
	}
	limit := clampPageSize(q.Limit)
	tells, err := s.allTells(ctx)
	if err != nil {
		return TellPage{}, err
	}
	total := len(tells)
	start, end, next, hasMore, err := pageBounds(total, limit, q.Cursor)
	if err != nil {
		return TellPage{}, err
	}
	items := make([]Tell, 0, end-start)
	for _, dto := range tells[start:end] {
		items = append(items, dto.tell())
	}
	return TellPage{Items: items, NextCursor: next, HasMore: hasMore}, nil
}

func (s *RecordStore) TellCounts(ctx context.Context) (TellCounts, error) {
	if err := s.available(); err != nil {
		return TellCounts{}, err
	}
	tells, err := s.allTells(ctx)
	if err != nil {
		return TellCounts{}, err
	}
	var counts TellCounts
	for _, dto := range tells {
		switch dto.State {
		case TellReceived:
			counts.Received++
		case TellDelivered:
			counts.Delivered++
		case TellExecuted:
			counts.Executed++
		case TellFailed:
			counts.Failed++
		}
	}
	return counts, nil
}

// LegacyFailed returns the preserved terminal failure reason for a migrated
// tell. Ordinary lifecycle transitions never move a failed row.
func (t Tell) LegacyFailed() (reason string, ok bool) {
	if t.State != TellFailed {
		return "", false
	}
	return t.LastFailure, true
}

// updateTell performs one compare-and-set transition. mutate returns false
// when the current row already represents the requested idempotent outcome.
func (s *RecordStore) updateTell(ctx context.Context, id string, mutate func(*Tell) (bool, error)) (Tell, error) {
	if err := s.available(); err != nil {
		return Tell{}, err
	}
	for attempt := 0; attempt < recordCreateAttempts; attempt++ {
		record, found, err := recordio.Get(ctx, s.hub, recordCollectionTells, id)
		if err != nil {
			return Tell{}, err
		}
		if !found || id == tellOrderKey {
			return Tell{}, ErrNotFound
		}
		var dto tellDTO
		if err := json.Unmarshal(record.Data, &dto); err != nil {
			return Tell{}, err
		}
		tell := dto.tell()
		changed, err := mutate(&tell)
		if err != nil {
			return Tell{}, err
		}
		if !changed {
			return tell, nil
		}
		next := tellToDTO(tell, dto.Order)
		data, err := json.Marshal(next)
		if err != nil {
			return Tell{}, err
		}
		op, err := ext.RecordPut(recordCollectionTells, id, record.Seq, record.SortKey, data)
		if err != nil {
			return Tell{}, err
		}
		if err := recordio.Commit(ctx, s.hub, []wire.RecordOperation{op}); err != nil {
			if recordio.IsConflict(err) {
				continue
			}
			return Tell{}, err
		}
		return tell, nil
	}
	return Tell{}, ErrConflict
}

func (s *RecordStore) MarkTellDelivered(ctx context.Context, id, deliveryID string, at time.Time) (Tell, error) {
	return s.updateTell(ctx, id, func(tell *Tell) (bool, error) {
		switch tell.State {
		case TellExecuted, TellDelivered:
			return false, nil
		case TellReceived:
			tell.State = TellDelivered
			tell.DeliveredAt = at
			tell.DeliveryID = deliveryID
			tell.LastFailure = ""
			return true, nil
		default:
			return false, ErrInvalidTransition
		}
	})
}

func (s *RecordStore) MarkTellExecuted(ctx context.Context, id, executionID string, at time.Time) (Tell, error) {
	return s.updateTell(ctx, id, func(tell *Tell) (bool, error) {
		switch tell.State {
		case TellExecuted:
			return false, nil
		case TellDelivered:
			tell.State = TellExecuted
			tell.ExecutedAt = at
			tell.ExecutionID = executionID
			return true, nil
		case TellReceived:
			return false, ErrInvalidTransition
		default:
			return false, ErrInvalidTransition
		}
	})
}

func (s *RecordStore) RecordTellAttempt(ctx context.Context, id, failure string, _ time.Time) (Tell, error) {
	return s.updateTell(ctx, id, func(tell *Tell) (bool, error) {
		if tell.State != TellReceived {
			return false, nil
		}
		tell.Attempts++
		tell.LastFailure = failure
		return true, nil
	})
}

func (s *RecordStore) GetWorkoutReceipt(ctx context.Context, key string) (WorkoutReceipt, bool, error) {
	if err := s.available(); err != nil {
		return WorkoutReceipt{}, false, err
	}
	record, found, err := recordio.Get(ctx, s.hub, recordCollectionWorkouts, key)
	if err != nil || !found {
		return WorkoutReceipt{}, false, err
	}
	var dto workoutReceiptDTO
	if err := json.Unmarshal(record.Data, &dto); err != nil {
		return WorkoutReceipt{}, false, err
	}
	return workoutReceiptFromDTO(dto), true, nil
}

func (s *RecordStore) SaveWorkoutReceipt(ctx context.Context, receipt WorkoutReceipt) (WorkoutReceipt, bool, error) {
	if err := s.available(); err != nil {
		return WorkoutReceipt{}, false, err
	}
	if receipt.Key == "" {
		return WorkoutReceipt{}, false, ErrInvalidQuery
	}
	if existing, found, err := s.GetWorkoutReceipt(ctx, receipt.Key); err != nil {
		return WorkoutReceipt{}, false, err
	} else if found {
		return existing, false, nil
	}
	data, err := json.Marshal(workoutReceiptToDTO(receipt))
	if err != nil {
		return WorkoutReceipt{}, false, err
	}
	op, err := ext.RecordPut(recordCollectionWorkouts, receipt.Key, 0, []byte(receipt.Key), data)
	if err != nil {
		return WorkoutReceipt{}, false, err
	}
	if err := recordio.Commit(ctx, s.hub, []wire.RecordOperation{op}); err != nil {
		if recordio.IsConflict(err) {
			if existing, found, readErr := s.GetWorkoutReceipt(ctx, receipt.Key); readErr == nil && found {
				return existing, false, nil
			}
		}
		return WorkoutReceipt{}, false, err
	}
	return receipt, true, nil
}

func (s *RecordStore) ListWorkoutReceipts(ctx context.Context, q WorkoutReceiptQuery) (WorkoutReceiptPage, error) {
	if err := s.available(); err != nil {
		return WorkoutReceiptPage{}, err
	}
	limit := clampPageSize(q.Limit)
	records, _, err := recordio.Scan(ctx, s.hub, wire.RecordsScanParams{
		Collection: recordCollectionWorkouts, Order: "seq_asc", Limit: ext.RecordScanLimit,
	})
	if err != nil {
		return WorkoutReceiptPage{}, err
	}
	receipts := make([]WorkoutReceipt, 0, len(records))
	for _, record := range records {
		var dto workoutReceiptDTO
		if err := json.Unmarshal(record.Data, &dto); err != nil {
			return WorkoutReceiptPage{}, err
		}
		receipts = append(receipts, workoutReceiptFromDTO(dto))
	}
	total := len(receipts)
	start, end, next, hasMore, err := pageBounds(total, limit, q.Cursor)
	if err != nil {
		return WorkoutReceiptPage{}, err
	}
	items := make([]WorkoutReceipt, 0, end-start)
	// Newest first, matching MemoryStore's reversed insertion order.
	for i := start; i < end; i++ {
		items = append(items, receipts[total-1-i])
	}
	return WorkoutReceiptPage{Items: items, NextCursor: next, HasMore: hasMore, Total: total}, nil
}

func workoutReceiptToDTO(receipt WorkoutReceipt) workoutReceiptDTO {
	return workoutReceiptDTO{
		Key: receipt.Key, WorkoutID: receipt.WorkoutID, TaskID: receipt.TaskID,
		TrainingDay: receipt.TrainingDay, AcceptedAt: receipt.AcceptedAt,
	}
}

func workoutReceiptFromDTO(dto workoutReceiptDTO) WorkoutReceipt {
	return WorkoutReceipt{
		Key: dto.Key, WorkoutID: dto.WorkoutID, TaskID: dto.TaskID,
		TrainingDay: dto.TrainingDay, AcceptedAt: dto.AcceptedAt,
	}
}
