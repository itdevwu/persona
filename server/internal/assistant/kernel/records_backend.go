package kernel

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/modapi"
)

type recordStore interface {
	ExtensionRecordsGet(context.Context, extension.StorageScope, extension.RecordGetQuery) (extension.RecordGetResult, error)
	ExtensionRecordsScan(context.Context, extension.StorageScope, extension.RecordScanQuery) (extension.RecordScanResult, error)
	ExtensionRecordsCommitPart(context.Context, extension.StorageScope, extension.RecordPartRequest) (extension.RecordCommitResult, error)
}

// recordBackend connects the kernel's module record port to the manager's existing extension record engine:
// the same validation, per-owner concurrency gate, quota checks, optimistic revisions and atomic multi-part
// commits, with a manager-and-module scope instead of an installed extension's.
type recordBackend struct {
	manager string
	store   func() platform.Store
	gate    storage.PerPluginGate
}

// NewRecordBackend returns the manager's module record engine. store may return nil without a database; declared
// record calls then fail with modapi.ErrRecordUnavailable.
func NewRecordBackend(managerID string, store func() platform.Store) modapi.RecordBackend {
	if managerID == "" {
		managerID = "local"
	}
	return &recordBackend{manager: managerID, store: store}
}

func (b *recordBackend) backend() (recordStore, error) {
	if b == nil || b.store == nil {
		return nil, modapi.ErrRecordUnavailable
	}
	st := b.store()
	if st == nil {
		return nil, modapi.ErrRecordUnavailable
	}
	backend, ok := st.(recordStore)
	if !ok {
		return nil, modapi.ErrRecordUnavailable
	}
	return backend, nil
}

func (b *recordBackend) scope(space modapi.RecordSpace) extension.StorageScope {
	return extension.ModuleRecordScope(b.manager, string(space.ModuleID), space.Collections)
}

func (b *recordBackend) GetRecords(ctx context.Context, space modapi.RecordSpace, query modapi.RecordGetQuery) (modapi.RecordGetResult, error) {
	backend, err := b.backend()
	if err != nil {
		return modapi.RecordGetResult{}, err
	}
	if err := storage.ValidateRecordGet(query); err != nil {
		return modapi.RecordGetResult{}, mapError(err)
	}
	scope := b.scope(space)
	release, err := b.gate.Acquire(ctx, scope.Plugin, false)
	if err != nil {
		return modapi.RecordGetResult{}, mapError(err)
	}
	defer release()
	result, err := backend.ExtensionRecordsGet(ctx, scope, query)
	return result, mapError(err)
}

func (b *recordBackend) ScanRecords(ctx context.Context, space modapi.RecordSpace, query modapi.RecordScanQuery) (modapi.RecordScanResult, error) {
	backend, err := b.backend()
	if err != nil {
		return modapi.RecordScanResult{}, err
	}
	if err := storage.ValidateRecordScan(query); err != nil {
		return modapi.RecordScanResult{}, mapError(err)
	}
	scope := b.scope(space)
	release, err := b.gate.Acquire(ctx, scope.Plugin, false)
	if err != nil {
		return modapi.RecordScanResult{}, mapError(err)
	}
	defer release()
	result, err := backend.ExtensionRecordsScan(ctx, scope, query)
	return result, mapError(err)
}

func (b *recordBackend) CommitRecords(ctx context.Context, space modapi.RecordSpace, batch modapi.RecordCommitRequest) (modapi.RecordCommitResult, error) {
	backend, err := b.backend()
	if err != nil {
		return modapi.RecordCommitResult{}, err
	}
	now := time.Now()
	requestID := batch.RequestID
	if requestID == "" {
		requestID = modapi.NewRecordRequestID()
	}
	if err := storage.ValidateRecordRequest(string(requestID), now); err != nil {
		return modapi.RecordCommitResult{}, mapError(err)
	}
	plan, err := storage.PlanRecordBatch(string(requestID), batch.Guards, batch.Ops)
	if err != nil {
		return modapi.RecordCommitResult{}, mapError(err)
	}
	scope := b.scope(space)
	release, err := b.gate.Acquire(ctx, scope.Plugin, true)
	if err != nil {
		return modapi.RecordCommitResult{}, mapError(err)
	}
	defer release()

	var result extension.RecordCommitResult
	for i := 0; i < plan.PartCount; i++ {
		part, err := plan.Part(i)
		if err != nil {
			return modapi.RecordCommitResult{}, mapError(err)
		}
		result, err = backend.ExtensionRecordsCommitPart(ctx, scope, part)
		if err != nil {
			return modapi.RecordCommitResult{}, mapError(err)
		}
	}
	return result, nil
}

func mapError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var unknown *extension.CommitUnknownError
	switch {
	case errors.As(err, &unknown), errors.Is(err, storage.ErrUnknown):
		return modapi.ErrRecordUnknown
	case errors.Is(err, extension.ErrRecordCursor):
		return modapi.ErrRecordCursor
	case errors.Is(err, extension.ErrRecordConflict), errors.Is(err, storage.ErrConflict):
		return modapi.ErrRecordConflict
	case errors.Is(err, extension.ErrRecordExpired), errors.Is(err, storage.ErrExpired):
		return modapi.ErrRecordExpired
	case errors.Is(err, extension.ErrStorageQuota), errors.Is(err, storage.ErrQuota), errors.Is(err, modapi.ErrRecordQuota):
		return modapi.ErrRecordQuota
	case errors.Is(err, extension.ErrRecordInvalid), errors.Is(err, storage.ErrInvalid):
		return modapi.ErrRecordInvalid
	case errors.Is(err, storage.ErrBusy):
		return modapi.ErrRecordBusy
	case errors.Is(err, extension.ErrStorageDenied), errors.Is(err, storage.ErrDenied):
		return modapi.ErrRecordUnavailable
	case errors.Is(err, extension.ErrStorageScope), errors.Is(err, storage.ErrUnavailable):
		return modapi.ErrRecordUnavailable
	default:
		return fmt.Errorf("%w: %v", modapi.ErrRecordUnavailable, err)
	}
}
