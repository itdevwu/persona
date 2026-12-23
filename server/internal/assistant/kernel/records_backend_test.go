package kernel

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/modapi"
)

type fakeRecordDB struct {
	platform.Store
	scope     extension.StorageScope
	query     extension.RecordGetQuery
	scan      extension.RecordScanQuery
	part      extension.RecordPartRequest
	getErr    error
	scanErr   error
	commitErr error
}

func (f *fakeRecordDB) ExtensionRecordsGet(_ context.Context, scope extension.StorageScope, query extension.RecordGetQuery) (extension.RecordGetResult, error) {
	f.scope, f.query = scope, query
	if f.getErr != nil {
		return extension.RecordGetResult{}, f.getErr
	}
	return extension.RecordGetResult{HighSeq: 9, Consumed: len(query.Keys)}, nil
}

func (f *fakeRecordDB) ExtensionRecordsScan(_ context.Context, scope extension.StorageScope, query extension.RecordScanQuery) (extension.RecordScanResult, error) {
	f.scope, f.scan = scope, query
	if f.scanErr != nil {
		return extension.RecordScanResult{}, f.scanErr
	}
	return extension.RecordScanResult{HighSeq: 10}, nil
}

func (f *fakeRecordDB) ExtensionRecordsCommitPart(_ context.Context, scope extension.StorageScope, part extension.RecordPartRequest) (extension.RecordCommitResult, error) {
	f.scope, f.part = scope, part
	if f.commitErr != nil {
		return extension.RecordCommitResult{}, f.commitErr
	}
	return extension.RecordCommitResult{RequestID: part.RequestID, State: extension.RecordCommitCommitted, NextPart: part.PartCount}, nil
}

func testBackend(db *fakeRecordDB) modapi.RecordBackend {
	return NewRecordBackend("manager-a", func() platform.Store { return db })
}

func TestBackendUsesManagerAndModuleScope(t *testing.T) {
	db := &fakeRecordDB{}
	backend := testBackend(db)
	space := modapi.RecordSpace{ModuleID: "task-workspace", Collections: []string{"entries", "ops"}}
	ctx := t.Context()

	get, err := backend.GetRecords(ctx, space, modapi.RecordGetQuery{Collection: "entries", Keys: []modapi.RecordLogicalKey{"a"}})
	if err != nil || get.HighSeq != 9 || get.Consumed != 1 {
		t.Fatalf("get: %+v %v", get, err)
	}
	if db.query.Collection != "entries" || len(db.query.Keys) != 1 {
		t.Fatalf("get query = %+v", db.query)
	}
	if db.scope.ModuleID != "task-workspace" || db.scope.ManagerID != "manager-a" || db.scope.Plugin != "module:task-workspace" ||
		!db.scope.Granted.AllowsRecord("entries") || !db.scope.Granted.AllowsRecord("ops") || db.scope.Granted.AllowsRecord("other") {
		t.Fatalf("get scope = %+v", db.scope)
	}

	scan, err := backend.ScanRecords(ctx, space, modapi.RecordScanQuery{Collection: "ops", Order: modapi.RecordScanSortAsc, Limit: 5})
	if err != nil || scan.HighSeq != 10 {
		t.Fatalf("scan: %+v %v", scan, err)
	}
	if db.scan.Collection != "ops" || db.scan.Limit != 5 {
		t.Fatalf("scan query = %+v", db.scan)
	}

	requestID := extension.RecordRequestID(storage.NewRequestID(time.Now()))
	commit, err := backend.CommitRecords(ctx, space, modapi.RecordCommitRequest{
		RequestID: requestID,
		Guards:    []modapi.RecordGuard{{Collection: "entries", ExpectedHighSeq: 0}},
		Ops: []modapi.RecordOperation{{
			Op: modapi.RecordOpPut, Collection: "entries", Key: "a", Expected: 0, SortKey: []byte{1}, Data: []byte("v"),
		}},
	})
	if err != nil || commit.State != extension.RecordCommitCommitted || commit.RequestID != requestID {
		t.Fatalf("commit: %+v %v", commit, err)
	}
	if db.part.RequestID != requestID || db.part.PartCount != 1 || db.part.OpCount != 1 || len(db.part.Body) == 0 {
		t.Fatalf("commit part = %+v", db.part)
	}
}

func TestBackendGeneratesRequestIDAndMapsErrors(t *testing.T) {
	db := &fakeRecordDB{}
	backend := testBackend(db)
	space := modapi.RecordSpace{ModuleID: "records", Collections: []string{"entries"}}
	batch := modapi.RecordCommitRequest{Ops: []modapi.RecordOperation{{
		Op: modapi.RecordOpPut, Collection: "entries", Key: "a", Expected: 0, SortKey: []byte{1}, Data: []byte("v"),
	}}}
	if _, err := backend.CommitRecords(t.Context(), space, batch); err != nil {
		t.Fatal(err)
	}
	if _, err := extension.ParseRecordFingerprint(db.part.Fingerprint.String()); err != nil || db.part.RequestID == "" {
		t.Fatalf("generated request did not produce a complete part: %+v err=%v", db.part, err)
	}

	for _, tc := range []struct {
		name string
		err  error
		want error
	}{
		{"conflict", extension.ErrRecordConflict, modapi.ErrRecordConflict},
		{"cursor", extension.ErrRecordCursor, modapi.ErrRecordCursor},
		{"expired", extension.ErrRecordExpired, modapi.ErrRecordExpired},
		{"quota", extension.ErrStorageQuota, modapi.ErrRecordQuota},
		{"invalid", extension.ErrRecordInvalid, modapi.ErrRecordInvalid},
		{"unknown", &extension.CommitUnknownError{Err: errors.New("lost")}, modapi.ErrRecordUnknown},
		{"scope", extension.ErrStorageScope, modapi.ErrRecordUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db.commitErr = tc.err
			_, err := backend.CommitRecords(t.Context(), space, batch)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestBackendRejectsInvalidRequestsAndMissingStore(t *testing.T) {
	db := &fakeRecordDB{}
	backend := testBackend(db)
	space := modapi.RecordSpace{ModuleID: "records", Collections: []string{"entries"}}
	if _, err := backend.GetRecords(t.Context(), space, modapi.RecordGetQuery{Collection: "entries"}); !errors.Is(err, modapi.ErrRecordInvalid) {
		t.Fatalf("empty keys error = %v", err)
	}
	if _, err := backend.ScanRecords(t.Context(), space, modapi.RecordScanQuery{Collection: "entries", Order: "sideways", Limit: 1}); !errors.Is(err, modapi.ErrRecordInvalid) {
		t.Fatalf("bad scan error = %v", err)
	}
	if db.scope.ModuleID != "" || db.part.RequestID != "" {
		t.Fatal("invalid request reached the database")
	}

	none := NewRecordBackend("manager-a", func() platform.Store { return nil })
	if _, err := none.GetRecords(t.Context(), space, modapi.RecordGetQuery{Collection: "entries", Keys: []modapi.RecordLogicalKey{"a"}}); !errors.Is(err, modapi.ErrRecordUnavailable) {
		t.Fatalf("nil store error = %v", err)
	}
	wrong := NewRecordBackend("manager-a", func() platform.Store { return struct{ platform.Store }{Store: db} })
	if _, err := wrong.GetRecords(t.Context(), space, modapi.RecordGetQuery{Collection: "entries", Keys: []modapi.RecordLogicalKey{"a"}}); !errors.Is(err, modapi.ErrRecordUnavailable) {
		t.Fatalf("store without records error = %v", err)
	}
}
