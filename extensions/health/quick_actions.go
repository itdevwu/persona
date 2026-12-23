package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
)

// Stable shortcut ids also appear in persona-extension.json. They contain no Health-specific host route or RPC;
// the generic Manager applies the declared audience/source/approval policy before this code runs.
const (
	quickWaterToday     = "water_today"
	quickWaterDrink     = "water_drink"
	quickWaterAmount    = "water_amount"
	quickTell           = "health_tell"
	quickReminderDrink  = "reminder_drink"
	quickReminderLog    = "reminder_log"
	quickReminderSnooze = "reminder_snooze"
)

func (svc *service) quickShortcuts() map[string]ext.Shortcut {
	actions := map[string]ext.Shortcut{
		quickWaterToday:     svc.quickWaterToday,
		quickWaterDrink:     svc.quickWaterWrite(quickWaterDrink),
		quickWaterAmount:    svc.quickWaterWrite(quickWaterAmount),
		quickTell:           svc.quickTellHealth,
		quickReminderDrink:  svc.quickReminder(quickReminderDrink, intake.ReminderDrink),
		quickReminderLog:    svc.quickReminder(quickReminderLog, intake.ReminderLog),
		quickReminderSnooze: svc.quickReminder(quickReminderSnooze, intake.ReminderSnooze),
	}
	for id, run := range actions {
		actions[id] = svc.quickCapabilityGuard(run)
	}
	return actions
}

// quickCapabilitySupported is checked from the initialized hub info. Direct unit construction without Init keeps
// the zero "unknown" state allowed; an old hub that explicitly omits the capability fails closed.
func quickCapabilitySupported(capabilities []string) bool {
	return slices.Contains(capabilities, wire.HubCapabilityQuickActions)
}

func (svc *service) quickCapabilityGuard(run ext.Shortcut) ext.Shortcut {
	return func(ctx context.Context, r *ext.ShortcutRequest) (*wire.ShortcutResult, error) {
		svc.mu.RLock()
		known, supported := svc.quickKnown, svc.quickSupported
		svc.mu.RUnlock()
		if known && !supported {
			return nil, &ext.Error{Code: "unknown_method", Message: "this hub does not support scoped quick actions"}
		}
		return run(ctx, r)
	}
}

func quickCaller(r *ext.ShortcutRequest) (*wire.QuickCaller, error) {
	if r.Quick == nil || r.Quick.Caller == nil {
		return nil, &ext.Error{Code: "permission_denied", Message: "authenticated caller is required"}
	}
	c := r.Quick.Caller
	if c.DeviceID == "" || c.Installation == "" || (c.Role != wire.QuickAudienceFull && c.Role != wire.QuickAudienceAnswer) {
		return nil, &ext.Error{Code: "permission_denied", Message: "authenticated caller is incomplete"}
	}
	return c, nil
}

func quickInputHash(action string, input *wire.QuickInput) string {
	raw, _ := json.Marshal(struct {
		Action string           `json:"action"`
		Input  *wire.QuickInput `json:"input"`
	}{action, input})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func quickReceipt(operation string, id, status string, at time.Time, duplicate bool) *wire.QuickReceipt {
	return &wire.QuickReceipt{
		OperationID: wire.QuickOperationID(operation), ReceiptID: id, Status: status,
		Duplicate: duplicate, ConfirmedAt: at.UTC(),
	}
}

func (svc *service) bindIntake(ctx context.Context, caller *wire.QuickCaller) error {
	if svc.intake == nil {
		return &ext.Error{Code: "invalid", Message: "intake is unavailable"}
	}
	if err := svc.intake.BindQuickInstallation(ctx, caller.Installation); err != nil {
		return healthQuickError(err)
	}
	return nil
}

func (svc *service) quickWaterToday(ctx context.Context, r *ext.ShortcutRequest) (*wire.ShortcutResult, error) {
	caller, err := quickCaller(r)
	if err != nil {
		return nil, err
	}
	if r.Quick.Mode != wire.QuickModeSnapshot || svc.intake == nil {
		return nil, &ext.Error{Code: "invalid", Message: "water_today answers snapshots only"}
	}
	if err := svc.bindIntake(ctx, caller); err != nil {
		return nil, err
	}
	settings, err := svc.intake.Settings(ctx)
	if err != nil {
		return nil, healthQuickError(err)
	}
	dashboard, err := svc.intake.Dashboard(ctx, 1)
	if err != nil {
		return nil, healthQuickError(err)
	}
	now := time.Now().UTC()
	snapshot := &wire.QuickSnapshot{
		ObservedAt: now, ValidUntil: now.Add(5 * time.Minute), DayEnd: dashboard.Until.UTC(),
		Timezone: dashboard.Zone,
		Metrics: []wire.QuickMetric{
			{ID: "water_today", Value: dashboard.Water.Today.Tenths(), Scale: 1,
				Goal: func() *int64 { v := int64(dashboard.Water.Goal) * 10; return &v }(), Unit: "ml"},
		},
		Options: []wire.QuickOption{{ID: "cup", Label: fmt.Sprintf("%d ml", settings.Water.Cup)}},
	}
	return &wire.ShortcutResult{Quick: &wire.QuickResult{Snapshot: snapshot}}, nil
}

func (svc *service) quickWaterWrite(action string) ext.Shortcut {
	return func(ctx context.Context, r *ext.ShortcutRequest) (*wire.ShortcutResult, error) {
		caller, err := quickCaller(r)
		if err != nil {
			return nil, err
		}
		if err := svc.bindIntake(ctx, caller); err != nil {
			return nil, err
		}
		operation := string(r.Quick.OperationID)
		hash := quickInputHash(action, r.Quick.Input)
		amountML := 0
		if r.Quick.Mode == wire.QuickModePrepare || r.Quick.Mode == wire.QuickModeExecute {
			if action == quickWaterAmount {
				if r.Quick.Input == nil || r.Quick.Input.Integer == nil || *r.Quick.Input.Integer < 1 || *r.Quick.Input.Integer > 3000 {
					return nil, &ext.Error{Code: "invalid", Message: "amount must be 1 to 3000 ml"}
				}
				amountML = int(*r.Quick.Input.Integer)
			} else {
				if r.Quick.Input == nil || r.Quick.Input.OptionID != "cup" {
					return nil, &ext.Error{Code: "invalid", Message: "the only server-authorized default is cup"}
				}
			}
		}
		command := intake.QuickWaterCommand{
			Operation: operation, DeviceID: caller.DeviceID, Installation: caller.Installation,
			InputHash: hash, Action: action, AmountML: amountML,
		}
		switch r.Quick.Mode {
		case wire.QuickModePrepare:
			if err := svc.intake.PrepareQuickWater(ctx, command); err != nil {
				return nil, healthQuickError(err)
			}
			return &wire.ShortcutResult{Quick: &wire.QuickResult{}}, nil
		case wire.QuickModeExecute:
			rec, duplicate, err := svc.intake.LogQuickWater(ctx, command)
			if err != nil {
				return nil, healthQuickError(err)
			}
			return &wire.ShortcutResult{Quick: &wire.QuickResult{Receipt: quickReceipt(
				rec.Operation, rec.ReceiptID, "committed", rec.ConfirmedAt, duplicate)}}, nil
		case wire.QuickModeReceipt:
			rec, err := svc.intake.QuickReceipt(ctx, operation, caller.DeviceID, caller.Installation)
			if err != nil {
				return nil, healthQuickError(err)
			}
			return &wire.ShortcutResult{Quick: &wire.QuickResult{Receipt: quickReceipt(
				rec.Operation, rec.ReceiptID, rec.Status, rec.ConfirmedAt, true)}}, nil
		default:
			return nil, &ext.Error{Code: "invalid", Message: "unsupported water mode"}
		}
	}
}

func (svc *service) quickTellHealth(ctx context.Context, r *ext.ShortcutRequest) (*wire.ShortcutResult, error) {
	caller, err := quickCaller(r)
	if err != nil {
		return nil, err
	}
	if svc.devices == nil || svc.devices.TellInbox() == nil {
		return nil, &ext.Error{Code: "invalid", Message: "tell inbox is unavailable"}
	}
	verified, err := svc.devices.QuickCaller(caller.Installation, caller.Source)
	if err != nil {
		return nil, healthQuickError(err)
	}
	operation := string(r.Quick.OperationID)
	if r.Quick.Mode == wire.QuickModeReceipt {
		tell, err := svc.devices.TellInbox().QuickReceipt(ctx, verified, caller.DeviceID, operation)
		if err != nil {
			return nil, healthQuickError(err)
		}
		return &wire.ShortcutResult{Quick: &wire.QuickResult{Receipt: tellQuickReceipt(operation, tell, true)}}, nil
	}
	if r.Quick.Input == nil {
		return nil, &ext.Error{Code: "invalid", Message: "tell text is required"}
	}
	req, err := devices.ParseTellRequest(mustJSON(devices.TellRequest{ClientID: operation, Text: r.Quick.Input.Text}))
	if err != nil {
		return nil, healthQuickError(err)
	}
	if r.Quick.Mode == wire.QuickModePrepare {
		if _, err := devices.MapTellRequest(verified, req, time.Now().UTC()); err != nil {
			return nil, healthQuickError(err)
		}
		return &wire.ShortcutResult{Quick: &wire.QuickResult{}}, nil
	}
	if r.Quick.Mode != wire.QuickModeExecute {
		return nil, &ext.Error{Code: "invalid", Message: "unsupported tell mode"}
	}
	received, err := svc.devices.TellInbox().ReceiveQuick(ctx, verified, caller.DeviceID, req)
	if err != nil {
		return nil, healthQuickError(err)
	}
	return &wire.ShortcutResult{Quick: &wire.QuickResult{Receipt: tellQuickReceipt(operation, received.Tell, received.Duplicate)}}, nil
}

func tellQuickReceipt(operation string, tell devices.Tell, duplicate bool) *wire.QuickReceipt {
	status := string(devices.TellReceived)
	at := tell.ReceivedAt
	if tell.State == devices.TellDelivered && !tell.DeliveredAt.IsZero() {
		status, at = string(devices.TellDelivered), tell.DeliveredAt
	} else if tell.State == devices.TellExecuted && !tell.ExecutedAt.IsZero() {
		status, at = string(devices.TellExecuted), tell.ExecutedAt
	}
	return quickReceipt(operation, tell.ID, status, at, duplicate)
}

func (svc *service) quickReminder(action string, reminderAction intake.ReminderAction) ext.Shortcut {
	return func(ctx context.Context, r *ext.ShortcutRequest) (*wire.ShortcutResult, error) {
		caller, err := quickCaller(r)
		if err != nil {
			return nil, err
		}
		if err := svc.bindIntake(ctx, caller); err != nil {
			return nil, err
		}
		operation := string(r.Quick.OperationID)
		if r.Quick.Mode == wire.QuickModePrepare {
			return &wire.ShortcutResult{Quick: &wire.QuickResult{}}, nil
		}
		if r.Quick.Mode == wire.QuickModeReceipt {
			rec, err := svc.intake.QuickReceipt(ctx, operation, caller.DeviceID, caller.Installation)
			if err != nil {
				return nil, healthQuickError(err)
			}
			return &wire.ShortcutResult{Quick: &wire.QuickResult{Receipt: quickReceipt(
				rec.Operation, rec.ReceiptID, rec.Status, rec.ConfirmedAt, true)}}, nil
		}
		if r.Quick.Mode != wire.QuickModeExecute || r.Quick.OccurrenceRef == "" {
			return nil, &ext.Error{Code: "invalid", Message: "a notification occurrence is required"}
		}
		amountML := 0
		if reminderAction == intake.ReminderLog {
			if r.Quick.Input == nil || r.Quick.Input.Integer == nil {
				return nil, &ext.Error{Code: "invalid", Message: "amount is required"}
			}
			amountML = int(*r.Quick.Input.Integer)
		}
		rec, duplicate, err := svc.intake.ConsumeReminderQuick(ctx, intake.ReminderQuickCommand{
			Ref: r.Quick.OccurrenceRef, Installation: caller.Installation, DeviceID: caller.DeviceID,
			Operation: operation, InputHash: quickInputHash(action, r.Quick.Input),
			Action: reminderAction, AmountML: amountML,
		})
		if err != nil {
			return nil, healthQuickError(err)
		}
		return &wire.ShortcutResult{Quick: &wire.QuickResult{Receipt: quickReceipt(
			rec.Operation, rec.ReceiptID, rec.Status, rec.ConfirmedAt, duplicate)}}, nil
	}
}

func mustJSON(v any) []byte {
	raw, _ := json.Marshal(v)
	return raw
}

func healthQuickError(err error) error {
	switch {
	case errors.Is(err, intake.ErrQuickReceiptNotFound), errors.Is(err, devices.ErrNotFound):
		return &ext.Error{Code: "not_found", Message: "the original receipt is not available"}
	case errors.Is(err, intake.ErrQuickReceiptOwner), errors.Is(err, intake.ErrOccurrenceInvalid),
		errors.Is(err, devices.ErrUnverifiedCaller), errors.Is(err, devices.ErrSpaceMismatch):
		return &ext.Error{Code: "permission_denied", Message: "this action is no longer valid for this device"}
	case errors.Is(err, intake.ErrQuickConflict), errors.Is(err, intake.ErrOperationConflict),
		errors.Is(err, intake.ErrOccurrenceConsumed), errors.Is(err, devices.ErrConflict):
		return &ext.Error{Code: "conflict", Message: "this operation was already settled differently"}
	case errors.Is(err, intake.ErrInvalidEntry), errors.Is(err, devices.ErrInvalidQuery):
		return &ext.Error{Code: "invalid", Message: "the value is not valid"}
	case errors.Is(err, intake.ErrUnavailable), errors.Is(err, devices.ErrUnavailable):
		return &ext.Error{Code: "invalid", Message: "storage is unavailable"}
	default:
		if strings.Contains(err.Error(), "unavailable") {
			return &ext.Error{Code: "invalid", Message: "storage is unavailable"}
		}
		return err
	}
}
