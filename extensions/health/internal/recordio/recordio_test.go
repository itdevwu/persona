package recordio

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func newScanTestHub(t *testing.T, answer func(wire.RecordsScanParams) (wire.RecordsScanResult, error)) *ext.Hub {
	t.Helper()
	var hub *ext.Hub
	program := ext.Program{
		ID: "recordio-scan-test", Version: "1.0.0",
		Init: func(_ context.Context, _ *ext.Init, h *ext.Hub) (map[string]any, error) {
			hub = h
			return nil, nil
		},
	}
	manifest := []byte(`{"manifest_version":1,"id":"recordio-scan-test","name":"RecordIO scan test","version":"1.0.0","engines":{"extension_protocol":1},"permissions":{"storage":{"records":["samples"]}}}`)
	rpc := exttest.Start(t, manifest, exttest.Serve(t, program))
	rpc.Answer("storage.records.scan", func(raw json.RawMessage) (any, error) {
		var params wire.RecordsScanParams
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		return answer(params)
	})
	if hub == nil {
		t.Fatal("initialize did not capture Hub")
	}
	return hub
}

func scanTestRecord(key string, seq int64) wire.StorageRecord {
	return wire.StorageRecord{
		Key:        key,
		Revision:   ext.RecordSequence(seq),
		Seq:        ext.RecordSequence(seq),
		SortKeyB64: base64.StdEncoding.EncodeToString([]byte(key)),
		DataB64:    base64.StdEncoding.EncodeToString([]byte(`{"key":"` + key + `"}`)),
	}
}

func scanTestPage(high int64, keys []string, next string) wire.RecordsScanResult {
	result := wire.RecordsScanResult{HighSeq: ext.RecordSequence(high), HasMore: next != "", NextCursor: next}
	for i, key := range keys {
		result.Records = append(result.Records, scanTestRecord(key, int64(i+1)))
	}
	return result
}

func TestScanRestartsSortedScanAfterConflictWithoutDuplicates(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	conflicted := false
	hub := newScanTestHub(t, func(params wire.RecordsScanParams) (wire.RecordsScanResult, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if params.Cursor == "" {
			return scanTestPage(11, []string{"a"}, "page-2"), nil
		}
		if !conflicted {
			conflicted = true
			return wire.RecordsScanResult{}, &ext.Error{Code: "storage_conflict", Message: "snapshot changed"}
		}
		if params.Cursor != "page-2" {
			return wire.RecordsScanResult{}, fmt.Errorf("unexpected cursor %q", params.Cursor)
		}
		return scanTestPage(11, []string{"b"}, ""), nil
	})

	records, high, err := Scan(context.Background(), hub, wire.RecordsScanParams{Collection: "samples", Order: "sort_asc"})
	if err != nil {
		t.Fatal(err)
	}
	if high != 11 {
		t.Fatalf("high = %d, want 11", high)
	}
	got := make([]string, len(records))
	for i, record := range records {
		got[i] = record.Key
	}
	if fmt.Sprint(got) != "[a b]" {
		t.Fatalf("records = %v, want [a b] without the failed attempt repeated", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 4 || !conflicted {
		t.Fatalf("calls = %d conflicted = %v, want 4 calls and one restart", calls, conflicted)
	}
}

func TestScanEachResetClearsFailedAttempt(t *testing.T) {
	var mu sync.Mutex
	conflicted := false
	resets := 0
	var collected []string
	hub := newScanTestHub(t, func(params wire.RecordsScanParams) (wire.RecordsScanResult, error) {
		mu.Lock()
		defer mu.Unlock()
		if params.Cursor == "" {
			return scanTestPage(3, []string{"a"}, "page-2"), nil
		}
		if !conflicted {
			conflicted = true
			return wire.RecordsScanResult{}, &ext.Error{Code: "storage_conflict"}
		}
		return scanTestPage(3, []string{"b"}, ""), nil
	})

	high, err := ScanEach(context.Background(), hub, wire.RecordsScanParams{Collection: "samples", Order: "sort_asc"},
		func() {
			mu.Lock()
			resets++
			mu.Unlock()
			collected = nil
		},
		func(record Record) (bool, error) {
			collected = append(collected, record.Key)
			return true, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if high != 3 || fmt.Sprint(collected) != "[a b]" {
		t.Fatalf("high = %d collected = %v, want 3 and [a b]", high, collected)
	}
	mu.Lock()
	defer mu.Unlock()
	if resets != 1 {
		t.Fatalf("resets = %d, want 1", resets)
	}
}

func TestScanBindsSortedConflictRestarts(t *testing.T) {
	var mu sync.Mutex
	firstPages := 0
	hub := newScanTestHub(t, func(params wire.RecordsScanParams) (wire.RecordsScanResult, error) {
		mu.Lock()
		defer mu.Unlock()
		if params.Cursor == "" {
			firstPages++
			return scanTestPage(1, []string{"a"}, "page-2"), nil
		}
		return wire.RecordsScanResult{}, &ext.Error{Code: "storage_conflict"}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err := Scan(ctx, hub, wire.RecordsScanParams{Collection: "samples", Order: "sort_asc"})
	if !IsConflict(err) {
		t.Fatalf("error = %v, want the final storage conflict", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if firstPages != scanConflictRestarts+1 {
		t.Fatalf("first pages = %d, want %d bounded attempts", firstPages, scanConflictRestarts+1)
	}
}

func TestScanEachStopsImmediatelyWhenVisitorStops(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	hub := newScanTestHub(t, func(params wire.RecordsScanParams) (wire.RecordsScanResult, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		page, _ := strconv.Atoi(params.Cursor)
		start := page * 2
		keys := []string{fmt.Sprintf("r%d", start), fmt.Sprintf("r%d", start+1)}
		return scanTestPage(99, keys, strconv.Itoa(page+1)), nil
	})

	visited := 0
	high, err := ScanEach(context.Background(), hub, wire.RecordsScanParams{Collection: "samples", Order: "sort_asc"}, nil,
		func(Record) (bool, error) {
			visited++
			return visited < 5, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if high != 99 || visited != 5 {
		t.Fatalf("high = %d visited = %d, want 99 and 5", high, visited)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 3 {
		t.Fatalf("scan calls = %d, want 3 pages and no fourth request", calls)
	}
}
