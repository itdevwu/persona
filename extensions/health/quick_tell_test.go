package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	testRecordInstallationRef = "stable-record-installation-ref"
	testQuickInstallation     = "storage-key@1766476800000000"
)

type quickTellRecordHost struct {
	mu      sync.Mutex
	seq     map[string]int64
	records map[string]map[string]wire.StorageRecord
	nextReq int64
}

func newQuickTellRecordHost() *quickTellRecordHost {
	return &quickTellRecordHost{seq: map[string]int64{}, records: map[string]map[string]wire.StorageRecord{}}
}

func (h *quickTellRecordHost) get(raw json.RawMessage) (any, error) {
	var params wire.RecordsGetParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	result := wire.RecordsGetResult{HighSeq: ext.RecordSequence(h.seq[params.Collection]), Consumed: len(params.Keys)}
	collection := h.records[params.Collection]
	for _, key := range params.Keys {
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

func (h *quickTellRecordHost) commit(raw json.RawMessage) (any, error) {
	var params wire.RecordsCommitParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, err
	}
	if params.PartCount != 1 {
		return nil, fmt.Errorf("test host expected one commit part, got %d", params.PartCount)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, op := range params.Ops {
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
	for _, op := range params.Ops {
		if op.Op == "check" {
			continue
		}
		if h.records[op.Collection] == nil {
			h.records[op.Collection] = map[string]wire.StorageRecord{}
		}
		h.seq[op.Collection]++
		seq := h.seq[op.Collection]
		switch op.Op {
		case "put":
			record := wire.StorageRecord{Key: op.Key, Revision: ext.RecordSequence(seq), Seq: ext.RecordSequence(seq)}
			if op.SortKeyB64 != nil {
				record.SortKeyB64 = *op.SortKeyB64
			}
			if op.DataB64 != nil {
				record.DataB64 = *op.DataB64
			}
			h.records[op.Collection][op.Key] = record
		case "remove":
			delete(h.records[op.Collection], op.Key)
		}
	}
	return wire.RecordsCommitResult{RequestID: params.RequestID, State: "committed", NextPart: params.PartCount}, nil
}

func (h *quickTellRecordHost) request(raw json.RawMessage) (any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nextReq++
	return wire.StorageRequestResult{RequestID: fmt.Sprintf("%d:abcdefghijklmnopqrst", time.Now().UnixNano()+h.nextReq)}, nil
}

func TestHealthTellQuickActionBindsRealInstallationGeneration(t *testing.T) {
	svc := newService(Options{Clock: fixedNowClock{}})
	host := exttest.StartWith(t, manifest, exttest.Serve(t, svc.program()), func(params *wire.InitializeParams) {
		params.Hub.OwnerRef = "owner-test"
		params.Hub.InstallationRef = testRecordInstallationRef
		params.Hub.Capabilities = []string{wire.HubCapabilityStorageRecords, wire.HubCapabilityQuickActions}
	})
	records := newQuickTellRecordHost()
	host.Answer("storage.request", records.request)
	host.Answer("storage.records.get", records.get)
	host.Answer("storage.records.commit", records.commit)

	if svc.devices == nil {
		t.Fatal("record initialization did not wire devices")
	}
	caller := &wire.QuickCaller{
		DeviceID: "watch-a", Role: wire.QuickAudienceFull, Source: "watch",
		Installation: testQuickInstallation, Owner: "owner-test",
	}
	const operation = "health-tell-operation-0001"
	run := func(mode string, identity *wire.QuickCaller) (*wire.ShortcutResult, error) {
		request := wire.ShortcutRunParams{
			Contribution: quickTell, UIVersion: 6, Locale: "en",
			Quick: &wire.QuickRequest{Mode: mode, OperationID: operation, Caller: identity},
		}
		if mode != wire.QuickModeReceipt {
			request.Quick.Input = &wire.QuickInput{Text: "remember my knee pain"}
		}
		var result wire.ShortcutResult
		err := host.Call("shortcut.run", request, &result)
		return &result, err
	}

	if _, err := run(wire.QuickModePrepare, caller); err != nil {
		t.Fatalf("prepare with quick generation distinct from InstallationRef: %v", err)
	}
	executed, err := run(wire.QuickModeExecute, caller)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if executed.Quick == nil || executed.Quick.Receipt == nil || executed.Quick.Receipt.ReceiptID == "" {
		t.Fatalf("execute result has no receipt: %+v", executed)
	}
	receipt, err := run(wire.QuickModeReceipt, caller)
	if err != nil {
		t.Fatalf("receipt: %v", err)
	}
	if receipt.Quick == nil || receipt.Quick.Receipt == nil ||
		receipt.Quick.Receipt.ReceiptID != executed.Quick.Receipt.ReceiptID {
		t.Fatalf("receipt = %+v, want %s", receipt, executed.Quick.Receipt.ReceiptID)
	}

	other := *caller
	other.Installation = "storage-key@1766476800000001"
	_, err = run(wire.QuickModeExecute, &other)
	var coded *ext.Error
	if !errors.As(err, &coded) || coded.Code != "permission_denied" {
		t.Fatalf("different installation error = %v, want permission_denied", err)
	}
	_, err = run(wire.QuickModeReceipt, &other)
	if !errors.As(err, &coded) || coded.Code != "permission_denied" {
		t.Fatalf("different installation receipt error = %v, want permission_denied", err)
	}
}
