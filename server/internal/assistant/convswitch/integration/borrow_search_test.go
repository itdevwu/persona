package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// hangingSearch is a store whose search of the stored history never answers.
type hangingSearch struct {
	*db.DB
	searches atomic.Int32
}

func (s *hangingSearch) ConversationItemsContaining(ctx context.Context, _, _, _ string, _, _ int, _ []byte, _ int) ([]logwire.Item, error) {
	s.searches.Add(1)
	<-ctx.Done()
	return nil, ctx.Err()
}

// longTurnHub is a computer whose main conversation is one very long turn of other conversations' messages.
type longTurnHub struct {
	*handoffTestHub
	items []proto.Item
	mu    sync.Mutex
	sent  []map[string]any
}

func (h *longTurnHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	var req struct {
		SessionID string `json:"session_id"`
		Limit     int    `json:"limit"`
		Turns     int    `json:"turns"`
		Before    int    `json:"before_seq"`
		After     *int   `json:"after_seq"`
	}
	_ = json.Unmarshal(p.Params, &req)
	switch p.Method {
	case assistant.DeviceSessionItems:
		if req.SessionID != "chat" {
			return json.RawMessage(`{"history":"target-1","from_seq":0,"to_seq":0,"has_more":false,"items":[]}`), nil
		}
		start, end := 0, len(h.items)
		if req.After != nil {
			start = min(*req.After, end)
			end = min(end, start+max(req.Limit, 1))
		} else {
			if req.Before > 0 {
				end = min(end, req.Before-1)
			}
			limit := req.Limit
			if req.Turns > 0 {
				limit = 2 * req.Turns
			}
			start = max(0, end-max(limit, 1))
		}
		from := start
		if start > 0 {
			from = start + 1
		}
		return json.Marshal(map[string]any{"history": "gen-1", "from_seq": from, "to_seq": end, "has_more": start > 0,
			"more_after": end < len(h.items), "items": h.items[start:end]})
	case assistant.DeviceAssistantHandoff:
		return json.RawMessage(`{}`), nil
	case "assistant.segment.prepare":
		return json.RawMessage(`{"session_id":"target","prepared":true}`), nil
	case assistant.DeviceSessionSend, assistant.DeviceAssistantSend:
		var sent map[string]any
		_ = json.Unmarshal(p.Params, &sent)
		h.mu.Lock()
		h.sent = append(h.sent, sent)
		h.mu.Unlock()
		return json.RawMessage(`{"ok":true,"session_id":"target"}`), nil
	}
	return h.handoffTestHub.DeviceCall(ctx, p)
}

// logUntilDone is t.Logf while the test runs: a service can log a moment after its Run ended.
func logUntilDone(t *testing.T) func(string, ...any) {
	var mu sync.Mutex
	done := false
	t.Cleanup(func() { mu.Lock(); defer mu.Unlock(); done = true })
	return func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		if !done {
			t.Logf(format, args...)
		}
	}
}

// askToSwitch asks for a switch of the conversation chat, again while the answer is to try again: a service that has
// just started may hold the conversation's row for a moment.
func askToSwitch(ctx context.Context, t *testing.T, svc *assistant.Service, body string) {
	t.Helper()
	for {
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/assistant/conversations/chat/switch", strings.NewReader(body)))
		if w.Code == http.StatusOK {
			return
		}
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"busy"`) || ctx.Err() != nil {
			t.Fatalf("switch: %d %s", w.Code, w.Body)
		}
		<-time.After(50 * time.Millisecond)
	}
}

// A search that never answers costs a switch seconds, never the switch or the first message: the new engine is told
// that something is missing, and gets none of what could not be checked.
func TestASwitchGoesOnWhenTheBorrowSearchHangs(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	d, _, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	hub := &longTurnHub{handoffTestHub: newHandoffTestHub()}
	for seq := 1; seq <= 2700; seq++ {
		it := proto.Item{ID: fmt.Sprint("i", seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: "a made-up answer"}
		if seq == 1 {
			it.Role, it.Text = "user", "a made-up question"
		} else if seq%2 == 0 {
			it.Role, it.Text, it.From = "user", "a made-up report", "other-chat"
		}
		hub.items = append(hub.items, it)
	}
	const rev = 5
	hub.sessions[[2]string{"server", "chat"}] = proto.Session{MachineID: "server", SessionID: "chat", Assistant: true, Agent: "codex", Launcher: "codex", Status: proto.StatusIdle, State: proto.StateIdle, Rev: rev}
	must(d.PutSetting(ctx, settings.ProfileKey, map[string]any{"machine_id": "server", "main": "chat", "main_machine_id": "server"}))
	stored := ""
	for at := 0; at < len(hub.items); at += 500 {
		end := min(at+500, len(hub.items))
		must(d.PutConversationPage(ctx, db.ConversationPage{MachineID: "server", SessionID: "chat", History: "gen-1", ExpectedHistory: stored, Revision: rev, FromSeq: at, ThroughSeq: end, Tail: end == len(hub.items), Items: hub.items[at:end]}))
		stored = "gen-1"
	}
	store := &hangingSearch{DB: d}
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}, Logf: logUntilDone(t)})
	stopped := make(chan struct{})
	runCtx, stop := context.WithCancel(ctx)
	go func() { defer close(stopped); svc.Run(runCtx) }()
	defer func() { stop(); <-stopped }()

	began := time.Now()
	askToSwitch(ctx, t, svc, `{"operation_id":"move","expected_epoch":1,"source_machine_id":"server","machine_id":"server","launcher":"claude"}`)
	must(svc.Call(ctx, "server", assistant.DeviceSessionSend, map[string]any{"session_id": "chat", "text": "the first message", "client_msg_id": "m1"}, nil))
	until := func(what string, ok func() bool) {
		t.Helper()
		for !ok() {
			select {
			case <-ctx.Done():
				c, _ := d.LogicalConversation(context.WithoutCancel(ctx), "server", "chat")
				t.Fatalf("never: %s: %+v", what, c)
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	until("the first message went", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.sent) > 0
	})
	took := time.Since(began)
	t.Logf("the first message went after %s with %d searches", took.Round(time.Millisecond), store.searches.Load())
	if took > 15*time.Second {
		t.Errorf("a hanging search held the first message for %s", took)
	}
	until("the switch and the message are settled, so that nothing sends it again", func() bool {
		c, err := d.LogicalConversation(ctx, "server", "chat")
		must(err)
		pending, err := d.ConversationInputPending(ctx, "server", "chat")
		must(err)
		return c.Switch == nil && !pending
	})
	hub.mu.Lock()
	defer hub.mu.Unlock()
	text, _ := hub.sent[0]["text"].(string)
	if len(hub.sent) != 1 || hub.sent[0]["session_id"] != "target" || !strings.HasSuffix(text, "the first message") {
		t.Fatalf("sent %d messages: %+v", len(hub.sent), hub.sent)
	}
	if store.searches.Load() == 0 || strings.Contains(text, "made-up") || strings.Count(text, "<"+"persona-context") != 1 {
		t.Fatalf("%d searches; the first message carries: %s", store.searches.Load(), text)
	}
	c, err := d.LogicalConversation(ctx, "server", "chat")
	must(err)
	if a, ok := c.Active(); !ok || a.SessionID != "target" || c.Epoch != 2 {
		t.Fatalf("not switched: %+v", c)
	}
}
