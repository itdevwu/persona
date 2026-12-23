package intake

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

type recordTestHub struct {
	mu      sync.Mutex
	seq     map[string]int64
	records map[string]map[string]wire.StorageRecord
}

func newRecordTestHub(t *testing.T) *RecordStore {
	t.Helper()
	hub := &recordTestHub{seq: map[string]int64{}, records: map[string]map[string]wire.StorageRecord{}}
	var sdkHub *ext.Hub
	program := ext.Program{
		ID: "intake-record-test", Version: "1.0.0",
		Init: func(_ context.Context, _ *ext.Init, h *ext.Hub) (map[string]any, error) {
			sdkHub = h
			return nil, nil
		},
	}
	manifest := []byte(`{"manifest_version":1,"id":"intake-record-test","name":"Intake record test","version":"1.0.0","engines":{"extension_protocol":1},"permissions":{"storage":{"records":["entries","operations","state"]}}}`)
	host := exttest.Start(t, manifest, exttest.Serve(t, program))
	host.Answer("storage.request", func(json.RawMessage) (any, error) {
		return wire.StorageRequestResult{RequestID: fmt.Sprintf("%d:abcdefghijklmnopqrst", time.Now().UnixMilli())}, nil
	})
	host.Answer("storage.records.get", hub.get)
	host.Answer("storage.records.scan", hub.scan)
	host.Answer("storage.records.commit", hub.commit)
	if sdkHub == nil {
		t.Fatal("initialize did not capture Hub")
	}
	return NewRecordStore(sdkHub)
}

func (h *recordTestHub) get(raw json.RawMessage) (any, error) {
	var p wire.RecordsGetParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	collection := h.records[p.Collection]
	result := wire.RecordsGetResult{HighSeq: ext.RecordSequence(h.seq[p.Collection]), Consumed: len(p.Keys)}
	if result.Consumed > 1 {
		result.Consumed = 1 // Exercise SDK-side continuation even for small fixtures.
	}
	for _, key := range p.Keys {
		lookup := wire.RecordLookup{Key: key}
		if record, ok := collection[key]; ok {
			lookup.Found = true
			copy := record
			lookup.Record = &copy
		}
		result.Results = append(result.Results, lookup)
	}
	return result, nil
}

func (h *recordTestHub) scan(raw json.RawMessage) (any, error) {
	var p wire.RecordsScanParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	lower, _ := base64.StdEncoding.DecodeString(p.LowerB64)
	upper, _ := base64.StdEncoding.DecodeString(p.UpperB64)
	type item struct {
		key    string
		sort   string
		record wire.StorageRecord
	}
	items := make([]item, 0)
	for key, record := range h.records[p.Collection] {
		sortKey, _ := base64.StdEncoding.DecodeString(record.SortKeyB64)
		if p.Order == "sort_asc" && (lower != nil && string(sortKey) < string(lower) || upper != nil && string(sortKey) >= string(upper)) {
			continue
		}
		items = append(items, item{key: key, sort: string(sortKey) + "\x00" + key, record: record})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].sort < items[j].sort })
	start := 0
	if p.Cursor != "" {
		start, _ = strconv.Atoi(p.Cursor)
	}
	if start > len(items) {
		start = len(items)
	}
	end := min(start+p.Limit, len(items))
	if end > start+2 {
		end = start + 2 // Force keyset-cursor continuation in the adapter.
	}
	result := wire.RecordsScanResult{HighSeq: ext.RecordSequence(h.seq[p.Collection]), HasMore: end < len(items)}
	for _, item := range items[start:end] {
		result.Records = append(result.Records, item.record)
	}
	if result.HasMore {
		result.NextCursor = strconv.Itoa(end)
	}
	return result, nil
}

func (h *recordTestHub) commit(raw json.RawMessage) (any, error) {
	var p wire.RecordsCommitParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	// Validate every expected revision before changing any record.
	for _, op := range p.Ops {
		expected, err := strconv.ParseInt(op.ExpectedRevision, 10, 64)
		if err != nil {
			return nil, err
		}
		current := int64(0)
		if record, ok := h.records[op.Collection][op.Key]; ok {
			current, _ = strconv.ParseInt(record.Seq, 10, 64)
		}
		if current != expected {
			return nil, &ext.Error{Code: "storage_conflict", Message: fmt.Sprintf("revision mismatch %s/%s current=%d expected=%d", op.Collection, op.Key, current, expected)}
		}
	}
	for _, op := range p.Ops {
		if h.records[op.Collection] == nil {
			h.records[op.Collection] = map[string]wire.StorageRecord{}
		}
		h.seq[op.Collection]++
		seq := h.seq[op.Collection]
		switch op.Op {
		case "put":
			sortKey, data := "", ""
			if op.SortKeyB64 != nil {
				sortKey = *op.SortKeyB64
			}
			if op.DataB64 != nil {
				data = *op.DataB64
			}
			h.records[op.Collection][op.Key] = wire.StorageRecord{
				Key: op.Key, Revision: ext.RecordSequence(seq), Seq: ext.RecordSequence(seq), SortKeyB64: sortKey, DataB64: data,
			}
		case "remove":
			delete(h.records[op.Collection], op.Key)
		}
	}
	return wire.RecordsCommitResult{RequestID: p.RequestID, State: "committed", NextPart: p.PartCount}, nil
}

func testAmount(t *testing.T, kind Kind, tenths int64) Amount {
	t.Helper()
	amount := AmountFromTenths(tenths)
	if !amount.ValidFor(kind) {
		t.Fatalf("invalid test amount %d", tenths)
	}
	return amount
}

func TestRecordStoreAddReplayConflictUndoAndRange(t *testing.T) {
	store := newRecordTestHub(t)
	at := time.Date(2026, 12, 23, 10, 0, 0, 0, time.FixedZone("Tokyo", 9*3600))
	command := AddEntry{
		Operation: "op-replay", ID: "entry-replay", Kind: KindWater,
		Amount: testAmount(t, KindWater, 2500), At: at, Note: "water", Zone: "Asia/Tokyo",
	}
	first, changed, err := store.AddEntry(context.Background(), command)
	if err != nil || !changed || first.Seq == 0 || first.CreatedAt.IsZero() || first.Amount.Tenths() != 2500 {
		t.Fatalf("first add = %+v, %v, %v", first, changed, err)
	}
	retry := command
	retry.At = at.Add(2 * time.Hour)
	retry.Zone = "UTC"
	second, changed, err := store.AddEntry(context.Background(), retry)
	if err != nil || changed || second.Seq != first.Seq || !second.At.Equal(at) || second.Zone != "Asia/Tokyo" {
		t.Fatalf("retry = %+v, %v, %v; first %+v", second, changed, err, first)
	}
	conflict := command
	conflict.Note = "different"
	if _, _, err := store.AddEntry(context.Background(), conflict); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("operation conflict = %v", err)
	}
	entries, err := store.EntriesBetween(context.Background(), at.Add(-time.Hour), at.Add(time.Hour))
	if err != nil || len(entries) != 1 || entries[0].ID != first.ID {
		t.Fatalf("range = %+v, %v", entries, err)
	}
	undone, changed, err := store.UndoEntry(context.Background(), first.ID)
	if err != nil || !changed || undone.DeletedAt == nil || undone.Seq <= first.Seq {
		t.Fatalf("undo = %+v, %v, %v", undone, changed, err)
	}
	repeated, changed, err := store.UndoEntry(context.Background(), first.ID)
	if err != nil || changed || repeated.Seq != undone.Seq {
		t.Fatalf("repeat undo = %+v, %v, %v", repeated, changed, err)
	}
	replayed, changed, err := store.AddEntry(context.Background(), command)
	if err != nil || changed || replayed.DeletedAt == nil || replayed.Seq != undone.Seq {
		t.Fatalf("add after undo = %+v, %v, %v", replayed, changed, err)
	}
	entries, err = store.EntriesBetween(context.Background(), at.Add(-time.Hour), at.Add(time.Hour))
	if err != nil || len(entries) != 0 {
		t.Fatalf("active range after undo = %+v, %v", entries, err)
	}
	missing, changed, err := store.UndoEntry(context.Background(), "missing")
	if err != nil || changed || missing != nil {
		t.Fatalf("missing undo = %+v, %v, %v", missing, changed, err)
	}
}

func TestRecordStoreItemsReminderImportAndFinish(t *testing.T) {
	store := newRecordTestHub(t)
	ctx := context.Background()
	settings := DefaultSettings()
	settings.Water.Goal = 2250
	if err := store.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	loadedSettings, err := store.LoadSettings(ctx)
	if err != nil || loadedSettings != settings {
		t.Fatalf("settings = %+v, %v", loadedSettings, err)
	}
	next := ItemState{Items: []ItemID{ItemWater, ItemProtein}, Unknown: []ItemID{"future.item"}}
	saved, err := store.SaveItems(ctx, 0, next)
	if err != nil || saved.Revision != 1 || !saved.Saved {
		t.Fatalf("save items = %+v, %v", saved, err)
	}
	if _, err := store.SaveItems(ctx, 0, next); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale items error = %v", err)
	}

	issued := time.Date(2026, 12, 22, 23, 0, 0, 0, time.UTC)
	expected, err := store.LoadReminder(ctx)
	if err != nil {
		t.Fatal(err)
	}
	nextReminder := cloneReminderState(expected)
	nextReminder.Installation = "installation-a"
	nextReminder.Last = issued
	nextReminder.Occurrences = map[string]ReminderOccurrence{
		"occ-1": {
			Ref: "occ-1", IssuedAt: issued, PresetAmount: testAmount(t, KindWater, 2500),
			State: OccurrencePending, AllowedActions: []ReminderAction{ReminderDrink},
		},
	}
	ok, err := store.CompareAndSetReminder(ctx, expected, nextReminder)
	if err != nil || !ok {
		t.Fatalf("reminder CAS = %v, %v", ok, err)
	}
	wrong := cloneReminderState(expected)
	wrong.Reason = ReasonHeld
	if ok, err := store.CompareAndSetReminder(ctx, wrong, nextReminder); err != nil || ok {
		t.Fatalf("stale reminder CAS = %v, %v", ok, err)
	}
	loadedReminder, err := store.LoadReminder(ctx)
	if err != nil || !sameReminderRecord(loadedReminder, nextReminder) {
		t.Fatalf("reminder = %+v, %v", loadedReminder, err)
	}

	at := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	row := Entry{ID: "imported-1", Kind: KindWater, Amount: testAmount(t, KindWater, 1000), At: at}
	added, err := store.ImportEntries(ctx, []Entry{row, row})
	if err != nil || added != 1 {
		t.Fatalf("import = %d, %v", added, err)
	}
	added, err = store.ImportEntries(ctx, []Entry{row})
	if err != nil || added != 0 {
		t.Fatalf("repeat import = %d, %v", added, err)
	}
	receipt := ImportReceipt{At: at, Records: 1, Version: "old", Digest: "digest"}
	if err := store.FinishWaterImport(ctx, settings, nextReminder, receipt); err != nil {
		t.Fatal(err)
	}
	loadedReceipt, found, err := store.LoadImportReceipt(ctx)
	if err != nil || !found || loadedReceipt.Records != 1 || loadedReceipt.Digest != "digest" || !loadedReceipt.At.Equal(at) {
		t.Fatalf("receipt = %+v, %v, %v", loadedReceipt, found, err)
	}
}

func TestRecordStoreEntriesScanPagination(t *testing.T) {
	store := newRecordTestHub(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	rows := make([]Entry, 5)
	for i := range rows {
		rows[i] = Entry{
			ID: EntryID(fmt.Sprintf("page-%d", i)), Kind: KindWater,
			Amount: testAmount(t, KindWater, 1000), At: at.Add(time.Duration(i) * time.Minute),
		}
	}
	if added, err := store.ImportEntries(ctx, rows); err != nil || added != len(rows) {
		t.Fatalf("import = %d, %v", added, err)
	}
	entries, err := store.EntriesBetween(ctx, at.Add(-time.Minute), at.Add(10*time.Minute))
	if err != nil || len(entries) != len(rows) {
		t.Fatalf("paginated entries = %d, %v; want %d", len(entries), err, len(rows))
	}
	for i := range entries {
		if entries[i].ID != rows[i].ID {
			t.Fatalf("entry %d = %q, want %q", i, entries[i].ID, rows[i].ID)
		}
	}
}

func TestEntryTimeKeyOrdersAcrossOffsets(t *testing.T) {
	a := time.Date(2026, 12, 23, 9, 0, 0, 0, time.FixedZone("east", 9*3600))
	b := a.UTC().Add(time.Nanosecond)
	if strings.Compare(string(entryTimeKey(a, "a")), string(entryTimeKey(a, "b"))) >= 0 {
		t.Fatal("equal-time tie must use entry ID")
	}
	if strings.Compare(string(entryTimeKey(a, "a")), string(entryTimeKey(b, "a"))) >= 0 {
		t.Fatal("instant order was not preserved")
	}
}
