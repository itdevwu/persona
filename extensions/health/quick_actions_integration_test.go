package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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

type quickCommitRecorder struct {
	mu      sync.Mutex
	commits []wire.RecordsCommitParams
}

func (r *quickCommitRecorder) record(params wire.RecordsCommitParams) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.commits = append(r.commits, params)
}

func (r *quickCommitRecorder) snapshot() []wire.RecordsCommitParams {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]wire.RecordsCommitParams(nil), r.commits...)
}

type quickIntegration struct {
	svc     *service
	host    *exttest.Host
	records *quickTellRecordHost
	commits *quickCommitRecorder
}

func newQuickIntegration(t *testing.T) *quickIntegration {
	t.Helper()
	svc := newService(Options{Clock: fixedNowClock{}})
	host := exttest.StartWith(t, manifest, exttest.Serve(t, svc.program()), func(params *wire.InitializeParams) {
		params.Hub.OwnerRef = "owner-test"
		params.Hub.InstallationRef = testRecordInstallationRef
		params.Hub.Capabilities = []string{wire.HubCapabilityStorageRecords, wire.HubCapabilityQuickActions}
	})
	records := newQuickTellRecordHost()
	recorder := &quickCommitRecorder{}
	host.Answer("storage.request", records.request)
	host.Answer("storage.records.get", records.get)
	host.Answer("storage.records.scan", func(raw json.RawMessage) (any, error) {
		var params wire.RecordsScanParams
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		records.mu.Lock()
		defer records.mu.Unlock()
		out := make([]wire.StorageRecord, 0, len(records.records[params.Collection]))
		for _, record := range records.records[params.Collection] {
			out = append(out, record)
		}
		return wire.RecordsScanResult{HighSeq: ext.RecordSequence(records.seq[params.Collection]), Records: out}, nil
	})
	host.Answer("storage.records.commit", func(raw json.RawMessage) (any, error) {
		var params wire.RecordsCommitParams
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		result, err := records.commit(raw)
		if err == nil {
			recorder.record(params)
		}
		return result, err
	})
	return &quickIntegration{svc: svc, host: host, records: records, commits: recorder}
}

func (q *quickIntegration) caller(installation, source string) *wire.QuickCaller {
	return &wire.QuickCaller{
		DeviceID: "watch-a", Role: wire.QuickAudienceFull, Source: source,
		Installation: installation, Owner: "owner-test",
	}
}

func (q *quickIntegration) run(action, mode, operation, occurrence string,
	input *wire.QuickInput, caller *wire.QuickCaller) (*wire.ShortcutResult, error) {
	params := wire.ShortcutRunParams{
		Contribution: action, UIVersion: 6, Locale: "en",
		Quick: &wire.QuickRequest{
			Mode: mode, OperationID: wire.QuickOperationID(operation), OccurrenceRef: occurrence,
			Input: input, Caller: caller,
		},
	}
	var result wire.ShortcutResult
	err := q.host.Call("shortcut.run", params, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func quickInteger(value int64) *wire.QuickInput { return &wire.QuickInput{Integer: &value} }

func requireQuickReceipt(t *testing.T, result *wire.ShortcutResult) *wire.QuickReceipt {
	t.Helper()
	if result == nil || result.Quick == nil || result.Quick.Receipt == nil {
		t.Fatalf("missing quick receipt: %+v", result)
	}
	if result.Quick.Receipt.OperationID == "" || result.Quick.Receipt.ReceiptID == "" ||
		result.Quick.Receipt.ConfirmedAt.IsZero() {
		t.Fatalf("invalid receipt: %+v", result.Quick.Receipt)
	}
	switch result.Quick.Receipt.Status {
	case wire.QuickReceiptStatusReceived, wire.QuickReceiptStatusCommitted,
		wire.QuickReceiptStatusDelivered, wire.QuickReceiptStatusExecuted:
	default:
		t.Fatalf("invalid receipt status: %+v", result.Quick.Receipt)
	}
	return result.Quick.Receipt
}

func TestAllSevenQuickActionsIntegration(t *testing.T) {
	installation := "storage-key@1766476800000000"

	t.Run(quickWaterToday, func(t *testing.T) {
		q := newQuickIntegration(t)
		result, err := q.run(quickWaterToday, wire.QuickModeSnapshot, "", "", nil, q.caller(installation, "watch"))
		if err != nil {
			t.Fatal(err)
		}
		if result.Quick == nil || result.Quick.Snapshot == nil || len(result.Quick.Snapshot.Metrics) != 1 {
			t.Fatalf("snapshot=%+v", result.Quick)
		}
	})

	for _, tc := range []struct {
		action string
		input  *wire.QuickInput
		amount int64
	}{
		{quickWaterDrink, &wire.QuickInput{OptionID: "cup"}, 0},
		{quickWaterAmount, quickInteger(300), 300},
	} {
		t.Run(tc.action, func(t *testing.T) {
			q := newQuickIntegration(t)
			caller := q.caller(installation, "watch")
			const operation = "water-operation-0001"
			if _, err := q.run(tc.action, wire.QuickModePrepare, operation, "", tc.input, caller); err != nil {
				t.Fatalf("prepare: %v", err)
			}
			executed, err := q.run(tc.action, wire.QuickModeExecute, operation, "", tc.input, caller)
			if err != nil {
				t.Fatalf("execute: %v", err)
			}
			first := requireQuickReceipt(t, executed)
			if first.Duplicate {
				t.Fatal("first execute marked duplicate")
			}
			replayed, err := q.run(tc.action, wire.QuickModeExecute, operation, "", tc.input, caller)
			if err != nil {
				t.Fatalf("replay execute: %v", err)
			}
			second := requireQuickReceipt(t, replayed)
			if !second.Duplicate || second.ReceiptID != first.ReceiptID {
				t.Fatalf("replay=%+v first=%+v", second, first)
			}
			lookedUp, err := q.run(tc.action, wire.QuickModeReceipt, operation, "", nil, caller)
			if err != nil {
				t.Fatalf("receipt: %v", err)
			}
			third := requireQuickReceipt(t, lookedUp)
			if third.ReceiptID != first.ReceiptID {
				t.Fatalf("lookup=%+v want %s", third, first.ReceiptID)
			}
		})
	}

	t.Run(quickTell, func(t *testing.T) {
		q := newQuickIntegration(t)
		caller := q.caller(installation, "watch")
		const operation = "tell-operation-0001"
		input := &wire.QuickInput{Text: "remember my knee pain"}
		if _, err := q.run(quickTell, wire.QuickModePrepare, operation, "", input, caller); err != nil {
			t.Fatalf("prepare: %v", err)
		}
		executed, err := q.run(quickTell, wire.QuickModeExecute, operation, "", input, caller)
		if err != nil {
			t.Fatalf("execute: %v", err)
		}
		first := requireQuickReceipt(t, executed)
		lookedUp, err := q.run(quickTell, wire.QuickModeReceipt, operation, "", nil, caller)
		if err != nil {
			t.Fatalf("receipt: %v", err)
		}
		if got := requireQuickReceipt(t, lookedUp); got.ReceiptID != first.ReceiptID {
			t.Fatalf("receipt=%+v want %s", got, first.ReceiptID)
		}
	})

	for _, action := range []string{quickReminderDrink, quickReminderLog, quickReminderSnooze} {
		t.Run(action, func(t *testing.T) {
			q := newQuickIntegration(t)
			ref := "occurrence-" + action
			q.seedWaterReminder(t, installation, ref)
			caller := q.caller(installation, "notification")
			operation := "operation-" + action
			input := (*wire.QuickInput)(nil)
			if action == quickReminderLog {
				input = quickInteger(300)
			}
			if _, err := q.run(action, wire.QuickModePrepare, operation, ref, input, caller); err != nil {
				t.Fatalf("prepare: %v", err)
			}
			executed, err := q.run(action, wire.QuickModeExecute, operation, ref, input, caller)
			if err != nil {
				t.Fatalf("execute: %v", err)
			}
			first := requireQuickReceipt(t, executed)
			lookedUp, err := q.run(action, wire.QuickModeReceipt, operation, ref, nil, caller)
			if err != nil {
				t.Fatalf("receipt: %v", err)
			}
			if got := requireQuickReceipt(t, lookedUp); got.ReceiptID != first.ReceiptID {
				t.Fatalf("receipt=%+v want %s", got, first.ReceiptID)
			}
			commits := q.commits.snapshot()
			last := commits[len(commits)-1]
			collections := map[string]bool{}
			for _, op := range last.Ops {
				collections[op.Collection] = true
			}
			if !collections["operations"] || !collections["state"] ||
				(action != quickReminderSnooze && !collections["entries"]) {
				t.Fatalf("reminder commit collections=%v action=%s", collections, action)
			}
		})
	}
}

func TestQuickWaterExecuteIsOneAtomicRecordCommit(t *testing.T) {
	q := newQuickIntegration(t)
	installation := "storage-key@1766476800000000"
	caller := q.caller(installation, "watch")
	const operation = "atomic-water-op-0001"
	input := &wire.QuickInput{OptionID: "cup"}
	if _, err := q.run(quickWaterDrink, wire.QuickModePrepare, operation, "", input, caller); err != nil {
		t.Fatal(err)
	}
	executed, err := q.run(quickWaterDrink, wire.QuickModeExecute, operation, "", input, caller)
	if err != nil {
		t.Fatal(err)
	}
	requireQuickReceipt(t, executed)

	var found *wire.RecordsCommitParams
	for i := range q.commits.snapshot() {
		params := q.commits.snapshot()[i]
		collections := map[string]bool{}
		for _, op := range params.Ops {
			collections[op.Collection] = true
		}
		if collections["entries"] && collections["operations"] && collections["state"] {
			paramsCopy := params
			found = &paramsCopy
			break
		}
	}
	if found == nil {
		t.Fatal("no single commit contained entries, operations and state")
	}
	if found.PartCount != 1 || len(found.Ops) < 4 {
		t.Fatalf("atomic commit parts=%d ops=%d, want one part with settings check and three writes", found.PartCount, len(found.Ops))
	}
}

func TestQuickWaterCupChangeAfterPrepareConflicts(t *testing.T) {
	q := newQuickIntegration(t)
	installation := "storage-key@1766476800000000"
	caller := q.caller(installation, "watch")
	const operation = "cup-change-op-0001"
	input := &wire.QuickInput{OptionID: "cup"}
	if _, err := q.run(quickWaterDrink, wire.QuickModePrepare, operation, "", input, caller); err != nil {
		t.Fatal(err)
	}
	settings := map[string]any{
		"water": map[string]any{
			"goal_ml": 2000, "cup_ml": 300, "remind": true, "start": "09:00", "end": "21:00",
			"interval_minutes": 60, "weekends": true, "stop_when_done": true,
		},
		"protein": map[string]any{"goal_g": 60},
	}
	q.seedState(t, "settings", settings)
	_, err := q.run(quickWaterDrink, wire.QuickModeExecute, operation, "", input, caller)
	if err == nil {
		t.Fatal("execute succeeded after the confirmed cup changed")
	}
	var coded *ext.Error
	if !errors.As(err, &coded) || coded.Code != "conflict" {
		t.Fatalf("error=%v, want conflict", err)
	}
	q.records.mu.Lock()
	entries := len(q.records.records["entries"])
	q.records.mu.Unlock()
	if entries != 0 {
		t.Fatalf("entries=%d after cup conflict, want none", entries)
	}
}

func TestQuickReceiptRejectsPreviousInstallationAndRecoversLostResponse(t *testing.T) {
	q := newQuickIntegration(t)
	generation1 := "storage-key@1766476800000000"
	generation2 := "storage-key@1766476800000001"
	caller1 := q.caller(generation1, "watch")
	const operation = "lost-response-op-0001"
	input := quickInteger(250)
	if _, err := q.run(quickWaterAmount, wire.QuickModePrepare, operation, "", input, caller1); err != nil {
		t.Fatal(err)
	}
	executed, err := q.run(quickWaterAmount, wire.QuickModeExecute, operation, "", input, caller1)
	if err != nil {
		t.Fatal(err)
	}
	first := requireQuickReceipt(t, executed)

	// A lost response is recovered with the same operation id, never a regenerated one.
	lookup, err := q.run(quickWaterAmount, wire.QuickModeReceipt, operation, "", nil, caller1)
	if err != nil {
		t.Fatal(err)
	}
	if got := requireQuickReceipt(t, lookup); got.ReceiptID != first.ReceiptID || got.OperationID != wire.QuickOperationID(operation) {
		t.Fatalf("lookup=%+v first=%+v", got, first)
	}

	caller2 := q.caller(generation2, "watch")
	if _, err := q.run(quickWaterAmount, wire.QuickModeReceipt, operation, "", nil, caller2); err == nil {
		t.Fatal("new installation generation read the old generation receipt")
	}
	if _, err := q.run(quickWaterAmount, wire.QuickModeReceipt, operation, "", nil, caller1); err == nil {
		t.Fatal("revoked old installation generation moved state backwards and read its receipt")
	}
	if _, err := q.run(quickWaterAmount, wire.QuickModeExecute, operation, "", input, caller1); err == nil {
		t.Fatal("old installation generation replayed a write after reinstall")
	}
}

func TestQuickReceiptSurvivesCacheEvictionViaOperationRecord(t *testing.T) {
	q := newQuickIntegration(t)
	installation := "storage-key@1766476800000000"
	caller := q.caller(installation, "watch")
	const firstOperation = "durable-water-op-0000"
	// The reminder state keeps at most 64 quick receipts.
	for i := 0; i < 65; i++ {
		operation := fmt.Sprintf("durable-water-op-%04d", i)
		result, err := q.run(quickWaterAmount, wire.QuickModeExecute, operation, "", quickInteger(250), caller)
		if err != nil {
			t.Fatalf("execute %d: %v", i, err)
		}
		requireQuickReceipt(t, result)
	}
	lookup, err := q.run(quickWaterAmount, wire.QuickModeReceipt, firstOperation, "", nil, caller)
	if err != nil {
		t.Fatalf("first receipt after cache eviction: %v", err)
	}
	if got := requireQuickReceipt(t, lookup); got.OperationID != wire.QuickOperationID(firstOperation) {
		t.Fatalf("operation=%s want %s", got.OperationID, firstOperation)
	}
}

func (q *quickIntegration) seedState(t *testing.T, key string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	q.records.mu.Lock()
	defer q.records.mu.Unlock()
	if q.records.records["state"] == nil {
		q.records.records["state"] = map[string]wire.StorageRecord{}
	}
	next := q.records.seq["state"] + 1
	revision := strconv.FormatInt(next, 10)
	q.records.seq["state"] = next
	q.records.records["state"][key] = wire.StorageRecord{
		Key: key, Revision: revision, Seq: revision, DataB64: base64.StdEncoding.EncodeToString(data),
	}
}

func (q *quickIntegration) seedWaterReminder(t *testing.T, installation, ref string) {
	t.Helper()
	settings := map[string]any{
		"water": map[string]any{
			"goal_ml": 2000, "cup_ml": 250, "remind": true, "start": "09:00", "end": "21:00",
			"interval_minutes": 60, "weekends": true, "stop_when_done": true,
		},
		"protein": map[string]any{"goal_g": 60},
	}
	q.seedState(t, "settings", settings)
	hashInput := fmt.Sprintf("%d|%d|%t|%s|%s|%d|%t|%t", 2000, 250, true, "09:00", "21:00", 60, true, true)
	sum := sha256.Sum256([]byte(hashInput))
	now := time.Now().UTC()
	state := map[string]any{
		"installation": installation,
		"occurrences": map[string]any{
			ref: map[string]any{
				"ref": ref, "legacy_id": "water-" + ref, "installation": installation,
				"issued_at": now.Add(-time.Minute), "expires_at": now.Add(time.Hour),
				"settings_hash": hex.EncodeToString(sum[:16]), "items_revision": 0,
				"allowed_actions": []string{"drink", "log", "snooze"},
				"preset_tenths":   2500, "state": "pending",
			},
		},
	}
	q.seedState(t, "reminder", state)
}
