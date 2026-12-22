//go:build !hub_shard || hub_push

package hub

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apns"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ledgerOutboxStore is an in-memory assistant.OutboxStore shared across assistant restarts to exercise the real
// manager.outbox replay path and duplicate-ID replay.
type ledgerOutboxStore struct {
	mu    sync.Mutex
	seq   int64
	items []db.OutboxItem
}

func (m *ledgerOutboxStore) OutboxAdd(_ context.Context, it db.OutboxItem, _ int, _ time.Time) error {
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

func (m *ledgerOutboxStore) OutboxItemsAfter(_ context.Context, after int64, limit int) ([]db.OutboxItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	start := 0
	for start < len(m.items) && m.items[start].Seq <= after {
		start++
	}
	return slices.Clone(m.items[start:min(start+limit, len(m.items))]), nil
}

func (m *ledgerOutboxStore) OutboxCount(context.Context) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items), nil
}

func (m *ledgerOutboxStore) OutboxDone(_ context.Context, ids []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items = slices.DeleteFunc(m.items, func(x db.OutboxItem) bool { return slices.Contains(ids, x.ID) })
	return nil
}

func (m *ledgerOutboxStore) seed(n assistantwire.Notification) {
	body, err := json.Marshal(n)
	if err != nil {
		panic(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	m.items = append(m.items, db.OutboxItem{Seq: m.seq, ID: n.ID, Kind: "push", Body: body, CreatedAt: time.Now()})
}

func (m *ledgerOutboxStore) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items)
}

type ledgerE2E struct {
	t      *testing.T
	h      *Hub
	st     *platformtest.MemStore
	node   *assistantNode
	apns   *fakeAPNs
	att    *testAssistant
	server *httptest.Server
	outbox *ledgerOutboxStore
}

func newLedgerE2E(t *testing.T, tasks ...schedule.Task) *ledgerE2E {
	t.Helper()
	ctx := context.Background()
	h := newTestHub(t)
	f := &fakeAPNs{gone: map[string]bool{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	p := newPusher(t.TempDir(), nil, func(format string, args ...any) {
		t.Logf(format, args...)
	})
	t.Cleanup(p.sends.Wait)
	store := newGradingStore()
	p.store = store
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	p.direct = apns.NewWithKey(apnsConfig{KeyID: "K", TeamID: "T", Topic: "app.example"}, key)
	p.direct.Base = srv.URL
	h.push = p
	p.quiesce = &h.quiesce
	p.revoked = h.isDeviceRevoked
	p.hubID = h.hubID
	p.onZeroAccepted = h.pushZeroAccepted
	p.web.quiesce = &h.quiesce
	p.web.revoked = h.isDeviceRevoked

	n := newAssistantNode(t, h)
	n.m.info.Home = "/home/me"
	n.m.mu.Lock()
	n.m.online = true
	n.m.sessions = []proto.Session{
		{SessionID: "main-conv", Launcher: "claude", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/me/.persona/assistant"},
		{SessionID: "side-conv", Launcher: "claude", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/me/.persona/assistant"},
		{SessionID: "sub-conv", Launcher: "claude", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/me/.persona/assistant"},
		{SessionID: "brief-conv", Launcher: "claude", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/me/.persona/assistant"},
	}
	n.m.mu.Unlock()
	n.mu.Lock()
	n.known["main-conv"], n.known["side-conv"], n.known["sub-conv"], n.known["brief-conv"] = true, true, true, true
	n.mu.Unlock()

	st := &platformtest.MemStore{}
	if err := st.PutSetting(ctx, "assistant", assistant.Settings{MachineID: "server", Main: "main-conv", Timezone: "UTC"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant.tasks", tasks); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "model_config.assistant", map[string]any{"revision": 1, "binding": assistantwire.ModelBinding{Provider: "launcher.claude"}}); err != nil {
		t.Fatal(err)
	}
	fx := &ledgerE2E{t: t, h: h, st: st, node: n, apns: f, outbox: &ledgerOutboxStore{}}
	fx.att = fx.connect()
	return fx
}

func (fx *ledgerE2E) addPhone() {
	fx.t.Helper()
	if err := fx.h.push.register(Device{DeviceID: "phone", Name: "phone", APNSToken: "tok-phone", Topic: "app.example"}); err != nil {
		fx.t.Fatal(err)
	}
	if err := fx.h.push.setPrefs("phone", NotifyPrefs{Input: true, Done: DoneAlways}); err != nil {
		fx.t.Fatal(err)
	}
}

func (fx *ledgerE2E) connect() *testAssistant {
	t, h := fx.t, fx.h
	if h.busStore() == nil {
		h.bus.idents = &memIdents{}
	}
	mux := http.NewServeMux()
	h.busRoutes(mux)
	if fx.server != nil {
		fx.server.Close()
	}
	fx.server = httptest.NewServer(mux)
	t.Cleanup(fx.server.Close)
	return dialAssistantWithStore(t, h, fx.server.URL, false, fx.st, func(o *assistant.BusOptions) {
		o.Outbox = fx.outbox
	})
}

func (fx *ledgerE2E) restartAssistant() {
	fx.t.Helper()
	old := fx.att
	old.stop()
	<-old.done
	if fx.server != nil {
		fx.server.Close()
	}
	h := fx.h
	if h.busStore() == nil {
		h.bus.idents = &memIdents{}
	}
	mux := http.NewServeMux()
	h.busRoutes(mux)
	fx.server = httptest.NewServer(mux)
	fx.t.Cleanup(fx.server.Close)
	fx.att = dialAssistantWithStore(fx.t, h, fx.server.URL, false, fx.st, func(o *assistant.BusOptions) {
		o.Outbox = fx.outbox
	})
}

func (fx *ledgerE2E) notify(session string, args map[string]any) (string, proto.ToolResult) {
	fx.t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		fx.t.Fatal(err)
	}
	res := fx.h.asst().Tool(context.Background(), assistantwire.ToolCall{Name: "notify_user", Arguments: raw, MachineID: "server", SessionID: session})
	text := ""
	for _, c := range res.Content {
		text += c.Text
	}
	return text, res
}

func (fx *ledgerE2E) setItems(items ...proto.Item) {
	fx.node.mu.Lock()
	defer fx.node.mu.Unlock()
	fx.node.items = slices.Clone(items)
}

func (fx *ledgerE2E) ledger() map[string]assistantwire.CardLedgerCount {
	t := fx.t
	var days map[string][]assistantwire.CardLedgerCount
	found, err := fx.st.Setting(context.Background(), "assistant.card_ledger", &days)
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		return map[string]assistantwire.CardLedgerCount{}
	}
	out := map[string]assistantwire.CardLedgerCount{}
	for _, rows := range days {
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

func (fx *ledgerE2E) requireLedger(source string, n, held, category int) {
	fx.t.Helper()
	got := fx.ledger()[source]
	if got.N != n || got.Held != held || (n+held > 0 && got.Category != category) {
		fx.t.Fatalf("ledger[%s] = %+v, want N=%d Held=%d Category=%d; full ledger=%+v", source, got, n, held, category, fx.ledger())
	}
}

func (fx *ledgerE2E) attempts() int {
	fx.apns.mu.Lock()
	defer fx.apns.mu.Unlock()
	return len(fx.apns.got)
}

func (fx *ledgerE2E) requireAPNs(n int) {
	fx.t.Helper()
	if n > 0 {
		fx.apns.calls(fx.t, n)
	}
	if got := fx.attempts(); got != n {
		fx.t.Fatalf("APNs calls = %d, want %d", got, n)
	}
}

func (fx *ledgerE2E) clearRings() {
	fx.h.mu.Lock()
	for c := range fx.h.clients {
		delete(fx.h.clients, c)
	}
	fx.h.rings.devices = map[string]*notifyRing{}
	fx.h.mu.Unlock()
}

func (fx *ledgerE2E) eventually(what string, cond func() bool) {
	fx.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	fx.t.Fatalf("timed out waiting for %s", what)
}

func TestNotifyLedgerRealHubBoundary(t *testing.T) {
	brief := schedule.Task{ID: "rt_brief", Title: "Morning briefing", Prompt: "Summarize my day", Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: true, EveryRunNotice: true, RunMachineID: "server", RunSessionID: "brief-conv"}
	brief.NoticeGrant = brief.NoticeBasis()
	fx := newLedgerE2E(t, brief, schedule.Task{
		ID: "rt_sub", Title: "Build watch", Prompt: "Watch the build", Repeat: schedule.RepeatInterval, EveryMinutes: 15,
		Enabled: true, Push: assistantwire.PushAsked, RunMachineID: "server", RunSessionID: "sub-conv",
	})

	// 1. Zero devices: a verified subscribed notify_user gets a real Hub receipt with devices=0/no_device and never
	// counts as pushed.
	text, res := fx.notify("sub-conv", map[string]any{"title": "Build still running", "body": "No device yet."})
	if res.IsError {
		t.Fatalf("notify_user zero devices: %s", text)
	}
	t.Logf("zero-device answer: %s", text)
	fx.requireLedger("notify_scheduled", 0, 0, 7)
	fx.requireAPNs(0)

	// 2. Filtered: a reachable device that muted the assistant filters the notice; no push is counted.
	if err := fx.h.push.setPrefs("muted", NotifyPrefs{Input: true, Done: DoneAlways, MutedManagers: []string{assistantwire.AssistantID}}); err != nil {
		t.Fatal(err)
	}
	ringConnect(t, fx.h, "muted", "ws_notify")
	text, res = fx.notify("sub-conv", map[string]any{"title": "Build filtered", "body": "Muted device."})
	if res.IsError {
		t.Fatalf("notify_user filtered: %s", text)
	}
	t.Logf("filtered answer: %s", text)
	fx.requireLedger("notify_scheduled", 0, 0, 7)
	fx.requireAPNs(0)
	fx.clearRings()

	// 3. Offline kept: a ws_notify device that is away keeps the notice; no device route took it yet, so no push count.
	tablet := ringConnect(t, fx.h, "tablet", "ws_notify")
	ringDisconnect(fx.h, tablet)
	text, res = fx.notify("sub-conv", map[string]any{"title": "Build kept", "body": "Offline device."})
	if res.IsError {
		t.Fatalf("notify_user offline kept: %s", text)
	}
	t.Logf("kept answer: %s", text)
	fx.requireLedger("notify_scheduled", 0, 0, 7)
	fx.requireAPNs(0)
	// Clearing rings also drops the kept event so later delivered notifications only hit the phone.
	fx.clearRings()

	// 3b. NotifyReply and NotifyDecide with zero devices: the Hub's real RPC receipts must carry an explicit devices=0
	// (not the old-Hub nil-Devices compatibility branch), so Assistant ledger settlement counts neither as pushed.
	now := time.Now().UTC()
	zeroReply := assistantwire.Notification{
		ID: "ntf_reply_zero_replay", Kind: assistantwire.NotifyReply, Subtitle: "server", Title: "Agent", Body: "Which branch?",
		DeviceID: "server", SessionID: "side-conv", Level: assistantwire.LevelP0, RelatedKey: "reply:zero:1",
	}
	zeroDecide := assistantwire.Notification{
		ID: "ntf_decide_zero_replay", Kind: assistantwire.NotifyDecide, Subtitle: "server", Title: "Decision", Body: "Pick the release plan",
		DeviceID: "server", SessionID: "main-conv", Level: assistantwire.LevelP0,
		RelatedKey: assistantwire.TodoPushKey("td_zero_replay", assistantwire.TodoPushDecide),
		Todo:       &assistantwire.NotifyTodo{ID: "td_zero_replay", AskedAt: now, Recommend: "Option A"},
	}
	if err := fx.st.PutSetting(context.Background(), "assistant.card_ledger_pending", map[string]map[string]any{
		zeroReply.ID:  {"source": "agent_reply", "owner": "side-conv", "at": now},
		zeroDecide.ID: {"source": "decision_direction", "owner": "main-conv", "at": now},
	}); err != nil {
		t.Fatal(err)
	}
	fx.outbox.seed(zeroReply)
	fx.outbox.seed(zeroDecide)
	fx.restartAssistant()
	fx.eventually("zero-device reply/decide outbox replay to settle", func() bool {
		var pending map[string]json.RawMessage
		_, _ = fx.st.Setting(context.Background(), "assistant.card_ledger_pending", &pending)
		return len(pending) == 0 && fx.outbox.count() == 0
	})
	if r := fx.ledger()["agent_reply"]; r.N != 0 || r.Held != 0 {
		t.Fatalf("zero-device agent_reply ledger = %+v, want no count", r)
	}
	if r := fx.ledger()["decision_direction"]; r.N != 0 || r.Held != 0 {
		t.Fatalf("zero-device decision_direction ledger = %+v, want no count", r)
	}
	fx.requireAPNs(0)

	// 4. Unverified P0 + actions.P1=push: the manager marks the downgraded P0 and the Hub hard-holds it even when
	// grading would push P1. The real receipt reports held decision_gate and devices=0; the card is counted held,
	// not pushed, and no APNs request is made.
	fx.addPhone()
	base := parseGradingTestConfig(t, `{"version":1,"enabled":true,"actions":{"P1":"push"}}`, false)
	if err := writePushGradingBase(context.Background(), fx.h.push.store, base); err != nil {
		t.Fatal(err)
	}
	fx.h.push.invalidatePushGradingCache()
	text, res = fx.notify("main-conv", map[string]any{"title": "Model claims urgency", "body": "Unreferenced P0.", "push_level": "P0"})
	if res.IsError {
		t.Fatalf("notify_user unverified P0: %s", text)
	}
	t.Logf("unverified P0 answer: %s", text)
	fx.requireLedger("notify_user", 0, 1, 0)
	fx.requireAPNs(0)

	// 5. Verified scheduled briefing: restore P1=hold and verify the live scheduled turn's notify_user keeps its
	// grading exemption and reaches the phone once, recorded under notify_scheduled category 7.
	hold := parseGradingTestConfig(t, `{"version":1,"enabled":true,"actions":{"P1":"hold"}}`, false)
	if err := writePushGradingBase(context.Background(), fx.h.push.store, hold); err != nil {
		t.Fatal(err)
	}
	fx.h.push.invalidatePushGradingCache()
	sess, err := runNow(t, fx.h, "rt_brief")
	if err != nil {
		t.Fatalf("run briefing: %v", err)
	}
	if sess.SessionID == "" {
		t.Fatal("briefing run returned no session")
	}
	fx.setItems(proto.Item{Role: "user", Kind: proto.KindText, TS: time.Now(),
		Text: prompts.MessageSourceText(brief.Prompt, schedule.TaskMessageSource(brief))})
	text, res = fx.notify(sess.SessionID, map[string]any{"title": "Briefing ready", "body": "Your morning report is ready.", "push_level": "P1"})
	if res.IsError {
		t.Fatalf("notify_user briefing: %s", text)
	}
	t.Logf("briefing answer: %s", text)
	if !strings.Contains(text, "push_grading=scheduled_briefing") {
		t.Fatalf("briefing answer = %q, want push_grading=scheduled_briefing exemption", text)
	}
	fx.requireLedger("notify_scheduled", 1, 0, 7)
	fx.requireAPNs(1)

	// 6. Verified owner_quote: the owner's recent words authorize one notice as a category-7 subscribed push; reusing
	// the same quote is rejected and counted held instead of pushed.
	const quoteText = "Tell me when the build passes"
	fx.setItems(proto.Item{
		Seq: 1, Role: "user", Kind: proto.KindText, Text: quoteText, TS: time.Now().UTC().Add(-2 * time.Minute),
	})
	text, res = fx.notify("side-conv", map[string]any{"title": "Build passed", "body": "Release build passed.", "owner_quote": quoteText})
	if res.IsError {
		t.Fatalf("notify_user owner_quote: %s", text)
	}
	t.Logf("owner_quote answer: %s", text)
	fx.requireLedger("notify_owner_asked", 1, 0, 7)
	fx.requireAPNs(2)
	text, res = fx.notify("side-conv", map[string]any{"title": "Build passed again", "body": "Duplicate quote.", "owner_quote": quoteText})
	if res.IsError {
		t.Fatalf("notify_user reused owner_quote: %s", text)
	}
	t.Logf("owner_quote reused answer: %s", text)
	fx.requireLedger("notify_owner_asked", 1, 0, 7)
	fx.requireLedger("notify_user", 0, 2, 0)
	fx.requireAPNs(2)

	// 7. NotifyReply and NotifyDecide through the real manager.outbox -> Hub receipt -> Assistant ledger path:
	// queue both, restart the assistant with pending identities seeded, and verify both settle once as delivered cards.
	reply := assistantwire.Notification{
		ID: "ntf_reply_replay", Kind: assistantwire.NotifyReply, Subtitle: "server", Title: "Agent", Body: "Which branch?",
		DeviceID: "server", SessionID: "side-conv", Level: assistantwire.LevelP0, RelatedKey: "reply:replay:1",
	}
	decide := assistantwire.Notification{
		ID: "ntf_decide_replay", Kind: assistantwire.NotifyDecide, Subtitle: "server", Title: "Decision", Body: "Pick the release plan",
		DeviceID: "server", SessionID: "main-conv", Level: assistantwire.LevelP0,
		RelatedKey: assistantwire.TodoPushKey("td_replay", assistantwire.TodoPushDecide),
		Todo:       &assistantwire.NotifyTodo{ID: "td_replay", AskedAt: now, Recommend: "Option A"},
	}
	pendingSeed := map[string]map[string]any{
		reply.ID:  {"source": "agent_reply", "owner": "side-conv", "at": now},
		decide.ID: {"source": "decision_direction", "owner": "main-conv", "at": now},
	}
	if err := fx.st.PutSetting(context.Background(), "assistant.card_ledger_pending", pendingSeed); err != nil {
		t.Fatal(err)
	}
	fx.outbox.seed(reply)
	fx.outbox.seed(decide)
	fx.restartAssistant()
	fx.eventually("outbox replay to settle reply and decision", func() bool {
		l := fx.ledger()
		return l["agent_reply"].N == 1 && l["decision_direction"].N == 1 && fx.outbox.count() == 0
	})
	if r := fx.ledger()["agent_reply"]; r.N != 1 || r.Held != 0 || r.Category != 0 {
		t.Fatalf("agent_reply ledger = %+v, want N=1 category 0", r)
	}
	if r := fx.ledger()["decision_direction"]; r.N != 1 || r.Held != 0 || r.Category != 1 {
		t.Fatalf("decision_direction ledger = %+v, want N=1 category 1", r)
	}
	fx.requireAPNs(4)
	var pending map[string]json.RawMessage
	if found, err := fx.st.Setting(context.Background(), "assistant.card_ledger_pending", &pending); err != nil || found && len(pending) != 0 {
		t.Fatalf("pending after outbox settlement found=%v len=%d err=%v, want empty", found, len(pending), err)
	}
	var settled map[string]time.Time
	if found, err := fx.st.Setting(context.Background(), "assistant.card_ledger_settled", &settled); err != nil || !found || len(settled) < 2 {
		t.Fatalf("settled tombstones found=%v len=%d err=%v, want reply and decision", found, len(settled), err)
	}
	for _, id := range []string{reply.ID, decide.ID} {
		if _, ok := settled[id]; !ok {
			t.Fatalf("settled tombstones %v miss %s", settled, id)
		}
	}

	// 8. Duplicate ID replay: re-queue the exact same IDs and restart; the Hub returns the cached receipt and the
	// Assistant's settled tombstones keep the ledger counts and APNs attempts unchanged.
	fx.outbox.seed(reply)
	fx.outbox.seed(decide)
	fx.restartAssistant()
	fx.eventually("duplicate outbox replay to drain", func() bool { return fx.outbox.count() == 0 })
	if r := fx.ledger()["agent_reply"]; r.N != 1 || r.Held != 0 || r.Category != 0 {
		t.Fatalf("after duplicate replay agent_reply ledger = %+v, want N=1 category 0", r)
	}
	if r := fx.ledger()["decision_direction"]; r.N != 1 || r.Held != 0 || r.Category != 1 {
		t.Fatalf("after duplicate replay decision_direction ledger = %+v, want N=1 category 1", r)
	}
	fx.requireAPNs(4)
}
