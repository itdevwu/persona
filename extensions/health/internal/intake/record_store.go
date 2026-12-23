package intake

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// RecordStore keeps Intake's business data in three exact-grant collections.
// The host owns installation partitioning and storage revisions; all DTO and
// index decisions here remain private to Intake.
const (
	recordCollectionEntries    = "entries"
	recordCollectionOperations = "operations"
	recordCollectionState      = "state"

	recordStateSettings = "settings"
	recordStateItems    = "items"
	recordStateReminder = "reminder"
	recordStateReceipt  = "import_receipt"
)

var errRecordCAS = errors.New("health intake: record storage compare-and-set failed")

// RecordStore is the production Store backed by the public structured-record
// RPCs. It never falls back to process memory when the host lacks the ability.
type RecordStore struct{ hub *ext.Hub }

// NewRecordStore constructs an Intake store over an authorized Hub. Callers
// must only use it after checking storage_records and the three collections.
func NewRecordStore(hub *ext.Hub) *RecordStore { return &RecordStore{hub: hub} }

var _ Store = (*RecordStore)(nil)

type recordEntryDTO struct {
	ID           EntryID    `json:"id"`
	Kind         Kind       `json:"kind"`
	AmountTenths int64      `json:"amount_tenths"`
	At           time.Time  `json:"at"`
	Note         string     `json:"note,omitempty"`
	Zone         string     `json:"zone,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	DeletedAt    *time.Time `json:"deleted_at,omitempty"`
}

type recordOperationDTO struct {
	EntryID      EntryID `json:"entry_id,omitempty"`
	Kind         Kind    `json:"kind,omitempty"`
	AmountTenths int64   `json:"amount_tenths,omitempty"`
	Note         string  `json:"note,omitempty"`
	// Preparation is written before a default-cup execute. Quick is the final durable receipt and remains after the
	// bounded reminder cache evicts this operation.
	Preparation *QuickPreparation   `json:"preparation,omitempty"`
	Quick       *QuickReceiptRecord `json:"quick,omitempty"`
}

// UnmarshalJSON accepts the PascalCase operation fields written briefly by the X2-A change alongside the stable
// snake_case encoding. Older persisted rows use entry_id/amount_tenths, so canonical writes stay snake_case.
func (d *recordOperationDTO) UnmarshalJSON(data []byte) error {
	type canonical recordOperationDTO
	var decoded canonical
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var legacy struct {
		EntryID      EntryID `json:"EntryID"`
		Kind         Kind    `json:"Kind"`
		AmountTenths int64   `json:"AmountTenths"`
		Note         string  `json:"Note"`
	}
	if err := json.Unmarshal(data, &legacy); err != nil {
		return err
	}
	if decoded.EntryID == "" {
		decoded.EntryID = legacy.EntryID
	}
	if decoded.Kind == "" {
		decoded.Kind = legacy.Kind
	}
	if decoded.AmountTenths == 0 {
		decoded.AmountTenths = legacy.AmountTenths
	}
	if decoded.Note == "" {
		decoded.Note = legacy.Note
	}
	*d = recordOperationDTO(decoded)
	return nil
}

type recordReminderDTO struct {
	Last                 time.Time                      `json:"last,omitempty"`
	Snooze               time.Time                      `json:"snooze,omitempty"`
	Reason               ReminderReason                 `json:"reason,omitempty"`
	Pending              *PendingReminder               `json:"pending,omitempty"`
	Installation         string                         `json:"installation,omitempty"`
	RevokedInstallations []string                       `json:"revoked_installations,omitempty"`
	Occurrences          map[string]recordOccurrenceDTO `json:"occurrences,omitempty"`
	QuickReceipts        map[string]QuickReceiptRecord  `json:"quick_receipts,omitempty"`
}

type recordOccurrenceDTO struct {
	Ref              string                  `json:"ref"`
	LegacyID         string                  `json:"legacy_id,omitempty"`
	Installation     string                  `json:"installation,omitempty"`
	IssuedAt         time.Time               `json:"issued_at"`
	ExpiresAt        time.Time               `json:"expires_at"`
	SettingsHash     string                  `json:"settings_hash,omitempty"`
	ItemsRevision    int64                   `json:"items_revision"`
	ReminderLast     time.Time               `json:"reminder_last,omitempty"`
	ReminderSnooze   time.Time               `json:"reminder_snooze,omitempty"`
	AllowedActions   []ReminderAction        `json:"allowed_actions,omitempty"`
	PresetTenths     int64                   `json:"preset_tenths"`
	State            ReminderOccurrenceState `json:"state"`
	WinningOperation string                  `json:"winning_operation,omitempty"`
	WinningAction    ReminderAction          `json:"winning_action,omitempty"`
	EntryID          EntryID                 `json:"entry_id,omitempty"`
	SnoozeUntil      time.Time               `json:"snooze_until,omitempty"`
	ConfirmedAt      time.Time               `json:"confirmed_at,omitempty"`
}

type storedRecord struct {
	data     []byte
	sequence int64
	found    bool
}

func (s *RecordStore) AddEntry(ctx context.Context, command AddEntry) (Entry, bool, error) {
	if s == nil || s.hub == nil {
		return Entry{}, false, ErrUnavailable
	}
	if command.Operation != "" {
		if existing, found, err := s.operationEntry(ctx, OperationID(command.Operation)); err != nil {
			return Entry{}, false, err
		} else if found {
			if !sameEntryOperation(existing, command) {
				return existing, false, ErrOperationConflict
			}
			return existing, false, nil
		}
	}
	if existing, found, err := s.entry(ctx, command.ID); err != nil {
		return Entry{}, false, err
	} else if found {
		if command.Operation != "" && !sameEntryOperation(existing, command) {
			return existing, false, ErrOperationConflict
		}
		return existing, false, nil
	}

	now := time.Now().UTC()
	dto := recordEntryDTO{
		ID: command.ID, Kind: command.Kind, AmountTenths: command.Amount.Tenths(),
		At: command.At, Note: command.Note, Zone: command.Zone, CreatedAt: now,
	}
	entryData, err := json.Marshal(dto)
	if err != nil {
		return Entry{}, false, err
	}
	entryOp, err := ext.RecordPut(recordCollectionEntries, string(command.ID), 0, entryTimeKey(command.At, command.ID), entryData)
	if err != nil {
		return Entry{}, false, err
	}
	ops := []wire.RecordOperation{entryOp}
	if command.Operation != "" {
		operationData, err := json.Marshal(recordOperationDTO{
			EntryID: command.ID, Kind: command.Kind, AmountTenths: command.Amount.Tenths(), Note: command.Note,
		})
		if err != nil {
			return Entry{}, false, err
		}
		operationOp, err := ext.RecordPut(recordCollectionOperations, string(command.Operation), 0,
			[]byte(string(command.Operation)), operationData)
		if err != nil {
			return Entry{}, false, err
		}
		ops = append(ops, operationOp)
	}
	if err := s.commit(ctx, ops); err != nil {
		// A lost response or a concurrent first writer may already have committed
		// the winner. Reconcile by stable operation/entry identity before failing.
		if existing, found, readErr := s.operationEntry(ctx, command.Operation); readErr == nil && found {
			if command.Operation != "" && !sameEntryOperation(existing, command) {
				return existing, false, ErrOperationConflict
			}
			return existing, false, nil
		}
		if existing, found, readErr := s.entry(ctx, command.ID); readErr == nil && found {
			if command.Operation != "" && !sameEntryOperation(existing, command) {
				return existing, false, ErrOperationConflict
			}
			return existing, false, nil
		}
		return Entry{}, false, err
	}
	saved, found, err := s.entry(ctx, command.ID)
	if err != nil {
		return Entry{}, false, err
	}
	if !found {
		return Entry{}, false, ErrUnavailable
	}
	return saved, true, nil
}

func (s *RecordStore) UndoEntry(ctx context.Context, id EntryID) (*Entry, bool, error) {
	if s == nil || s.hub == nil {
		return nil, false, ErrUnavailable
	}
	for attempt := 0; attempt < 4; attempt++ {
		record, err := s.one(ctx, recordCollectionEntries, string(id))
		if err != nil {
			return nil, false, err
		}
		if !record.found {
			return nil, false, nil
		}
		entry, err := decodeEntry(record)
		if err != nil {
			return nil, false, err
		}
		if entry.DeletedAt != nil {
			return &entry, false, nil
		}
		now := time.Now().UTC()
		dto := entryDTO(entry)
		dto.DeletedAt = &now
		data, err := json.Marshal(dto)
		if err != nil {
			return nil, false, err
		}
		op, err := ext.RecordPut(recordCollectionEntries, string(id), record.sequence, entryTimeKey(entry.At, id), data)
		if err != nil {
			return nil, false, err
		}
		if err := s.commit(ctx, []wire.RecordOperation{op}); err != nil {
			if isRecordConflict(err) {
				continue
			}
			if current, found, readErr := s.entry(ctx, id); readErr == nil && found && current.DeletedAt != nil {
				return &current, true, nil
			}
			return nil, false, err
		}
		current, found, err := s.entry(ctx, id)
		if err != nil || !found {
			return nil, false, err
		}
		return &current, true, nil
	}
	return nil, false, errRecordCAS
}

func (s *RecordStore) EntriesBetween(ctx context.Context, from, until time.Time) ([]Entry, error) {
	if s == nil || s.hub == nil {
		return nil, ErrUnavailable
	}
	lower := base64.StdEncoding.EncodeToString(entryTimeBound(from))
	upper := base64.StdEncoding.EncodeToString(entryTimeBound(until))
	var entries []Entry
	var cursor string
	for {
		page, err := s.hub.RecordsScan(ctx, wire.RecordsScanParams{
			Collection: recordCollectionEntries, Order: "sort_asc",
			LowerB64: lower, UpperB64: upper, Cursor: cursor, Limit: 256,
		})
		if err != nil {
			if isRecordConflict(err) && cursor != "" {
				entries = nil
				cursor = ""
				continue
			}
			return nil, err
		}
		for _, record := range page.Records {
			stored, err := decodeStoredRecord(wire.RecordLookup{Found: true, Record: &record})
			if err != nil {
				return nil, err
			}
			entry, err := decodeEntry(stored)
			if err != nil {
				return nil, err
			}
			if entry.DeletedAt == nil && !entry.At.Before(from) && entry.At.Before(until) {
				entries = append(entries, entry)
			}
		}
		if !page.HasMore {
			break
		}
		if page.NextCursor == "" || page.NextCursor == cursor {
			return nil, ErrUnavailable
		}
		cursor = page.NextCursor
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].At.Equal(entries[j].At) {
			return entries[i].ID < entries[j].ID
		}
		return entries[i].At.Before(entries[j].At)
	})
	return entries, nil
}

func (s *RecordStore) LoadSettings(ctx context.Context) (Settings, error) {
	settings, _, err := s.LoadQuickSettings(ctx)
	return settings, err
}

// LoadQuickSettings returns the settings value together with its state-record revision. The revision is checked in the
// same transaction as a default-cup quick write so a cup change between prepare and commit cannot pass silently.
func (s *RecordStore) LoadQuickSettings(ctx context.Context) (Settings, int64, error) {
	if s == nil || s.hub == nil {
		return Settings{}, 0, ErrUnavailable
	}
	record, err := s.state(ctx, recordStateSettings)
	if err != nil {
		return Settings{}, 0, err
	}
	if !record.found {
		return DefaultSettings(), 0, nil
	}
	var settings Settings
	if err := json.Unmarshal(record.data, &settings); err != nil {
		return Settings{}, 0, err
	}
	if settings.Validate() != nil {
		settings = DefaultSettings()
	}
	return settings, revisionOrZero(record), nil
}

func (s *RecordStore) SaveSettings(ctx context.Context, settings Settings) error {
	for attempt := 0; attempt < 4; attempt++ {
		record, err := s.state(ctx, recordStateSettings)
		if err != nil {
			return err
		}
		data, err := json.Marshal(settings)
		if err != nil {
			return err
		}
		expected := revisionOrZero(record)
		op, err := ext.RecordPut(recordCollectionState, recordStateSettings, expected, []byte(recordStateSettings), data)
		if err != nil {
			return err
		}
		if err := s.commit(ctx, []wire.RecordOperation{op}); err != nil {
			if isRecordConflict(err) {
				continue
			}
			if current, readErr := s.LoadSettings(ctx); readErr == nil && current == settings {
				return nil
			}
			return err
		}
		return nil
	}
	return errRecordCAS
}

func (s *RecordStore) LoadItems(ctx context.Context) (ItemState, error) {
	record, err := s.state(ctx, recordStateItems)
	if err != nil {
		return ItemState{}, err
	}
	if !record.found {
		return ItemState{}, nil
	}
	var state ItemState
	if err := json.Unmarshal(record.data, &state); err != nil {
		return ItemState{}, err
	}
	return state, nil
}

func (s *RecordStore) SaveItems(ctx context.Context, expected int64, next ItemState) (ItemState, error) {
	record, err := s.state(ctx, recordStateItems)
	if err != nil {
		return ItemState{}, err
	}
	current, err := s.LoadItems(ctx)
	if err != nil {
		return ItemState{}, err
	}
	if current.Revision != expected {
		return ItemState{}, &RevisionConflict{Current: current}
	}
	next.Revision = expected + 1
	next.Saved = true
	data, err := json.Marshal(next)
	if err != nil {
		return ItemState{}, err
	}
	op, err := ext.RecordPut(recordCollectionState, recordStateItems, revisionOrZero(record), []byte(recordStateItems), data)
	if err != nil {
		return ItemState{}, err
	}
	if err := s.commit(ctx, []wire.RecordOperation{op}); err != nil {
		latest, loadErr := s.LoadItems(ctx)
		if loadErr == nil && (isRecordConflict(err) || latest.Revision != expected) {
			if latest.Revision == next.Revision && sameItems(latest, next) {
				return next, nil
			}
			return ItemState{}, &RevisionConflict{Current: latest}
		}
		return ItemState{}, err
	}
	return next, nil
}

func (s *RecordStore) LoadReminder(ctx context.Context) (ReminderState, error) {
	record, err := s.state(ctx, recordStateReminder)
	if err != nil {
		return ReminderState{}, err
	}
	if !record.found {
		return ReminderState{}, nil
	}
	var dto recordReminderDTO
	if err := json.Unmarshal(record.data, &dto); err != nil {
		return ReminderState{}, err
	}
	return reminderFromDTO(dto), nil
}

func (s *RecordStore) CompareAndSetReminder(ctx context.Context, expected, next ReminderState) (bool, error) {
	record, err := s.state(ctx, recordStateReminder)
	if err != nil {
		return false, err
	}
	current := ReminderState{}
	if record.found {
		if current, err = s.LoadReminder(ctx); err != nil {
			return false, err
		}
	}
	if !sameReminderRecord(current, expected) {
		return false, nil
	}
	data, err := json.Marshal(reminderToDTO(next))
	if err != nil {
		return false, err
	}
	op, err := ext.RecordPut(recordCollectionState, recordStateReminder, revisionOrZero(record), []byte(recordStateReminder), data)
	if err != nil {
		return false, err
	}
	if err := s.commit(ctx, []wire.RecordOperation{op}); err != nil {
		latest, loadErr := s.LoadReminder(ctx)
		if loadErr == nil && sameReminderRecord(latest, next) {
			return true, nil
		}
		if isRecordConflict(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (s *RecordStore) ImportEntries(ctx context.Context, rows []Entry) (int, error) {
	if s == nil || s.hub == nil {
		return 0, ErrUnavailable
	}
	unique := make([]Entry, 0, len(rows))
	seen := make(map[EntryID]struct{}, len(rows))
	for _, row := range rows {
		if _, exists := seen[row.ID]; exists {
			continue
		}
		seen[row.ID] = struct{}{}
		if row.CreatedAt.IsZero() {
			row.CreatedAt = time.Now().UTC()
		}
		unique = append(unique, row)
	}
	added := 0
	for start := 0; start < len(unique); start += 100 {
		end := min(start+100, len(unique))
		batch := unique[start:end]
		committed := false
		for attempt := 0; attempt < 4 && !committed; attempt++ {
			ids := make([]string, len(batch))
			for i := range batch {
				ids[i] = string(batch[i].ID)
			}
			existing, err := s.getMany(ctx, recordCollectionEntries, ids)
			if err != nil {
				return added, err
			}
			missing := make([]Entry, 0, len(batch)-len(existing))
			for _, row := range batch {
				if _, found := existing[string(row.ID)]; !found {
					missing = append(missing, row)
				}
			}
			if len(missing) == 0 {
				committed = true
				break
			}
			ops := make([]wire.RecordOperation, 0, len(missing))
			for _, row := range missing {
				data, err := json.Marshal(entryDTO(row))
				if err != nil {
					return added, err
				}
				op, err := ext.RecordPut(recordCollectionEntries, string(row.ID), 0, entryTimeKey(row.At, row.ID), data)
				if err != nil {
					return added, err
				}
				ops = append(ops, op)
			}
			if err := s.commit(ctx, ops); err != nil {
				if isRecordConflict(err) {
					continue
				}
				return added, err
			}
			added += len(missing)
			committed = true
		}
		if !committed {
			return added, errRecordCAS
		}
	}
	return added, nil
}

func (s *RecordStore) LoadImportReceipt(ctx context.Context) (ImportReceipt, bool, error) {
	record, err := s.state(ctx, recordStateReceipt)
	if err != nil {
		return ImportReceipt{}, false, err
	}
	if !record.found {
		return ImportReceipt{}, false, nil
	}
	var receipt ImportReceipt
	if err := json.Unmarshal(record.data, &receipt); err != nil {
		return ImportReceipt{}, false, err
	}
	return receipt, true, nil
}

func (s *RecordStore) FinishWaterImport(ctx context.Context, settings Settings, reminder ReminderState, receipt ImportReceipt) error {
	for attempt := 0; attempt < 4; attempt++ {
		records, err := s.getMany(ctx, recordCollectionState, []string{recordStateSettings, recordStateReminder, recordStateReceipt})
		if err != nil {
			return err
		}
		settingsData, err := json.Marshal(settings)
		if err != nil {
			return err
		}
		reminderData, err := json.Marshal(reminderToDTO(reminder))
		if err != nil {
			return err
		}
		receiptData, err := json.Marshal(receipt)
		if err != nil {
			return err
		}
		ops := make([]wire.RecordOperation, 0, 3)
		for _, item := range []struct {
			key  string
			data []byte
		}{{recordStateSettings, settingsData}, {recordStateReminder, reminderData}, {recordStateReceipt, receiptData}} {
			expected := int64(0)
			if current, ok := records[item.key]; ok {
				expected = current.sequence
			}
			op, err := ext.RecordPut(recordCollectionState, item.key, expected, []byte(item.key), item.data)
			if err != nil {
				return err
			}
			ops = append(ops, op)
		}
		if err := s.commit(ctx, ops); err != nil {
			if isRecordConflict(err) {
				continue
			}
			return err
		}
		return nil
	}
	return errRecordCAS
}

func (s *RecordStore) operationEntry(ctx context.Context, operation OperationID) (Entry, bool, error) {
	if operation == "" {
		return Entry{}, false, nil
	}
	records, err := s.getMany(ctx, recordCollectionOperations, []string{string(operation)})
	if err != nil {
		return Entry{}, false, err
	}
	record, ok := records[string(operation)]
	if !ok {
		return Entry{}, false, nil
	}
	var operationDTO recordOperationDTO
	if err := json.Unmarshal(record.data, &operationDTO); err != nil {
		return Entry{}, false, err
	}
	return s.entry(ctx, operationDTO.EntryID)
}

func (s *RecordStore) loadOperationDTO(ctx context.Context, operation OperationID) (recordOperationDTO, storedRecord, error) {
	record, err := s.one(ctx, recordCollectionOperations, string(operation))
	if err != nil || !record.found {
		return recordOperationDTO{}, record, err
	}
	var dto recordOperationDTO
	if err := json.Unmarshal(record.data, &dto); err != nil {
		return recordOperationDTO{}, record, err
	}
	return dto, record, nil
}

// LoadQuickOperation reads the unbounded durable operation index, not the 64-entry reminder receipt cache.
func (s *RecordStore) LoadQuickOperation(ctx context.Context, operation string) (quickOperationState, bool, error) {
	if s == nil || s.hub == nil {
		return quickOperationState{}, false, ErrUnavailable
	}
	dto, record, err := s.loadOperationDTO(ctx, quickEntryOperation(operation))
	if err != nil {
		return quickOperationState{}, false, err
	}
	if !record.found {
		return quickOperationState{}, false, nil
	}
	return quickOperationState{EntryID: dto.EntryID, Preparation: dto.Preparation, Receipt: dto.Quick}, true, nil
}

// SaveQuickPreparation records the exact default-cup value and settings revision confirmed by the owner.
func (s *RecordStore) SaveQuickPreparation(ctx context.Context, operation string,
	preparation QuickPreparation) (quickOperationState, error) {
	if s == nil || s.hub == nil {
		return quickOperationState{}, ErrUnavailable
	}
	op := quickEntryOperation(operation)
	_, record, err := s.loadOperationDTO(ctx, op)
	if err != nil {
		return quickOperationState{}, err
	}
	if record.found {
		return quickOperationState{}, errRecordCAS
	}
	data, err := json.Marshal(recordOperationDTO{Preparation: &preparation})
	if err != nil {
		return quickOperationState{}, err
	}
	put, err := ext.RecordPut(recordCollectionOperations, string(op), 0, []byte(op), data)
	if err != nil {
		return quickOperationState{}, err
	}
	if err := s.commit(ctx, []wire.RecordOperation{put}); err != nil {
		if isRecordConflict(err) {
			return quickOperationState{}, errRecordCAS
		}
		return quickOperationState{}, err
	}
	return quickOperationState{Preparation: &preparation}, nil
}

// CommitQuick commits at most one entry, the durable operation/receipt record and the reminder state as one record
// batch. A settings revision check can be part of the same batch. No second receipt-only transaction is needed.
func (s *RecordStore) CommitQuick(ctx context.Context, commit quickCommit) (quickCommitResult, error) {
	if s == nil || s.hub == nil {
		return quickCommitResult{}, ErrUnavailable
	}
	op := quickEntryOperation(commit.Operation)
	opDTO, opRecord, err := s.loadOperationDTO(ctx, op)
	if err != nil {
		return quickCommitResult{}, err
	}
	if opDTO.Quick != nil {
		if err := checkQuickCommitReceipt(*opDTO.Quick, commit.Receipt); err != nil {
			return quickCommitResult{}, err
		}
		return quickCommitResult{Receipt: *opDTO.Quick, Changed: false}, nil
	}
	if opDTO.EntryID != "" {
		// An older process committed the entry but crashed before its receipt. Do not overwrite that operation under a
		// new identity; the caller can reconcile it through the legacy path.
		return quickCommitResult{}, ErrOperationConflict
	}
	if prep := opDTO.Preparation; prep != nil &&
		(prep.DeviceID != commit.Receipt.DeviceID || prep.Installation != commit.Receipt.Installation ||
			prep.InputHash != commit.Receipt.InputHash || prep.Action != commit.Receipt.Action) {
		return quickCommitResult{}, ErrQuickConflict
	}

	reminderRecord, err := s.state(ctx, recordStateReminder)
	if err != nil {
		return quickCommitResult{}, err
	}
	current := ReminderState{}
	if reminderRecord.found {
		dto := recordReminderDTO{}
		if err := json.Unmarshal(reminderRecord.data, &dto); err != nil {
			return quickCommitResult{}, err
		}
		current = reminderFromDTO(dto)
	}
	if !sameReminderRecord(current, commit.Expected) {
		return quickCommitResult{}, errRecordCAS
	}

	now := time.Now().UTC()
	receipt := commit.Receipt
	receipt.ConfirmedAt = now
	next := cloneReminderState(commit.Next)
	if next.QuickReceipts == nil {
		next.QuickReceipts = map[string]QuickReceiptRecord{}
	}
	next.QuickReceipts[receipt.Operation] = receipt

	result := quickCommitResult{Receipt: receipt, Changed: true}
	ops := make([]wire.RecordOperation, 0, 4)
	if commit.SettingsRevision != nil {
		ops = append(ops, ext.RecordCheck(recordCollectionState, recordStateSettings, *commit.SettingsRevision))
	}
	if commit.Entry != nil {
		command := *commit.Entry
		if command.Operation == "" {
			command.Operation = op
		}
		if command.ID == "" {
			command.ID = operationEntryID(command.Operation)
		}
		entry := Entry{
			ID: command.ID, Kind: command.Kind, Amount: command.Amount, At: command.At, Note: command.Note,
			Zone: command.Zone, CreatedAt: now,
		}
		entryData, err := json.Marshal(entryDTO(entry))
		if err != nil {
			return quickCommitResult{}, err
		}
		entryPut, err := ext.RecordPut(recordCollectionEntries, string(entry.ID), 0,
			entryTimeKey(entry.At, entry.ID), entryData)
		if err != nil {
			return quickCommitResult{}, err
		}
		ops = append(ops, entryPut)
		opDTO.EntryID = entry.ID
		opDTO.Kind = entry.Kind
		opDTO.AmountTenths = entry.Amount.Tenths()
		opDTO.Note = entry.Note
		result.Entry = entry
		if now.After(next.Last) {
			next.Last = now
		}
	}
	for ref, occurrence := range next.Occurrences {
		if occurrence.WinningOperation == receipt.Operation {
			occurrence.ConfirmedAt = now
			if result.Entry.ID != "" {
				occurrence.EntryID = result.Entry.ID
			}
			next.Occurrences[ref] = occurrence
		}
	}
	opDTO.Quick = &receipt
	operationData, err := json.Marshal(opDTO)
	if err != nil {
		return quickCommitResult{}, err
	}
	operationPut, err := ext.RecordPut(recordCollectionOperations, string(op), revisionOrZero(opRecord),
		[]byte(op), operationData)
	if err != nil {
		return quickCommitResult{}, err
	}
	reminderData, err := json.Marshal(reminderToDTO(next))
	if err != nil {
		return quickCommitResult{}, err
	}
	reminderPut, err := ext.RecordPut(recordCollectionState, recordStateReminder, revisionOrZero(reminderRecord),
		[]byte(recordStateReminder), reminderData)
	if err != nil {
		return quickCommitResult{}, err
	}
	ops = append(ops, operationPut, reminderPut)
	if err := s.commit(ctx, ops); err != nil {
		// A lost commit response is uncertain. If the identical durable operation is now visible, return its original
		// receipt; otherwise a definite revision conflict is retried by the caller.
		if committed, _, readErr := s.loadOperationDTO(ctx, op); readErr == nil && committed.Quick != nil {
			if err := checkQuickCommitReceipt(*committed.Quick, commit.Receipt); err != nil {
				return quickCommitResult{}, err
			}
			return quickCommitResult{Receipt: *committed.Quick, Changed: false}, nil
		}
		if isRecordConflict(err) {
			return quickCommitResult{}, errRecordCAS
		}
		return quickCommitResult{}, err
	}
	return result, nil
}

func (s *RecordStore) entry(ctx context.Context, id EntryID) (Entry, bool, error) {
	record, err := s.one(ctx, recordCollectionEntries, string(id))
	if err != nil || !record.found {
		return Entry{}, false, err
	}
	entry, err := decodeEntry(record)
	return entry, true, err
}

func (s *RecordStore) state(ctx context.Context, key string) (storedRecord, error) {
	return s.one(ctx, recordCollectionState, key)
}

func (s *RecordStore) one(ctx context.Context, collection, key string) (storedRecord, error) {
	records, err := s.getMany(ctx, collection, []string{key})
	if err != nil {
		return storedRecord{}, err
	}
	return records[key], nil
}

func (s *RecordStore) getMany(ctx context.Context, collection string, keys []string) (map[string]storedRecord, error) {
	out := make(map[string]storedRecord, len(keys))
	for len(keys) > 0 {
		n := min(len(keys), ext.RecordGetKeys)
		batch := keys[:n]
		result, err := s.hub.RecordsGet(ctx, wire.RecordsGetParams{Collection: collection, Keys: batch})
		if err != nil {
			return nil, err
		}
		if result.Consumed < 1 || result.Consumed > len(batch) || result.Consumed > len(result.Results) {
			return nil, ErrUnavailable
		}
		for _, lookup := range result.Results[:result.Consumed] {
			record, err := decodeStoredRecord(lookup)
			if err != nil {
				return nil, err
			}
			if record.found {
				out[lookup.Key] = record
			}
		}
		keys = keys[result.Consumed:]
	}
	return out, nil
}

func (s *RecordStore) commit(ctx context.Context, ops []wire.RecordOperation) error {
	if len(ops) == 0 {
		return nil
	}
	request, err := s.hub.StorageRequest(ctx)
	if err != nil {
		return err
	}
	_, err = s.hub.RecordsCommit(ctx, ext.RecordBatch{RequestID: request.RequestID, Ops: ops})
	return err
}

func decodeStoredRecord(lookup wire.RecordLookup) (storedRecord, error) {
	if !lookup.Found || lookup.Record == nil {
		return storedRecord{}, nil
	}
	sequence, err := strconv.ParseInt(lookup.Record.Seq, 10, 64)
	if err != nil || sequence <= 0 {
		return storedRecord{}, ErrUnavailable
	}
	data, err := base64.StdEncoding.Strict().DecodeString(lookup.Record.DataB64)
	if err != nil {
		return storedRecord{}, err
	}
	return storedRecord{data: data, sequence: sequence, found: true}, nil
}

func decodeEntry(record storedRecord) (Entry, error) {
	var dto recordEntryDTO
	if err := json.Unmarshal(record.data, &dto); err != nil {
		return Entry{}, err
	}
	return Entry{
		ID: dto.ID, Kind: dto.Kind, Amount: AmountFromTenths(dto.AmountTenths), At: dto.At,
		Note: dto.Note, Zone: dto.Zone, Seq: record.sequence, CreatedAt: dto.CreatedAt, DeletedAt: dto.DeletedAt,
	}, nil
}

func entryDTO(entry Entry) recordEntryDTO {
	return recordEntryDTO{
		ID: entry.ID, Kind: entry.Kind, AmountTenths: entry.Amount.Tenths(), At: entry.At,
		Note: entry.Note, Zone: entry.Zone, CreatedAt: entry.CreatedAt, DeletedAt: entry.DeletedAt,
	}
}

func sameEntryOperation(existing Entry, command AddEntry) bool {
	return existing.Kind == command.Kind && existing.Amount == command.Amount && existing.Note == command.Note
}

func revisionOrZero(record storedRecord) int64 {
	if !record.found {
		return 0
	}
	return record.sequence
}

func entryTimeBound(at time.Time) []byte {
	key := make([]byte, 12)
	seconds := uint64(at.Unix()) ^ (uint64(1) << 63)
	binary.BigEndian.PutUint64(key[:8], seconds)
	binary.BigEndian.PutUint32(key[8:], uint32(at.Nanosecond()))
	return key
}

func entryTimeKey(at time.Time, id EntryID) []byte {
	bound := entryTimeBound(at)
	bound = append(bound, 0)
	return append(bound, id...)
}

func isRecordConflict(err error) bool {
	var coded *ext.Error
	return errors.As(err, &coded) && coded.Code == "storage_conflict"
}

func sameItems(a, b ItemState) bool {
	return a.Revision == b.Revision && a.Saved == b.Saved && slicesEqual(a.Items, b.Items) && slicesEqual(a.Unknown, b.Unknown)
}

func slicesEqual[T comparable](a, b []T) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func reminderToDTO(state ReminderState) recordReminderDTO {
	dto := recordReminderDTO{
		Last: state.Last, Snooze: state.Snooze, Reason: state.Reason, Pending: state.Pending,
		Installation: state.Installation, RevokedInstallations: state.RevokedInstallations,
		QuickReceipts: state.QuickReceipts,
	}
	if state.Occurrences != nil {
		dto.Occurrences = make(map[string]recordOccurrenceDTO, len(state.Occurrences))
		for key, occurrence := range state.Occurrences {
			dto.Occurrences[key] = recordOccurrenceDTO{
				Ref: occurrence.Ref, LegacyID: occurrence.LegacyID, Installation: occurrence.Installation,
				IssuedAt: occurrence.IssuedAt, ExpiresAt: occurrence.ExpiresAt, SettingsHash: occurrence.SettingsHash,
				ItemsRevision: occurrence.ItemsRevision, ReminderLast: occurrence.ReminderLast,
				ReminderSnooze: occurrence.ReminderSnooze, AllowedActions: occurrence.AllowedActions,
				PresetTenths: occurrence.PresetAmount.Tenths(), State: occurrence.State,
				WinningOperation: occurrence.WinningOperation, WinningAction: occurrence.WinningAction,
				EntryID: occurrence.EntryID, SnoozeUntil: occurrence.SnoozeUntil, ConfirmedAt: occurrence.ConfirmedAt,
			}
		}
	}
	return dto
}

func reminderFromDTO(dto recordReminderDTO) ReminderState {
	state := ReminderState{
		Last: dto.Last, Snooze: dto.Snooze, Reason: dto.Reason, Pending: dto.Pending,
		Installation: dto.Installation, RevokedInstallations: dto.RevokedInstallations,
		QuickReceipts: dto.QuickReceipts,
	}
	if dto.Occurrences != nil {
		state.Occurrences = make(map[string]ReminderOccurrence, len(dto.Occurrences))
		for key, occurrence := range dto.Occurrences {
			state.Occurrences[key] = ReminderOccurrence{
				Ref: occurrence.Ref, LegacyID: occurrence.LegacyID, Installation: occurrence.Installation,
				IssuedAt: occurrence.IssuedAt, ExpiresAt: occurrence.ExpiresAt, SettingsHash: occurrence.SettingsHash,
				ItemsRevision: occurrence.ItemsRevision, ReminderLast: occurrence.ReminderLast,
				ReminderSnooze: occurrence.ReminderSnooze, AllowedActions: occurrence.AllowedActions,
				PresetAmount: AmountFromTenths(occurrence.PresetTenths), State: occurrence.State,
				WinningOperation: occurrence.WinningOperation, WinningAction: occurrence.WinningAction,
				EntryID: occurrence.EntryID, SnoozeUntil: occurrence.SnoozeUntil, ConfirmedAt: occurrence.ConfirmedAt,
			}
		}
	}
	return state
}

func sameReminderRecord(a, b ReminderState) bool {
	if !a.Last.Equal(b.Last) || !a.Snooze.Equal(b.Snooze) || a.Reason != b.Reason || a.Installation != b.Installation ||
		!slices.Equal(a.RevokedInstallations, b.RevokedInstallations) ||
		len(a.Occurrences) != len(b.Occurrences) || len(a.QuickReceipts) != len(b.QuickReceipts) {
		return false
	}
	if a.Pending == nil || b.Pending == nil {
		if (a.Pending == nil) != (b.Pending == nil) {
			return false
		}
	} else if a.Pending.OccurrenceID != b.Pending.OccurrenceID || a.Pending.OccurrenceRef != b.Pending.OccurrenceRef ||
		a.Pending.Title != b.Pending.Title || a.Pending.Body != b.Pending.Body || !a.Pending.RetryAt.Equal(b.Pending.RetryAt) {
		return false
	}
	for ref, ao := range a.Occurrences {
		bo, ok := b.Occurrences[ref]
		if !ok || ao.Ref != bo.Ref || ao.LegacyID != bo.LegacyID || ao.Installation != bo.Installation ||
			!ao.IssuedAt.Equal(bo.IssuedAt) || !ao.ExpiresAt.Equal(bo.ExpiresAt) ||
			ao.SettingsHash != bo.SettingsHash || ao.ItemsRevision != bo.ItemsRevision ||
			!ao.ReminderLast.Equal(bo.ReminderLast) || !ao.ReminderSnooze.Equal(bo.ReminderSnooze) ||
			!equalActions(ao.AllowedActions, bo.AllowedActions) || ao.PresetAmount != bo.PresetAmount ||
			ao.State != bo.State || ao.WinningOperation != bo.WinningOperation || ao.WinningAction != bo.WinningAction ||
			ao.EntryID != bo.EntryID || !ao.SnoozeUntil.Equal(bo.SnoozeUntil) || !ao.ConfirmedAt.Equal(bo.ConfirmedAt) {
			return false
		}
	}
	for operation, ar := range a.QuickReceipts {
		br, ok := b.QuickReceipts[operation]
		if !ok || ar.Operation != br.Operation || ar.DeviceID != br.DeviceID || ar.Installation != br.Installation ||
			ar.InputHash != br.InputHash || ar.Action != br.Action || ar.AmountTenths != br.AmountTenths ||
			ar.ReceiptID != br.ReceiptID || ar.Status != br.Status || !ar.ConfirmedAt.Equal(br.ConfirmedAt) {
			return false
		}
	}
	return true
}

func equalActions(a, b []ReminderAction) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
