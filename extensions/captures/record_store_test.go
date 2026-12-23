package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type memoryRecordHub struct {
	mu     sync.Mutex
	seq    map[string]int64
	rows   map[string]map[string]wire.StorageRecord
	reqSeq int
}

func newMemoryRecordHub() *memoryRecordHub {
	return &memoryRecordHub{seq: map[string]int64{}, rows: map[string]map[string]wire.StorageRecord{}}
}

func (h *memoryRecordHub) StorageRequest(context.Context) (wire.StorageRequestResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reqSeq++
	return wire.StorageRequestResult{RequestID: fmt.Sprintf("1760000000000:recordtest%08d", h.reqSeq)}, nil
}

func (h *memoryRecordHub) RecordsGet(_ context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	result := wire.RecordsGetResult{HighSeq: "0", Consumed: len(p.Keys)}
	for _, key := range p.Keys {
		row, ok := h.rows[p.Collection][key]
		lookup := wire.RecordLookup{Key: key, Found: ok}
		if ok {
			copy := row
			lookup.Record = &copy
		}
		result.Results = append(result.Results, lookup)
	}
	return result, nil
}

func (h *memoryRecordHub) RecordsScan(_ context.Context, p wire.RecordsScanParams) (wire.RecordsScanResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	rows := make([]wire.StorageRecord, 0, len(h.rows[p.Collection]))
	for _, row := range h.rows[p.Collection] {
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool {
		left, _ := base64.StdEncoding.DecodeString(rows[i].SortKeyB64)
		right, _ := base64.StdEncoding.DecodeString(rows[j].SortKeyB64)
		if bytes.Equal(left, right) {
			if p.Order == "sort_desc" {
				return rows[i].Key > rows[j].Key
			}
			return rows[i].Key < rows[j].Key
		}
		if p.Order == "sort_desc" {
			return bytes.Compare(left, right) > 0
		}
		return bytes.Compare(left, right) < 0
	})
	limit := p.Limit
	if limit <= 0 || limit > len(rows) {
		limit = len(rows)
	}
	return wire.RecordsScanResult{HighSeq: "0", Records: rows[:limit], HasMore: false}, nil
}

func (h *memoryRecordHub) RecordsCommit(_ context.Context, batch ext.RecordBatch) (wire.RecordsCommitResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, op := range batch.Ops {
		expected, _ := strconv.ParseInt(op.ExpectedRevision, 10, 64)
		current := h.rows[op.Collection][op.Key]
		actual, _ := strconv.ParseInt(current.Revision, 10, 64)
		if expected == 0 && current.Key != "" || expected > 0 && actual != expected {
			return wire.RecordsCommitResult{}, &ext.Error{Code: "storage_conflict", Message: "CAS failed"}
		}
		if op.Op == "remove" && current.Key == "" {
			return wire.RecordsCommitResult{}, &ext.Error{Code: "storage_conflict", Message: "missing remove"}
		}
	}
	for _, op := range batch.Ops {
		if op.Op == "check" {
			continue
		}
		if op.Op == "remove" {
			delete(h.rows[op.Collection], op.Key)
			continue
		}
		h.seq[op.Collection]++
		if h.rows[op.Collection] == nil {
			h.rows[op.Collection] = map[string]wire.StorageRecord{}
		}
		sortKey, data := "", ""
		if op.SortKeyB64 != nil {
			sortKey = *op.SortKeyB64
		}
		if op.DataB64 != nil {
			data = *op.DataB64
		}
		revision := strconv.FormatInt(h.seq[op.Collection], 10)
		h.rows[op.Collection][op.Key] = wire.StorageRecord{
			Key: op.Key, Revision: revision, Seq: revision, SortKeyB64: sortKey, DataB64: data,
		}
	}
	return wire.RecordsCommitResult{RequestID: batch.RequestID, State: "committed", NextPart: 1}, nil
}

func testRecordScope() Scope {
	return Scope{Owner: "owner-ref", Installation: "installation-ref"}
}

func testRecordCapture(id, operation string, created time.Time) Capture {
	return Capture{
		ID: CaptureID(id), ClientOperationID: OperationID(operation), CreatedAt: created, UpdatedAt: created,
		Source: SourceWeb, Kind: KindText, Text: "note " + id, Status: StatusNew,
	}
}

func TestHubRecordStoreInsertReplayRestartAndReads(t *testing.T) {
	ctx := t.Context()
	hub := newMemoryRecordHub()
	scope := testRecordScope()
	store, err := newHubRecordStore(hub, scope)
	if err != nil {
		t.Fatal(err)
	}
	createdAt := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	candidate := testRecordCapture("cap_one", "ui_operation_0001", createdAt)
	stored, created, err := store.Insert(ctx, scope, candidate)
	if err != nil || !created || stored.ID != candidate.ID {
		t.Fatalf("Insert = %+v, %v, %v", stored, created, err)
	}
	duplicate := testRecordCapture("cap_other", "ui_operation_0001", createdAt.Add(time.Minute))
	winner, created, err := store.Insert(ctx, scope, duplicate)
	if err != nil || created || winner.ID != candidate.ID {
		t.Fatalf("duplicate Insert = %+v, %v, %v; want original", winner, created, err)
	}

	restarted, err := newHubRecordStore(hub, scope)
	if err != nil {
		t.Fatal(err)
	}
	byOperation, found, err := restarted.GetByOperation(ctx, scope, "ui_operation_0001")
	if err != nil || !found || byOperation.Text != candidate.Text {
		t.Fatalf("restart GetByOperation = %+v, %v, %v", byOperation, found, err)
	}
	active, err := restarted.List(ctx, scope, Filter{Statuses: ActiveStatuses(), Limit: 20})
	if err != nil || len(active) != 1 || active[0].ID != candidate.ID {
		t.Fatalf("active List = %+v, %v", active, err)
	}
	pending, err := restarted.Pending(ctx, scope, 20)
	if err != nil || len(pending) != 1 || pending[0].ID != candidate.ID {
		t.Fatalf("Pending = %+v, %v", pending, err)
	}
	if _, _, err := restarted.GetByOperation(ctx, Scope{Owner: "other", Installation: scope.Installation}, "ui_operation_0001"); err == nil {
		t.Fatal("scope mismatch was accepted")
	}
}

func TestHubRecordStoreClassificationRemovesPending(t *testing.T) {
	ctx := t.Context()
	hub := newMemoryRecordHub()
	scope := testRecordScope()
	store, _ := newHubRecordStore(hub, scope)
	createdAt := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	candidate := testRecordCapture("cap_classify", "ui_operation_0002", createdAt)
	if _, _, err := store.Insert(ctx, scope, candidate); err != nil {
		t.Fatal(err)
	}
	result := Classification{Title: "A safe title", Tagged: true}
	changed, err := store.SaveClassification(ctx, scope, candidate.ID, result, createdAt.Add(time.Minute))
	if err != nil || !changed {
		t.Fatalf("SaveClassification = %v, %v", changed, err)
	}
	pending, err := store.Pending(ctx, scope, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending after classification = %+v, %v", pending, err)
	}
	rows, err := store.List(ctx, scope, Filter{Statuses: []Status{StatusSorted}, Limit: 10})
	if err != nil || len(rows) != 1 || !rows[0].Classification.Tagged || rows[0].Status != StatusSorted {
		t.Fatalf("sorted rows = %+v, %v", rows, err)
	}
	again, err := store.SaveClassification(ctx, scope, candidate.ID, result, createdAt.Add(2*time.Minute))
	if err != nil || !again {
		t.Fatalf("repeat successful classification should remain idempotently applicable: %v, %v", again, err)
	}
}

func TestHubRecordStoreFailureCapAndSortKeyBeforeEpoch(t *testing.T) {
	ctx := t.Context()
	hub := newMemoryRecordHub()
	scope := testRecordScope()
	store, _ := newHubRecordStore(hub, scope)
	createdAt := time.Date(1969, 12, 31, 23, 59, 59, 0, time.UTC)
	candidate := testRecordCapture("cap_failure", "ui_operation_0003", createdAt)
	if _, _, err := store.Insert(ctx, scope, candidate); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= maxSortAttempts; attempt++ {
		if err := store.FailClassification(ctx, scope, candidate.ID, createdAt.Add(time.Duration(attempt)*time.Minute)); err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
		pending, err := store.Pending(ctx, scope, 10)
		if err != nil {
			t.Fatal(err)
		}
		if attempt < maxSortAttempts && len(pending) != 1 {
			t.Fatalf("attempt %d removed pending early", attempt)
		}
		if attempt == maxSortAttempts && len(pending) != 0 {
			t.Fatal("failed-at-cap row remained pending")
		}
	}
	rows, err := store.List(ctx, scope, Filter{Statuses: []Status{StatusFailed}, Limit: 10})
	if err != nil || len(rows) != 1 || rows[0].Attempts != maxSortAttempts {
		t.Fatalf("failed rows = %+v, %v", rows, err)
	}

	earlier := captureSortKey(createdAt)
	later := captureSortKey(createdAt.Add(time.Second))
	if bytes.Compare(earlier, later) >= 0 {
		t.Fatal("pre-epoch sort keys do not preserve chronological order")
	}
}

func TestRecordsInitializedRequiresCapabilityAndExactGrants(t *testing.T) {
	init := &ext.Init{}
	init.Hub.OwnerRef, init.Hub.InstallationRef = "owner", "installation"
	if recordsInitialized(init) {
		t.Fatal("initialized records without capability or grants")
	}
	init.Hub.Capabilities = []string{wire.HubCapabilityStorageRecords}
	init.Granted.Storage = &wire.StoragePermission{Records: []string{
		recordCollectionCaptures, recordCollectionOperations, recordCollectionActive, recordCollectionPending,
	}}
	if recordsInitialized(init) {
		t.Fatal("initialized records with a missing filed collection")
	}
	init.Granted.Storage.Records = append(init.Granted.Storage.Records, recordCollectionFiled)
	if !recordsInitialized(init) {
		t.Fatal("complete record initialization was rejected")
	}
}

func TestCaptureRecordJSONDoesNotNeedScopeFields(t *testing.T) {
	// Scope remains trusted method context; owner/installation are not copied
	// into the durable capture payload or its logical key.
	raw, err := json.Marshal(testRecordCapture("cap_scope", "ui_operation_0004", time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("owner")) || bytes.Contains(raw, []byte("installation")) {
		t.Fatalf("capture payload leaked trusted scope fields: %s", raw)
	}
}
