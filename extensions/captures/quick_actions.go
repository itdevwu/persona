package main

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	quickCaptureSave    = "capture_quick_save"
	quickCaptureSummary = "capture_active_summary"
)

var errCaptureQuickConflict = errors.New("capture operation reused with different text")

func quickCaptureShortcuts(services *atomic.Pointer[Service]) map[string]ext.Shortcut {
	actions := map[string]ext.Shortcut{
		quickCaptureSave: func(ctx context.Context, r *ext.ShortcutRequest) (*wire.ShortcutResult, error) {
			return services.Load().quickSave(ctx, r)
		},
		quickCaptureSummary: func(ctx context.Context, r *ext.ShortcutRequest) (*wire.ShortcutResult, error) {
			return services.Load().quickSummary(ctx, r)
		},
	}
	for id, run := range actions {
		actions[id] = func(ctx context.Context, r *ext.ShortcutRequest) (*wire.ShortcutResult, error) {
			if service := services.Load(); service != nil && service.quickKnown.Load() && !service.quickSupported.Load() {
				return nil, &ext.Error{Code: "unknown_method", Message: "this hub does not support scoped quick actions"}
			}
			return run(ctx, r)
		}
	}
	return actions
}

func quickCapabilitySupported(capabilities []string) bool {
	return slices.Contains(capabilities, wire.HubCapabilityQuickActions)
}

func captureCaller(r *ext.ShortcutRequest) (*wire.QuickCaller, error) {
	if r.Quick == nil || r.Quick.Caller == nil || r.Quick.Caller.DeviceID == "" ||
		r.Quick.Caller.Installation == "" || r.Quick.Caller.Role != wire.QuickAudienceFull {
		return nil, &ext.Error{Code: "permission_denied", Message: "captures quick actions require a full device"}
	}
	return r.Quick.Caller, nil
}

func (s *Service) quickSummary(ctx context.Context, r *ext.ShortcutRequest) (*wire.ShortcutResult, error) {
	if _, err := captureCaller(r); err != nil {
		return nil, err
	}
	if r.Quick.Mode != wire.QuickModeSnapshot {
		return nil, &ext.Error{Code: "invalid", Message: "capture_active_summary answers snapshots only"}
	}
	if s == nil || !s.Available() {
		return nil, &ext.Error{Code: "invalid", Message: "capture storage is unavailable"}
	}
	active, err := s.Active(ctx)
	if err != nil {
		return nil, captureQuickError(err)
	}
	now := time.Now().UTC()
	return &wire.ShortcutResult{Quick: &wire.QuickResult{Snapshot: &wire.QuickSnapshot{
		ObservedAt: now, ValidUntil: now.Add(5 * time.Minute),
		Metrics: []wire.QuickMetric{
			{ID: "waiting", Value: int64(active.Waiting), Scale: 0, Unit: "count"},
			{ID: "new", Value: int64(active.New), Scale: 0, Unit: "count"},
			{ID: "sensitive", Value: int64(active.Sensitive), Scale: 0, Unit: "count"},
			{ID: "safe", Value: int64(active.Safe), Scale: 0, Unit: "count"},
		},
		Options: []wire.QuickOption{},
	}}}, nil
}

func (s *Service) quickSave(ctx context.Context, r *ext.ShortcutRequest) (*wire.ShortcutResult, error) {
	if _, err := captureCaller(r); err != nil {
		return nil, err
	}
	operation := OperationID(r.Quick.OperationID)
	if r.Quick.Mode == wire.QuickModeReceipt {
		if s == nil || !s.Available() {
			return nil, &ext.Error{Code: "invalid", Message: "capture storage is unavailable"}
		}
		stored, ok, err := s.Operation(ctx, operation)
		if err != nil {
			return nil, captureQuickError(err)
		}
		if !ok {
			return nil, &ext.Error{Code: "not_found", Message: "the original capture receipt is not available"}
		}
		return captureQuickReceipt(operation, stored, true), nil
	}
	if r.Quick.Input == nil {
		return nil, &ext.Error{Code: "invalid", Message: "text is required"}
	}
	normalized, err := normalizeCreate(CreateInput{
		ClientOperationID: string(operation), Source: string(SourceShortcut), Kind: string(KindText),
		Text: r.Quick.Input.Text,
	})
	if err != nil {
		return nil, captureQuickError(err)
	}
	if r.Quick.Mode == wire.QuickModePrepare {
		return &wire.ShortcutResult{Quick: &wire.QuickResult{}}, nil
	}
	if r.Quick.Mode != wire.QuickModeExecute {
		return nil, &ext.Error{Code: "invalid", Message: "unsupported capture mode"}
	}
	if s == nil || !s.Available() {
		return nil, &ext.Error{Code: "invalid", Message: "capture storage is unavailable"}
	}
	created, err := s.Create(ctx, CreateInput{
		ClientOperationID: string(operation), Source: string(SourceShortcut), Kind: string(KindText),
		Text: r.Quick.Input.Text,
	})
	if err != nil {
		return nil, captureQuickError(err)
	}
	stored, ok, err := s.Operation(ctx, operation)
	if err != nil {
		return nil, captureQuickError(err)
	}
	if !ok {
		return nil, &ext.Error{Code: "invalid", Message: "capture commit could not be read back"}
	}
	if stored.Kind != normalized.Kind || stored.Text != normalized.Text || stored.Source != normalized.Source ||
		stored.URL != normalized.URL || stored.SpaceHint != normalized.SpaceHint {
		return nil, &ext.Error{Code: "conflict", Message: errCaptureQuickConflict.Error()}
	}
	return captureQuickReceipt(operation, stored, created.Duplicate), nil
}

func captureQuickReceipt(operation OperationID, stored Capture, duplicate bool) *wire.ShortcutResult {
	at := stored.CreatedAt
	if at.IsZero() {
		at = stored.UpdatedAt
	}
	return &wire.ShortcutResult{Quick: &wire.QuickResult{Receipt: &wire.QuickReceipt{
		OperationID: wire.QuickOperationID(operation), ReceiptID: string(stored.ID), Status: "committed",
		Duplicate: duplicate, ConfirmedAt: at.UTC(),
	}}}
}

func captureQuickError(err error) error {
	switch {
	case errors.Is(err, ErrStoreUnavailable):
		return &ext.Error{Code: "invalid", Message: "capture storage is unavailable"}
	case errors.Is(err, ErrInvalidCapture):
		return &ext.Error{Code: "invalid", Message: "the quick capture is not valid"}
	default:
		return err
	}
}
