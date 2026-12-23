package intake

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

// ReminderAction is one authenticated response to a water notification.
type ReminderAction string

const (
	ReminderDrink  ReminderAction = "drink"
	ReminderLog    ReminderAction = "log"
	ReminderSnooze ReminderAction = "snooze"
)

// ReminderResponse is the typed form of the old notification action request.
// ReminderID is the stable occurrence identifier from the notification.
type ReminderResponse struct {
	ReminderID string
	Action     ReminderAction
	Amount     string
}

// ReminderResponseResult reports the confirmed entry or snooze and today's
// water total for the notification's limited response UI.
type ReminderResponseResult struct {
	Entry   Entry
	Changed bool
	Snoozed bool
	Today   Amount
	Goal    int
}

// RespondToReminder handles the narrow notification-button flow. Integration
// must authenticate the notification/device action before calling this method;
// it is not a general page-write bypass. Drink and log derive the same stable
// entry ID from the reminder and action, so a repeated tap or lost response does
// not add a second glass.
func (in *Intake) RespondToReminder(ctx context.Context, response ReminderResponse) (ReminderResponseResult, error) {
	if response.ReminderID == "" || len(response.ReminderID) > 128 ||
		strings.TrimSpace(response.ReminderID) != response.ReminderID ||
		strings.ContainsAny(response.ReminderID, "\x00\r\n") {
		return ReminderResponseResult{}, ErrInvalidEntry
	}
	switch response.Action {
	case ReminderSnooze:
		if _, err := in.Snooze(ctx, in.clock.Now()); err != nil {
			return ReminderResponseResult{}, err
		}
		dashboard, err := in.dashboard(ctx, in.clock.Now(), in.location, 1)
		if err != nil {
			return ReminderResponseResult{}, err
		}
		return ReminderResponseResult{Snoozed: true, Today: dashboard.Water.Today, Goal: dashboard.Water.Goal}, nil
	case ReminderDrink, ReminderLog:
		settings, err := in.loadSettings(ctx)
		if err != nil {
			return ReminderResponseResult{}, err
		}
		amount := AmountFromTenths(int64(settings.Water.Cup) * 10)
		if response.Action == ReminderLog {
			amount, err = ParseAmount(KindWater, response.Amount)
			if err != nil {
				return ReminderResponseResult{}, err
			}
		}
		entry, changed, err := in.Log(ctx, AddEntry{
			ID:     reminderEntryID(response.ReminderID, string(response.Action)),
			Kind:   KindWater,
			Amount: amount,
		})
		if err != nil {
			return ReminderResponseResult{}, err
		}
		dashboard, err := in.dashboard(ctx, in.clock.Now(), in.location, 1)
		if err != nil {
			return ReminderResponseResult{}, err
		}
		return ReminderResponseResult{
			Entry: entry, Changed: changed, Today: dashboard.Water.Today, Goal: dashboard.Water.Goal,
		}, nil
	default:
		return ReminderResponseResult{}, ErrInvalidEntry
	}
}

// ReminderQuickCommand is one authenticated choice on a persistent notification occurrence. Installation and
// DeviceID come from the Manager's verified QuickCaller, never from notification content.
type ReminderQuickCommand struct {
	Ref          string
	Installation string
	DeviceID     string
	Operation    string
	InputHash    string
	Action       ReminderAction
	AmountML     int
}

// ConsumeReminderQuick settles the whole notification instance once. RecordStore commits the entry, operation,
// occurrence, reminder state and receipt together; lightweight stores retain the legacy CAS-claim sequence.
func (in *Intake) ConsumeReminderQuick(ctx context.Context, cmd ReminderQuickCommand) (QuickReceiptRecord, bool, error) {
	if in.store == nil {
		return QuickReceiptRecord{}, false, ErrUnavailable
	}
	if !validQuickIdentity(cmd.DeviceID, cmd.Operation) || cmd.Ref == "" || len(cmd.Ref) > 192 ||
		!slices.Contains([]ReminderAction{ReminderDrink, ReminderLog, ReminderSnooze}, cmd.Action) {
		return QuickReceiptRecord{}, false, ErrInvalidEntry
	}
	if ops, ok := in.store.(quickOperationStore); ok {
		return in.consumeReminderQuickAtomic(ctx, cmd, ops)
	}
	return in.consumeReminderQuickLegacy(ctx, cmd)
}

func (in *Intake) consumeReminderQuickLegacy(ctx context.Context, cmd ReminderQuickCommand) (QuickReceiptRecord, bool, error) {
	if in.store == nil {
		return QuickReceiptRecord{}, false, ErrUnavailable
	}
	if !validQuickIdentity(cmd.DeviceID, cmd.Operation) || cmd.Ref == "" || len(cmd.Ref) > 192 ||
		!slices.Contains([]ReminderAction{ReminderDrink, ReminderLog, ReminderSnooze}, cmd.Action) {
		return QuickReceiptRecord{}, false, ErrInvalidEntry
	}
	now := in.clock.Now()
	op := quickEntryOperation(cmd.Operation)
	var occurrence ReminderOccurrence
	replay := false
	claimed := false
	for attempt := 0; attempt < 5 && !claimed; attempt++ {
		current, err := in.store.LoadReminder(ctx)
		if err != nil {
			return QuickReceiptRecord{}, false, err
		}
		if rec, found, err := checkQuickReplay(current, cmd.Operation, cmd.DeviceID, cmd.Installation, cmd.InputHash); found || err != nil {
			return rec, true, err
		}
		occ, ok := current.Occurrences[cmd.Ref]
		if !ok {
			return QuickReceiptRecord{}, false, ErrOccurrenceInvalid
		}
		if occ.WinningOperation != "" {
			if occ.WinningOperation != cmd.Operation {
				return QuickReceiptRecord{}, false, ErrOccurrenceConsumed
			}
			if occ.WinningAction != cmd.Action {
				return QuickReceiptRecord{}, false, ErrQuickConflict
			}
			occurrence, replay, claimed = occ, true, true
			break
		}
		if err := in.validateOccurrenceChoice(ctx, current, occ, cmd, now); err != nil {
			return QuickReceiptRecord{}, false, err
		}
		next := cloneReminderState(current)
		claim := next.Occurrences[cmd.Ref]
		claim.State = OccurrenceConsuming
		claim.WinningOperation = cmd.Operation
		claim.WinningAction = cmd.Action
		if cmd.Action == ReminderSnooze && claim.SnoozeUntil.IsZero() {
			claim.SnoozeUntil = now.Add(snoozeDuration)
		}
		next.Occurrences[cmd.Ref] = claim
		ok, err = in.store.CompareAndSetReminder(ctx, current, next)
		if err != nil {
			return QuickReceiptRecord{}, false, err
		}
		if ok {
			occurrence, claimed = claim, true
		}
	}
	if !claimed {
		return QuickReceiptRecord{}, false, ErrReminderConflict
	}

	var entry Entry
	var changed bool
	amount := Amount{}
	confirmedAt := now.UTC()
	if cmd.Action == ReminderDrink || cmd.Action == ReminderLog {
		amount = occurrence.PresetAmount
		if cmd.Action == ReminderLog {
			if cmd.AmountML < 1 || cmd.AmountML > 3000 {
				return QuickReceiptRecord{}, false, ErrInvalidEntry
			}
			amount = AmountFromTenths(int64(cmd.AmountML) * 10)
		} else if cmd.AmountML != 0 || !amount.ValidFor(KindWater) {
			return QuickReceiptRecord{}, false, ErrInvalidEntry
		}
		var err error
		entry, changed, err = in.store.AddEntry(ctx, AddEntry{
			Operation: op, ID: operationEntryID(op), Kind: KindWater, Amount: amount,
			At: now.In(in.location), Zone: in.location.String(),
		})
		if err != nil {
			return QuickReceiptRecord{}, false, err
		}
		if !entry.CreatedAt.IsZero() {
			confirmedAt = entry.CreatedAt
		}
	}
	receiptID := string(entry.ID)
	if cmd.Action == ReminderSnooze {
		receiptID = "snooze:" + cmd.Ref
		if !occurrence.ConfirmedAt.IsZero() {
			confirmedAt = occurrence.ConfirmedAt
		}
	}
	rec := QuickReceiptRecord{
		Operation: cmd.Operation, DeviceID: cmd.DeviceID, Installation: cmd.Installation,
		InputHash: cmd.InputHash, Action: string(cmd.Action), ReceiptID: receiptID,
		Status: "committed", ConfirmedAt: confirmedAt,
	}
	if cmd.Action != ReminderSnooze {
		rec.AmountTenths = amount.Tenths()
	}

	for attempt := 0; attempt < 5; attempt++ {
		current, err := in.store.LoadReminder(ctx)
		if err != nil {
			return QuickReceiptRecord{}, false, err
		}
		if old, ok := current.QuickReceipts[cmd.Operation]; ok {
			checked, err := checkQuickReceipt(old, cmd.Operation, cmd.DeviceID, cmd.Installation, cmd.InputHash)
			return checked, true, err
		}
		next := cloneReminderState(current)
		occ, ok := next.Occurrences[cmd.Ref]
		if !ok || occ.WinningOperation != cmd.Operation {
			return QuickReceiptRecord{}, false, ErrOccurrenceConsumed
		}
		occ.State = OccurrenceConsumed
		occ.EntryID = entry.ID
		occ.ConfirmedAt = confirmedAt
		if cmd.Action == ReminderSnooze {
			snoozeUntil := occ.SnoozeUntil
			if current.Snooze.After(now) {
				snoozeUntil = current.Snooze
			}
			occ.SnoozeUntil = snoozeUntil
			next.Snooze = snoozeUntil
			next.Pending = nil
			next.Reason = ReasonNone
		} else {
			if entry.CreatedAt.After(next.Last) {
				next.Last = entry.CreatedAt
			}
			next.Snooze = time.Time{}
			next.Pending = nil
			next.Reason = ReasonNone
		}
		next.Occurrences[cmd.Ref] = occ
		if next.QuickReceipts == nil {
			next.QuickReceipts = map[string]QuickReceiptRecord{}
		}
		next.QuickReceipts[cmd.Operation] = rec
		ok, err = in.store.CompareAndSetReminder(ctx, current, next)
		if err != nil {
			return QuickReceiptRecord{}, false, err
		}
		if ok {
			in.wakeScheduler()
			return rec, replay || !changed, nil
		}
	}
	return QuickReceiptRecord{}, false, ErrReminderConflict
}

func (in *Intake) consumeReminderQuickAtomic(ctx context.Context, cmd ReminderQuickCommand,
	ops quickOperationStore) (QuickReceiptRecord, bool, error) {
	op := quickEntryOperation(cmd.Operation)
	for attempt := 0; attempt < 5; attempt++ {
		current, err := in.store.LoadReminder(ctx)
		if err != nil {
			return QuickReceiptRecord{}, false, err
		}
		if rec, found, err := in.findQuickReplay(ctx, current, cmd.Operation, cmd.DeviceID, cmd.Installation, cmd.InputHash); found || err != nil {
			return rec, true, err
		}
		occ, ok := current.Occurrences[cmd.Ref]
		if !ok {
			return QuickReceiptRecord{}, false, ErrOccurrenceInvalid
		}
		if occ.WinningOperation != "" {
			if occ.WinningOperation != cmd.Operation {
				return QuickReceiptRecord{}, false, ErrOccurrenceConsumed
			}
			if occ.WinningAction != cmd.Action {
				return QuickReceiptRecord{}, false, ErrQuickConflict
			}
			// A previous-version process may have left a CAS claim without its entry/receipt. Its legacy completion is
			// idempotent by the stable operation and occurrence identity.
			return in.consumeReminderQuickLegacy(ctx, cmd)
		}
		if err := in.validateOccurrenceChoice(ctx, current, occ, cmd, in.clock.Now()); err != nil {
			return QuickReceiptRecord{}, false, err
		}

		now := in.clock.Now().UTC()
		amount := Amount{}
		if cmd.Action == ReminderDrink {
			amount = occ.PresetAmount
			if cmd.AmountML != 0 || !amount.ValidFor(KindWater) {
				return QuickReceiptRecord{}, false, ErrInvalidEntry
			}
		} else if cmd.Action == ReminderLog {
			if cmd.AmountML < 1 || cmd.AmountML > 3000 {
				return QuickReceiptRecord{}, false, ErrInvalidEntry
			}
			amount = AmountFromTenths(int64(cmd.AmountML) * 10)
		} else if cmd.AmountML != 0 {
			return QuickReceiptRecord{}, false, ErrInvalidEntry
		}

		var entry *AddEntry
		receiptID := "snooze:" + cmd.Ref
		if cmd.Action != ReminderSnooze {
			entry = &AddEntry{
				Operation: op, ID: operationEntryID(op), Kind: KindWater, Amount: amount,
				At: now.In(in.location), Zone: in.location.String(),
			}
			receiptID = string(entry.ID)
		}
		rec := QuickReceiptRecord{
			Operation: cmd.Operation, DeviceID: cmd.DeviceID, Installation: cmd.Installation,
			InputHash: cmd.InputHash, Action: string(cmd.Action), ReceiptID: receiptID,
			Status: "committed", ConfirmedAt: now,
		}
		if entry != nil {
			rec.AmountTenths = amount.Tenths()
		}

		next := cloneReminderState(current)
		settled := next.Occurrences[cmd.Ref]
		settled.State = OccurrenceConsumed
		settled.WinningOperation = cmd.Operation
		settled.WinningAction = cmd.Action
		settled.ConfirmedAt = now
		if entry != nil {
			settled.EntryID = entry.ID
			next.Snooze = time.Time{}
			next.Pending = nil
			next.Reason = ReasonNone
		} else {
			snoozeUntil := settled.SnoozeUntil
			if snoozeUntil.IsZero() {
				snoozeUntil = now.Add(snoozeDuration)
			}
			if current.Snooze.After(now) {
				snoozeUntil = current.Snooze
			}
			settled.SnoozeUntil = snoozeUntil
			next.Snooze = snoozeUntil
			next.Pending = nil
			next.Reason = ReasonNone
		}
		next.Occurrences[cmd.Ref] = settled
		rememberQuickReceipt(&next, rec)

		result, err := ops.CommitQuick(ctx, quickCommit{
			Operation: cmd.Operation, Entry: entry, Receipt: rec, Expected: current, Next: next,
		})
		if err == nil {
			in.wakeScheduler()
			return result.Receipt, !result.Changed, nil
		}
		if errors.Is(err, errRecordCAS) {
			continue
		}
		if saved, found, readErr := ops.LoadQuickOperation(ctx, cmd.Operation); readErr == nil && found && saved.Receipt != nil {
			if checkErr := checkQuickCommitReceipt(*saved.Receipt, rec); checkErr != nil {
				return QuickReceiptRecord{}, true, checkErr
			}
			return *saved.Receipt, true, nil
		}
		return QuickReceiptRecord{}, false, err
	}
	return QuickReceiptRecord{}, false, ErrReminderConflict
}

func (in *Intake) validateOccurrenceChoice(ctx context.Context, current ReminderState, occ ReminderOccurrence,
	cmd ReminderQuickCommand, now time.Time) error {
	if occ.State != OccurrencePending || occ.Installation == "" || occ.Installation != cmd.Installation ||
		current.Installation != cmd.Installation || !now.Before(occ.ExpiresAt) ||
		!slices.Contains(occ.AllowedActions, cmd.Action) {
		return ErrOccurrenceInvalid
	}
	settings, err := in.loadSettings(ctx)
	if err != nil {
		return err
	}
	items, err := in.Items(ctx)
	if err != nil {
		return err
	}
	if !settings.Water.Remind || !waterItemVisible(items) ||
		waterSettingsRevision(settings.Water) != occ.SettingsHash || items.Revision != occ.ItemsRevision ||
		!current.Last.Equal(occ.ReminderLast) || !current.Snooze.Equal(occ.ReminderSnooze) ||
		(current.Pending != nil && current.Pending.OccurrenceID != occ.LegacyID) {
		return ErrOccurrenceInvalid
	}
	return nil
}
