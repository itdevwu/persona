package ext

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestRecordsCommitDeterministicFrameSplit(t *testing.T) {
	var mu sync.Mutex
	var calls []wire.RecordsCommitParams
	hub := scriptedHub(t, func(method string, params json.RawMessage) (any, *Error) {
		if method != "storage.records.commit" {
			t.Fatalf("method = %s", method)
		}
		var in wire.RecordsCommitParams
		if err := json.Unmarshal(params, &in); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		calls = append(calls, in)
		mu.Unlock()
		return wire.RecordsCommitResult{RequestID: in.RequestID, State: "staging", NextPart: in.PartIndex + 1}, nil
	})

	ops := make([]wire.RecordOperation, 300)
	for i := range ops {
		op, err := RecordPut("entries", recordTestKey(i), 0, []byte{byte(i)}, []byte("x"))
		if err != nil {
			t.Fatal(err)
		}
		ops[i] = op
	}
	guards := []wire.RecordGuard{{Collection: "state", ExpectedHighSeq: "0"}, {Collection: "entries", ExpectedHighSeq: "0"}}
	if _, err := hub.RecordsCommit(context.Background(), RecordBatch{
		RequestID: "1733000000000:abcdefghijklmnopqrstuv", Guards: guards, Ops: ops,
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 3 {
		t.Fatalf("parts = %d, want 3", len(calls))
	}
	wantCounts := []int{128, 128, 44}
	fingerprint := calls[0].Fingerprint
	for i, call := range calls {
		if call.PartIndex != i || call.PartCount != 3 || call.OpCount != 300 || len(call.Ops) != wantCounts[i] {
			t.Fatalf("part %d layout: %+v", i, call)
		}
		if call.Fingerprint != fingerprint || len(call.Guards) != 2 || call.Guards[0].Collection != "entries" {
			t.Fatalf("part %d changed fingerprint/guards", i)
		}
		if err := wire.ValidateParams("storage.records.commit", mustJSON(t, call)); err != nil {
			t.Fatalf("part %d invalid: %v", i, err)
		}
	}
}

func TestRecordsCommitRejectsDuplicateKeyBeforeRPC(t *testing.T) {
	calls := 0
	hub := scriptedHub(t, func(method string, params json.RawMessage) (any, *Error) {
		calls++
		return nil, nil
	})
	op, err := RecordPut("entries", "same", 0, nil, []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.RecordsCommit(context.Background(), RecordBatch{
		RequestID: "1733000000000:abcdefghijklmnopqrstuv", Ops: []wire.RecordOperation{op, op},
	}); err == nil || calls != 0 {
		t.Fatalf("duplicate key err=%v calls=%d", err, calls)
	}
}

func recordTestKey(i int) string {
	const alphabet = "0123456789abcdef"
	key := make([]byte, 12)
	for j := range key {
		key[j] = alphabet[(i>>(j*4))&15]
	}
	return "entry-" + string(key)
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
