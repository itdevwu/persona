package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

type ledgerOutbox struct {
	mu    sync.Mutex
	seq   int64
	items []db.OutboxItem
}

func (m *ledgerOutbox) OutboxAdd(_ context.Context, it db.OutboxItem, keep int, staleBefore time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if slices.ContainsFunc(m.items, func(x db.OutboxItem) bool { return x.ID == it.ID }) {
		return nil
	}
	m.seq++
	it.Seq = m.seq
	if it.CreatedAt.IsZero() {
		it.CreatedAt = time.Now()
	}
	m.items = append(m.items, it)
	return nil
}

func (m *ledgerOutbox) OutboxItemsAfter(_ context.Context, after int64, limit int) ([]db.OutboxItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	start := 0
	for start < len(m.items) && m.items[start].Seq <= after {
		start++
	}
	return slices.Clone(m.items[start:min(start+limit, len(m.items))]), nil
}

func (m *ledgerOutbox) OutboxCount(context.Context) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items), nil
}

func (m *ledgerOutbox) OutboxDone(_ context.Context, ids []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items = slices.DeleteFunc(m.items, func(x db.OutboxItem) bool { return slices.Contains(ids, x.ID) })
	return nil
}

func (m *ledgerOutbox) len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items)
}

func (m *ledgerOutbox) pushes() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, it := range m.items {
		if it.Kind == "push" {
			n++
		}
	}
	return n
}

func TestOutboxQueuedNotificationSettlesCardLedgerOnce(t *testing.T) {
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

	var mu sync.Mutex
	up := false
	var replayed []assistantwire.OutboxItem
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		isUp := up
		mu.Unlock()
		if !isUp {
			http.Error(w, "away", http.StatusServiceUnavailable)
			return
		}
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		conn := bus.NewConn(r.Context(), ws)
		p := rpc.New("h", conn)
		p.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case assistantwire.MethodHello, assistantwire.MethodSnapshot:
				return map[string]any{}, nil
			case assistantwire.MethodOutbox:
				var o assistantwire.Outbox
				if err := json.Unmarshal(params, &o); err != nil {
					return nil, &rpc.Error{Code: bus.CodeInvalidParams, Message: err.Error()}
				}
				res := assistantwire.OutboxResult{Done: []string{}}
				for _, it := range o.Items {
					mu.Lock()
					replayed = append(replayed, it)
					mu.Unlock()
					res.Done = append(res.Done, it.ID)
					if it.Notification != nil {
						res.Notifications = append(res.Notifications, assistantwire.OutboxNotificationResult{
							ID: assistantwire.NotificationID(it.Notification.ID), Result: assistantwire.NotifyResult{OK: true, Devices: idx(1)},
						})
					}
				}
				return res, nil
			}
			return nil, &rpc.Error{Code: "not_found", Message: method}
		}
		_ = p.Serve(r.Context(), conn)
	}))
	t.Cleanup(srv.Close)

	outbox := &ledgerOutbox{}
	b := assistant.NewBusHub(assistant.BusOptions{Hub: srv.URL, Token: "jb_x", Logf: t.Logf, Backoff: 20 * time.Millisecond, Outbox: outbox})
	svc := assistant.New(assistant.Options{Hub: b, Store: func() assistant.Store { return st }, Logf: t.Logf})
	runCtx, cancel := context.WithCancel(ctx)
	served := make(chan error, 1)
	go func() { served <- b.Serve(runCtx, svc) }()
	t.Cleanup(func() {
		cancel()
		<-served
	})

	// The hub is away: the tool's push is queued in the outbox and must not count as pushed or held yet.
	raw, _ := json.Marshal(map[string]any{"title": "Queued notice", "body": "Will replay"})
	res := svc.Tool(ctx, assistant.ToolCall{Name: "notify_user", Arguments: raw, MachineID: "m1", SessionID: "sub-conv"})
	if res.IsError {
		t.Fatalf("notify_user while queued failed: %+v", res)
	}
	if outbox.pushes() != 1 {
		outbox.mu.Lock()
		detail, _ := json.Marshal(outbox.items)
		outbox.mu.Unlock()
		t.Fatalf("outbox pushes = %d, want 1 queued push: %s", outbox.pushes(), detail)
	}
	var pending map[string]json.RawMessage
	found, err := st.Setting(ctx, "assistant.card_ledger_pending", &pending)
	if err != nil || !found || len(pending) != 1 {
		t.Fatalf("pending card ledger entries found=%v len=%d err=%v, want 1", found, len(pending), err)
	}
	var days map[string][]assistantwire.CardLedgerCount
	found, err = st.Setting(ctx, "assistant.card_ledger", &days)
	if err != nil {
		t.Fatal(err)
	}
	for _, rows := range days {
		for _, r := range rows {
			if r.N != 0 || r.Held != 0 {
				t.Fatalf("queued push counted before replay: %+v", r)
			}
		}
	}

	// The hub returns: the outbox replay settles the pending card once as a real device dispatch.
	mu.Lock()
	up = true
	mu.Unlock()
	waitForCondition(t, "outbox replay to settle card ledger", func() bool {
		var l map[string][]assistantwire.CardLedgerCount
		if _, err := st.Setting(ctx, "assistant.card_ledger", &l); err != nil {
			return false
		}
		for _, rows := range l {
			for _, r := range rows {
				if r.Source == "notify_scheduled" && r.N == 1 && r.Category == 7 {
					return true
				}
			}
		}
		return false
	})
	waitForCondition(t, "outbox to drain", func() bool { return outbox.len() == 0 })
	mu.Lock()
	items := slices.Clone(replayed)
	mu.Unlock()
	if len(items) == 0 || items[0].Notification == nil || items[0].Notification.ID == "" {
		t.Fatalf("replayed outbox = %+v, want the one queued notification", items)
	}
	if got := ledgerCounts(t, st)["notify_scheduled"]; got.N != 1 || got.Held != 0 || got.Category != 7 {
		t.Fatalf("settled notify_scheduled ledger = %+v, want category 7 N=1 Held=0", got)
	}
	pending = map[string]json.RawMessage{}
	if found, err := st.Setting(ctx, "assistant.card_ledger_pending", &pending); err != nil || found && len(pending) != 0 {
		t.Fatalf("pending card ledger after settlement found=%v len=%d err=%v, want empty", found, len(pending), err)
	}
}
