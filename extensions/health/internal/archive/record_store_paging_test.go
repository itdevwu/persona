package archive

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

func storedObjectOfSize(size int, fill byte) []byte {
	prefix := `{"payload":"`
	suffix := `"}`
	if size < len(prefix)+len(suffix) {
		panic("requested object is too small")
	}
	return []byte(prefix + strings.Repeat(string(fill), size-len(prefix)-len(suffix)) + suffix)
}

func assertStoredRecordsBelowValueCap(t *testing.T, host *fakeArchiveHost) {
	t.Helper()
	host.mu.Lock()
	defer host.mu.Unlock()
	for collection, rows := range host.records {
		for key, record := range rows {
			raw, err := base64.StdEncoding.Strict().DecodeString(record.DataB64)
			if err != nil {
				t.Fatalf("%s/%s data: %v", collection, key, err)
			}
			if len(raw) >= ext.RecordValueBytes {
				t.Errorf("%s/%s payload = %d bytes, want strictly below %d", collection, key, len(raw), ext.RecordValueBytes)
			}
		}
	}
}

func TestRecordStoreOversizedAssociationsRoundTripBelowValueCap(t *testing.T) {
	ctx := context.Background()
	store, mem, host := newArchiveTestStore(t)
	enableArchive(t, ctx, mem, store)

	batch := archiveTestBatch("assoc-large", 1, []int{1})
	associations := make([]Association, 1000)
	for i := range associations {
		associations[i] = Association{UUID: archiveUUID(i), Of: SampleType(strings.Repeat("a", 128))}
	}
	batch.Samples[0].Associations = associations
	// Both fields sit at the inline threshold. '<' is valid JSON but expands to
	// a six-byte escape when the enclosing DTO is marshaled, so the final-size
	// guard must also move these fields out of line.
	batch.Samples[0].Metadata = Metadata(storedObjectOfSize(inlineFieldBytes, '<'))
	batch.Samples[0].Extra = Extra(storedObjectOfSize(inlineFieldBytes, '>'))
	if err := ValidateBatch(batch, testNow); err != nil {
		t.Fatalf("legal maximal batch rejected: %v", err)
	}
	if _, err := store.CommitBatch(ctx, batch, testNow); err != nil {
		t.Fatalf("commit: %v", err)
	}

	host.mu.Lock()
	record, ok := host.records[colSamples][string(batch.Samples[0].UUID)]
	var dto sampleDTO
	if ok {
		raw, err := base64.StdEncoding.Strict().DecodeString(record.DataB64)
		if err == nil {
			err = json.Unmarshal(raw, &dto)
		}
		if err != nil {
			host.mu.Unlock()
			t.Fatal(err)
		}
	}
	partCount := len(host.records[colParts])
	host.mu.Unlock()
	if !ok || dto.AssociationsPart == nil {
		t.Fatalf("large associations were not externalized: %+v", dto.AssociationsPart)
	}
	if partCount == 0 {
		t.Fatal("no content part records were written")
	}
	assertStoredRecordsBelowValueCap(t, host)

	page, err := store.Samples(ctx, SampleQuery{Of: batch.Of, Limit: 10, IncludeDeleted: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Samples) != 1 {
		t.Fatalf("samples = %d, want 1", len(page.Samples))
	}
	got := page.Samples[0]
	if !reflect.DeepEqual(got.Associations, associations) {
		t.Fatalf("associations changed: got %d entries, want %d", len(got.Associations), len(associations))
	}
	if string(got.Metadata) != string(batch.Samples[0].Metadata) {
		t.Fatal("metadata did not round-trip byte for byte")
	}
	if string(got.Extra) != string(batch.Samples[0].Extra) {
		t.Fatal("extra did not round-trip byte for byte")
	}

	changes, err := store.Changes(ctx, 0, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes.Changes) != 1 || !reflect.DeepEqual(changes.Changes[0].Associations, associations) {
		t.Fatalf("changes hydration = %+v, want all associations", changes.Changes)
	}
}

func TestRecordStoreQuoteHeavyAnchorRoundTripsBelowValueCap(t *testing.T) {
	ctx := context.Background()
	store, mem, host := newArchiveTestStore(t)
	enableArchive(t, ctx, mem, store)

	batch := archiveTestBatch("anchor-quotes", 1, []int{1})
	batch.Anchor = Anchor(strings.Repeat(`"`, 60<<10))
	if err := ValidateBatch(batch, testNow); err != nil {
		t.Fatalf("legal 60 KiB anchor rejected: %v", err)
	}
	if _, err := store.CommitBatch(ctx, batch, testNow); err != nil {
		t.Fatalf("commit: %v", err)
	}

	progressKey := progressRecordKey(batch.Stream.Install, batch.Of)
	host.mu.Lock()
	record, ok := host.records[colProgress][progressKey]
	var dto progressDTO
	if ok {
		raw, err := base64.StdEncoding.Strict().DecodeString(record.DataB64)
		if err == nil {
			err = json.Unmarshal(raw, &dto)
		}
		if err != nil {
			host.mu.Unlock()
			t.Fatal(err)
		}
	}
	host.mu.Unlock()
	if !ok || dto.AnchorPart == nil || dto.Progress.Anchor != "" {
		t.Fatalf("large anchor was not externalized: %+v", dto.AnchorPart)
	}
	assertStoredRecordsBelowValueCap(t, host)

	assertAnchor := func(want Anchor) {
		t.Helper()
		status, err := store.ArchiveStatus(ctx)
		if err != nil {
			t.Fatal(err)
		}
		stream := streamByID(t, status, batch.Stream.Install)
		for _, progress := range stream.Types {
			if progress.Of == batch.Of {
				if progress.Anchor != want {
					t.Fatalf("anchor length = %d, want %d identical bytes", len(progress.Anchor), len(want))
				}
				return
			}
		}
		t.Fatalf("progress for %s not found", batch.Of)
	}
	assertAnchor(batch.Anchor)

	// A later batch without a new anchor preserves the existing external value
	// instead of re-embedding it or dropping it.
	next := archiveTestBatch("anchor-preserve", 1, []int{1})
	if _, err := store.CommitBatch(ctx, next, testNow); err != nil {
		t.Fatal(err)
	}
	assertAnchor(batch.Anchor)
}

func TestRecordStoreChangesAndSamplesStopAfterLimitPlusOneMatch(t *testing.T) {
	ctx := context.Background()
	store, mem, host := newArchiveTestStore(t)
	enableArchive(t, ctx, mem, store)

	ids := make([]int, 120)
	for i := range ids {
		ids[i] = i
	}
	if _, err := store.CommitBatch(ctx, archiveTestBatch("many-samples", 1, ids), testNow); err != nil {
		t.Fatal(err)
	}
	host.mu.Lock()
	host.scanPageLimit = 7
	host.scanCalls = 0
	host.mu.Unlock()

	const limit = 10
	scanCount := func() int {
		host.mu.Lock()
		defer host.mu.Unlock()
		return host.scanCalls
	}

	after := Seq(0)
	seen := make(map[SampleUUID]bool)
	lastSeq := Seq(0)
	for pages := 0; ; pages++ {
		if pages > 30 {
			t.Fatal("Changes pagination did not terminate")
		}
		before := scanCount()
		page, err := store.Changes(ctx, after, limit, nil)
		if err != nil {
			t.Fatal(err)
		}
		if calls := scanCount() - before; calls > 2 {
			t.Fatalf("Changes requested %d host pages for %d matches, want at most 2", calls, limit+1)
		}
		if len(page.Changes) > limit || page.HasMore && len(page.Changes) != limit {
			t.Fatalf("Changes page size=%d hasMore=%v", len(page.Changes), page.HasMore)
		}
		for _, sample := range page.Changes {
			if seen[sample.UUID] {
				t.Fatalf("duplicate change %s", sample.UUID)
			}
			seen[sample.UUID] = true
			if sample.Seq <= lastSeq {
				t.Fatalf("change seq %d after %d is not increasing", sample.Seq, lastSeq)
			}
			lastSeq = sample.Seq
		}
		if !page.HasMore {
			break
		}
		next, err := strconv.ParseInt(page.Next, 10, 64)
		if err != nil || next <= int64(after) {
			t.Fatalf("invalid next change cursor %q: %v", page.Next, err)
		}
		after = Seq(next)
	}
	if len(seen) != len(ids) {
		t.Fatalf("Changes traversed %d rows, want %d", len(seen), len(ids))
	}

	cursor := ""
	seen = make(map[SampleUUID]bool)
	var lastStart time.Time
	lastID := SampleUUID("")
	for pages := 0; ; pages++ {
		if pages > 30 {
			t.Fatal("Samples pagination did not terminate")
		}
		before := scanCount()
		page, err := store.Samples(ctx, SampleQuery{
			Of: "HKQuantityTypeStepCount", Limit: limit, Cursor: cursor, IncludeDeleted: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if calls := scanCount() - before; calls > 2 {
			t.Fatalf("Samples requested %d host pages for %d matches, want at most 2", calls, limit+1)
		}
		if len(page.Samples) > limit || page.HasMore && len(page.Samples) != limit {
			t.Fatalf("Samples page size=%d hasMore=%v", len(page.Samples), page.HasMore)
		}
		for _, sample := range page.Samples {
			if seen[sample.UUID] {
				t.Fatalf("duplicate sample %s", sample.UUID)
			}
			seen[sample.UUID] = true
			start := sample.Start.Time()
			if lastID != "" && (start.Before(lastStart) || start.Equal(lastStart) && sample.UUID <= lastID) {
				t.Fatalf("sample order did not advance: %s/%s after %s/%s", start, sample.UUID, lastStart, lastID)
			}
			lastStart = start
			lastID = sample.UUID
		}
		if !page.HasMore {
			if page.NextCursor != "" {
				t.Fatalf("final Samples page returned cursor %q", page.NextCursor)
			}
			break
		}
		if page.NextCursor == "" {
			t.Fatal("Samples hasMore without a next cursor")
		}
		cursor = page.NextCursor
	}
	if len(seen) != len(ids) {
		t.Fatalf("Samples traversed %d rows, want %d", len(seen), len(ids))
	}
}
