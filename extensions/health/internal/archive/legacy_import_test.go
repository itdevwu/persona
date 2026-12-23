package archive

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/health/internal/legacyio"
)

func TestLegacyConvertGoldenPreservesDeleteReasonAndSeq(t *testing.T) {
	received := time.Date(2026, 12, 20, 4, 0, 0, 0, time.UTC)
	deleted := time.Date(2026, 12, 21, 4, 0, 0, 0, time.UTC)
	start := time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)
	sourceID, deviceID := int64(7), int64(9)
	input := LegacyInput{
		Streams: []LegacyStreamRow{{
			ID: "phone-1", DeviceModel: "iPhone", OSVersion: "26.2", AppVersion: "2.0",
			TimeZone: "Asia/Shanghai", CreatedAt: received, LastBatchAt: &received,
		}},
		Sources: []LegacySourceRow{{ID: sourceID, BundleID: "com.example.health", Name: "Watch", Version: "11"}},
		Devices: []LegacyDeviceRow{{ID: deviceID, Name: "Watch", Model: "Watch7,1", Hardware: "h", ProductType: "Watch"}},
		Samples: []LegacySampleRow{
			{
				UUID: "aaaaaaaa-aaaa-5aaa-8aaa-aaaaaaaaaaaa", Seq: 101, Revision: 9,
				Type: "HKQuantityTypeIdentifierHeartRate", Kind: "quantity",
				StartAt: &start, EndAt: &start, TZ: "Asia/Shanghai", TZSource: TZFromSample,
				Value: floatPointer(72), Unit: "count/min", SourceID: &sourceID, DeviceID: &deviceID,
				Metadata:     json.RawMessage(`{"HKDeviceManufacturer":"Apple"}`),
				Extra:        json.RawMessage(`{"note":"preserved"}`),
				Associations: json.RawMessage(`[{"uuid":"bbbbbbbb-bbbb-5bbb-8bbb-bbbbbbbbbbbb","type":"HKQuantityTypeIdentifierHeartRateVariability"}]`),
				StreamID:     "phone-1", Generation: 3, ReceivedAt: received,
			},
			{
				UUID: "bbbbbbbb-bbbb-5bbb-8bbb-bbbbbbbbbbbb", Seq: 102, Revision: 2,
				Type: "HKQuantityTypeIdentifierHeartRateVariability", Kind: "quantity",
				StreamID: "phone-1", Generation: 3, ReceivedAt: received,
				DeletedAt: &deleted, DeleteReason: DeletedByHealthKit,
			},
			{
				UUID: "cccccccc-cccc-5ccc-8ccc-cccccccccccc", Seq: 103, Revision: 1,
				Type: "HKQuantityTypeIdentifierRestingHeartRate", Kind: "quantity",
				StreamID: "phone-1", Generation: 3, ReceivedAt: received,
				DeletedAt: &deleted, DeleteReason: DeletedByReconcile,
			},
		},
		Batches: []LegacyBatchRow{{
			BatchID: "batch-1", StreamID: "phone-1", Type: "HKQuantityTypeIdentifierHeartRate",
			Trigger:    "background_delivery",
			Result:     json.RawMessage(`{"batch":"batch-1","inserted":1,"seq_max":101,"reconcile":"none"}`),
			ReceivedAt: received,
		}},
		Progress: []LegacyProgressRow{{
			StreamID: "phone-1", Type: "HKQuantityTypeIdentifierHeartRate", Kind: "quantity",
			Phase: PhaseIncremental, Generation: 3, Anchor: "anchor-token", Samples: 44,
			Reconcile: ReconcileHeld, LastBatchAt: &received,
		}},
	}
	raw, _ := json.Marshal(input)
	result, err := ConvertLegacy(raw)
	if err != nil {
		t.Fatal(err)
	}
	if result.MaxSeq != 103 {
		t.Fatalf("max seq = %d", result.MaxSeq)
	}
	byKey := opsByKey(result.Ops)
	live := decodeRecord[sampleDTO](t, byKey["aaaaaaaa-aaaa-5aaa-8aaa-aaaaaaaaaaaa"])
	if live.Revision != 9 || live.Digest == "" || live.SourceRef == "" || live.DeviceRef == "" ||
		live.Metadata == nil || live.Extra == nil || len(live.Associations) != 1 {
		t.Fatalf("live sample = %+v", live)
	}
	healthkit := decodeRecord[sampleDTO](t, byKey["bbbbbbbb-bbbb-5bbb-8bbb-bbbbbbbbbbbb"])
	reconcile := decodeRecord[sampleDTO](t, byKey["cccccccc-cccc-5ccc-8ccc-cccccccccccc"])
	if healthkit.Reason != DeletedByHealthKit || reconcile.Reason != DeletedByReconcile {
		t.Fatalf("delete reasons merged: %q / %q", healthkit.Reason, reconcile.Reason)
	}
	batch := decodeRecord[legacyBatchStatus](t, byKey["batch_batch-1"])
	if string(batch.LegacyResult) == "" || batch.Result.Inserted != 1 || batch.Stream != "phone-1" {
		t.Fatalf("batch = %+v", batch)
	}

	reordered := input
	reordered.Samples = []LegacySampleRow{input.Samples[2], input.Samples[0], input.Samples[1]}
	secondRaw, _ := json.Marshal(reordered)
	second, err := ConvertLegacy(secondRaw)
	if err != nil {
		t.Fatal(err)
	}
	if second.Digest != result.Digest {
		t.Fatal("sample order changed the deterministic digest")
	}
	legacyio.CheckGolden(t, "archive", result)
	assertFactsRoundTrip(t, result)
}

func assertFactsRoundTrip(t *testing.T, result legacyio.DomainResult) {
	t.Helper()
	stored := make(map[string]map[string][]byte)
	for _, op := range result.Ops {
		if stored[op.Collection] == nil {
			stored[op.Collection] = make(map[string][]byte)
		}
		stored[op.Collection][op.Key] = op.Value
	}
	facts, err := legacyio.NormalizeFacts(stored)
	if err != nil {
		t.Fatal(err)
	}
	want := legacyio.FromOps(result.Ops)
	if len(facts) != len(want) {
		t.Fatalf("facts = %d, want %d", len(facts), len(want))
	}
	for i := range want {
		if facts[i].Collection != want[i].Collection || facts[i].Key != want[i].Key ||
			!legacyio.JSONEqual(facts[i].Value, want[i].Value) {
			t.Fatalf("fact %d changed on reverse normalization", i)
		}
	}
}

// TestLegacySameSampleDoesNotRaiseRevision is the migration parity check for
// content digest: rebuilding the target digest from the original fields must
// classify an unchanged re-upload as unchanged at the same revision.
func TestLegacySameSampleDigestMatchesUploadCanonicalization(t *testing.T) {
	received := time.Date(2026, 12, 20, 4, 0, 0, 0, time.UTC)
	sourceID := int64(7)
	row := LegacySampleRow{
		UUID: "aaaaaaaa-aaaa-5aaa-8aaa-aaaaaaaaaaaa", Seq: 1, Revision: 4,
		Type: "HKQuantityTypeIdentifierHeartRate", Kind: "quantity",
		TZ: "Asia/Shanghai", TZSource: TZFromSample, Value: floatPointer(72), Unit: "count/min",
		SourceID: &sourceID, Metadata: json.RawMessage(`{"b":2,"a":1}`),
		Associations: json.RawMessage(`[]`), StreamID: "s", ReceivedAt: received,
	}
	input := LegacyInput{
		Sources: []LegacySourceRow{{ID: sourceID, BundleID: "b", Name: "n", Version: "v"}},
		Samples: []LegacySampleRow{row},
	}
	raw, _ := json.Marshal(input)
	result, err := ConvertLegacy(raw)
	if err != nil {
		t.Fatal(err)
	}
	byKey := opsByKey(result.Ops)
	dto := decodeRecord[sampleDTO](t, byKey[row.UUID])

	// Resolve the same content through the ordinary upload path's canonical
	// resolver and compare digests.
	upload := UploadSample{
		UUID: SampleUUID(row.UUID), TZ: row.TZ, Value: row.Value, Unit: row.Unit,
		Metadata: Metadata(row.Metadata), Associations: []Association{},
	}
	batch := Batch{Of: row.Type, Class: row.Kind, Stream: Stream{TimeZone: row.TZ}, Sources: []Source{{BundleID: "b", Name: "n", Version: "v"}}}
	index := 0
	upload.Source = &index
	content := resolveContent(batch, &upload)
	if got := content.digest(); dto.Digest != fmtHex(got[:]) {
		t.Fatalf("digest mismatch:\n migrated %s\n upload   %x", dto.Digest, got)
	}
}

func fmtHex(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, len(b)*2)
	for i, v := range b {
		out[i*2] = digits[v>>4]
		out[i*2+1] = digits[v&0xf]
	}
	return string(out)
}

func opsByKey(ops []legacyio.Op) map[string]legacyio.Op {
	out := make(map[string]legacyio.Op, len(ops))
	for _, op := range ops {
		out[op.Key] = op
	}
	return out
}

func decodeRecord[T any](t *testing.T, op legacyio.Op) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(op.Value, &value); err != nil {
		t.Fatal(err)
	}
	return value
}
