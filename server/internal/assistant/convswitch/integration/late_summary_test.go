package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// lateSummaryRig is a long conversation switched while the model that summarizes it takes its time.
type lateSummaryRig struct {
	*testing.T
	ctx     context.Context
	d       *db.DB
	store   *heldSummaries
	hub     *lateSummaryHub
	svc     *assistant.Service
	stop    func()
	log     func(string, ...any)
	answers chan string // what the model says, one a call; closed: "" at once
	calls   atomic.Int32
	asking  atomic.Int32 // model calls under way
	asked   time.Time    // when the last switch was asked for
	epoch   int
}

// heldSummaries counts how often a summary could not be stored yet.
type heldSummaries struct {
	*db.DB
	held atomic.Int32
}

func (s *heldSummaries) SettleOwedSummary(ctx context.Context, machine, session, operation string, edit func(json.RawMessage) (json.RawMessage, error)) (bool, error) {
	settled, err := s.DB.SettleOwedSummary(ctx, machine, session, operation, edit)
	if !settled && err == nil {
		s.held.Add(1)
	}
	return settled, err
}

type lateSummaryHub struct {
	*longTurnHub
	ai       aiwire.Config
	prepared atomic.Int32
	receipts sync.Map      // the session each preparation made, by its operation, as a node keeps it
	refused  atomic.Bool   // the next preparation is turned down
	lost     atomic.Bool   // the next preparation is done, but its answer never comes
	accept   chan struct{} // when set, the engine takes a message only once it is closed
}

func (h *lateSummaryHub) Hello(ctx context.Context) (assistant.Hello, error) {
	hello, err := h.longTurnHub.Hello(ctx)
	hello.Locale, hello.Models.AI = "en", h.ai
	return hello, err
}

func (h *lateSummaryHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case "assistant.segment.prepare", "assistant.segment.receipt":
		var req struct {
			Operation string `json:"operation_id"`
		}
		_ = json.Unmarshal(p.Params, &req)
		if p.Method == "assistant.segment.prepare" {
			if h.refused.CompareAndSwap(true, false) {
				return nil, &rpc.Error{Code: proto.CodeLauncherMissing, Message: "made-up refusal", Data: json.RawMessage(`{"delivered":"none"}`)}
			}
			h.receipts.LoadOrStore(req.Operation, fmt.Sprintf(`{"session_id":"target-%d","prepared":true}`, h.prepared.Add(1)))
			if h.lost.CompareAndSwap(true, false) {
				<-ctx.Done()
				return nil, ctx.Err()
			}
		}
		if answer, ok := h.receipts.Load(req.Operation); ok {
			return json.RawMessage(answer.(string)), nil
		}
		return json.RawMessage(`{"unknown":true}`), nil
	case assistant.DeviceSessionSend, assistant.DeviceAssistantSend:
		out, err := h.longTurnHub.DeviceCall(ctx, p)
		if h.accept != nil {
			select {
			case <-h.accept:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return out, err
	}
	return h.longTurnHub.DeviceCall(ctx, p)
}

// newLateSummaryRig is ready to switch; without a model, nothing can write a summary.
func newLateSummaryRig(t *testing.T, model bool) *lateSummaryRig {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	t.Cleanup(cancel)
	r := &lateSummaryRig{T: t, ctx: ctx, answers: make(chan string, 8), epoch: 1, log: logUntilDone(t)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.Copy(io.Discard, req.Body) // only then does the server notice a caller that went away
		r.asking.Add(1)
		defer r.asking.Add(-1)
		r.calls.Add(1)
		select {
		case text := <-r.answers:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"content": []map[string]any{{"type": "text", "text": text}}})
		case <-req.Context().Done():
		}
	}))
	t.Cleanup(server.Close)
	key := filepath.Join(t.TempDir(), "api.key")
	r.must(os.WriteFile(key, []byte("synthetic-key"), 0o600))
	r.d, _, _ = pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
	r.store = &heldSummaries{DB: r.d}
	r.hub = &lateSummaryHub{longTurnHub: &longTurnHub{handoffTestHub: newHandoffTestHub()}}
	if model {
		r.hub.ai = aiwire.Config{BaseURL: server.URL, APIKeyFile: key, Model: "synthetic-model"}
	}
	for seq := 1; seq <= 60; seq++ { // more than a handoff carries as it is
		it := proto.Item{ID: fmt.Sprint("i", seq), Seq: seq, Role: "user", Kind: proto.KindText, Text: fmt.Sprintf("made-up question %d. %s", seq, strings.Repeat("some words ", 90))}
		if seq%2 == 0 {
			it.Role, it.Text = "assistant", fmt.Sprintf("made-up answer %d. %s", seq, strings.Repeat("more words ", 90))
		}
		r.hub.items = append(r.hub.items, it)
	}
	const rev = 5
	r.hub.sessions[[2]string{"server", "chat"}] = proto.Session{MachineID: "server", SessionID: "chat", Assistant: true, Agent: "codex", Launcher: "codex", Status: proto.StatusIdle, State: proto.StateIdle, Rev: rev}
	r.must(r.d.PutSetting(ctx, settings.ProfileKey, map[string]any{"machine_id": "server", "main": "chat", "main_machine_id": "server"}))
	r.must(r.d.PutConversationPage(ctx, db.ConversationPage{MachineID: "server", SessionID: "chat", History: "gen-1", Revision: rev, FromSeq: 0, ThroughSeq: 60, Tail: true, Items: r.hub.items}))
	r.start()
	t.Cleanup(func() { r.stop() })
	return r
}

func (r *lateSummaryRig) must(err error) {
	r.Helper()
	if err != nil {
		r.Fatal(err)
	}
}

func (r *lateSummaryRig) start() {
	ctx, cancel := context.WithCancel(r.ctx)
	r.svc = assistant.New(assistant.Options{Hub: r.hub, Store: func() assistant.Store { return r.store }, Modules: []modapi.Module{}, Logf: r.log})
	done := make(chan struct{})
	go func() { defer close(done); r.svc.Run(ctx) }()
	r.stop = func() { cancel(); <-done }
}

// restart stops the manager and starts another. The model call the first one gave up has ended by then, so that it takes
// no answer meant for the second.
func (r *lateSummaryRig) restart() {
	r.Helper()
	r.stop()
	r.until("the old manager's model call ended", func() bool { return r.asking.Load() == 0 })
	r.start()
}

func (r *lateSummaryRig) switchTo(launcher, operation string) {
	r.Helper()
	r.asked = time.Now()
	askToSwitch(r.ctx, r.T, r.svc, fmt.Sprintf(`{"operation_id":%q,"expected_epoch":%d,"source_machine_id":"server","machine_id":"server","launcher":%q}`, operation, r.epoch, launcher))
	r.epoch++
}

func (r *lateSummaryRig) send(id string) {
	r.Helper()
	r.say(id, "message "+id)
}

func (r *lateSummaryRig) say(id, text string) {
	r.Helper()
	r.must(r.svc.Call(r.ctx, "server", assistant.DeviceSessionSend, map[string]any{"session_id": "chat", "text": text, "client_msg_id": id}, nil))
}

func (r *lateSummaryRig) until(what string, ok func() bool) {
	r.Helper()
	for !ok() {
		select {
		case <-r.ctx.Done():
			c, _ := r.d.LogicalConversation(context.WithoutCancel(r.ctx), "server", "chat")
			r.Fatalf("never: %s; sent %d; %+v", what, len(r.sent()), c)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (r *lateSummaryRig) sent() []map[string]any {
	r.hub.mu.Lock()
	defer r.hub.mu.Unlock()
	return append([]map[string]any{}, r.hub.sent...)
}

// arrives waits for the nth message at an engine and gives what it carries.
func (r *lateSummaryRig) arrives(n int, id, session string) string {
	r.Helper()
	r.until("message "+id, func() bool { return len(r.sent()) >= n })
	got := r.sent()[n-1]
	text, _ := got["text"].(string)
	carried, ok := strings.CutSuffix(text, "message "+id)
	if len(r.sent()) != n || got["session_id"] != session || !ok {
		r.Fatalf("message %d of %d is not %s to %s: %.300s", n, len(r.sent()), id, session, text)
	}
	return carried
}

func (r *lateSummaryRig) settled() {
	r.Helper()
	r.until("the switch is accepted", func() bool {
		c, err := r.d.LogicalConversation(r.ctx, "server", "chat")
		return err == nil && c != nil && c.Switch == nil && c.Epoch == int64(r.epoch)
	})
}

// underWay waits until the new engine has taken over while the summary is still being written.
func (r *lateSummaryRig) underWay() {
	r.Helper()
	r.until("the new engine has taken over", func() bool {
		c, err := r.d.LogicalConversation(r.ctx, "server", "chat")
		return err == nil && c != nil && c.Epoch == 2 && r.calls.Load() == 1
	})
}

func (r *lateSummaryRig) ready() {
	r.Helper()
	r.until("the summary is stored", func() bool {
		owed, err := r.d.OwedSummaries(r.ctx)
		return err == nil && len(owed) == 0
	})
}

const (
	lateSummaryText = "They agreed on 42 rows."
	lateSummaryNote = "It was not ready for the first message here."
)

func (r *lateSummaryRig) wantLate(carried string) {
	r.Helper()
	if strings.Count(carried, lateSummaryText) != 1 || !strings.Contains(carried, lateSummaryNote) || strings.Contains(carried, "made-up answer") {
		r.Fatalf("the late summary: %.900s", carried)
	}
}

func (r *lateSummaryRig) wantNoSummaryYet(carried string) {
	r.Helper()
	if strings.Contains(carried, lateSummaryText) || !strings.Contains(carried, "made-up answer 60") || !strings.Contains(carried, "Some history is unavailable.") {
		r.Fatalf("the first message without the summary: %.900s", carried)
	}
}

func TestASummaryInTimeGoesWithTheFirstMessage(t *testing.T) {
	t.Parallel()
	r := newLateSummaryRig(t, true)
	r.switchTo("claude", "one")
	r.send("m1")
	r.underWay()
	if len(r.sent()) != 0 {
		t.Fatal("the first message did not wait for a summary that was under way")
	}
	r.answers <- lateSummaryText
	carried := r.arrives(1, "m1", "target-1")
	if strings.Count(carried, "> "+lateSummaryText) != 1 || strings.Contains(carried, lateSummaryNote) || !strings.Contains(carried, "made-up answer 60") {
		t.Fatalf("the first message: %.900s", carried)
	}
	t.Logf("the first message went %s after the request", time.Since(r.asked).Round(time.Millisecond))
	r.settled()
	r.send("m2")
	if carried := r.arrives(2, "m2", "target-1"); carried != "" || r.calls.Load() != 1 {
		t.Fatalf("%d model calls; the second message carries %.300s", r.calls.Load(), carried)
	}
}

func TestALateSummaryGoesWithTheNextMessageOnce(t *testing.T) {
	t.Parallel()
	r := newLateSummaryRig(t, true)
	r.hub.accept = make(chan struct{})
	r.switchTo("claude", "one")
	r.send("m1")
	r.wantNoSummaryYet(r.arrives(1, "m1", "target-1"))
	waited := time.Since(r.asked)
	t.Logf("without a summary the first message went %s after the request", waited.Round(time.Millisecond))
	if waited < segmentrotate.FirstMessageWait-time.Second || waited > segmentrotate.FirstMessageWait+2*time.Second {
		t.Errorf("the first message went after %s, want about %s", waited, segmentrotate.FirstMessageWait)
	}
	// The summary arrives while the first message is still on its way, so that message's acceptance must not take it.
	r.answers <- lateSummaryText
	r.until("the summary was held back", func() bool { return r.store.held.Load() >= 2 })
	close(r.hub.accept)
	r.settled()
	r.ready()
	r.say("command", "/compact") // a block in front would hide it from the engine
	r.until("the command", func() bool { return len(r.sent()) == 2 })
	if got := r.sent()[1]["text"]; got != "/compact" {
		t.Fatalf("the command went as %q", got)
	}
	r.send("m2")
	r.wantLate(r.arrives(3, "m2", "target-1"))
	r.until("the second message is accepted", func() bool {
		pending, err := r.d.ConversationInputPending(r.ctx, "server", "chat")
		return err == nil && !pending
	})
	r.send("m3")
	if carried := r.arrives(4, "m3", "target-1"); carried != "" || r.calls.Load() != 1 {
		t.Fatalf("%d model calls; the third message carries %.300s", r.calls.Load(), carried)
	}
}

func TestARestartKeepsTheSummaryToCome(t *testing.T) {
	t.Run("while the new engine is prepared", func(t *testing.T) {
		t.Parallel()
		r := newLateSummaryRig(t, true)
		r.hub.lost.Store(true)
		r.switchTo("claude", "one")
		r.send("m1")
		r.until("the engine is prepared and the model asked", func() bool { return r.hub.prepared.Load() == 1 && r.calls.Load() == 1 })
		r.restart()
		r.answers <- lateSummaryText
		if carried := r.arrives(1, "m1", "target-1"); strings.Count(carried, lateSummaryText) != 1 || r.hub.prepared.Load() != 1 {
			t.Fatalf("%d engines prepared; the first message: %.900s", r.hub.prepared.Load(), carried)
		}
	})
	t.Run("before the first message went", func(t *testing.T) {
		t.Parallel()
		r := newLateSummaryRig(t, true)
		r.switchTo("claude", "one")
		r.send("m1")
		r.underWay()
		r.restart()
		r.answers <- lateSummaryText
		if carried := r.arrives(1, "m1", "target-1"); strings.Count(carried, lateSummaryText) != 1 {
			t.Fatalf("the first message: %.900s", carried)
		}
	})
	t.Run("after it", func(t *testing.T) {
		t.Parallel()
		r := newLateSummaryRig(t, true)
		r.switchTo("claude", "one")
		r.send("m1")
		r.wantNoSummaryYet(r.arrives(1, "m1", "target-1"))
		r.settled()
		r.restart()
		r.until("the model is asked again", func() bool { return r.calls.Load() == 2 })
		r.answers <- lateSummaryText
		r.ready()
		r.send("m2")
		r.wantLate(r.arrives(2, "m2", "target-1"))
	})
}

// The second switch reads the whole conversation again, so the first one's summary goes nowhere.
func TestTwoSwitchesInARowCarryOneSummary(t *testing.T) {
	t.Parallel()
	r := newLateSummaryRig(t, true)
	r.switchTo("claude", "one")
	r.send("m1")
	r.wantNoSummaryYet(r.arrives(1, "m1", "target-1"))
	r.settled()
	r.switchTo("codex", "two")
	r.until("the model is asked for the second", func() bool { return r.calls.Load() == 2 })
	r.answers <- lateSummaryText
	r.answers <- lateSummaryText
	r.send("m2")
	if carried := r.arrives(2, "m2", "target-2"); strings.Count(carried, lateSummaryText) != 1 || strings.Contains(carried, lateSummaryNote) {
		t.Fatalf("the first message at the second engine: %.900s", carried)
	}
	r.settled()
	r.ready()
	r.send("m3")
	if carried := r.arrives(3, "m3", "target-2"); carried != "" {
		t.Fatalf("the next message carries %.300s", carried)
	}
}

// A model that cannot be asked costs the first message nothing, and no second handoff follows.
func TestAFailedSummaryDoesNotHoldTheFirstMessage(t *testing.T) {
	t.Parallel()
	r := newLateSummaryRig(t, false)
	r.switchTo("claude", "one")
	r.send("m1")
	r.wantNoSummaryYet(r.arrives(1, "m1", "target-1"))
	if waited := time.Since(r.asked); waited > segmentrotate.FirstMessageWait-time.Second {
		t.Errorf("the first message waited %s for a model that is not there", waited)
	}
	r.settled()
	r.send("m2")
	if carried := r.arrives(2, "m2", "target-1"); carried != "" {
		t.Fatalf("the second message carries %.300s", carried)
	}
}

// A switch that was turned down holds nothing: the next message goes to the engine the conversation stayed on.
func TestARefusedSwitchHoldsNoMessage(t *testing.T) {
	t.Parallel()
	r := newLateSummaryRig(t, true)
	r.hub.refused.Store(true)
	r.switchTo("claude", "one")
	r.until("the switch is turned down", func() bool {
		op, err := r.d.ConversationSwitch(r.ctx, "server", "chat", "one")
		return err == nil && op != nil && op.Phase == "rejected"
	})
	r.send("m1")
	if carried := r.arrives(1, "m1", "chat"); carried != "" {
		t.Fatalf("it carries %.300s", carried)
	}
	if waited := time.Since(r.asked); waited > segmentrotate.FirstMessageWait-2*time.Second {
		t.Errorf("the message went %s after the refused switch was asked for", waited)
	}
	r.until("the summary is given up", func() bool { return r.asking.Load() == 0 })
}

// A switch that takes over only with its whole summary (a rotation, a backup that goes on by itself) waits for it.
func TestAWholeSummaryComesBeforeTheSwitch(t *testing.T) {
	t.Parallel()
	r := newLateSummaryRig(t, true)
	r.must(r.d.AdoptConversation(r.ctx, "server", "chat", "segment-one", "codex", "gen-1"))
	r.asked = time.Now()
	r.must(r.d.BeginConversationSwitch(r.ctx, "server", "chat", db.ConversationSwitch{OperationID: "one", ExpectedEpoch: 1, SourceSegment: "segment-one",
		Request: json.RawMessage(`{"operation_id":"one","expected_epoch":1,"machine_id":"server","launcher":"claude","whole_summary":true}`)}))
	r.epoch++
	r.send("m1")
	r.until("the model is asked", func() bool { return r.calls.Load() == 1 })
	r.until("the first message would have gone by now", func() bool { return time.Since(r.asked) > segmentrotate.FirstMessageWait+time.Second })
	if len(r.sent()) != 0 || r.hub.prepared.Load() != 0 {
		t.Fatalf("it took over without its summary: %d prepared, %d sent", r.hub.prepared.Load(), len(r.sent()))
	}
	r.answers <- lateSummaryText
	if carried := r.arrives(1, "m1", "target-1"); strings.Count(carried, "> "+lateSummaryText) != 1 || strings.Contains(carried, lateSummaryNote) {
		t.Fatalf("the first message: %.900s", carried)
	}
}

// The receipt of a batch says how the summary ended, though the switch was done before.
func TestTheReceiptTellsALateSummary(t *testing.T) {
	t.Parallel()
	r := newLateSummaryRig(t, true)
	call := func(method, path, body string) (out struct {
		BatchID string `json:"batch_id"`
		Items   []struct {
			Outcome  string `json:"outcome"`
			Source   string `json:"summary_source"`
			Fallback string `json:"summary_fallback"`
		} `json:"items"`
	}) {
		t.Helper()
		w := httptest.NewRecorder()
		r.svc.ServeHTTP(w, httptest.NewRequestWithContext(r.ctx, method, "/api/v1/assistant/conversation-switches"+path, strings.NewReader(body)))
		if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != http.StatusOK || err != nil || len(out.Items) != 1 {
			t.Fatalf("%s %s: %d %s %v", method, path, w.Code, w.Body, err)
		}
		return out
	}
	batch := call(http.MethodPost, "", `{"conversation_ids":["chat"],"launcher":"claude"}`).BatchID
	r.until("the switch is done", func() bool { return call(http.MethodGet, "/"+batch, "").Items[0].Outcome == "switched" })
	if item := call(http.MethodGet, "/"+batch, "").Items[0]; item.Source != "" || item.Fallback != "" {
		t.Fatalf("before the summary: %+v", item)
	}
	r.answers <- lateSummaryText
	r.until("the receipt tells the summary", func() bool { return call(http.MethodGet, "/"+batch, "").Items[0].Source == "model" })
}
