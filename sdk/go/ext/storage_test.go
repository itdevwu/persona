package ext

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestStorageBytesAndValue(t *testing.T) {
	if encoded, err := StorageBytes(nil); err != nil || encoded != "" {
		t.Fatalf("StorageBytes(nil) = (%q, %v), want (\"\", nil)", encoded, err)
	}
	if decoded, err := StorageValue(""); err != nil || len(decoded) != 0 {
		t.Fatalf("StorageValue(\"\") = (%v, %v), want empty slice", decoded, err)
	}

	raw := []byte("fixture 😀 日本語 中文")
	encoded, err := StorageBytes(raw)
	if err != nil {
		t.Fatalf("StorageBytes(unicode): %v", err)
	}
	decoded, err := StorageValue(encoded)
	if err != nil || !bytes.Equal(decoded, raw) {
		t.Fatalf("StorageValue(unicode) = (%q, %v), want %q", decoded, err, raw)
	}

	maxPayload := make([]byte, StorageBytesMost)
	for i := range maxPayload {
		maxPayload[i] = byte(i % 256)
	}
	maxEncoded, err := StorageBytes(maxPayload)
	if err != nil {
		t.Fatalf("StorageBytes(64 KiB): %v", err)
	}
	if len(maxEncoded) != StorageEncodedMost {
		t.Fatalf("encoded 64 KiB length = %d, want %d", len(maxEncoded), StorageEncodedMost)
	}
	roundTrip, err := StorageValue(maxEncoded)
	if err != nil || !bytes.Equal(roundTrip, maxPayload) {
		t.Fatalf("StorageValue(64 KiB): err=%v equal=%v", err, bytes.Equal(roundTrip, maxPayload))
	}

	if _, err := StorageBytes(make([]byte, StorageBytesMost+1)); err == nil {
		t.Fatal("StorageBytes accepted 64 KiB + 1 byte")
	}

	// Both 65537 and 65538 decoded bytes still encode to 87384 base64 characters; StorageValue must reject them.
	for _, n := range []int{StorageBytesMost + 1, StorageBytesMost + 2} {
		over := base64.StdEncoding.EncodeToString(make([]byte, n))
		if len(over) != StorageEncodedMost {
			t.Fatalf("unexpected encoded len for %d bytes: %d", n, len(over))
		}
		if _, err := StorageValue(over); err == nil {
			t.Fatalf("StorageValue accepted %d decoded bytes", n)
		}
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{"over_encoded_bound", strings.Repeat("a", StorageEncodedMost+1)},
		{"unpadded", "YQ"},
		{"trailing_newline", "YQ==\n"},
		{"embedded_crlf", "YQ\r\n=="},
		{"leading_space", " YQ=="},
		{"trailing_space", "YQ== "},
		{"nonzero_pad_bits", "YR=="},
		{"url_safe_alphabet", "-_=="},
		{"non_base64", "!!!!"},
	}
	for _, tc := range invalid {
		if _, err := StorageValue(tc.raw); err == nil {
			t.Errorf("StorageValue(%s) unexpectedly succeeded", tc.name)
		}
	}
}

func TestStorageRevision(t *testing.T) {
	unconditional, err := json.Marshal(wire.StorageOperation{Kind: "put", Key: "state/a", Data: "eA=="})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(unconditional), `"revision"`) {
		t.Fatalf("nil revision should be omitted: %s", unconditional)
	}

	absent, err := json.Marshal(wire.StorageOperation{Kind: "put", Key: "state/a", Revision: StorageRevision(""), Data: "eA=="})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(absent), `"revision":""`) {
		t.Fatalf("empty revision must serialize explicitly: %s", absent)
	}

	cas, err := json.Marshal(wire.StorageOperation{Kind: "check", Key: "state/a", Revision: StorageRevision("rev-1")})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cas), `"revision":"rev-1"`) {
		t.Fatalf("CAS revision missing: %s", cas)
	}
}

func TestStorageAllMethodsWireContract(t *testing.T) {
	type capturedCall struct {
		method string
		params json.RawMessage
	}

	var mu sync.Mutex
	var captured []capturedCall
	var nextAnswer any

	h := scriptedHub(t, func(method string, params json.RawMessage) (any, *Error) {
		mu.Lock()
		defer mu.Unlock()
		captured = append(captured, capturedCall{method: method, params: slices.Clone(params)})
		return nextAnswer, nil
	})

	ctx := context.Background()
	forbiddenKeys := []string{"installation", "sql", "path", "owner", "hub"}
	exercised := map[string]bool{}

	check := func(t *testing.T, wantMethod string, answer any, invoke func() (any, error), wantResult any) {
		t.Helper()
		mu.Lock()
		nextAnswer = answer
		before := len(captured)
		mu.Unlock()

		got, err := invoke()
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", wantMethod, err)
		}

		mu.Lock()
		if len(captured) != before+1 {
			mu.Unlock()
			t.Fatalf("%s: sent %d frames, want 1", wantMethod, len(captured)-before)
		}
		call := captured[len(captured)-1]
		mu.Unlock()

		if call.method != wantMethod {
			t.Fatalf("method = %q, want %q", call.method, wantMethod)
		}
		if err := wire.ValidateParams(wantMethod, call.params); err != nil {
			t.Fatalf("%s: params failed schema validation (%s): %v", wantMethod, call.params, err)
		}

		var paramMap map[string]any
		if err := json.Unmarshal(call.params, &paramMap); err != nil {
			t.Fatalf("%s: params not JSON object (%s): %v", wantMethod, call.params, err)
		}
		for _, bad := range forbiddenKeys {
			if _, exists := paramMap[bad]; exists {
				t.Fatalf("%s: params leaked forbidden key %q: %s", wantMethod, bad, call.params)
			}
		}

		answerRaw, err := json.Marshal(answer)
		if err != nil {
			t.Fatalf("%s: marshal answer: %v", wantMethod, err)
		}
		if err := wire.ValidateResult(wantMethod, answerRaw); err != nil {
			t.Fatalf("%s: fixture result failed schema validation (%s): %v", wantMethod, answerRaw, err)
		}
		if !reflect.DeepEqual(got, wantResult) {
			t.Fatalf("%s: got %#v, want %#v", wantMethod, got, wantResult)
		}
		exercised[wantMethod] = true
	}

	reqRes := wire.StorageRequestResult{RequestID: "1733000000000:abcdefghijklmnopqrstuv"}
	check(t, "storage.request", reqRes,
		func() (any, error) { return h.StorageRequest(ctx) }, reqRes)

	entryRes := wire.StorageEntry{Revision: "rev-1", Data: "eA=="}
	check(t, "storage.get", entryRes,
		func() (any, error) { return h.StorageGet(ctx, "state/a") }, entryRes)

	listRes := wire.StorageListResult{
		Items: []wire.StorageMutationItem{{Key: "state/a", Revision: "rev-1"}},
		More:  true,
	}
	check(t, "storage.list", listRes,
		func() (any, error) { return h.StorageList(ctx, wire.StorageListParams{}) }, listRes)
	check(t, "storage.list", listRes,
		func() (any, error) {
			return h.StorageList(ctx, wire.StorageListParams{Prefix: "state/", After: "state/0", Limit: 16})
		}, listRes)

	txRes := wire.StorageTransactionResult{
		Items: []wire.StorageMutationItem{
			{Key: "state/a", Revision: "rev-2"},
			{Key: "state/old", Deleted: true},
			{Key: "queue/jobs", JobID: "job-1"},
			{Key: "queue/jobs", JobID: "job-0"},
		},
	}
	check(t, "storage.transaction", txRes,
		func() (any, error) {
			return h.StorageTransaction(ctx, wire.StorageTransactionParams{
				RequestID: reqRes.RequestID,
				Operations: []wire.StorageOperation{
					{Kind: "check", Key: "state/a", Revision: StorageRevision("rev-1")},
					{Kind: "put", Key: "state/a", Revision: StorageRevision(""), Data: "eA=="},
					{Kind: "delete", Key: "state/old"},
					{Kind: "enqueue", Key: "queue/jobs", Dedup: "event-1", Data: "eA==", NotBefore: 1733000005000},
					{Kind: "ack", Key: "queue/jobs", JobID: "job-0", Lease: "lease-0"},
				},
			})
		}, txRes)

	job := wire.StorageJob{
		ID:         "job-1",
		Dedup:      "event-1",
		Data:       "eA==",
		State:      "leased",
		NotBefore:  1733000005000,
		Attempts:   1,
		Lease:      "lease-1",
		LeaseUntil: 1733000035000,
	}
	qListRes := wire.StorageQueueListResult{Items: []wire.StorageJob{job}, More: false}
	check(t, "storage.queue.list", qListRes,
		func() (any, error) {
			return h.StorageQueueList(ctx, wire.StorageQueueListParams{Key: "queue/jobs", After: "job-0", Limit: 16})
		}, qListRes)

	enqRes := wire.StorageJobResult{ID: "job-1"}
	check(t, "storage.queue.enqueue", enqRes,
		func() (any, error) {
			return h.StorageQueueEnqueue(ctx, wire.StorageEnqueueParams{
				RequestID: reqRes.RequestID, Key: "queue/jobs", Dedup: "event-1", Data: "eA==", NotBefore: 1733000005000,
			})
		}, enqRes)

	claimHit := wire.StorageClaimResult{Job: &job}
	check(t, "storage.queue.claim", claimHit,
		func() (any, error) {
			return h.StorageQueueClaim(ctx, wire.StorageClaimParams{
				RequestID: reqRes.RequestID, Key: "queue/jobs", LeaseSeconds: 30,
			})
		}, claimHit)

	claimEmpty := wire.StorageClaimResult{}
	check(t, "storage.queue.claim", claimEmpty,
		func() (any, error) {
			return h.StorageQueueClaim(ctx, wire.StorageClaimParams{
				RequestID: reqRes.RequestID, Key: "queue/jobs", LeaseSeconds: 30,
			})
		}, claimEmpty)

	renewRes := wire.StorageJobResult{ID: "job-1", State: "leased"}
	for _, leaseSeconds := range []int{1, 60} {
		check(t, "storage.queue.renew", renewRes,
			func() (any, error) {
				return h.StorageQueueRenew(ctx, wire.StorageRenewParams{
					RequestID: reqRes.RequestID, Key: "queue/jobs", ID: "job-1", Lease: "lease-1", LeaseSeconds: leaseSeconds,
				})
			}, renewRes)
	}

	ackRes := wire.StorageJobResult{ID: "job-1", State: "completed"}
	check(t, "storage.queue.ack", ackRes,
		func() (any, error) {
			return h.StorageQueueAck(ctx, wire.StorageSettleParams{
				RequestID: reqRes.RequestID, Key: "queue/jobs", ID: "job-1", Lease: "lease-1",
			})
		}, ackRes)

	delRes := wire.StorageDeleteResult{Deleted: true}
	check(t, "storage.queue.forget", delRes,
		func() (any, error) {
			return h.StorageQueueForget(ctx, wire.StorageSettleParams{
				RequestID: reqRes.RequestID, Key: "queue/jobs", ID: "job-1",
			})
		}, delRes)

	retryRes := wire.StorageJobResult{ID: "job-1", State: "pending"}
	check(t, "storage.queue.retry", retryRes,
		func() (any, error) {
			return h.StorageQueueRetry(ctx, wire.StorageRetryParams{
				RequestID: reqRes.RequestID, Key: "queue/jobs", ID: "job-1", Lease: "lease-1", NotBefore: 1733000060000,
			})
		}, retryRes)

	blobCreateRes := wire.StorageBlobCreateResult{Handle: "blob-1"}
	check(t, "storage.blob.create", blobCreateRes,
		func() (any, error) {
			return h.StorageBlobCreate(ctx, wire.StorageBlobCreateParams{RequestID: reqRes.RequestID, Key: "media/img"})
		}, blobCreateRes)

	blobWriteRes := wire.StorageBlobWriteResult{Bytes: 1}
	check(t, "storage.blob.write", blobWriteRes,
		func() (any, error) {
			return h.StorageBlobWrite(ctx, wire.StorageBlobWriteParams{
				RequestID: reqRes.RequestID, Key: "media/img", Handle: "blob-1", Offset: 0, Data: "eA==",
			})
		}, blobWriteRes)

	blobFinishRes := wire.StorageBlobFinishResult{Handle: "blob-1", Bytes: 1, Complete: true}
	check(t, "storage.blob.finish", blobFinishRes,
		func() (any, error) {
			return h.StorageBlobFinish(ctx, wire.StorageBlobMutateParams{
				RequestID: reqRes.RequestID, Key: "media/img", Handle: "blob-1",
			})
		}, blobFinishRes)

	blobReadRes := wire.StorageBlobReadResult{Data: "eA==", Offset: 0, Bytes: 1, Eof: true}
	check(t, "storage.blob.read", blobReadRes,
		func() (any, error) {
			return h.StorageBlobRead(ctx, wire.StorageBlobReadParams{
				Key: "media/img", Handle: "blob-1", Offset: 0, Limit: 64,
			})
		}, blobReadRes)

	check(t, "storage.blob.delete", delRes,
		func() (any, error) {
			return h.StorageBlobDelete(ctx, wire.StorageBlobMutateParams{
				RequestID: reqRes.RequestID, Key: "media/img", Handle: "blob-1",
			})
		}, delRes)

	record := wire.StorageRecord{Key: "entry-1", Revision: "1", Seq: "1", SortKeyB64: "AQ==", DataB64: "eA=="}
	getRes := wire.RecordsGetResult{HighSeq: "1", Results: []wire.RecordLookup{{Key: "entry-1", Found: true, Record: &record}}, Consumed: 1}
	check(t, "storage.records.get", getRes,
		func() (any, error) {
			return h.RecordsGet(ctx, wire.RecordsGetParams{Collection: "entries", Keys: []string{"entry-1"}})
		}, getRes)

	scanRes := wire.RecordsScanResult{HighSeq: "1", Records: []wire.StorageRecord{record}, HasMore: false}
	check(t, "storage.records.scan", scanRes,
		func() (any, error) {
			return h.RecordsScan(ctx, wire.RecordsScanParams{Collection: "entries", Order: "sort_asc", Limit: 32})
		}, scanRes)

	put, err := RecordPut("entries", "entry-1", 0, []byte{1}, []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	commitRes := wire.RecordsCommitResult{RequestID: reqRes.RequestID, State: "committed", NextPart: 1}
	check(t, "storage.records.commit", commitRes,
		func() (any, error) {
			return h.RecordsCommit(ctx, RecordBatch{RequestID: reqRes.RequestID, Ops: []wire.RecordOperation{put}})
		}, commitRes)

	// Confirm every storage.* method declared in schema/extension/*.schema.json (wire.Calls) is covered.
	schemaStorageMethods := 0
	for name := range wire.Calls {
		if strings.HasPrefix(name, "storage.") {
			schemaStorageMethods++
			if !exercised[name] {
				t.Errorf("schema method %q was not exercised by storage client", name)
			}
		}
	}
	if schemaStorageMethods != 19 {
		t.Fatalf("expected 19 storage.* methods in wire.Calls, got %d", schemaStorageMethods)
	}
}

func TestStorageNoImplicitRetryAndErrorPassthrough(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	var payloads []json.RawMessage
	var replyErr *Error
	var replyVal any

	h := scriptedHub(t, func(method string, params json.RawMessage) (any, *Error) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, method)
		payloads = append(payloads, slices.Clone(params))
		return replyVal, replyErr
	})

	ctx := context.Background()

	// Unknown commit outcome must surface verbatim and never trigger an automatic retry.
	txParams := wire.StorageTransactionParams{
		RequestID:  "fixture-original",
		Operations: []wire.StorageOperation{{Kind: "put", Key: "state/a", Data: "eA=="}},
	}
	replyErr = &Error{Code: "storage_unknown", Message: "unknown commit", Data: json.RawMessage(`{"op":0}`)}
	_, err := h.StorageTransaction(ctx, txParams)
	var wireErr *Error
	if !errors.As(err, &wireErr) || wireErr.Code != "storage_unknown" || wireErr.Message != "unknown commit" || string(wireErr.Data) != `{"op":0}` {
		t.Fatalf("StorageTransaction error = %#v, want storage_unknown with data", err)
	}
	mu.Lock()
	if len(calls) != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 call (no implicit retry), got %d", len(calls))
	}
	mu.Unlock()

	// Caller-controlled replay of storage.queue.renew preserves exact request identity and recovers the receipt.
	renewParams := wire.StorageRenewParams{
		RequestID:    "fixture-renew-original",
		Key:          "queue/jobs",
		ID:           "job-123",
		Lease:        "lease-abc",
		LeaseSeconds: 30,
	}
	mu.Lock()
	replyErr = &Error{Code: "storage_unknown", Message: "lost renewal response"}
	replyVal = nil
	mu.Unlock()

	_, err = h.StorageQueueRenew(ctx, renewParams)
	wireErr = nil
	if !errors.As(err, &wireErr) || wireErr.Code != "storage_unknown" {
		t.Fatalf("StorageQueueRenew first attempt = %#v, want storage_unknown", err)
	}
	mu.Lock()
	firstPayload := payloads[len(payloads)-1]
	callCount := len(calls)
	replyErr = nil
	replyVal = wire.StorageJobResult{ID: "job-123", State: "leased"}
	mu.Unlock()
	if callCount != 2 {
		t.Fatalf("expected 2 total calls before replay, got %d", callCount)
	}

	got, err := h.StorageQueueRenew(ctx, renewParams)
	if err != nil || got != (wire.StorageJobResult{ID: "job-123", State: "leased"}) {
		t.Fatalf("StorageQueueRenew replay = (%+v, %v)", got, err)
	}
	mu.Lock()
	secondPayload := payloads[len(payloads)-1]
	mu.Unlock()
	if !bytes.Equal(firstPayload, secondPayload) {
		t.Fatalf("replay payload differed:\nfirst:  %s\nsecond: %s", firstPayload, secondPayload)
	}

	// Standard hub error codes pass through unchanged without client-side masking.
	for _, code := range []string{
		"permission_denied", "invalid_params", "storage_quota", "storage_conflict",
		"not_found", "storage_retired", "storage_expired",
	} {
		mu.Lock()
		replyErr = &Error{Code: code, Message: "fixture " + code}
		replyVal = nil
		before := len(calls)
		mu.Unlock()

		_, err := h.StorageGet(ctx, "state/a")
		wireErr = nil
		if !errors.As(err, &wireErr) || wireErr.Code != code {
			t.Fatalf("StorageGet(%s) = %#v, want code %s", code, err, code)
		}
		mu.Lock()
		after := len(calls)
		mu.Unlock()
		if after != before+1 {
			t.Fatalf("StorageGet(%s) sent %d frames, want 1", code, after-before)
		}
	}

	// A canceled context does not write a frame.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	mu.Lock()
	beforeCancel := len(calls)
	mu.Unlock()
	if _, err := h.StorageRequest(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled StorageRequest = %v, want context.Canceled", err)
	}
	mu.Lock()
	afterCancel := len(calls)
	mu.Unlock()
	if afterCancel != beforeCancel {
		t.Fatalf("canceled call wrote %d frames", afterCancel-beforeCancel)
	}
}

func TestStorageClosedHub(t *testing.T) {
	raw, hub := startWithHub(t, Program{ID: "example", Version: "1.0.0"})
	_ = raw.in.Close()
	<-raw.done
	if _, err := hub.StorageRequest(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed hub StorageRequest = %v, want ErrClosed", err)
	}
}

func TestStorageConcurrentCalls(t *testing.T) {
	h := scriptedHub(t, func(method string, params json.RawMessage) (any, *Error) {
		switch method {
		case "storage.get":
			var p wire.StorageKeyParams
			_ = json.Unmarshal(params, &p)
			enc, _ := StorageBytes([]byte(p.Key))
			return wire.StorageEntry{Revision: "rev-" + p.Key, Data: enc}, nil
		case "storage.queue.enqueue":
			var p wire.StorageEnqueueParams
			_ = json.Unmarshal(params, &p)
			return wire.StorageJobResult{ID: "job-" + p.Dedup, State: "pending"}, nil
		case "storage.blob.read":
			var p wire.StorageBlobReadParams
			_ = json.Unmarshal(params, &p)
			enc, _ := StorageBytes([]byte(p.Handle))
			return wire.StorageBlobReadResult{Data: enc, Offset: p.Offset, Bytes: len(p.Handle), Eof: true}, nil
		default:
			return nil, &Error{Code: "unknown_method", Message: method}
		}
	})

	const workers = 24
	ctx := context.Background()
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			switch i % 3 {
			case 0:
				key := fmt.Sprintf("state/k%d", i)
				got, err := h.StorageGet(ctx, key)
				if err != nil {
					errs <- err
					return
				}
				raw, err := StorageValue(got.Data)
				if err != nil || got.Revision != "rev-"+key || string(raw) != key {
					errs <- fmt.Errorf("StorageGet(%s) = (%+v, %q, %v)", key, got, raw, err)
				}
			case 1:
				dedup := fmt.Sprintf("d%d", i)
				enc, _ := StorageBytes([]byte(dedup))
				got, err := h.StorageQueueEnqueue(ctx, wire.StorageEnqueueParams{
					RequestID: fmt.Sprintf("req-%d", i), Key: "queue/q", Dedup: dedup, Data: enc,
				})
				if err != nil || got.ID != "job-"+dedup {
					errs <- fmt.Errorf("StorageQueueEnqueue(%s) = (%+v, %v)", dedup, got, err)
				}
			case 2:
				handle := fmt.Sprintf("blob-%d", i)
				got, err := h.StorageBlobRead(ctx, wire.StorageBlobReadParams{
					Key: "media/m", Handle: handle, Offset: 0, Limit: 64,
				})
				if err != nil {
					errs <- err
					return
				}
				raw, err := StorageValue(got.Data)
				if err != nil || string(raw) != handle || !got.Eof {
					errs <- fmt.Errorf("StorageBlobRead(%s) = (%+v, %q, %v)", handle, got, raw, err)
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}
