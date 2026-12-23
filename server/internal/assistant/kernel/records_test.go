package kernel

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/modapi"
)

type recordingRecordBackend struct {
	space   modapi.RecordSpace
	gets    int
	scans   int
	commits int
}

func (b *recordingRecordBackend) GetRecords(_ context.Context, space modapi.RecordSpace, _ modapi.RecordGetQuery) (modapi.RecordGetResult, error) {
	b.gets++
	b.space = space
	return modapi.RecordGetResult{HighSeq: 1}, nil
}

func (b *recordingRecordBackend) ScanRecords(_ context.Context, space modapi.RecordSpace, _ modapi.RecordScanQuery) (modapi.RecordScanResult, error) {
	b.scans++
	b.space = space
	return modapi.RecordScanResult{HighSeq: 2}, nil
}

func (b *recordingRecordBackend) CommitRecords(_ context.Context, space modapi.RecordSpace, _ modapi.RecordCommitRequest) (modapi.RecordCommitResult, error) {
	b.commits++
	b.space = space
	return modapi.RecordCommitResult{State: "committed"}, nil
}

func TestRecordCollectionsValidation(t *testing.T) {
	tooMany := make([]string, modapi.RecordCollections+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("c%d", i)
	}
	for _, tc := range []struct {
		name        string
		collections []string
		want        string
	}{
		{name: "empty entry", collections: []string{""}, want: "invalid collection"},
		{name: "upper case", collections: []string{"Entries"}, want: "invalid collection"},
		{name: "slash", collections: []string{"entries/private"}, want: "invalid collection"},
		{name: "duplicate", collections: []string{"entries", "entries"}, want: "duplicate collection"},
		{name: "too many", collections: tooMany, want: "at most"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := plainModule("records")
			m.info.RecordCollections = tc.collections
			k := New([]modapi.Module{m}, nil, t.Logf)
			if k.Loaded("records") || !strings.Contains(k.Skipped("records"), tc.want) {
				t.Fatalf("loaded=%v skipped=%q, want reason containing %q", k.Loaded("records"), k.Skipped("records"), tc.want)
			}
		})
	}

	for _, collections := range [][]string{nil, {}, {"entries"}, {"entries", "ops.v1", "audit_log-2"}} {
		m := plainModule("records")
		m.info.RecordCollections = collections
		if k := New([]modapi.Module{m}, nil, t.Logf); !k.Loaded("records") {
			t.Fatalf("collections %v not loaded: %s", collections, k.Skipped("records"))
		}
	}
}

func TestRecordsPortChecksEveryCollectionBeforeBackend(t *testing.T) {
	backend := &recordingRecordBackend{}
	m := plainModule("records")
	m.info.RecordCollections = []string{"entries"}
	var records modapi.RecordsPort
	m.reg = func(h modapi.Host) error {
		records = h.Records()
		return nil
	}
	k := NewWithPorts([]modapi.Module{m}, nil, modapi.Ports{Records: backend}, t.Logf)
	if !k.Loaded("records") || records == nil {
		t.Fatalf("module did not load: %s", k.Skipped("records"))
	}
	ctx := t.Context()
	if got, err := records.Get(ctx, modapi.RecordGetQuery{Collection: "entries", Keys: []modapi.RecordLogicalKey{"a"}}); err != nil || got.HighSeq != 1 {
		t.Fatalf("allowed get: %+v %v", got, err)
	}
	if got, err := records.Scan(ctx, modapi.RecordScanQuery{Collection: "entries", Order: modapi.RecordScanSortAsc, Limit: 10}); err != nil || got.HighSeq != 2 {
		t.Fatalf("allowed scan: %+v %v", got, err)
	}
	if _, err := records.Commit(ctx, modapi.RecordCommitRequest{
		Guards: []modapi.RecordGuard{{Collection: "entries", ExpectedHighSeq: 0}},
		Ops:    []modapi.RecordOperation{{Op: modapi.RecordOpPut, Collection: "entries", Key: "a", SortKey: []byte{1}, Data: []byte("v")}},
	}); err != nil {
		t.Fatalf("allowed commit: %v", err)
	}
	if backend.gets != 1 || backend.scans != 1 || backend.commits != 1 {
		t.Fatalf("backend calls get/scan/commit=%d/%d/%d", backend.gets, backend.scans, backend.commits)
	}
	if backend.space.ModuleID != "records" || len(backend.space.Collections) != 1 || backend.space.Collections[0] != "entries" {
		t.Fatalf("backend space = %+v", backend.space)
	}

	before := backend.gets + backend.scans + backend.commits
	denied := []struct {
		name string
		call func() error
	}{
		{"get", func() error {
			_, err := records.Get(ctx, modapi.RecordGetQuery{Collection: "other", Keys: []modapi.RecordLogicalKey{"a"}})
			return err
		}},
		{"scan", func() error {
			_, err := records.Scan(ctx, modapi.RecordScanQuery{Collection: "other", Order: modapi.RecordScanSortAsc, Limit: 10})
			return err
		}},
		{"guard", func() error {
			_, err := records.Commit(ctx, modapi.RecordCommitRequest{
				Guards: []modapi.RecordGuard{{Collection: "other"}},
				Ops:    []modapi.RecordOperation{{Op: modapi.RecordOpPut, Collection: "entries", Key: "a"}},
			})
			return err
		}},
		{"operation", func() error {
			_, err := records.Commit(ctx, modapi.RecordCommitRequest{
				Ops: []modapi.RecordOperation{{Op: modapi.RecordOpRemove, Collection: "other", Key: "a"}},
			})
			return err
		}},
	}
	for _, tc := range denied {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call(); !errors.Is(err, modapi.ErrRecordCollectionDenied) {
				t.Fatalf("error = %v, want ErrRecordCollectionDenied", err)
			}
		})
	}
	if after := backend.gets + backend.scans + backend.commits; after != before {
		t.Fatalf("denied requests reached the backend: calls %d -> %d", before, after)
	}
}

func TestRecordsWithoutDeclarationsOrStoreFailClosed(t *testing.T) {
	t.Run("undeclared module loads and cannot read or write", func(t *testing.T) {
		backend := &recordingRecordBackend{}
		m := plainModule("plain")
		var records modapi.RecordsPort
		m.reg = func(h modapi.Host) error {
			records = h.Records()
			return nil
		}
		k := NewWithPorts([]modapi.Module{m}, nil, modapi.Ports{Records: backend}, t.Logf)
		if !k.Loaded("plain") || records == nil {
			t.Fatalf("plain module did not load: %s", k.Skipped("plain"))
		}
		if _, err := records.Get(t.Context(), modapi.RecordGetQuery{Collection: "entries", Keys: []modapi.RecordLogicalKey{"a"}}); !errors.Is(err, modapi.ErrRecordCollectionDenied) {
			t.Fatalf("get error = %v", err)
		}
		if _, err := records.Commit(t.Context(), modapi.RecordCommitRequest{
			Ops: []modapi.RecordOperation{{Op: modapi.RecordOpPut, Collection: "entries", Key: "a"}},
		}); !errors.Is(err, modapi.ErrRecordCollectionDenied) {
			t.Fatalf("commit error = %v", err)
		}
		if backend.gets+backend.scans+backend.commits != 0 {
			t.Fatal("undeclared module reached the backend")
		}
	})

	t.Run("declared module without a store is unavailable", func(t *testing.T) {
		m := plainModule("records")
		m.info.RecordCollections = []string{"entries"}
		var records modapi.RecordsPort
		m.reg = func(h modapi.Host) error { records = h.Records(); return nil }
		if k := New([]modapi.Module{m}, nil, t.Logf); !k.Loaded("records") {
			t.Fatalf("module did not load: %s", k.Skipped("records"))
		}
		if _, err := records.Get(t.Context(), modapi.RecordGetQuery{Collection: "entries", Keys: []modapi.RecordLogicalKey{"a"}}); !errors.Is(err, modapi.ErrRecordUnavailable) {
			t.Fatalf("error = %v, want ErrRecordUnavailable", err)
		}
	})
}

func TestRecordCollectionsAreSnapshottedAtLoad(t *testing.T) {
	m := plainModule("records")
	m.info.RecordCollections = []string{"entries"}
	var records modapi.RecordsPort
	m.reg = func(h modapi.Host) error { records = h.Records(); return nil }
	NewWithPorts([]modapi.Module{m}, nil, modapi.Ports{Records: &recordingRecordBackend{}}, t.Logf)
	m.info.RecordCollections[0] = "other"
	if _, err := records.Get(t.Context(), modapi.RecordGetQuery{Collection: "entries", Keys: []modapi.RecordLogicalKey{"a"}}); err != nil {
		t.Fatalf("mutating the manifest changed the loaded whitelist: %v", err)
	}
	if _, err := records.Get(t.Context(), modapi.RecordGetQuery{Collection: "other", Keys: []modapi.RecordLogicalKey{"a"}}); !errors.Is(err, modapi.ErrRecordCollectionDenied) {
		t.Fatalf("new manifest collection was admitted: %v", err)
	}
}
