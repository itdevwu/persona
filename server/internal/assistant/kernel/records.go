package kernel

import (
	"context"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/modapi"
)

// validateRecordCollections checks the manifest slot before a module can load. An omitted or empty list means
// the module has no record access; every entry that is present must be one exact, valid, unique collection.
func validateRecordCollections(collections []string) error {
	if len(collections) > modapi.RecordCollections {
		return fmt.Errorf("record_collections: at most %d collections", modapi.RecordCollections)
	}
	seen := make(map[string]struct{}, len(collections))
	for _, name := range collections {
		if !modapi.RecordCollection(name).Valid() {
			return fmt.Errorf("record_collections: invalid collection %q", name)
		}
		if _, duplicate := seen[name]; duplicate {
			return fmt.Errorf("record_collections: duplicate collection %q", name)
		}
		seen[name] = struct{}{}
	}
	return nil
}

// moduleRecords is the per-module view of the manager's record engine. It checks the manifest whitelist before
// every operation, including guards, so an undeclared collection fails before the backend sees the request.
type moduleRecords struct {
	space   modapi.RecordSpace
	backend modapi.RecordBackend
}

func (p moduleRecords) allowed(collection modapi.RecordCollection) error {
	if !slices.Contains(p.space.Collections, string(collection)) {
		return fmt.Errorf("%w: %q", modapi.ErrRecordCollectionDenied, collection)
	}
	return nil
}

func (p moduleRecords) ready() error {
	if p.backend == nil {
		return modapi.ErrRecordUnavailable
	}
	return nil
}

func (p moduleRecords) Get(ctx context.Context, query modapi.RecordGetQuery) (modapi.RecordGetResult, error) {
	if err := p.allowed(query.Collection); err != nil {
		return modapi.RecordGetResult{}, err
	}
	if err := p.ready(); err != nil {
		return modapi.RecordGetResult{}, err
	}
	return p.backend.GetRecords(ctx, p.space, query)
}

func (p moduleRecords) Scan(ctx context.Context, query modapi.RecordScanQuery) (modapi.RecordScanResult, error) {
	if err := p.allowed(query.Collection); err != nil {
		return modapi.RecordScanResult{}, err
	}
	if err := p.ready(); err != nil {
		return modapi.RecordScanResult{}, err
	}
	return p.backend.ScanRecords(ctx, p.space, query)
}

func (p moduleRecords) Commit(ctx context.Context, batch modapi.RecordCommitRequest) (modapi.RecordCommitResult, error) {
	for _, guard := range batch.Guards {
		if err := p.allowed(guard.Collection); err != nil {
			return modapi.RecordCommitResult{}, err
		}
	}
	for _, op := range batch.Ops {
		if err := p.allowed(op.Collection); err != nil {
			return modapi.RecordCommitResult{}, err
		}
	}
	if err := p.ready(); err != nil {
		return modapi.RecordCommitResult{}, err
	}
	return p.backend.CommitRecords(ctx, p.space, batch)
}

func (h *host) Records() modapi.RecordsPort {
	return moduleRecords{
		space:   modapi.RecordSpace{ModuleID: modapi.ModuleID(h.info.ID), Collections: h.info.RecordCollections},
		backend: h.ports.Records,
	}
}
