package archive

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

// TestRecordStoreRevisionCarryFitsNearLimitSample is the #39428 regression:
// fitting at revision 0 and then assigning prior.Revision+1 can cross the
// 96 KiB value cap when the revision gains a digit (9→10). Fitting must use
// the final revision.
func TestRecordStoreRevisionCarryFitsNearLimitSample(t *testing.T) {
	ctx := t.Context()
	store, _, host := newArchiveTestStore(t)
	enableArchive(t, ctx, NewMemoryStore(), store)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	batch := archiveTestBatch("rev-carry-1", 1, []int{1})
	if _, err := store.CommitBatch(ctx, batch, now); err != nil {
		t.Fatalf("initial commit: %v", err)
	}

	id := string(batch.Samples[0].UUID)
	host.mu.Lock()
	rec := host.records[colSamples][id]
	raw, err := base64.StdEncoding.Strict().DecodeString(rec.DataB64)
	if err != nil {
		host.mu.Unlock()
		t.Fatal(err)
	}
	var prior sampleDTO
	if err := json.Unmarshal(raw, &prior); err != nil {
		host.mu.Unlock()
		t.Fatal(err)
	}

	// Two independently inline fields plus many associations bring the DTO
	// close to the cap without triggering the unconditional >32 KiB field
	// chunking. Metadata size is the one-byte-at-a-time tunable.
	prior.Extra = json.RawMessage(storedObjectOfSize(inlineFieldBytes-8, 'e'))
	// Fill the association field close to its inline limit so the metadata
	// tunable can cross the record cap.
	associations := make([]Association, 0, 256)
	for i := 0; i < 256; i++ {
		candidate := append(associations, Association{
			UUID: SampleUUID("aaaaaaaa-aaaa-5aaa-8aaa-aaaaaaaaaaaa"),
			Of:   SampleType(strings.Repeat("t", 110)),
		})
		if len(mustJSON(candidate)) > inlineFieldBytes-64 {
			break
		}
		associations = candidate
	}
	if len(associations) == 0 {
		host.mu.Unlock()
		t.Fatal("no associations built")
	}
	assocRaw := mustJSON(associations)
	if len(assocRaw) > inlineFieldBytes {
		host.mu.Unlock()
		t.Fatalf("associations too large for inline setup: %d", len(assocRaw))
	}
	prior.Associations = associations
	prior.AssociationsPart = nil
	prior.ExtraPart = nil
	prior.MetadataPart = nil

	// Find metadata size S such that the ordinary upload DTO at revision 0
	// (what uploadDTO measures) is just below the cap, while the same DTO at
	// revision 9+1 crosses it. The regression only exists in that window.
	low, high := 0, inlineFieldBytes
	found := -1
	for low <= high {
		mid := (low + high) / 2
		prior.Metadata = json.RawMessage(storedObjectOfSize(mid, 'm'))
		prior.Revision = 0
		size := len(mustJSON(prior))
		if size < ext.RecordValueBytes {
			found = mid
			low = mid + 1
		} else {
			high = mid - 1
		}
	}
	if found < 0 {
		host.mu.Unlock()
		t.Fatal("could not size a near-limit revision-0 record")
	}
	prior.Metadata = json.RawMessage(storedObjectOfSize(found, 'm'))
	prior.Revision = 0
	atZero := len(mustJSON(prior))
	prior.Revision = 9
	seed := mustJSON(prior)
	if len(seed) >= ext.RecordValueBytes {
		host.mu.Unlock()
		t.Fatalf("revision-9 seed itself exceeds cap: %d", len(seed))
	}
	atTen := prior
	atTen.Revision = 10
	if len(mustJSON(atTen)) < ext.RecordValueBytes {
		host.mu.Unlock()
		t.Fatalf("test did not cross the cap on revision 9→10 (zero=%d nine=%d ten=%d)",
			atZero, len(seed), len(mustJSON(atTen)))
	}
	t.Logf("boundary sizes: revision0=%d revision9=%d revision10=%d", atZero, len(seed), len(mustJSON(atTen)))
	rec.DataB64 = encodeB64(seed)
	host.records[colSamples][id] = rec
	host.mu.Unlock()

	changed := archiveTestBatch("rev-carry-2", 1, []int{1})
	changed.Samples[0].Metadata = Metadata(prior.Metadata)
	changed.Samples[0].Extra = Extra(prior.Extra)
	changed.Samples[0].Associations = associations
	value := 73.0
	if prior.Value != nil {
		value = *prior.Value + 1 // same JSON digit count, different content digest
	}
	changed.Samples[0].Value = &value
	if _, err := store.CommitBatch(ctx, changed, now.Add(time.Minute)); err != nil {
		t.Fatalf("revision 9→10 near-limit commit: %v", err)
	}
	assertStoredRecordsBelowValueCap(t, host)

	host.mu.Lock()
	defer host.mu.Unlock()
	finalRaw, err := base64.StdEncoding.Strict().DecodeString(host.records[colSamples][id].DataB64)
	if err != nil {
		t.Fatal(err)
	}
	var stored sampleDTO
	if err := json.Unmarshal(finalRaw, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Revision != 10 {
		t.Fatalf("revision = %d, want 10", stored.Revision)
	}
	if stored.AssociationsPart == nil && stored.ExtraPart == nil && stored.MetadataPart == nil {
		t.Fatal("near-limit record was not externalized after the revision carry")
	}
}
