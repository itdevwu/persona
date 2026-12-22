package integration_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ledgerTestHub is a Hub stub that returns the exact notify.request receipts the hub would send for each title so
// the real assistant tool -> gate -> card ledger path is exercised end to end.
type ledgerTestHub struct {
	*stubHub
	mu      sync.Mutex
	notify  []assistant.Notification
	results map[string]assistant.NotifyResult
	items   map[string][]proto.Item
}

func (h *ledgerTestHub) NotifyRequest(_ context.Context, req assistant.NotifyRequest) (assistant.NotifyResult, error) {
	h.mu.Lock()
	h.notify = append(h.notify, req.Notification)
	res := h.results[req.Notification.Title]
	h.mu.Unlock()
	return res, nil
}

func (h *ledgerTestHub) DeviceCall(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceSessionItems {
		var q struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(p.Params, &q)
		return json.Marshal(map[string]any{"items": h.items[q.SessionID]})
	}
	return json.Marshal(map[string]any{})
}

func ledgerCounts(t *testing.T, st *integrationStore) map[string]assistantwire.CardLedgerCount {
	t.Helper()
	var ledger map[string][]assistantwire.CardLedgerCount
	found, err := st.Setting(context.Background(), "assistant.card_ledger", &ledger)
	if err != nil || !found {
		t.Fatalf("card ledger setting found=%v err=%v", found, err)
	}
	out := map[string]assistantwire.CardLedgerCount{}
	for _, rows := range ledger {
		for _, r := range rows {
			cur := out[r.Source]
			cur.Source, cur.Category = r.Source, r.Category
			cur.N += r.N
			cur.Held += r.Held
			out[r.Source] = cur
		}
	}
	return out
}

func TestNotifyReceiptOutcomesReachCardLedger(t *testing.T) {
	ctx := context.Background()
	idx := func(n int) *int { return &n }
	st := &integrationStore{MemStore: &platformtest.MemStore{}}
	if err := st.PutSetting(ctx, "assistant", map[string]any{"machine_id": "m1", "main": "conv-main", "timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant.tasks", []schedule.Task{{
		ID: "rt_sub", Title: "Build watch", Prompt: "Watch the build", Repeat: schedule.RepeatInterval, EveryMinutes: 15,
		Enabled: true, Push: assistantwire.PushAsked, RunMachineID: "m1", RunSessionID: "sub-conv",
	}}); err != nil {
		t.Fatal(err)
	}
	hub := &ledgerTestHub{
		stubHub: &stubHub{hello: assistant.Hello{
			Owner: "owner", Locale: "en", Assistant: assistantwire.Placement{MachineID: "m1"},
			Notify: assistantwire.NotifyTimings{DoneDelayMS: 1, LongTurnMS: 60_000},
		}},
		items: map[string][]proto.Item{
			"quote-conv": {{Seq: 1, Role: "user", Kind: proto.KindText, Text: "Tell me when the build passes", TS: time.Now().UTC().Add(-2 * time.Minute)}},
		},
		results: map[string]assistant.NotifyResult{
			"Unverified P0":  {OK: true, Held: true, Reason: assistantwire.PushHeldDecisionGate, Devices: idx(0)},
			"Sub notice":     {OK: true, Devices: idx(1)},
			"Quote notice":   {OK: true, Devices: idx(2)},
			"Bad quote":      {OK: true, Held: true, Reason: assistantwire.PushHeldDecisionGate, Devices: idx(0)},
			"Held outcome":   {OK: true, Held: true, Reason: "ln_p1_held", Devices: idx(0)},
			"No device":      {OK: true, Devices: idx(0), Reason: "no_device"},
			"Filtered":       {OK: true, Devices: idx(0), Reason: "filtered"},
			"Kept":           {OK: true, Devices: idx(0), Kept: 1, Reason: "no_device"},
			"Muted":          {OK: true, Devices: idx(0), Reason: "muted"},
			"Cooldown":       {OK: true, Devices: idx(0), Reason: "ln_notify_cooldown_10m"},
			"Legacy hub nil": {OK: true},
			"Delivered":      {OK: true, Devices: idx(1)},
		},
	}
	devs := &receiptTestDevices{machineID: "m1", connectedAt: time.Now().Add(-time.Minute)}
	svc := assistant.New(assistant.Options{
		Hub: hub, Devices: devs, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {},
	})
	call := func(session, title string, extra map[string]any) proto.ToolResult {
		t.Helper()
		args := map[string]any{"title": title, "body": "details for " + title}
		for k, v := range extra {
			args[k] = v
		}
		raw, _ := json.Marshal(args)
		res := svc.Tool(ctx, assistant.ToolCall{Name: "notify_user", Arguments: raw, MachineID: "m1", SessionID: session})
		if res.IsError {
			t.Fatalf("notify_user %q: %+v", title, res)
		}
		return res
	}

	call("conv-main", "Unverified P0", map[string]any{"push_level": "P0"})
	call("sub-conv", "Sub notice", nil)
	call("quote-conv", "Quote notice", map[string]any{"push_level": "P0", "owner_quote": "Tell me when the build passes"})
	call("quote-conv", "Bad quote", map[string]any{"push_level": "P0", "owner_quote": "never said by the owner"})
	for _, title := range []string{"Held outcome", "No device", "Filtered", "Kept", "Muted", "Cooldown", "Legacy hub nil", "Delivered"} {
		call("sub-conv", title, nil)
	}

	hub.mu.Lock()
	pushes := make(map[string]assistant.Notification)
	for _, n := range hub.notify {
		pushes[n.Title] = n
	}
	hub.mu.Unlock()
	if n := pushes["Unverified P0"]; n.Level != assistantwire.LevelP1 || n.GateClass != assistantwire.PushGateSilent {
		t.Fatalf("unverified P0 sent to hub as %+v, want P1/silent", n)
	}
	if n := pushes["Sub notice"]; n.GateClass != assistantwire.PushGateSubscribed {
		t.Fatalf("verified subscription sent as %+v, want subscribed", n)
	}
	if n := pushes["Quote notice"]; n.GateClass != assistantwire.PushGateSubscribed || n.Level != assistantwire.LevelP0 {
		t.Fatalf("verified owner_quote sent as %+v, want subscribed P0", n)
	}
	if n := pushes["Bad quote"]; n.Level != assistantwire.LevelP1 || n.GateClass != assistantwire.PushGateSilent {
		t.Fatalf("unverified owner_quote sent as %+v, want P1/silent", n)
	}
	// The quote rejection reason survives on the notification record.
	recs := fetchNotifications(t, svc)
	var badQuote *assistantwire.NotificationRecord
	for i := range recs {
		if recs[i].Title == "Bad quote" {
			badQuote = &recs[i]
		}
	}
	if badQuote == nil || !badQuote.Held || badQuote.HeldReason != assistantwire.PushHeldDecisionGateQuoteUnverified {
		t.Fatalf("bad quote notification = %+v, want held with quote_unverified", badQuote)
	}

	got := ledgerCounts(t, st)
	sub := got["notify_scheduled"]
	if sub.Category != 7 || sub.N != 3 || sub.Held != 1 {
		t.Fatalf("notify_scheduled ledger = %+v, want category 7 N=3 Held=1", sub)
	}
	asked := got["notify_owner_asked"]
	if asked.Category != 7 || asked.N != 1 || asked.Held != 0 {
		t.Fatalf("notify_owner_asked ledger = %+v, want category 7 N=1", asked)
	}
	raw := got["notify_user"]
	if raw.Category != 0 || raw.N != 0 || raw.Held != 2 {
		t.Fatalf("notify_user ledger = %+v, want category 0 N=0 Held=2 (unverified P0 + bad quote)", raw)
	}
	// Held category-0 pushes are not bugs; verified category-7 pushes are not bugs either.
	if rep := fetchSelfCheck(t, svc); rep.Interventions.CardBugs != 0 {
		t.Fatalf("self-check card bugs = %+v, want 0", rep.Interventions)
	}
}
