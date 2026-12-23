package intake

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// Quick receipt and notification-occurrence state is plugin-private. It travels in ReminderState so the existing
// Store persists it and CompareAndSetReminder arbitrates competing devices and processes. The D2 record adapter can
// commit the same state with the business row in one transaction without changing the quick-action protocol.

var (
	ErrQuickReceiptNotFound = errors.New("health intake: quick receipt not found")
	ErrQuickReceiptOwner    = errors.New("health intake: quick receipt belongs to another device")
	ErrQuickConflict        = errors.New("health intake: operation reused with different quick input")
	ErrOccurrenceInvalid    = errors.New("health intake: notification occurrence is expired, revoked or superseded")
	ErrOccurrenceConsumed   = errors.New("health intake: notification occurrence already has a different choice")
)

const quickReceiptsMost = 64

// QuickReceiptRecord is the durable result of one quick operation. DeviceID is the authenticated manager identity,
// never a value taken from the request body.
type QuickReceiptRecord struct {
	Operation   string
	DeviceID    string
	InputHash   string
	Action      string
	ReceiptID   string
	Status      string
	ConfirmedAt time.Time
}

// QuickWaterCommand is one idempotent water write from the scoped shortcut surface. AmountML 0 selects the current
// server-side cup; an explicit amount is still validated by the domain.
type QuickWaterCommand struct {
	Operation string
	DeviceID  string
	InputHash string
	AmountML  int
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

// QuickReceipt returns one operation's receipt only to the device that created it.
func (in *Intake) QuickReceipt(ctx context.Context, operation, device string) (QuickReceiptRecord, error) {
	if in.store == nil {
		return QuickReceiptRecord{}, ErrUnavailable
	}
	if !validQuickIdentity(device, operation) {
		return QuickReceiptRecord{}, ErrQuickReceiptNotFound
	}
	reminder, err := in.store.LoadReminder(ctx)
	if err != nil {
		return QuickReceiptRecord{}, err
	}
	rec, ok := reminder.QuickReceipts[operation]
	if !ok {
		return QuickReceiptRecord{}, ErrQuickReceiptNotFound
	}
	if rec.DeviceID != device {
		return QuickReceiptRecord{}, ErrQuickReceiptOwner
	}
	return rec, nil
}

func checkQuickReplay(reminder ReminderState, operation, device, inputHash string) (QuickReceiptRecord, bool, error) {
	rec, ok := reminder.QuickReceipts[operation]
	if !ok {
		return QuickReceiptRecord{}, false, nil
	}
	if rec.DeviceID != device {
		return QuickReceiptRecord{}, false, ErrQuickReceiptOwner
	}
	if rec.InputHash != inputHash {
		return QuickReceiptRecord{}, false, ErrQuickConflict
	}
	return rec, true, nil
}

// LogQuickWater commits one water amount and its receipt. Replaying the same operation and input returns the
// original entry and confirmation; a different input conflicts even after a restart.
func (in *Intake) LogQuickWater(ctx context.Context, cmd QuickWaterCommand) (QuickReceiptRecord, bool, error) {
	if in.store == nil {
		return QuickReceiptRecord{}, false, ErrUnavailable
	}
	if !validQuickIdentity(cmd.DeviceID, cmd.Operation) {
		return QuickReceiptRecord{}, false, ErrInvalidEntry
	}
	reminder, err := in.store.LoadReminder(ctx)
	if err != nil {
		return QuickReceiptRecord{}, false, err
	}
	if rec, found, err := checkQuickReplay(reminder, cmd.Operation, cmd.DeviceID, cmd.InputHash); found || err != nil {
		return rec, true, err
	}

	amount := AmountFromTenths(int64(cmd.AmountML) * 10)
	if cmd.AmountML == 0 {
		settings, err := in.loadSettings(ctx)
		if err != nil {
			return QuickReceiptRecord{}, false, err
		}
		amount = AmountFromTenths(int64(settings.Water.Cup) * 10)
	}
	if !amount.ValidFor(KindWater) {
		return QuickReceiptRecord{}, false, ErrInvalidEntry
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
		Operation: cmd.Operation, DeviceID: cmd.DeviceID, InputHash: cmd.InputHash,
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
			if old.DeviceID != rec.DeviceID || old.InputHash != rec.InputHash {
				return QuickReceiptRecord{}, ErrQuickConflict
			}
			return old, nil
		}
		next := cloneReminderState(current)
		if next.QuickReceipts == nil {
			next.QuickReceipts = map[string]QuickReceiptRecord{}
		}
		next.QuickReceipts[rec.Operation] = rec
		if len(next.QuickReceipts) > quickReceiptsMost {
			oldestOp, oldestAt := "", time.Time{}
			for op, item := range next.QuickReceipts {
				if op != rec.Operation && (oldestOp == "" || item.ConfirmedAt.Before(oldestAt)) {
					oldestOp, oldestAt = op, item.ConfirmedAt
				}
			}
			if oldestOp != "" {
				delete(next.QuickReceipts, oldestOp)
			}
		}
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
	return in.updateReminder(ctx, func(current *ReminderState) bool {
		if current.Installation == installation {
			return false
		}
		firstBind := current.Installation == ""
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
}

// cloneReminderMaps keeps CAS snapshots independent from the store's returned value.
func cloneReminderMaps(state *ReminderState) {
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
