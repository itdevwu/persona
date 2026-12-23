package archive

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

type fakeArchiveHost struct {
	mu      sync.Mutex
	seq     map[string]int64
	records map[string]map[string]wire.StorageRecord
	staged  map[string][]wire.RecordOperation
	done    map[string]wire.RecordsCommitResult

	failNextSweepCommit error
	commitHook          func(ops []wire.RecordOperation)
	scanCalls           int
	scanPageLimit       int
}

func newArchiveTestStore(t *testing.T) (*RecordStore, *MemoryStore, *fakeArchiveHost) {
	t.Helper()
	host := &fakeArchiveHost{
		seq: map[string]int64{}, records: map[string]map[string]wire.StorageRecord{},
		staged: map[string][]wire.RecordOperation{}, done: map[string]wire.RecordsCommitResult{},
	}
	var sdkHub *ext.Hub
	program := ext.Program{
		ID: "archive-record-test", Version: "1.0.0",
		Init: func(_ context.Context, _ *ext.Init, h *ext.Hub) (map[string]any, error) {
			sdkHub = h
			return nil, nil
		},
	}
	manifest := []byte(`{"manifest_version":1,"id":"archive-record-test","name":"Archive record test","version":"1.0.0","engines":{"extension_protocol":1},"permissions":{"storage":{"records":["archive_samples","archive_observations","archive_progress","archive_batches","archive_settings","archive_refs","archive_parts","archive_sweeps"]}}}`)
	rpc := exttest.Start(t, manifest, exttest.Serve(t, program))
	rpc.Answer("storage.request", func(json.RawMessage) (any, error) {
		return wire.StorageRequestResult{RequestID: fmt.Sprintf("%d:abcdefghijklmnopqrst", time.Now().UnixNano())}, nil
	})
	rpc.Answer("storage.records.get", host.get)
	rpc.Answer("storage.records.scan", host.scan)
	rpc.Answer("storage.records.commit", host.commit)
	if sdkHub == nil {
		t.Fatal("initialize did not capture Hub")
	}
	return NewRecordStore(sdkHub), NewMemoryStore(), host
}

func (h *fakeArchiveHost) get(raw json.RawMessage) (any, error) {
	var p wire.RecordsGetParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	collection := h.records[p.Collection]
	result := wire.RecordsGetResult{HighSeq: ext.RecordSequence(h.seq[p.Collection])}
	for _, key := range p.Keys {
		lookup := wire.RecordLookup{Key: key}
		if record, ok := collection[key]; ok {
			lookup.Found = true
			copy := record
			lookup.Record = &copy
		}
		result.Results = append(result.Results, lookup)
	}
	result.Consumed = min(len(p.Keys), 16)
	return result, nil
}

func (h *fakeArchiveHost) scan(raw json.RawMessage) (any, error) {
	var p wire.RecordsScanParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.scanCalls++
	type item struct {
		key    string
		sort   string
		seq    int64
		record wire.StorageRecord
	}
	items := make([]item, 0)
	lower, _ := base64.StdEncoding.DecodeString(p.LowerB64)
	upper, _ := base64.StdEncoding.DecodeString(p.UpperB64)
	after, _ := strconv.ParseInt(p.AfterSeq, 10, 64)
	for key, record := range h.records[p.Collection] {
		seq, _ := strconv.ParseInt(record.Seq, 10, 64)
		sortKey, _ := base64.StdEncoding.DecodeString(record.SortKeyB64)
		switch p.Order {
		case "seq_asc":
			if seq <= after {
				continue
			}
		case "sort_asc":
			if len(lower) > 0 && string(sortKey) < string(lower) || len(upper) > 0 && string(sortKey) >= string(upper) {
				continue
			}
		}
		items = append(items, item{key: key, sort: string(sortKey) + "\x00" + key, seq: seq, record: record})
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
	if h.scanPageLimit > 0 {
		limit = min(limit, h.scanPageLimit)
	}
	end := min(start+limit, len(items))
	result := wire.RecordsScanResult{HighSeq: ext.RecordSequence(h.seq[p.Collection]), HasMore: end < len(items)}
	for _, item := range items[start:end] {
		result.Records = append(result.Records, item.record)
	}
	if result.HasMore {
		result.NextCursor = strconv.Itoa(end)
	}
	return result, nil
}

func (h *fakeArchiveHost) commit(raw json.RawMessage) (any, error) {
	var p wire.RecordsCommitParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if result, ok := h.done[p.RequestID]; ok {
		return result, nil
	}
	if p.PartIndex == 0 {
		h.staged[p.RequestID] = nil
	}
	h.staged[p.RequestID] = append(h.staged[p.RequestID], p.Ops...)
	if p.PartIndex+1 < p.PartCount {
		return wire.RecordsCommitResult{RequestID: p.RequestID, State: "staging", NextPart: p.PartIndex + 1}, nil
	}
	ops := h.staged[p.RequestID]
	for _, guard := range p.Guards {
		expected, _ := strconv.ParseInt(guard.ExpectedHighSeq, 10, 64)
		if h.seq[guard.Collection] != expected {
			return nil, &ext.Error{Code: "storage_conflict", Message: "high water mismatch"}
		}
	}
	for _, op := range ops {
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
	if h.commitHook != nil {
		h.commitHook(ops)
	}
	touched := map[string]bool{}
	for _, op := range ops {
		if op.Op == "check" {
			touched[op.Collection] = true
			continue
		}
		if h.records[op.Collection] == nil {
			h.records[op.Collection] = map[string]wire.StorageRecord{}
		}
		h.seq[op.Collection]++
		seq := h.seq[op.Collection]
		touched[op.Collection] = true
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
	result := wire.RecordsCommitResult{RequestID: p.RequestID, State: "committed", NextPart: p.PartCount}
	for collection := range touched {
		result.Heads = append(result.Heads, wire.RecordCommitHead{Collection: collection, HighSeq: ext.RecordSequence(h.seq[collection]), Changed: 1})
	}
	sort.Slice(result.Heads, func(i, j int) bool { return result.Heads[i].Collection < result.Heads[j].Collection })
	h.done[p.RequestID] = result
	delete(h.staged, p.RequestID)
	if h.failNextSweepCommit != nil {
		failure := h.failNextSweepCommit
		h.failNextSweepCommit = nil
		for _, op := range ops {
			if op.Collection == colSweeps {
				return result, failure
			}
		}
	}
	return result, nil
}

func archiveUUID(i int) SampleUUID {
	return SampleUUID(fmt.Sprintf("00000000-0000-4000-8000-%012x", i))
}

func archiveTestBatch(id string, generation int, ids []int) Batch {
	stream := Stream{Install: "phone-a", TimeZone: "Asia/Tokyo", DeviceModel: "Phone", OSVersion: "26", AppVersion: "1"}
	batch := Batch{
		V: BatchVersion, Batch: BatchID(id), Stream: stream, Trigger: TriggerAppRefresh,
		Of: "HKQuantityTypeStepCount", Class: "step", Generation: generation,
		Phase: PhaseIncremental, Sources: []Source{{BundleID: "com.example.health", Name: "Health", Version: "1"}},
		Devices: []Device{{Name: "Watch", Model: "Watch", Hardware: "hw", ProductType: "product"}},
	}
	for _, i := range ids {
		start := At(time.Date(2026, 12, 20, 0, i, 0, 0, time.UTC))
		value := float64(i + 1)
		batch.Samples = append(batch.Samples, UploadSample{
			UUID: archiveUUID(i), Start: start, End: At(start.Time().Add(time.Minute)),
			Value: &value, Unit: "count", Source: intPtr(0), Device: intPtr(0),
			Metadata: Metadata(fmt.Sprintf(`{"i":%d}`, i)),
		})
	}
	return batch
}

func intPtr(v int) *int { return &v }

func enableArchive(t *testing.T, ctx context.Context, mem *MemoryStore, store *RecordStore) {
	t.Helper()
	if _, err := mem.CompareAndSetArchiveSettings(ctx, 0, true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompareAndSetArchiveSettings(ctx, 0, true); err != nil {
		t.Fatal(err)
	}
}

func assertSameArchiveState(t *testing.T, ctx context.Context, mem *MemoryStore, store *RecordStore, after Seq) {
	t.Helper()
	memStatus, err := mem.ArchiveStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	recStatus, err := store.ArchiveStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(memStatus, recStatus) {
		t.Fatalf("status mismatch\nmem=%#v\nrec=%#v", memStatus, recStatus)
	}
	memChanges, err := mem.Changes(ctx, after, 2000, nil)
	if err != nil {
		t.Fatal(err)
	}
	recChanges, err := store.Changes(ctx, after, 2000, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(memChanges, recChanges) {
		t.Fatalf("changes mismatch\nafter=%d\nmem=%#v\nrec=%#v", after, memChanges, recChanges)
	}
	query := SampleQuery{Of: "HKQuantityTypeStepCount", Limit: 2000, IncludeDeleted: true}
	memSamples, err := mem.Samples(ctx, query)
	if err != nil {
		t.Fatal(err)
	}
	recSamples, err := store.Samples(ctx, query)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(memSamples, recSamples) {
		t.Fatalf("samples mismatch\nmem=%#v\nrec=%#v", memSamples, recSamples)
	}
}

func TestRecordStoreDifferentialWithMemory(t *testing.T) {
	ctx := context.Background()
	store, mem, _ := newArchiveTestStore(t)
	enableArchive(t, ctx, mem, store)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	steps := []struct {
		batch Batch
	}{
		{archiveTestBatch("b1", 1, []int{1, 2, 3})},
		{archiveTestBatch("b2", 1, []int{1, 2, 3})}, // unchanged observations only
	}
	revised := archiveTestBatch("b3", 1, []int{1, 4})
	revised.Samples[0].ValueLabel = "revised"
	revised.Deleted = []SampleUUID{archiveUUID(2)}
	steps = append(steps, struct{ batch Batch }{revised})

	permanentDelete := archiveTestBatch("b4", 1, []int{2})
	permanentDelete.Deleted = []SampleUUID{archiveUUID(2)}
	steps = append(steps, struct{ batch Batch }{permanentDelete})

	for i, step := range steps {
		want, err := mem.CommitBatch(ctx, step.batch, now)
		if err != nil {
			t.Fatalf("memory step %d: %v", i, err)
		}
		got, err := store.CommitBatch(ctx, step.batch, now)
		if err != nil {
			t.Fatalf("record step %d: %v", i, err)
		}
		if !reflect.DeepEqual(want, got) {
			t.Fatalf("result step %d mismatch\nwant=%#v\ngot=%#v", i, want, got)
		}
		assertSameArchiveState(t, ctx, mem, store, 0)
	}

	// A HealthKit tombstone can never be revived by a later upload.
	revive := archiveTestBatch("b5", 1, []int{2})
	want, err := mem.CommitBatch(ctx, revive, now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.CommitBatch(ctx, revive, now)
	if err != nil || !reflect.DeepEqual(want, got) {
		t.Fatalf("permanent tombstone mismatch want=%#v got=%#v err=%v", want, got, err)
	}
	assertSameArchiveState(t, ctx, mem, store, 0)

	// Complete a generation with enough observations: unseen live rows sweep.
	complete := archiveTestBatch("b6", 2, []int{1, 3, 4})
	complete.Complete = true
	complete.Phase = PhaseBackfill
	complete.Anchor = "anchor-6"
	want, err = mem.CommitBatch(ctx, complete, now)
	if err != nil {
		t.Fatal(err)
	}
	got, err = store.CommitBatch(ctx, complete, now)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("sweep result mismatch\nwant=%#v\ngot=%#v", want, got)
	}
	assertSameArchiveState(t, ctx, mem, store, 0)

	// Reconcile tombstones are revivable.
	reviveReconcile := archiveTestBatch("b7", 2, []int{2})
	want, err = mem.CommitBatch(ctx, reviveReconcile, now)
	if err != nil {
		t.Fatal(err)
	}
	got, err = store.CommitBatch(ctx, reviveReconcile, now)
	if err != nil || !reflect.DeepEqual(want, got) {
		t.Fatalf("reconcile revive mismatch want=%#v got=%#v err=%v", want, got, err)
	}
	assertSameArchiveState(t, ctx, mem, store, 0)

	// Replay returns the original SeqMax even after later writes advance it.
	beforeReplay := got.SeqMax
	later := archiveTestBatch("b8", 2, []int{5, 6})
	if _, err := mem.CommitBatch(ctx, later, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CommitBatch(ctx, later, now); err != nil {
		t.Fatal(err)
	}
	replay := archiveTestBatch("b7", 2, []int{2})
	memReplay, err := mem.CommitBatch(ctx, replay, now)
	if err != nil {
		t.Fatal(err)
	}
	recReplay, err := store.CommitBatch(ctx, replay, now)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(memReplay, recReplay) {
		t.Fatalf("replay mismatch mem=%#v rec=%#v", memReplay, recReplay)
	}
	if recReplay.SeqMax != beforeReplay || !recReplay.Duplicate {
		t.Fatalf("replay changed high water: %#v", recReplay)
	}

	// Disabling is a revision-checked owner action and blocks final commit.
	if _, err := store.CompareAndSetArchiveSettings(ctx, 1, false); err != nil {
		t.Fatal(err)
	}
	disabled := archiveTestBatch("b9", 2, []int{7})
	if _, err := store.CommitBatch(ctx, disabled, now); !errors.Is(err, ErrDisabled) {
		t.Fatalf("expected disabled, got %v", err)
	}
}

func TestRecordStoreLargeMetadataChunksRoundTrip(t *testing.T) {
	ctx := context.Background()
	store, _, host := newArchiveTestStore(t)
	enableArchive(t, ctx, NewMemoryStore(), store)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	batch := archiveTestBatch("large", 1, []int{1})
	largeMetadata := `{"blob":"` + strings.Repeat("m", 200<<10) + `"}`
	largeExtra := `{"extra":"` + strings.Repeat("e", 180<<10) + `"}`
	batch.Samples[0].Metadata = Metadata(largeMetadata)
	batch.Samples[0].Extra = Extra(largeExtra)
	if _, err := store.CommitBatch(ctx, batch, now); err != nil {
		t.Fatal(err)
	}
	host.mu.Lock()
	partCount := len(host.records[colParts])
	for _, record := range host.records[colSamples] {
		data, _ := base64.StdEncoding.DecodeString(record.DataB64)
		if len(data) > ext.RecordValueBytes {
			t.Fatalf("main sample record too large: %d", len(data))
		}
	}
	host.mu.Unlock()
	if partCount < 8 {
		t.Fatalf("expected multiple content chunks, got %d", partCount)
	}
	page, err := store.Samples(ctx, SampleQuery{Of: batch.Of, IncludeDeleted: true, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Samples) != 1 || string(page.Samples[0].Metadata) != largeMetadata || string(page.Samples[0].Extra) != largeExtra {
		t.Fatalf("large fields did not round trip")
	}
}

func TestRecordStore5000Samples24MiBCommit(t *testing.T) {
	if testing.Short() {
		t.Skip("large archive commit")
	}
	ctx := context.Background()
	store, _, host := newArchiveTestStore(t)
	enableArchive(t, ctx, NewMemoryStore(), store)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	batch := archiveTestBatch("huge", 1, nil)
	batch.Samples = make([]UploadSample, 0, MaxItems)
	padding := strings.Repeat("x", 4600)
	for i := 1; i <= MaxItems; i++ {
		start := At(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Second))
		value := float64(i)
		batch.Samples = append(batch.Samples, UploadSample{
			UUID: archiveUUID(i), Start: start, End: At(start.Time().Add(time.Second)),
			Value: &value, Unit: "count", Source: intPtr(0), Device: intPtr(0),
			Metadata: Metadata(fmt.Sprintf(`{"i":%d,"pad":"%s"}`, i, padding)),
		})
	}
	result, err := store.CommitBatch(ctx, batch, now)
	if err != nil {
		t.Fatal(err)
	}
	if result.Inserted != MaxItems || result.SeqMax != MaxItems {
		t.Fatalf("unexpected result: %#v", result)
	}
	host.mu.Lock()
	refCount := len(host.records[colRefs])
	host.mu.Unlock()
	if refCount != 2 {
		t.Fatalf("shared source/device references were copied per sample: %d refs", refCount)
	}
	last, err := store.Changes(ctx, Seq(MaxItems-1), 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(last.Changes) != 1 || last.Changes[0].UUID != archiveUUID(MaxItems) {
		t.Fatalf("last change mismatch: %#v", last)
	}
}

func TestRecordStoreOversizedSweepPreparesThenAtomicallyFinishes(t *testing.T) {
	ctx := context.Background()
	store, mem, host := newArchiveTestStore(t)
	enableArchive(t, ctx, mem, store)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	initial := archiveTestBatch("seed", 1, []int{1, 2, 3, 4, 5, 6})
	if _, err := store.CommitBatch(ctx, initial, now); err != nil {
		t.Fatal(err)
	}
	oldProgress, err := store.ArchiveStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}

	oldOps, oldBytes := archiveMaxBatchOps, archiveMaxBatchBytes
	oldChunk := sweepChunkOps
	archiveMaxBatchOps = 10
	sweepChunkOps = 2
	defer func() {
		archiveMaxBatchOps, archiveMaxBatchBytes = oldOps, oldBytes
		sweepChunkOps = oldChunk
	}()

	complete := archiveTestBatch("complete", 2, []int{1, 2, 3})
	complete.Complete = true
	complete.Phase = PhaseBackfill
	complete.Anchor = "final-anchor"

	// Simulate a lost response after the first private chunk committed. The
	// retry must resume the same preparation and count each deletion once.
	host.failNextSweepCommit = errors.New("lost commit response")
	if _, err := store.CommitBatch(ctx, complete, now); err == nil {
		t.Fatal("expected injected unknown commit error")
	}
	host.mu.Lock()
	prepRecords := len(host.records[colSweeps])
	host.mu.Unlock()
	if prepRecords != 1 {
		t.Fatalf("expected one private preparation record, got %d", prepRecords)
	}
	midStatus, err := store.ArchiveStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(oldProgress.Streams, midStatus.Streams) {
		t.Fatalf("progress/anchor advanced during preparation\nold=%#v\nmid=%#v", oldProgress.Streams, midStatus.Streams)
	}

	result, err := store.CommitBatch(ctx, complete, now)
	if err != nil {
		t.Fatal(err)
	}
	if result.Reconcile != ReconcileSwept || result.Swept != 3 {
		t.Fatalf("unexpected sweep result: %#v", result)
	}
	if result.SeqMax != 9 { // six seeds + three reconcile tombstones
		t.Fatalf("unexpected final high water: %d", result.SeqMax)
	}
	finalStatus, err := store.ArchiveStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(finalStatus.Streams) != 1 || len(finalStatus.Streams[0].Types) != 1 {
		t.Fatalf("missing final progress: %#v", finalStatus.Streams)
	}
	progress := finalStatus.Streams[0].Types[0]
	if progress.Phase != PhaseIncremental || progress.Anchor != "final-anchor" || progress.Reconcile != ReconcileSwept {
		t.Fatalf("final progress not switched: %#v", progress)
	}
	host.mu.Lock()
	remainingPrep := len(host.records[colSweeps])
	host.mu.Unlock()
	if remainingPrep != 0 {
		t.Fatalf("preparation record was not removed: %d", remainingPrep)
	}
}

func TestRecordStoreReconcileHeldAndRejectedUploadKeepsProgress(t *testing.T) {
	ctx := context.Background()
	store, mem, _ := newArchiveTestStore(t)
	enableArchive(t, ctx, mem, store)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	seed := archiveTestBatch("seed-held", 1, []int{1, 2, 3, 4})
	if _, err := mem.CommitBatch(ctx, seed, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CommitBatch(ctx, seed, now); err != nil {
		t.Fatal(err)
	}
	complete := archiveTestBatch("complete-held", 2, []int{1})
	complete.Complete = true
	complete.Phase = PhaseBackfill
	complete.Anchor = "held-anchor"
	want, err := mem.CommitBatch(ctx, complete, now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.CommitBatch(ctx, complete, now)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(want, got) || got.Reconcile != ReconcileHeld || got.Swept != 0 {
		t.Fatalf("half-set guard mismatch want=%#v got=%#v", want, got)
	}
	assertSameArchiveState(t, ctx, mem, store, 0)

	before, err := store.ArchiveStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	oldBytes := archiveMaxBatchBytes
	archiveMaxBatchBytes = 1024
	defer func() { archiveMaxBatchBytes = oldBytes }()
	tooLarge := archiveTestBatch("too-large", 2, []int{10})
	tooLarge.Samples[0].Metadata = Metadata(`{"blob":"` + strings.Repeat("z", 4096) + `"}`)
	if _, err := store.CommitBatch(ctx, tooLarge, now); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("expected budget rejection, got %v", err)
	}
	after, err := store.ArchiveStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.HighWater != before.HighWater || !reflect.DeepEqual(after.Streams, before.Streams) {
		t.Fatalf("rejected batch moved high water or progress\nbefore=%#v\nafter=%#v", before, after)
	}
}
