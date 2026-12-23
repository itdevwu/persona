package intake

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Quick receipt and notification-occurrence state is plugin-private. It travels in ReminderState so the existing
// Store persists it and CompareAndSetReminder arbitrates competing devices and processes. RecordStore additionally
// keeps the unbounded receipt in the operations collection and commits entry, operation and reminder state together.

var (
	ErrQuickReceiptNotFound = errors.New("health intake: quick receipt not found")
	ErrQuickReceiptOwner    = errors.New("health intake: quick receipt belongs to another device")
	ErrQuickConflict        = errors.New("health intake: operation reused with different quick input")
	ErrOccurrenceInvalid    = errors.New("health intake: notification occurrence is expired, revoked or superseded")
	ErrOccurrenceConsumed   = errors.New("health intake: notification occurrence already has a different choice")
)

const quickReceiptsMost = 64

// QuickReceiptRecord is the durable result of one quick operation. DeviceID and Installation are the authenticated
// manager identities, never values taken from the request body. Installation is the current package generation, not
// the stable storage pseudonym; AmountTenths is the exact measurement that was committed.
type QuickReceiptRecord struct {
	Operation    string    `json:"operation,omitempty"`
	DeviceID     string    `json:"device_id,omitempty"`
	Installation string    `json:"installation,omitempty"`
	InputHash    string    `json:"input_hash,omitempty"`
	Action       string    `json:"action,omitempty"`
	AmountTenths int64     `json:"amount_tenths,omitempty"`
	ReceiptID    string    `json:"receipt_id,omitempty"`
	Status       string    `json:"status,omitempty"`
	ConfirmedAt  time.Time `json:"confirmed_at,omitempty"`
}

// UnmarshalJSON also decodes the untagged PascalCase encoding persisted before installation generation and exact
// amounts were added. New writes always use the snake_case tags above.
func (r *QuickReceiptRecord) UnmarshalJSON(data []byte) error {
	type canonical QuickReceiptRecord
	var decoded canonical
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var legacy struct {
		Operation    string    `json:"Operation"`
		DeviceID     string    `json:"DeviceID"`
		Installation string    `json:"Installation"`
		InputHash    string    `json:"InputHash"`
		Action       string    `json:"Action"`
		AmountTenths int64     `json:"AmountTenths"`
		ReceiptID    string    `json:"ReceiptID"`
		Status       string    `json:"Status"`
		ConfirmedAt  time.Time `json:"ConfirmedAt"`
	}
	if err := json.Unmarshal(data, &legacy); err != nil {
		return err
	}
	if decoded.Operation == "" {
		decoded.Operation = legacy.Operation
	}
	if decoded.DeviceID == "" {
		decoded.DeviceID = legacy.DeviceID
	}
	if decoded.Installation == "" {
		decoded.Installation = legacy.Installation
	}
	if decoded.InputHash == "" {
		decoded.InputHash = legacy.InputHash
	}
	if decoded.Action == "" {
		decoded.Action = legacy.Action
	}
	if decoded.AmountTenths == 0 {
		decoded.AmountTenths = legacy.AmountTenths
	}
	if decoded.ReceiptID == "" {
		decoded.ReceiptID = legacy.ReceiptID
	}
	if decoded.Status == "" {
		decoded.Status = legacy.Status
	}
	if decoded.ConfirmedAt.IsZero() {
		decoded.ConfirmedAt = legacy.ConfirmedAt
	}
	*r = QuickReceiptRecord(decoded)
	return nil
}

// QuickPreparation binds a default-cup operation to the settings revision the owner confirmed. It is stored in the
// same operations collection as the final receipt, but contains no business entry.
type QuickPreparation struct {
	Operation        string    `json:"operation"`
	DeviceID         string    `json:"device_id"`
	Installation     string    `json:"installation,omitempty"`
	InputHash        string    `json:"input_hash"`
	Action           string    `json:"action"`
	AmountTenths     int64     `json:"amount_tenths"`
	SettingsRevision int64     `json:"settings_revision"`
	CreatedAt        time.Time `json:"created_at"`
}

// QuickWaterCommand is one idempotent water write from the scoped shortcut surface. AmountML 0 selects the cup bound
// by PrepareQuickWater (or, for direct internal callers, the current server-side cup).
type QuickWaterCommand struct {
	Operation    string
	DeviceID     string
	Installation string
	InputHash    string
	Action       string
	AmountML     int
}

type quickOperationState struct {
	EntryID     EntryID
	Preparation *QuickPreparation
	Receipt     *QuickReceiptRecord
}

// quickOperationStore is the durable idempotency index. RecordStore implements it; lightweight test stores may keep
// the older reminder-only behavior. Production never relies on the bounded QuickReceipts cache alone.
type quickOperationStore interface {
	LoadQuickOperation(ctx context.Context, operation string) (quickOperationState, bool, error)
	SaveQuickPreparation(ctx context.Context, operation string, preparation QuickPreparation) (quickOperationState, error)
	CommitQuick(ctx context.Context, commit quickCommit) (quickCommitResult, error)
}

type quickSettingsReader interface {
	LoadQuickSettings(ctx context.Context) (Settings, int64, error)
}

// quickCommit is one all-or-nothing RecordStore batch. Entry is nil for snooze; Next replaces Expected only when the
// reminder record still matches Expected. SettingsRevision, when non-nil, is checked in the same transaction.
type quickCommit struct {
	Operation        string
	Entry            *AddEntry
	Receipt          QuickReceiptRecord
	Expected         ReminderState
	Next             ReminderState
	SettingsRevision *int64
}

type quickCommitResult struct {
	Receipt QuickReceiptRecord
	Entry   Entry
	Changed bool
}

func quickEntryOperation(operation string) OperationID {
	if validOperationID(OperationID(operation)) {
		return OperationID(operation)
	}
	sum := sha256.Sum256([]byte("quick\x00" + operation))
	return OperationID("q_" + hex.EncodeToString(sum[:]))
}

func validQuickIdentity(device, operation string) bool {
	return device != "" && len(device) <= 128 && operation != "" && len(operation) <= 128 &&
		strings.TrimSpace(operation) == operation
}

// QuickReceipt returns one operation's receipt only to the device and installation generation that created it.
// The optional installation argument keeps direct package callers source-compatible; the quick-action adapter always
// supplies the Manager-verified generation.
func (in *Intake) QuickReceipt(ctx context.Context, operation, device string, installations ...string) (QuickReceiptRecord, error) {
	if in.store == nil {
		return QuickReceiptRecord{}, ErrUnavailable
	}
	installation := ""
	if len(installations) > 0 {
		installation = installations[0]
	}
	if !validQuickIdentity(device, operation) {
		return QuickReceiptRecord{}, ErrQuickReceiptNotFound
	}
	reminder, err := in.store.LoadReminder(ctx)
	if err != nil {
		return QuickReceiptRecord{}, err
	}
	if err := quickGenerationActive(reminder, installation); err != nil {
		return QuickReceiptRecord{}, err
	}
	if ops, ok := in.store.(quickOperationStore); ok {
		state, found, err := ops.LoadQuickOperation(ctx, operation)
		if err != nil {
			return QuickReceiptRecord{}, err
		}
		if found && state.Receipt != nil {
			return checkQuickReceipt(*state.Receipt, operation, device, installation, "")
		}
	}
	rec, ok := reminder.QuickReceipts[operation]
	if !ok {
		return QuickReceiptRecord{}, ErrQuickReceiptNotFound
	}
	return checkQuickReceipt(rec, operation, device, installation, "")
}

func quickGenerationActive(state ReminderState, installation string) error {
	if installation == "" {
		return nil
	}
	if state.Installation != "" && state.Installation != installation {
		return ErrQuickReceiptOwner
	}
	if slices.Contains(state.RevokedInstallations, installation) {
		return ErrQuickReceiptOwner
	}
	return nil
}

func checkQuickReceipt(rec QuickReceiptRecord, operation, device, installation, inputHash string) (QuickReceiptRecord, error) {
	if rec.Operation != operation {
		return QuickReceiptRecord{}, ErrQuickReceiptNotFound
	}
	if rec.DeviceID != device {
		return QuickReceiptRecord{}, ErrQuickReceiptOwner
	}
	if installation != "" && rec.Installation != "" && rec.Installation != installation {
		// An empty generation means the receipt predates installation binding (or came from a direct caller that
		// does not supply one); its authenticated device, operation and input hash still have to match.
		return QuickReceiptRecord{}, ErrQuickReceiptOwner
	}
	if inputHash != "" && rec.InputHash != inputHash {
		return QuickReceiptRecord{}, ErrQuickConflict
	}
	return rec, nil
}

// checkQuickCommitReceipt validates an operation-index receipt returned from CommitQuick. The commit knows the
// exact action and amount it attempted, so unlike a receipt lookup it compares those too. Installation must match
// exactly: operation-index quick receipts were introduced with generation binding and have no legacy rows.
func checkQuickCommitReceipt(stored, expected QuickReceiptRecord) error {
	if stored.Operation != expected.Operation {
		return ErrQuickReceiptNotFound
	}
	if stored.DeviceID != expected.DeviceID || stored.Installation != expected.Installation {
		return ErrQuickReceiptOwner
	}
	if stored.InputHash != expected.InputHash || stored.Action != expected.Action ||
		stored.AmountTenths != expected.AmountTenths {
		return ErrQuickConflict
	}
	return nil
}

func checkQuickReplay(reminder ReminderState, operation, device, installation, inputHash string) (QuickReceiptRecord, bool, error) {
	rec, ok := reminder.QuickReceipts[operation]
	if !ok {
		return QuickReceiptRecord{}, false, nil
	}
	checked, err := checkQuickReceipt(rec, operation, device, installation, inputHash)
	if err != nil {
		return QuickReceiptRecord{}, false, err
	}
	return checked, true, nil
}

func (in *Intake) findQuickReplay(ctx context.Context, reminder ReminderState,
	operation, device, installation, inputHash string) (QuickReceiptRecord, bool, error) {
	if ops, ok := in.store.(quickOperationStore); ok {
		state, found, err := ops.LoadQuickOperation(ctx, operation)
		if err != nil {
			return QuickReceiptRecord{}, false, err
		}
		if found && state.Receipt != nil {
			rec, err := checkQuickReceipt(*state.Receipt, operation, device, installation, inputHash)
			return rec, true, err
		}
	}
	return checkQuickReplay(reminder, operation, device, installation, inputHash)
}

func (in *Intake) loadQuickSettings(ctx context.Context) (Settings, int64, error) {
	if reader, ok := in.store.(quickSettingsReader); ok {
		settings, revision, err := reader.LoadQuickSettings(ctx)
		return settings, revision, err
	}
	settings, err := in.loadSettings(ctx)
	return settings, 0, err
}

func (in *Intake) resolveQuickWater(ctx context.Context, cmd QuickWaterCommand) (Amount, *int64, error) {
	if cmd.AmountML < 0 || cmd.AmountML > 3000 {
		return Amount{}, nil, ErrInvalidEntry
	}
	if cmd.AmountML > 0 {
		return AmountFromTenths(int64(cmd.AmountML) * 10), nil, nil
	}
	settings, revision, err := in.loadQuickSettings(ctx)
	if err != nil {
		return Amount{}, nil, err
	}
	amount := AmountFromTenths(int64(settings.Water.Cup) * 10)
	if !amount.ValidFor(KindWater) {
		return Amount{}, nil, ErrInvalidEntry
	}
	if _, ok := in.store.(quickSettingsReader); ok {
		return amount, &revision, nil
	}
	return amount, nil, nil
}

// PrepareQuickWater durably binds the default cup and settings revision shown by the owner. Repeating prepare for the
// same operation is idempotent; changing the cup under the same operation is a conflict rather than a new measurement.
func (in *Intake) PrepareQuickWater(ctx context.Context, cmd QuickWaterCommand) error {
	if in.store == nil {
		return ErrUnavailable
	}
	if !validQuickIdentity(cmd.DeviceID, cmd.Operation) {
		return ErrInvalidEntry
	}
	amount, revision, err := in.resolveQuickWater(ctx, cmd)
	if err != nil {
		return err
	}
	if cmd.Installation != "" {
		reminder, err := in.store.LoadReminder(ctx)
		if err != nil {
			return err
		}
		if err := quickGenerationActive(reminder, cmd.Installation); err != nil {
			return err
		}
	}
	preparation := QuickPreparation{
		Operation: cmd.Operation, DeviceID: cmd.DeviceID, Installation: cmd.Installation,
		InputHash: cmd.InputHash, Action: cmd.Action, AmountTenths: amount.Tenths(), CreatedAt: in.clock.Now().UTC(),
	}
	if revision != nil {
		preparation.SettingsRevision = *revision
	}
	ops, ok := in.store.(quickOperationStore)
	if !ok {
		return nil
	}
	for attempt := 0; attempt < 5; attempt++ {
		state, found, err := ops.LoadQuickOperation(ctx, cmd.Operation)
		if err != nil {
			return err
		}
		if found {
			if state.Receipt != nil {
				_, err := checkQuickReceipt(*state.Receipt, cmd.Operation, cmd.DeviceID, cmd.Installation, cmd.InputHash)
				return err
			}
			if state.Preparation != nil {
				if !sameQuickPreparation(*state.Preparation, preparation) {
					return ErrQuickConflict
				}
				return nil
			}
			if state.EntryID != "" {
				return ErrQuickConflict
			}
		}
		if _, err := ops.SaveQuickPreparation(ctx, cmd.Operation, preparation); err != nil {
			if errors.Is(err, errRecordCAS) {
				continue
			}
			return err
		}
		return nil
	}
	return ErrReminderConflict
}

func sameQuickPreparation(a, b QuickPreparation) bool {
	return a.Operation == b.Operation && a.DeviceID == b.DeviceID && a.Installation == b.Installation &&
		a.InputHash == b.InputHash && a.Action == b.Action && a.AmountTenths == b.AmountTenths &&
		a.SettingsRevision == b.SettingsRevision
}

// LogQuickWater commits one water amount, its durable operation identity and its final receipt in one RecordStore
// transaction. Replaying the same operation and input returns the original receipt; a different input conflicts.
func (in *Intake) LogQuickWater(ctx context.Context, cmd QuickWaterCommand) (QuickReceiptRecord, bool, error) {
	if in.store == nil {
		return QuickReceiptRecord{}, false, ErrUnavailable
	}
	if !validQuickIdentity(cmd.DeviceID, cmd.Operation) {
		return QuickReceiptRecord{}, false, ErrInvalidEntry
	}
	if cmd.Action == "" {
		cmd.Action = "water"
	}
	if ops, ok := in.store.(quickOperationStore); ok {
		return in.logQuickWaterAtomic(ctx, cmd, ops)
	}
	return in.logQuickWaterLegacy(ctx, cmd)
}

func (in *Intake) logQuickWaterAtomic(ctx context.Context, cmd QuickWaterCommand,
	ops quickOperationStore) (QuickReceiptRecord, bool, error) {
	op := quickEntryOperation(cmd.Operation)
	for attempt := 0; attempt < 5; attempt++ {
		reminder, err := in.store.LoadReminder(ctx)
		if err != nil {
			return QuickReceiptRecord{}, false, err
		}
		if err := quickGenerationActive(reminder, cmd.Installation); err != nil {
			return QuickReceiptRecord{}, false, err
		}
		if rec, found, err := in.findQuickReplay(ctx, reminder, cmd.Operation, cmd.DeviceID, cmd.Installation, cmd.InputHash); found || err != nil {
			return rec, true, err
		}
		state, _, err := ops.LoadQuickOperation(ctx, cmd.Operation)
		if err != nil {
			return QuickReceiptRecord{}, false, err
		}
		amount, settingsRevision, err := in.resolveQuickWater(ctx, cmd)
		if err != nil {
			return QuickReceiptRecord{}, false, err
		}
		if state.Preparation != nil {
			prep := *state.Preparation
			if prep.DeviceID != cmd.DeviceID || prep.Installation != cmd.Installation ||
				prep.InputHash != cmd.InputHash || prep.Action != cmd.Action {
				return QuickReceiptRecord{}, false, ErrQuickConflict
			}
			if cmd.AmountML != 0 && amount.Tenths() != prep.AmountTenths {
				return QuickReceiptRecord{}, false, ErrQuickConflict
			}
			if cmd.AmountML == 0 {
				if reader, ok := in.store.(quickSettingsReader); ok {
					_, currentRevision, err := reader.LoadQuickSettings(ctx)
					if err != nil {
						return QuickReceiptRecord{}, false, err
					}
					if currentRevision != prep.SettingsRevision {
						return QuickReceiptRecord{}, false, ErrQuickConflict
					}
				}
				settingsRevision = &prep.SettingsRevision
			} else {
				settingsRevision = nil
			}
			amount = AmountFromTenths(prep.AmountTenths)
		}
		if !amount.ValidFor(KindWater) {
			return QuickReceiptRecord{}, false, ErrInvalidEntry
		}
		now := in.clock.Now().UTC()
		entry := AddEntry{
			Operation: op, Kind: KindWater, Amount: amount,
			At: now.In(in.location), Zone: in.location.String(),
		}
		entry.ID = operationEntryID(op)
		receipt := QuickReceiptRecord{
			Operation: cmd.Operation, DeviceID: cmd.DeviceID, Installation: cmd.Installation,
			InputHash: cmd.InputHash, Action: cmd.Action, AmountTenths: amount.Tenths(),
			ReceiptID: string(entry.ID), Status: "committed", ConfirmedAt: now,
		}
		next := cloneReminderState(reminder)
		applyQuickWaterState(&next, now)
		rememberQuickReceipt(&next, receipt)
		result, err := ops.CommitQuick(ctx, quickCommit{
			Operation: cmd.Operation, Entry: &entry, Receipt: receipt,
			Expected: reminder, Next: next, SettingsRevision: settingsRevision,
		})
		if err == nil {
			in.wakeScheduler()
			return result.Receipt, !result.Changed, nil
		}
		if errors.Is(err, errRecordCAS) {
			continue
		}
		if saved, found, readErr := ops.LoadQuickOperation(ctx, cmd.Operation); readErr == nil && found && saved.Receipt != nil {
			if checkErr := checkQuickCommitReceipt(*saved.Receipt, receipt); checkErr != nil {
				return QuickReceiptRecord{}, true, checkErr
			}
			return *saved.Receipt, true, nil
		}
		return QuickReceiptRecord{}, false, err
	}
	return QuickReceiptRecord{}, false, ErrReminderConflict
}

func applyQuickWaterState(next *ReminderState, confirmedAt time.Time) {
	if confirmedAt.After(next.Last) {
		next.Last = confirmedAt
	}
	next.Snooze = time.Time{}
	next.Reason = ReasonNone
	next.Pending = nil
}

func rememberQuickReceipt(state *ReminderState, rec QuickReceiptRecord) {
	if state.QuickReceipts == nil {
		state.QuickReceipts = map[string]QuickReceiptRecord{}
	}
	state.QuickReceipts[rec.Operation] = rec
	if len(state.QuickReceipts) <= quickReceiptsMost {
		return
	}
	oldestOp, oldestAt := "", time.Time{}
	for op, item := range state.QuickReceipts {
		if op != rec.Operation && (oldestOp == "" || item.ConfirmedAt.Before(oldestAt)) {
			oldestOp, oldestAt = op, item.ConfirmedAt
		}
	}
	if oldestOp != "" {
		delete(state.QuickReceipts, oldestOp)
	}
}

// logQuickWaterLegacy serves lightweight Store implementations. RecordStore takes the atomic path above.
func (in *Intake) logQuickWaterLegacy(ctx context.Context, cmd QuickWaterCommand) (QuickReceiptRecord, bool, error) {
	reminder, err := in.store.LoadReminder(ctx)
	if err != nil {
		return QuickReceiptRecord{}, false, err
	}
	if err := quickGenerationActive(reminder, cmd.Installation); err != nil {
		return QuickReceiptRecord{}, false, err
	}
	if rec, found, err := checkQuickReplay(reminder, cmd.Operation, cmd.DeviceID, cmd.Installation, cmd.InputHash); found || err != nil {
		return rec, true, err
	}
	amount, _, err := in.resolveQuickWater(ctx, cmd)
	if err != nil {
		return QuickReceiptRecord{}, false, err
	}
	entry, changed, err := in.Log(ctx, AddEntry{
		Operation: quickEntryOperation(cmd.Operation), Kind: KindWater, Amount: amount,
	})
	if err != nil {
		return QuickReceiptRecord{}, false, err
	}
	confirmed := entry.CreatedAt
	if confirmed.IsZero() {
		confirmed = in.clock.Now().UTC()
	}
	rec := QuickReceiptRecord{
		Operation: cmd.Operation, DeviceID: cmd.DeviceID, Installation: cmd.Installation,
		InputHash: cmd.InputHash, Action: cmd.Action, AmountTenths: amount.Tenths(),
		ReceiptID: string(entry.ID), Status: "committed", ConfirmedAt: confirmed,
	}
	savedReceipt, err := in.saveQuickReceipt(ctx, rec)
	if err != nil {
		return QuickReceiptRecord{}, false, err
	}
	return savedReceipt, !changed, nil
}

func (in *Intake) saveQuickReceipt(ctx context.Context, rec QuickReceiptRecord) (QuickReceiptRecord, error) {
	for attempt := 0; attempt < 5; attempt++ {
		current, err := in.store.LoadReminder(ctx)
		if err != nil {
			return QuickReceiptRecord{}, err
		}
		if old, ok := current.QuickReceipts[rec.Operation]; ok {
			if old.DeviceID != rec.DeviceID || old.InputHash != rec.InputHash ||
				(rec.Installation != "" && old.Installation != rec.Installation) {
				return QuickReceiptRecord{}, ErrQuickConflict
			}
			return old, nil
		}
		next := cloneReminderState(current)
		rememberQuickReceipt(&next, rec)
		ok, err := in.store.CompareAndSetReminder(ctx, current, next)
		if err != nil {
			return QuickReceiptRecord{}, err
		}
		if ok {
			return rec, nil
		}
	}
	return QuickReceiptRecord{}, ErrReminderConflict
}

// BindQuickInstallation records the manager-resolved installation generation. A changed generation revokes every
// unconsumed notification; this is what makes an uninstall/reinstall or a replacement runtime fail closed even
// when the retained business data is still readable.
func (in *Intake) BindQuickInstallation(ctx context.Context, installation string) error {
	if in.store == nil {
		return ErrUnavailable
	}
	if installation == "" || len(installation) > 128 {
		return ErrOccurrenceInvalid
	}
	rejected := false
	err := in.updateReminder(ctx, func(current *ReminderState) bool {
		if current.Installation == installation {
			return false
		}
		if slices.Contains(current.RevokedInstallations, installation) ||
			quickInstallationOlder(installation, current.Installation) {
			rejected = true
			return false
		}
		firstBind := current.Installation == ""
		if !firstBind {
			current.RevokedInstallations = appendRevokedInstallation(current.RevokedInstallations, current.Installation)
		}
		current.Installation = installation
		for ref, occ := range current.Occurrences {
			if firstBind && (occ.Installation == "" || occ.Installation == installation) {
				// Upgrade from a version that did not persist the generation on every occurrence: adopt the first
				// authenticated generation instead of revoking the notification it just issued.
				occ.Installation = installation
				current.Occurrences[ref] = occ
				continue
			}
			if occ.State == OccurrencePending || occ.State == OccurrenceConsuming {
				occ.State = OccurrenceRevoked
				current.Occurrences[ref] = occ
			}
		}
		return true
	})
	if err != nil {
		return err
	}
	if rejected {
		return ErrOccurrenceInvalid
	}
	return nil
}

// quickInstallationOlder compares the manager's storage@installed-microsecond generation when both values keep that
// readable form. Opaque/hashed generations are still fenced by RevokedInstallations once a newer one has bound.
func quickInstallationOlder(incoming, current string) bool {
	inAt, curAt := strings.LastIndex(incoming, "@"), strings.LastIndex(current, "@")
	if inAt < 0 || curAt < 0 {
		return false
	}
	inGen, inErr := strconv.ParseInt(incoming[inAt+1:], 10, 64)
	curGen, curErr := strconv.ParseInt(current[curAt+1:], 10, 64)
	return inErr == nil && curErr == nil && inGen < curGen
}

func appendRevokedInstallation(revoked []string, installation string) []string {
	if installation == "" || slices.Contains(revoked, installation) {
		return revoked
	}
	revoked = append(revoked, installation)
	const keep = 32
	if len(revoked) > keep {
		copy(revoked, revoked[len(revoked)-keep:])
		revoked = revoked[:keep]
	}
	return revoked
}

// cloneReminderMaps keeps CAS snapshots independent from the store's returned value.
func cloneReminderMaps(state *ReminderState) {
	state.RevokedInstallations = append([]string(nil), state.RevokedInstallations...)
	if len(state.Occurrences) > 0 {
		occurrences := make(map[string]ReminderOccurrence, len(state.Occurrences))
		for ref, occ := range state.Occurrences {
			occ.AllowedActions = append([]ReminderAction(nil), occ.AllowedActions...)
			occurrences[ref] = occ
		}
		state.Occurrences = occurrences
	}
	if len(state.QuickReceipts) > 0 {
		receipts := make(map[string]QuickReceiptRecord, len(state.QuickReceipts))
		for op, rec := range state.QuickReceipts {
			receipts[op] = rec
		}
		state.QuickReceipts = receipts
	}
}
