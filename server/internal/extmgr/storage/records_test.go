package storage

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
)

func recordTestPut(key, data string) extension.RecordOperation {
	return extension.RecordOperation{
		Op: extension.RecordOpPut, Collection: "entries", Key: extension.RecordLogicalKey(key), Expected: 0,
		SortKey: []byte(key), Data: []byte(data),
	}
}

func TestRecordBatchDeterministicCanonicalForm(t *testing.T) {
	requestID := NewRequestID(time.Now())
	guards := []extension.RecordGuard{
		{Collection: "operations", ExpectedHighSeq: 4},
		{Collection: "entries", ExpectedHighSeq: 9},
	}
	ops := []extension.RecordOperation{recordTestPut("b", "two"), recordTestPut("a", "one")}
	first, err := PlanRecordBatch(requestID, guards, ops)
	if err != nil {
		t.Fatal(err)
	}
	reorderedGuards := []extension.RecordGuard{guards[1], guards[0]}
	second, err := PlanRecordBatch(requestID, reorderedGuards, ops)
	if err != nil {
		t.Fatal(err)
	}
	if first.Fingerprint != second.Fingerprint || first.TotalBytes != second.TotalBytes || first.PartCount != 1 {
		t.Fatal("normalized guards changed the fingerprint")
	}
	if !bytes.Equal(first.Parts[0], second.Parts[0]) {
		t.Fatal("identical operations produced different canonical bytes")
	}
	decoded, err := extension.DecodeRecordPart(first.Parts[0])
	if err != nil || !reflect.DeepEqual(decoded, ops) {
		t.Fatalf("round trip: %#v err=%v", decoded, err)
	}
	changed := []extension.RecordOperation{recordTestPut("a", "one"), recordTestPut("b", "two")}
	third, err := PlanRecordBatch(requestID, guards, changed)
	if err != nil {
		t.Fatal(err)
	}
	if third.Fingerprint == first.Fingerprint {
		t.Fatal("operation order is not bound by the fingerprint")
	}
	changed[1].Data = []byte("different")
	fourth, err := PlanRecordBatch(requestID, guards, changed)
	if err != nil {
		t.Fatal(err)
	}
	if fourth.Fingerprint == third.Fingerprint {
		t.Fatal("operation content is not bound by the fingerprint")
	}
	part, err := first.Part(0)
	if err != nil || part.PartIndex != 0 || part.OpCount != 2 || part.TotalBytes != first.TotalBytes ||
		!reflect.DeepEqual(part.Guards, first.Guards) {
		t.Fatalf("part request: %+v err=%v", part, err)
	}
}

func TestRecordBatchRejectsInvalidOperations(t *testing.T) {
	valid := recordTestPut("key", "value")
	tests := []struct {
		name string
		op   func() extension.RecordOperation
		want error
	}{
		{"collection grammar", func() extension.RecordOperation {
			op := valid
			op.Collection = "Upper"
			return op
		}, ErrInvalid},
		{"empty key", func() extension.RecordOperation {
			op := valid
			op.Key = ""
			return op
		}, ErrInvalid},
		{"long key", func() extension.RecordOperation {
			op := valid
			op.Key = extension.RecordLogicalKey(bytes.Repeat([]byte{'k'}, extension.RecordKeyBytes+1))
			return op
		}, ErrInvalid},
		{"unknown op", func() extension.RecordOperation {
			op := valid
			op.Op = 99
			return op
		}, ErrInvalid},
		{"negative expected revision", func() extension.RecordOperation {
			op := valid
			op.Expected = -1
			return op
		}, ErrInvalid},
		{"put without sort", func() extension.RecordOperation {
			op := valid
			op.SortKey = nil
			return op
		}, ErrInvalid},
		{"put without data", func() extension.RecordOperation {
			op := valid
			op.Data = nil
			return op
		}, ErrInvalid},
		{"check with data", func() extension.RecordOperation {
			return extension.RecordOperation{Op: extension.RecordOpCheck, Collection: "entries", Key: "key", Data: []byte("x")}
		}, ErrInvalid},
		{"sort too large", func() extension.RecordOperation {
			op := valid
			op.SortKey = bytes.Repeat([]byte{'s'}, extension.RecordSortKeyBytes+1)
			return op
		}, ErrQuota},
		{"value too large", func() extension.RecordOperation {
			op := valid
			op.Data = bytes.Repeat([]byte{'d'}, extension.RecordValueBytes+1)
			return op
		}, ErrQuota},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := PlanRecordBatch(NewRequestID(time.Now()), nil, []extension.RecordOperation{test.op()})
			if !errors.Is(err, test.want) {
				t.Fatalf("error=%v want %v", err, test.want)
			}
		})
	}
	if _, err := PlanRecordBatch("not-a-request", nil, []extension.RecordOperation{valid}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("request id error=%v", err)
	}
	if _, err := PlanRecordBatch(NewRequestID(time.Now()), nil, nil); !errors.Is(err, ErrInvalid) {
		t.Fatal("empty batch accepted")
	}
	if _, err := PlanRecordBatch(NewRequestID(time.Now()), nil, []extension.RecordOperation{valid, valid}); !errors.Is(err, ErrInvalid) {
		t.Fatal("duplicate key modifications accepted")
	}
}

func TestRecordBatchCollectionAndOperationLimits(t *testing.T) {
	ops := make([]extension.RecordOperation, extension.RecordCollections+1)
	for i := range ops {
		ops[i] = recordTestPut("k", "v")
		ops[i].Collection = extension.RecordCollection(fmt.Sprintf("c%d", i))
	}
	if _, err := PlanRecordBatch(NewRequestID(time.Now()), nil, ops); !errors.Is(err, ErrQuota) {
		t.Fatalf("collection limit error=%v", err)
	}
	tooMany := make([]extension.RecordOperation, extension.RecordBatchOperations+1)
	for i := range tooMany {
		tooMany[i] = recordTestPut("k", "v")
		tooMany[i].Key = extension.RecordLogicalKey(string(rune('a')) + time.Unix(int64(i), 0).Format("150405.000000000"))
	}
	if _, err := PlanRecordBatch(NewRequestID(time.Now()), nil, tooMany); !errors.Is(err, ErrQuota) {
		t.Fatalf("operation count error=%v", err)
	}
}

func TestRecordBatchSplitsAtOperationAndByteBounds(t *testing.T) {
	ops := make([]extension.RecordOperation, extension.RecordFrameOperations+1)
	for i := range ops {
		ops[i] = recordTestPut(time.Unix(int64(i), 0).Format("150405.000000000"), "x")
	}
	plan, err := PlanRecordBatch(NewRequestID(time.Now()), nil, ops)
	if err != nil {
		t.Fatal(err)
	}
	if plan.PartCount != 2 || len(plan.Parts[0]) > extension.RecordPartBodyBytes {
		t.Fatalf("parts=%d first bytes=%d", plan.PartCount, len(plan.Parts[0]))
	}
	decoded, err := extension.DecodeRecordPart(plan.Parts[0])
	if err != nil || len(decoded) != extension.RecordFrameOperations {
		t.Fatalf("first frame ops=%d err=%v", len(decoded), err)
	}

	huge := recordTestPut("huge", string(bytes.Repeat([]byte{'h'}, extension.RecordValueBytes)))
	largePlan, err := PlanRecordBatch(NewRequestID(time.Now()), nil, []extension.RecordOperation{huge})
	if err != nil {
		t.Fatal(err)
	}
	if len(largePlan.Parts[0]) > extension.RecordPartBodyBytes {
		t.Fatalf("single oversized frame %d", len(largePlan.Parts[0]))
	}

	overBudget := make([]extension.RecordOperation, 700)
	for i := range overBudget {
		overBudget[i] = recordTestPut(time.Unix(int64(i), 0).Format("150405.000000000"),
			string(bytes.Repeat([]byte{'b'}, extension.RecordValueBytes)))
	}
	if _, err := PlanRecordBatch(NewRequestID(time.Now()), nil, overBudget); !errors.Is(err, ErrQuota) {
		t.Fatalf("64 MiB batch error=%v", err)
	}
}

func TestRecordRequestWindowAndErrorMapping(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	if err := ValidateRecordRequest(NewRequestID(now), now); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRecordRequest(NewRequestID(now.Add(-6*time.Minute)), now); !errors.Is(err, ErrExpired) {
		t.Fatalf("old request=%v", err)
	}
	if err := ValidateRecordRequest(NewRequestID(now.Add(10*time.Second)), now); !errors.Is(err, ErrInvalid) {
		t.Fatalf("future request=%v", err)
	}
	mappings := []struct {
		err  error
		want error
	}{
		{extension.ErrRecordInvalid, ErrInvalid},
		{extension.ErrRecordConflict, ErrConflict},
		{extension.ErrRecordCursor, ErrConflict},
		{extension.ErrRecordExpired, ErrExpired},
		{extension.ErrStorageQuota, ErrQuota},
		{extension.ErrStorageScope, ErrStale},
		{extension.ErrStorageDenied, ErrDenied},
		{&extension.CommitUnknownError{Err: errors.New("lost")}, ErrUnknown},
	}
	for _, mapping := range mappings {
		if got := MapRecordError(mapping.err); !errors.Is(got, mapping.want) {
			t.Fatalf("MapRecordError(%v)=%v want %v", mapping.err, got, mapping.want)
		}
	}
}

func TestValidateRecordReadCommands(t *testing.T) {
	query := extension.RecordGetQuery{Collection: "entries", Keys: []extension.RecordLogicalKey{"a", "a"}}
	if err := ValidateRecordGet(query); !errors.Is(err, ErrInvalid) {
		t.Fatalf("duplicate get keys=%v", err)
	}
	if err := ValidateRecordGet(extension.RecordGetQuery{Collection: "entries"}); !errors.Is(err, ErrInvalid) {
		t.Fatal("empty get accepted")
	}
	scan := extension.RecordScanQuery{Collection: "entries", Order: extension.RecordScanSortAsc, Limit: 257}
	if err := ValidateRecordScan(scan); !errors.Is(err, ErrInvalid) {
		t.Fatalf("scan limit=%v", err)
	}
	scan.Limit = 10
	scan.AfterSeq = 4
	if err := ValidateRecordScan(scan); !errors.Is(err, ErrInvalid) {
		t.Fatalf("sort scan with after_seq=%v", err)
	}
	seq := extension.RecordScanQuery{Collection: "entries", Order: extension.RecordScanSeqAsc, Limit: 10, Lower: []byte{1}}
	if err := ValidateRecordScan(seq); !errors.Is(err, ErrInvalid) {
		t.Fatalf("seq scan with sort bound=%v", err)
	}
}
