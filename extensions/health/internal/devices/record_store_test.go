package devices

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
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

type devicesRecordHub struct {
	mu      sync.Mutex
	seq     map[string]int64
	records map[string]map[string]wire.StorageRecord
	// beforeGet, when set, runs before a point read takes the hub lock. It
	// lets a test force a concurrent commit between two reads.
	beforeGet func(collection, key string)
}

func newDevicesRecordStore(t *testing.T) *RecordStore {
	store, _ := newDevicesRecordStoreHub(t)
	return store
}

func newDevicesRecordStoreHub(t *testing.T) (*RecordStore, *devicesRecordHub) {
	t.Helper()
	hub := &devicesRecordHub{seq: map[string]int64{}, records: map[string]map[string]wire.StorageRecord{}}
	var sdkHub *ext.Hub
	program := ext.Program{
		ID: "devices-record-test", Version: "1.0.0",
		Init: func(_ context.Context, _ *ext.Init, h *ext.Hub) (map[string]any, error) {
			sdkHub = h
			return nil, nil
		},
	}
	manifest := []byte(`{"manifest_version":1,"id":"devices-record-test","name":"Devices record test","version":"1.0.0","engines":{"extension_protocol":1},"permissions":{"storage":{"records":["devices_tells","devices_clients","devices_workouts"]}}}`)
	host := exttest.Start(t, manifest, exttest.Serve(t, program))
	host.Answer("storage.request", func(json.RawMessage) (any, error) {
		return wire.StorageRequestResult{RequestID: fmt.Sprintf("%d:abcdefghijklmnopqrst", time.Now().UnixNano())}, nil
	})
	host.Answer("storage.records.get", hub.get)
	host.Answer("storage.records.scan", hub.scan)
	host.Answer("storage.records.commit", hub.commit)
	if sdkHub == nil {
		t.Fatal("initialize did not capture Hub")
	}
	return NewRecordStore(sdkHub), hub
}

func (h *devicesRecordHub) get(raw json.RawMessage) (any, error) {
	var p wire.RecordsGetParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if h.beforeGet != nil {
		h.beforeGet(p.Collection, strings.Join(p.Keys, ","))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	collection := h.records[p.Collection]
	result := wire.RecordsGetResult{HighSeq: ext.RecordSequence(h.seq[p.Collection]), Consumed: len(p.Keys)}
	if result.Consumed > 1 {
		result.Consumed = 1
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

func (h *devicesRecordHub) scan(raw json.RawMessage) (any, error) {
	var p wire.RecordsScanParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	type item struct {
		key    string
		seq    int64
		sort   string
		record wire.StorageRecord
	}
	items := make([]item, 0)
	after, _ := strconv.ParseInt(p.AfterSeq, 10, 64)
	for key, record := range h.records[p.Collection] {
		seq, _ := strconv.ParseInt(record.Seq, 10, 64)
		if p.Order == "seq_asc" && seq <= after {
			continue
		}
		sortKey, _ := base64.StdEncoding.DecodeString(record.SortKeyB64)
		items = append(items, item{key: key, seq: seq, sort: string(sortKey) + "\x00" + key, record: record})
	}
	if p.Order == "seq_asc" {
		sort.Slice(items, func(i, j int) bool { return items[i].seq < items[j].seq })
	} else {
		sort.Slice(items, func(i, j int) bool { return items[i].sort < items[j].sort })
	}
	start := 0
	if p.Cursor != "" {
		start, _ = strconv.Atoi(p.Cursor)
	}
	if start > len(items) {
		start = len(items)
	}
	limit := p.Limit
	if limit <= 0 {
		limit = ext.RecordScanLimit
	}
	end := min(start+limit, len(items))
	if end > start+2 {
		end = start + 2 // Force SDK-side cursor continuation.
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

func (h *devicesRecordHub) commit(raw json.RawMessage) (any, error) {
	var p wire.RecordsCommitParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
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
			return nil, &ext.Error{Code: "storage_conflict", Message: "revision mismatch"}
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
				Key: op.Key, Revision: ext.RecordSequence(seq), Seq: ext.RecordSequence(seq),
				SortKeyB64: sortKey, DataB64: data,
			}
		case "remove":
			delete(h.records[op.Collection], op.Key)
		}
	}
	return wire.RecordsCommitResult{RequestID: p.RequestID, State: "committed", NextPart: p.PartCount}, nil
}

type devicesRecordClock struct{ now time.Time }

func (c *devicesRecordClock) Now() time.Time { return c.now }

func recordTestTell(id, installation, client, text string) Tell {
	return Tell{
		ID: id, InstallationID: installation, ClientID: client, Text: text,
		Source: SourceWatch, State: TellReceived, ReceivedAt: time.Date(2026, 12, 23, 9, 30, 0, 0, time.UTC),
	}
}

func TestTellDTORoundTripPreservesInternalFields(t *testing.T) {
	original := Tell{
		ID: "tell_1", InstallationID: "install-a", ClientID: "client-12345678", DeviceID: "watch-a",
		Text: "hello", Source: SourceQuickAction, State: TellExecuted,
		ReceivedAt:  time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC),
		DeliveredAt: time.Date(2026, 12, 23, 9, 1, 0, 0, time.UTC),
		ExecutedAt:  time.Date(2026, 12, 23, 9, 2, 0, 0, time.UTC),
		Attempts:    3, LastFailure: "temporary", DeliveryID: "delivery-1", ExecutionID: "execution-1",
	}
	data, err := json.Marshal(tellToDTO(original, 42))
	if err != nil {
		t.Fatal(err)
	}
	var decoded tellDTO
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Order != 42 {
		t.Fatalf("order = %d", decoded.Order)
	}
	if got := decoded.tell(); !reflect.DeepEqual(got, original) {
		t.Fatalf("round trip mismatch\n got %+v\nwant %+v", got, original)
	}
}

func TestRecordStoreTellIdempotencyConflictAndClientLookup(t *testing.T) {
	ctx := context.Background()
	store := newDevicesRecordStore(t)
	tell := recordTestTell("tell-1", "install-a", "client-12345678", "hello")

	created, isNew, err := store.CreateTell(ctx, tell)
	if err != nil || !isNew {
		t.Fatalf("CreateTell = %+v, %v, %v", created, isNew, err)
	}
	if created.State != TellReceived {
		t.Fatalf("state = %q", created.State)
	}
	replayed, isNew, err := store.CreateTell(ctx, tell)
	if err != nil || isNew || replayed.ID != tell.ID {
		t.Fatalf("replay = %+v, %v, %v", replayed, isNew, err)
	}
	conflict := tell
	conflict.Text = "different"
	if _, _, err := store.CreateTell(ctx, conflict); !errors.Is(err, ErrConflict) {
		t.Fatalf("different text error = %v", err)
	}
	conflict = tell
	conflict.Source = SourceShortcut
	if _, _, err := store.CreateTell(ctx, conflict); !errors.Is(err, ErrConflict) {
		t.Fatalf("different source error = %v", err)
	}
	byClient, found, err := store.GetTellByClient(ctx, "install-a", "client-12345678")
	if err != nil || !found || byClient.ID != tell.ID || byClient.InstallationID != "install-a" || byClient.ClientID != "client-12345678" {
		t.Fatalf("GetTellByClient = %+v, %v, %v", byClient, found, err)
	}
	if _, found, err := store.GetTellByClient(ctx, "install-b", "client-12345678"); err != nil || found {
		t.Fatalf("other installation lookup = %v, %v", found, err)
	}
}

// TestRecordStoreCreateTellReconcilesConcurrentCommitBetweenReads forces the
// exact race that made concurrent identical creators return ErrConflict: the
// client-index read misses, another creator commits both records before the
// tell-id read, and the tell already exists. The loser must replay the winner.
func TestRecordStoreCreateTellReconcilesConcurrentCommitBetweenReads(t *testing.T) {
	store, hub := newDevicesRecordStoreHub(t)
	ctx := context.Background()
	tell := recordTestTell("tell-concurrent", "install-a", "client-concurrent", "hello")
	clientKey := tellIdempotencyKey(tell.InstallationID, tell.ClientID)
	var once sync.Once
	hub.beforeGet = func(collection, key string) {
		if collection != recordCollectionTells || key != tell.ID {
			return
		}
		once.Do(func() {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			now := ext.RecordSequence(1)
			data, _ := json.Marshal(tellToDTO(tell, 1))
			clientData, _ := json.Marshal(tellClientDTO{TellID: tell.ID})
			hub.seq[recordCollectionTells] = 1
			hub.seq[recordCollectionClients] = 1
			if hub.records[recordCollectionTells] == nil {
				hub.records[recordCollectionTells] = map[string]wire.StorageRecord{}
			}
			if hub.records[recordCollectionClients] == nil {
				hub.records[recordCollectionClients] = map[string]wire.StorageRecord{}
			}
			hub.records[recordCollectionTells][tell.ID] = wire.StorageRecord{
				Key: tell.ID, Revision: now, Seq: now, DataB64: base64.StdEncoding.EncodeToString(data),
			}
			hub.records[recordCollectionClients][clientKey] = wire.StorageRecord{
				Key: clientKey, Revision: now, Seq: now, DataB64: base64.StdEncoding.EncodeToString(clientData),
			}
		})
	}
	got, created, err := store.CreateTell(ctx, tell)
	if err != nil {
		t.Fatalf("concurrent winner was not reconciled: %v", err)
	}
	if created {
		t.Fatal("loser reported created=true")
	}
	if got.ID != tell.ID || got.Text != tell.Text || got.Source != tell.Source {
		t.Fatalf("replayed tell = %+v", got)
	}
}

func TestRecordStoreConcurrentCreateTellHasOneWinner(t *testing.T) {
	ctx := context.Background()
	store := newDevicesRecordStore(t)
	const workers = 8
	var wg sync.WaitGroup
	results := make(chan Tell, workers)
	created := make(chan bool, workers)
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tell, isNew, err := store.CreateTell(ctx, recordTestTell("tell-concurrent", "install-a", "client-concurrent", "hello"))
			if err != nil {
				errs <- err
				return
			}
			results <- tell
			created <- isNew
		}()
	}
	wg.Wait()
	close(results)
	close(created)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	winners := 0
	for isNew := range created {
		if isNew {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("created winners = %d, want 1", winners)
	}
	for tell := range results {
		if tell.ID != "tell-concurrent" {
			t.Fatalf("tell ID = %q", tell.ID)
		}
	}
}

func TestRecordStoreTellLifecycleAndPagination(t *testing.T) {
	ctx := context.Background()
	store := newDevicesRecordStore(t)
	for i := 0; i < 3; i++ {
		client := fmt.Sprintf("client-%08d", i)
		tell := recordTestTell(fmt.Sprintf("tell-%d", i), "install-a", client, fmt.Sprintf("message %d", i))
		if _, _, err := store.CreateTell(ctx, tell); err != nil {
			t.Fatal(err)
		}
	}
	page, err := store.ListTells(ctx, TellQuery{Limit: 2})
	if err != nil || len(page.Items) != 2 || !page.HasMore || page.NextCursor == "" {
		t.Fatalf("first page = %+v, %v", page, err)
	}
	if page.Items[0].ID != "tell-0" || page.Items[1].ID != "tell-1" {
		t.Fatalf("order = %q, %q", page.Items[0].ID, page.Items[1].ID)
	}
	rest, err := store.ListTells(ctx, TellQuery{Limit: 2, Cursor: page.NextCursor})
	if err != nil || len(rest.Items) != 1 || rest.HasMore || rest.Items[0].ID != "tell-2" {
		t.Fatalf("second page = %+v, %v", rest, err)
	}

	if _, err := store.MarkTellExecuted(ctx, "tell-0", "execution-early", time.Now()); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("execute before delivery = %v", err)
	}
	if _, err := store.RecordTellAttempt(ctx, "missing", "timeout", time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing attempt = %v", err)
	}
	attempted, err := store.RecordTellAttempt(ctx, "tell-0", "timeout", time.Now())
	if err != nil || attempted.Attempts != 1 || attempted.LastFailure != "timeout" {
		t.Fatalf("attempt = %+v, %v", attempted, err)
	}
	deliveredAt := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	delivered, err := store.MarkTellDelivered(ctx, "tell-0", "delivery-1", deliveredAt)
	if err != nil || delivered.State != TellDelivered || delivered.DeliveryID != "delivery-1" ||
		!delivered.DeliveredAt.Equal(deliveredAt) || delivered.LastFailure != "" {
		t.Fatalf("delivered = %+v, %v", delivered, err)
	}
	repeated, err := store.MarkTellDelivered(ctx, "tell-0", "delivery-2", deliveredAt.Add(time.Minute))
	if err != nil || repeated.DeliveryID != "delivery-1" {
		t.Fatalf("repeated delivery = %+v, %v", repeated, err)
	}
	executedAt := deliveredAt.Add(time.Minute)
	executed, err := store.MarkTellExecuted(ctx, "tell-0", "execution-1", executedAt)
	if err != nil || executed.State != TellExecuted || executed.ExecutionID != "execution-1" || !executed.ExecutedAt.Equal(executedAt) {
		t.Fatalf("executed = %+v, %v", executed, err)
	}
	late, err := store.MarkTellDelivered(ctx, "tell-0", "delivery-3", executedAt.Add(time.Minute))
	if err != nil || late.State != TellExecuted || late.DeliveryID != "delivery-1" {
		t.Fatalf("late delivery = %+v, %v", late, err)
	}
	afterAttempt, err := store.RecordTellAttempt(ctx, "tell-0", "late failure", time.Now())
	if err != nil || afterAttempt.Attempts != 1 || afterAttempt.LastFailure != "" {
		t.Fatalf("attempt after execution = %+v, %v", afterAttempt, err)
	}
	counts, err := store.TellCounts(ctx)
	if err != nil || counts.Received != 2 || counts.Delivered != 0 || counts.Executed != 1 {
		t.Fatalf("counts = %+v, %v", counts, err)
	}
}

func TestRecordStoreTrustedCallerBindingAndQuickReceipt(t *testing.T) {
	ctx := context.Background()
	store := newDevicesRecordStore(t)
	clock := &devicesRecordClock{now: time.Date(2026, 12, 23, 11, 0, 0, 0, time.UTC)}
	tells := NewHealthTell(store, nil, clock)
	tells.bind(HealthSpaceID, "install-a")
	callerA, err := BindCaller("install-a", HealthSpaceID, "", SourceWatch)
	if err != nil {
		t.Fatal(err)
	}
	callerB, err := BindCaller("install-b", HealthSpaceID, "", SourceWatch)
	if err != nil {
		t.Fatal(err)
	}
	otherSpace, err := BindCaller("install-a", "other-space", "", SourceWatch)
	if err != nil {
		t.Fatal(err)
	}
	req := TellRequest{ClientID: "client-bind-1", Text: "hello"}
	if _, err := tells.Receive(ctx, callerB, req); !errors.Is(err, ErrSpaceMismatch) {
		t.Fatalf("wrong installation = %v", err)
	}
	if _, err := tells.Receive(ctx, otherSpace, req); !errors.Is(err, ErrSpaceMismatch) {
		t.Fatalf("wrong space = %v", err)
	}
	receipt, err := tells.ReceiveQuick(ctx, callerA, "device-a", req)
	if err != nil || receipt.Duplicate {
		t.Fatalf("ReceiveQuick = %+v, %v", receipt, err)
	}
	stored := receipt.Tell
	if stored.InstallationID != "install-a" || stored.DeviceID != "device-a" || stored.ClientID != req.ClientID {
		t.Fatalf("binding not persisted: %+v", stored)
	}
	if _, err := tells.QuickReceipt(ctx, callerA, "device-b", req.ClientID); !errors.Is(err, ErrUnverifiedCaller) {
		t.Fatalf("wrong quick device = %v", err)
	}
	quick, err := tells.QuickReceipt(ctx, callerA, "device-a", req.ClientID)
	if err != nil || quick.ID != stored.ID {
		t.Fatalf("QuickReceipt = %+v, %v", quick, err)
	}
	if _, err := tells.MarkExecuted(ctx, callerB, stored.ID, "execution-x"); !errors.Is(err, ErrSpaceMismatch) {
		t.Fatalf("wrong caller execution = %v", err)
	}
	if _, err := store.MarkTellDelivered(ctx, stored.ID, "delivery-1", clock.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := tells.MarkExecuted(ctx, callerA, stored.ID, "execution-1"); err != nil {
		t.Fatalf("bound execution: %v", err)
	}
}

func TestRecordStoreWorkoutReceiptIdempotencyAndNewestFirstPage(t *testing.T) {
	ctx := context.Background()
	store := newDevicesRecordStore(t)
	if _, _, err := store.SaveWorkoutReceipt(ctx, WorkoutReceipt{}); !errors.Is(err, ErrInvalidQuery) {
		t.Fatalf("empty key = %v", err)
	}
	for i := 0; i < 3; i++ {
		receipt := WorkoutReceipt{
			Key: fmt.Sprintf("workout:%d", i), WorkoutID: fmt.Sprintf("workout-%d", i),
			TaskID: fmt.Sprintf("task-%d", i),
			TrainingDay: TrainingDay{
				Date: fmt.Sprintf("2026-12-2%d", i), Timezone: "Asia/Tokyo", OffsetSeconds: 32400, Basis: DayFromRecord,
			},
			AcceptedAt: time.Date(2026, 12, 23, 12, i, 0, 0, time.UTC),
		}
		stored, created, err := store.SaveWorkoutReceipt(ctx, receipt)
		if err != nil || !created || stored.TaskID != receipt.TaskID {
			t.Fatalf("save %d = %+v, %v, %v", i, stored, created, err)
		}
	}
	original := WorkoutReceipt{Key: "workout:1", WorkoutID: "workout-1", TaskID: "task-1"}
	replay, created, err := store.SaveWorkoutReceipt(ctx, original)
	if err != nil || created || replay.TaskID != "task-1" || replay.TrainingDay.Date != "2026-12-21" {
		t.Fatalf("replay = %+v, %v, %v", replay, created, err)
	}
	got, found, err := store.GetWorkoutReceipt(ctx, "workout:1")
	if err != nil || !found || got.TaskID != "task-1" || got.TrainingDay.OffsetSeconds != 32400 ||
		!got.AcceptedAt.Equal(time.Date(2026, 12, 23, 12, 1, 0, 0, time.UTC)) {
		t.Fatalf("Get = %+v, %v, %v", got, found, err)
	}
	page, err := store.ListWorkoutReceipts(ctx, WorkoutReceiptQuery{Limit: 2})
	if err != nil || page.Total != 3 || len(page.Items) != 2 || !page.HasMore {
		t.Fatalf("first page = %+v, %v", page, err)
	}
	if page.Items[0].Key != "workout:2" || page.Items[1].Key != "workout:1" {
		t.Fatalf("newest-first = %q, %q", page.Items[0].Key, page.Items[1].Key)
	}
	rest, err := store.ListWorkoutReceipts(ctx, WorkoutReceiptQuery{Limit: 2, Cursor: page.NextCursor})
	if err != nil || len(rest.Items) != 1 || rest.HasMore || rest.Items[0].Key != "workout:0" {
		t.Fatalf("second page = %+v, %v", rest, err)
	}
}

func TestNilRecordStoreFailsClosed(t *testing.T) {
	ctx := context.Background()
	var store *RecordStore
	if _, _, err := store.CreateTell(ctx, Tell{}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("CreateTell = %v", err)
	}
	if _, _, err := store.GetWorkoutReceipt(ctx, "key"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("GetWorkoutReceipt = %v", err)
	}
}
