package integration_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// What a group visitor's guest runs on, asked as the extension manager asks (feishu.guest over the bus, its params as
// JSON), and what the assistant's computer is then told.

const (
	groupReply = "bot_group_reply"
	groupBook  = "bots.feishu.guest_convs"
)

type groupGuestWorld struct {
	*visitorWorld
	peer *rpc.Peer
	mu   sync.Mutex
	logs []string
	ends []string // feishu.guest_end's params
	sent []string // the sessions a later question went into
	turn int
	// thread is the one asked in last ("" om_1).
	thread string
}

// announcedDevices are computers whose nodes announce these capabilities.
type announcedDevices struct {
	assistant.Devices
	caps []string
}

func (d announcedDevices) NodeAnnounced(_, capability string) bool {
	return slices.Contains(d.caps, capability)
}

// announcing starts the assistant over the bus with computers that announce caps.
func (w *groupGuestWorld) announcing(caps ...string) {
	w.nodes = func(d assistant.Devices) assistant.Devices { return announcedDevices{d, caps} }
	w.peer = w.overBus()
}

func newGroupGuestWorld(t *testing.T) *groupGuestWorld {
	t.Helper()
	if !larkhost.InBuild(moduleswitch.Set{}) {
		t.Skip("the lark module is not in this build")
	}
	at := time.Now().UTC().Truncate(time.Second)
	w := &groupGuestWorld{visitorWorld: &visitorWorld{t: t, hub: newVisitorHub(at), db: moduleSettingsStore(t), ext: &platformtest.VisitorExt{}, at: at}}
	w.log = func(line string) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.logs = append(w.logs, line)
	}
	must(t, w.db.PutSetting(t.Context(), settings.ProfileKey, assistant.Settings{MachineID: "server"}))
	must(t, w.db.PutSetting(t.Context(), models.LaunchersManagedKey, []models.StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: "cc-group", Agent: "claude",
		BaseURL: "https://gateway.example", Models: []proto.ProviderModel{{ID: "claude-haiku-4-5"}, {ID: "claude-opus-4-5"}}}}}))
	w.hub.app(assistant.AppFeishu, assistant.FeishuStatusGet, func(json.RawMessage) (any, error) { return assistant.FeishuStatus{Ready: true}, nil })
	w.hub.app(assistant.AppFeishu, assistantwire.FeishuText, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	w.hub.app(assistant.AppFeishu, assistantwire.FeishuGuestEnd, func(p json.RawMessage) (any, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.ends = append(w.ends, string(p))
		return map[string]any{}, nil
	})
	w.hub.node(assistantwire.DeviceSessionSendOnce, func(p map[string]any) (any, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.sent = append(w.sent, fmt.Sprint(p["session_id"]))
		return map[string]any{}, nil
	})
	w.hub.recovery = map[string]assistantwire.LauncherRecovery{"server": {WaitSeconds: 1}}
	w.s = w.service(w.db)
	w.announcing(nodeproto.StartSessionID, nodeproto.GuestToolSession)
	return w
}

func (w *groupGuestWorld) configure(purpose, body string) {
	w.t.Helper()
	w.serve(http.MethodPut, "/api/v1/model-config/purposes/"+purpose, json.RawMessage(body))
}

// ask is one question in the group's thread, with fields over a turn that names nothing. It returns the assistant.send
// it started, nil when it started none, once the thread has its conversation, the question went into the one it had, or
// the turn ended.
func (w *groupGuestWorld) ask(fields string) map[string]any {
	w.t.Helper()
	w.turn++
	turn := map[string]any{"id": fmt.Sprintf("bg_%d", w.turn), "chat_id": "oc_a", "conversation": "om_1", "question": "what now",
		"tools": []string{}, "expires_at": time.Now().Add(time.Hour)}
	over := map[string]any{}
	must(w.t, json.Unmarshal([]byte(fields), &over))
	maps.Copy(turn, over)
	w.thread, _ = turn["conversation"].(string)
	before, was, done := len(w.started()), w.conversation(), w.outcomes()
	ctx, cancel := context.WithTimeout(w.t.Context(), 30*time.Second)
	defer cancel()
	for { // refused before anything is kept while the assistant's end of the bus is still coming up
		err := w.peer.Call(ctx, assistantwire.MethodFeishuGuest, turn, nil)
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			w.t.Fatalf("feishu.guest: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
	}
	for w.outcomes() == done && (w.conversation() == was || w.conversation() == "") {
		select {
		case <-ctx.Done():
			w.t.Fatalf("question %d came to nothing", w.turn)
		case <-time.After(5 * time.Millisecond):
		}
	}
	if got := w.started(); len(got) > before {
		return got[len(got)-1]
	}
	return nil
}

func (w *groupGuestWorld) outcomes() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.ends) + len(w.sent)
}

func (w *groupGuestWorld) mcp(method, session, name string) (string, bool) {
	w.t.Helper()
	raw, _ := json.Marshal(map[string]any{"session_id": session, "assistant": true, "guest": true, "name": name, "args": map[string]any{"text": "here"}})
	res, handled, err := w.s.NodeRequest(w.t.Context(), "server", method, raw)
	if err != nil || !handled {
		w.t.Fatalf("%s %s of %s: %v %v", method, name, session, handled, err)
	}
	out, _ := json.Marshal(res)
	var call proto.ToolResult
	_ = json.Unmarshal(out, &call)
	return string(out), call.IsError
}

// tools are the names session's list has.
func (w *groupGuestWorld) tools(session string) []string {
	w.t.Helper()
	raw, _ := w.mcp("mcp.tools", session, "")
	var list struct {
		Tools []proto.Tool `json:"tools"`
	}
	must(w.t, json.Unmarshal([]byte(raw), &list))
	names := []string{}
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// answered ends the turn as a posted reply does, so the thread takes the next question.
func (w *groupGuestWorld) answered() {
	w.t.Helper()
	if out, refused := w.mcp("mcp.call", w.conversation(), groupReply); refused {
		w.t.Fatalf("the reply of %s: %s", w.conversation(), out)
	}
}

// conversation is the session the thread is bound to, "" for none.
func (w *groupGuestWorld) conversation() string {
	w.t.Helper()
	var book map[string]struct {
		Session string `json:"session"`
	}
	_, err := w.db.Setting(w.t.Context(), groupBook, &book)
	must(w.t, err)
	return book["oc_a/"+cmp.Or(w.thread, "om_1")].Session
}

func (w *groupGuestWorld) started() []map[string]any {
	w.hub.vmu.Lock()
	defer w.hub.vmu.Unlock()
	return slices.Clone(w.hub.talks)
}

func (w *groupGuestWorld) logged(part string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.Count(strings.Join(w.logs, "\n"), part)
}

func (w *groupGuestWorld) ended() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.ends)
}

// purpose is a use as Model configuration shows it.
func (w *groupGuestWorld) purpose(id string) (p struct{ Name, Parent, Kind, Launch string }) {
	w.t.Helper()
	var list struct {
		Purposes []struct{ ID, Name, Parent, Kind, Launch string }
	}
	must(w.t, json.Unmarshal(w.serve(http.MethodGet, "/api/v1/model-config", nil), &list))
	for _, v := range list.Purposes {
		if v.ID == id {
			p.Name, p.Parent, p.Kind, p.Launch = v.Name, v.Parent, v.Kind, v.Launch
		}
	}
	return p
}

func modelOf(a map[string]any) string {
	return fmt.Sprintf("%v/%v/%v", a["launcher"], a["model"], a["effort"])
}

func expectModel(t *testing.T, what string, a map[string]any, launcher, model, effort string) {
	t.Helper()
	str := func(k string) string { s, _ := a[k].(string); return s }
	if a == nil || str("launcher") != launcher || str("model") != model || str("effort") != effort {
		t.Errorf("%s: ran on %s, want %s/%s/%s", what, modelOf(a), launcher, model, effort)
	}
}

const (
	assistantModel = `{"revision":0,"provider":"launcher.claude","model":"claude-sonnet-4-5","effort":"medium"}`
	mainModel      = `{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","effort":"high"}`
	guestModel     = `{"revision":0,"provider":"launcher.cc-group","model":"claude-haiku-4-5","effort":"low"}`
)

// The group's own model, then Group-chat visitors', then the proxy replies' launcher, then the conversation defaults;
// the main chat's is never used.
func TestGroupGuestModelPrecedence(t *testing.T) {
	const own = `{"launcher":"claude","model":"claude-opus-4-5","effort":"max","legacy_launcher":"codex"}`
	for _, c := range []struct {
		name, purpose, turn     string
		launcher, model, effort string
		hint                    int
	}{
		{"nothing set", "", `{}`, "claude", "claude-sonnet-4-5", "medium", 0},
		{"the proxy replies' launcher", "", `{"legacy_launcher":"cc-group"}`, "cc-group", "", "", 1},
		{"group.guest", guestModel, `{}`, "cc-group", "claude-haiku-4-5", "low", 0},
		{"group.guest over the proxy replies' launcher", guestModel, `{"legacy_launcher":"codex"}`, "cc-group", "claude-haiku-4-5", "low", 0},
		{"the group over everything", guestModel, own, "claude", "claude-opus-4-5", "max", 0},
		{"the group over the defaults", "", own, "claude", "claude-opus-4-5", "max", 0},
		{"only the group's effort", guestModel, `{"effort":"high","legacy_launcher":"codex"}`, "cc-group", "claude-haiku-4-5", "high", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newGroupGuestWorld(t)
			w.configure("assistant", assistantModel)
			w.configure("assistant.main", mainModel)
			if c.purpose != "" {
				w.configure("group.guest", c.purpose)
			}
			a := w.ask(c.turn)
			expectModel(t, c.name, a, c.launcher, c.model, c.effort)
			if got := w.logged("the proxy replies' launcher"); got != c.hint {
				t.Errorf("logged the migration hint %d times, want %d", got, c.hint)
			}
			if p := w.purpose("group.guest"); p.Name == "" || p.Parent != "assistant" || p.Kind != "launcher" || p.Launch != "headless" {
				t.Errorf("group.guest is %+v", p)
			}
		})
	}
}

// Another launcher starts from its own defaults, and another model without the effort chosen for the one before.
func TestGroupGuestOverrideClearsWhatItReplaces(t *testing.T) {
	for _, c := range []struct{ name, turn, launcher, model, effort string }{
		{"only a launcher", `{"launcher":"claude"}`, "claude", "", ""},
		{"a launcher and an effort", `{"launcher":"claude","effort":"high"}`, "claude", "", "high"},
		{"the same launcher", `{"launcher":"cc-group"}`, "cc-group", "claude-haiku-4-5", "low"},
		{"only a model", `{"model":"claude-opus-4-5"}`, "cc-group", "claude-opus-4-5", ""},
		{"the same model", `{"model":"claude-haiku-4-5"}`, "cc-group", "claude-haiku-4-5", "low"},
		{"a model and an effort", `{"model":"claude-opus-4-5","effort":"high"}`, "cc-group", "claude-opus-4-5", "high"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newGroupGuestWorld(t)
			w.configure("assistant", assistantModel)
			w.configure("group.guest", guestModel)
			expectModel(t, c.name, w.ask(c.turn), c.launcher, c.model, c.effort)
		})
	}
}

// pick makes the computer answer the starts under id, as Codex names its own threads.
func (w *groupGuestWorld) pick(id string) {
	w.hub.vmu.Lock()
	defer w.hub.vmu.Unlock()
	w.hub.pick = func(string) string { return id }
}

const noIsolation = "visitor session runs without isolation"

// A launcher without guest isolation runs a group visitor as it does a private-chat visitor's full session: allowed,
// with one warning in the log. Only the guest's own Persona tools are listed and run, under the id it was registered
// with and the one Codex gives it.
func TestGroupGuestRunsWithoutIsolationWithAWarning(t *testing.T) {
	w := newGroupGuestWorld(t)
	w.pick("codex-thread-1")
	a := w.ask(`{"launcher":"codex"}`)
	if a == nil || a["launcher"] != "codex" {
		t.Fatalf("a group visitor did not start on Codex: %v, ended %v", a, w.ended())
	}
	if a["guest"] != nil || a["public"] != true || a["guest_tool_session"] != a["new_session_id"] {
		t.Errorf("sent guest=%v public=%v guest_tool_session=%v of %v", a["guest"], a["public"], a["guest_tool_session"], a["new_session_id"])
	}
	if got := w.logged(noIsolation + ": runtime codex has none (session codex-thread-1)"); got != 1 || w.logged(noIsolation) != 1 {
		t.Errorf("warned %d times, %d of them of this session, want once", w.logged(noIsolation), got)
	}
	registered, _ := a["new_session_id"].(string)
	for _, id := range []string{registered, "codex-thread-1"} {
		if got := w.tools(id); !slices.Equal(got, []string{groupReply}) {
			t.Errorf("%s lists %v", id, got)
		}
		if out, refused := w.mcp("mcp.call", id, "agent_start"); !refused {
			t.Errorf("%s ran agent_start: %s", id, out)
		}
	}
	w.answered()
	if next := w.ask(`{"launcher":"codex"}`); next != nil {
		t.Errorf("the next question started another session: %v", next)
	}
	if got := w.logged(noIsolation); got != 1 {
		t.Errorf("a second question warned again: %d", got)
	}
}

// An answer that names a session the hub knew is not taken for the visitor's.
func TestGroupGuestWithoutIsolationTakesNoKnownSession(t *testing.T) {
	w := newGroupGuestWorld(t)
	w.hub.list("server", proto.Session{SessionID: "owner-1", MachineID: "server", Assistant: true, Agent: "codex", Launcher: "codex", Status: proto.StatusIdle})
	w.pick("owner-1")
	if a := w.ask(`{"launcher":"codex"}`); a == nil || a["launcher"] != "codex" || a["guest"] != nil {
		t.Fatalf("did not start on Codex as an ordinary conversation: %v", a)
	}
	if session := w.conversation(); session != "" {
		t.Errorf("the thread was bound to %s", session)
	}
	if got := w.logged(noIsolation); got != 0 || len(w.ended()) != 1 {
		t.Errorf("warned %d times, ended %v", got, w.ended())
	}
}

// stopped are the sessions the computers were asked to stop.
func (w *groupGuestWorld) stopped() []string {
	w.hub.vmu.Lock()
	defer w.hub.vmu.Unlock()
	return slices.Clone(w.hub.stopped)
}

// A computer whose node does not say it keeps Persona's tools to the registered guest's, or that cannot say, starts no
// unisolated visitor: its first tool list would be the owner's. The group gets the fixed sentence.
func TestGroupGuestWithoutIsolationNeedsTheNodesWord(t *testing.T) {
	for _, silent := range []bool{false, true} {
		t.Run(fmt.Sprintf("cannot say=%v", silent), func(t *testing.T) {
			w := newGroupGuestWorld(t)
			if w.announcing(nodeproto.StartSessionID); silent {
				w.nodes = nil
				w.peer = w.overBus()
			}
			if a := w.ask(`{"launcher":"codex"}`); a != nil {
				t.Errorf("started %v", a)
			}
			if ends := w.ended(); len(ends) != 1 || ends[0] != `{"guest":"bg_1","outcome":"unavailable"}` {
				t.Errorf("the turn ended with %v", ends)
			}
			if a := w.ask(`{}`); a == nil || a["guest"] == nil {
				t.Errorf("an isolated guest did not start there: %v", a)
			}
		})
	}
}

// A session the start made but that cannot be told of, or kept as the visitor's, is stopped: it would go on with the
// visitor's words and the runtime's own tools. One that was there before is left alone.
func TestGroupGuestStopsASessionItCannotKeep(t *testing.T) {
	refused := func(t *testing.T, w *groupGuestWorld, id string, stop bool) {
		t.Helper()
		w.pick(id)
		if a := w.ask(`{"launcher":"codex","conversation":"om_2"}`); a == nil || a["launcher"] != "codex" {
			t.Fatalf("did not start on Codex: %v", a)
		}
		if ends := w.ended(); len(ends) != 1 || !strings.Contains(ends[0], `"outcome":"unavailable"`) {
			t.Errorf("ended %v", ends)
		}
		if got := w.stopped(); slices.Contains(got, id) != stop || len(got) > 1 {
			t.Errorf("stopped %v, want %s stopped: %v", got, id, stop)
		}
	}
	t.Run("cannot be told of", func(t *testing.T) {
		w := newGroupGuestWorld(t)
		w.hub.list("server", proto.Session{SessionID: "owner-switching", MachineID: "server", Assistant: true, Agent: "claude", Launcher: "claude",
			Status: proto.StatusIdle, SessionPending: &proto.SessionPending{PendingSwitch: &proto.PendingSwitch{Agent: "codex"}}})
		refused(t, w, "codex-untold", true)
	})
	t.Run("cannot be kept", func(t *testing.T) {
		w := newGroupGuestWorld(t)
		store := &platformtest.FailingSettings{DB: w.db}
		w.store = store
		w.announcing(nodeproto.GuestToolSession)
		w.hub.on(func(string, string) { store.Unwritable = []string{"assistant.guests"} }, nil)
		refused(t, w, "codex-unkept", true)
	})
	t.Run("the owner's", func(t *testing.T) {
		w := newGroupGuestWorld(t)
		w.hub.list("server", proto.Session{SessionID: "owner-1", MachineID: "server", Assistant: true, Agent: "codex", Launcher: "codex", Status: proto.StatusIdle})
		refused(t, w, "owner-1", false)
	})
	t.Run("another visitor's", func(t *testing.T) {
		w := newGroupGuestWorld(t)
		w.pick("codex-first")
		if w.ask(`{"launcher":"codex"}`); w.conversation() != "codex-first" {
			t.Fatalf("the first thread runs in %q", w.conversation())
		}
		refused(t, w, "codex-first", false)
	})
}

// A conversation a change retired does nothing more in the group: its tools may have been taken back, and the steps of
// its calls would show under the next question. That holds after a restart too.
func TestGroupGuestRetiredSessionCallsNoTool(t *testing.T) {
	w := newGroupGuestWorld(t)
	var steps int
	w.hub.app(assistant.AppFeishu, assistant.FeishuStatusGet, func(json.RawMessage) (any, error) {
		return assistant.FeishuStatus{Ready: true, Features: assistant.FeishuFeatures{TopicCot: true}}, nil
	})
	w.hub.app(assistant.AppFeishu, assistantwire.FeishuCotCreate, func(json.RawMessage) (any, error) {
		return map[string]any{"cot_id": "cot_1", "message_id": "om_cot"}, nil
	})
	w.hub.app(assistant.AppFeishu, assistantwire.FeishuCotAppend, func(json.RawMessage) (any, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		steps++
		return map[string]any{}, nil
	})
	shown := func() int {
		w.mu.Lock()
		defer w.mu.Unlock()
		return steps
	}
	w.announcing(nodeproto.GuestToolSession) // reads the status above
	w.ask(`{"tools":["lark_chats"]}`)
	first := w.conversation()
	if out, refused := w.mcp("mcp.call", first, "lark_chats"); refused || shown() == 0 {
		t.Fatalf("the tool it was given: %s, %d steps", out, shown())
	}
	w.answered()
	w.ask(`{"tools":[],"model":"claude-haiku-4-5"}`)
	if second := w.conversation(); second == "" || second == first {
		t.Fatalf("the thread runs in %q after the change", second)
	}
	for _, restarted := range []bool{false, true} {
		if restarted {
			w.restart(w.db)
		}
		before := shown()
		if out, refused := w.mcp("mcp.call", first, "lark_chats"); !refused {
			t.Errorf("restarted=%v: the retired session called the tool: %s", restarted, out)
		}
		if got := shown(); got != before {
			t.Errorf("restarted=%v: the retired session wrote %d steps under the next question", restarted, got-before)
		}
	}
}

// Claude Code keeps every strip: the guest's tools only, its own directory, the default permission mode, no warning.
func TestGroupGuestKeepsItsIsolation(t *testing.T) {
	w := newGroupGuestWorld(t)
	w.configure("group.guest", guestModel)
	a := w.ask(`{}`)
	expectModel(t, "an isolated guest", a, "cc-group", "claude-haiku-4-5", "low")
	guest, _ := a["guest"].(map[string]any)
	if tools, _ := guest["tools"].([]any); len(tools) != 1 || tools[0] != groupReply {
		t.Errorf("guest = %v", guest)
	}
	if a["permission_mode"] != "" || a["guest_tool_session"] != nil || a["public"] != nil {
		t.Errorf("permission_mode=%v guest_tool_session=%v public=%v", a["permission_mode"], a["guest_tool_session"], a["public"])
	}
	if got := w.logged(noIsolation); got != 0 {
		t.Errorf("warned %d times about an isolated guest", got)
	}
}

// What the group is to run on is not there: nothing runs instead, the turn ends as unavailable with no reason for the
// group, and the log has it.
func TestGroupGuestUnavailableFailsClosed(t *testing.T) {
	// A binding saved while its launcher or model was still there.
	saved := func(binding map[string]any) func(*groupGuestWorld) {
		return func(w *groupGuestWorld) {
			must(w.t, w.db.PutSetting(w.t.Context(), models.ModelRecordKey("group.guest"), map[string]any{"revision": 1, "binding": binding}))
		}
	}
	for _, c := range []struct {
		name, turn, log string
		lose            func(w *groupGuestWorld)
		sent            int
	}{
		{name: "the group's launcher", turn: `{"launcher":"gone-launcher"}`, log: "gone-launcher"},
		{name: "group.guest's launcher", turn: `{}`, log: "cc-away", lose: saved(map[string]any{"provider": "launcher.cc-away"})},
		{name: "the group's model", turn: `{"launcher":"cc-group","model":"claude-nope-9"}`, log: "claude-nope-9"},
		{name: "group.guest's model", turn: `{}`, log: "claude-nope-9", lose: saved(map[string]any{"provider": "launcher.cc-group", "model": "claude-nope-9"})},
		{name: "the computer", turn: `{}`, log: "server is out of quota", sent: 1, lose: func(w *groupGuestWorld) {
			w.hub.on(nil, func(string, string) error { return errors.New("server is out of quota") })
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newGroupGuestWorld(t)
			w.configure("assistant", assistantModel)
			if c.lose != nil {
				c.lose(w)
			}
			w.ask(c.turn)
			if got := w.started(); len(got) != c.sent {
				t.Errorf("started %v", got)
			}
			if ends := w.ended(); len(ends) != 1 || ends[0] != `{"guest":"bg_1","outcome":"unavailable"}` {
				t.Errorf("the turn ended with %v", ends)
			}
			if w.logged(c.log) == 0 {
				t.Errorf("the log does not say why")
			}
			if session := w.conversation(); session != "" {
				t.Errorf("the thread was bound to %s", session)
			}
		})
	}
}

// A change of what the group runs on retires the thread's conversation at the next question, wherever it is made; a
// change that comes to the same keeps it.
func TestGroupGuestModelChangeStartsAFreshSession(t *testing.T) {
	w := newGroupGuestWorld(t)
	w.configure("assistant", assistantModel)
	expectModel(t, "first", w.ask(`{}`), "claude", "claude-sonnet-4-5", "medium")
	first := w.conversation()
	w.answered()
	w.configure("assistant.main", mainModel)
	if a := w.ask(`{}`); a != nil {
		t.Fatalf("the main chat's model started a new conversation: %s", modelOf(a))
	}
	w.answered()
	if a := w.ask(`{"launcher":"claude","model":"claude-sonnet-4-5","effort":"medium"}`); a != nil {
		t.Fatalf("the same model, set for the group, started a new conversation: %s", modelOf(a))
	}
	w.answered()
	expectModel(t, "the group's model", w.ask(`{"model":"claude-haiku-4-5"}`), "claude", "claude-haiku-4-5", "")
	second := w.conversation()
	if second == first || second == "" {
		t.Fatalf("the thread kept session %s", first)
	}
	if out, refused := w.mcp("mcp.call", first, groupReply); !refused {
		t.Errorf("the retired session answered the new question: %s", out)
	}
	w.answered()
	w.configure("group.guest", `{"revision":0,"effort":"low"}`)
	expectModel(t, "group.guest's effort", w.ask(`{}`), "claude", "claude-sonnet-4-5", "low")
	w.answered()
	if a := w.ask(`{"scope_version":"kb-2"}`); a == nil {
		t.Error("a new scope version kept the conversation")
	}
}
