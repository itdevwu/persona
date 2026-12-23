package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/larkxdm"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// dmWorld is a visitorWorld served over the bus whose private-chat visitors (model_config larkx.guest) run on the
// built-in agy runtime, which picks its own session ids; turn is what the extension manager hands over for request of
// the visitor sender, and session is the full session larkx's book holds for them.
type dmWorld struct {
	*visitorWorld
	peer *rpc.Peer
}

// newDMWorld serves it over the settings whose keys fail to read or save as the *toggled answered says.
func newDMWorld(t *testing.T, keys ...string) (dmWorld, *toggled) {
	t.Helper()
	w := newVisitorWorld(t)
	w.hub.fleetTestHub.mu.Lock()
	w.hub.launchers["server"] = append(w.hub.launchers["server"], proto.Launcher{Name: proto.HostAgy, Source: proto.HostAgy, Agent: "agy", Assistant: true, BuiltinCompanion: true,
		PermissionModes: proto.PermissionModeSetOf("default", "bypassPermissions")})
	w.hub.fleetTestHub.mu.Unlock()
	must(t, w.db.PutSetting(t.Context(), models.ModelRecordKey(models.PurposeLarkxGuest),
		models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher." + proto.HostAgy}}))
	book := &toggled{DB: w.db, keys: keys}
	return dmWorld{w, w.overBusOn(book)}, book
}

func (w dmWorld) turn(sender, request, mode string) error {
	var out map[string]any
	return w.peer.Call(w.t.Context(), assistantwire.MethodLarkxDMGuest, assistantwire.LarkxDMGuestTurn{RequestID: assistantwire.LarkxDMRequestID(request),
		MessageID: assistantwire.LarkxDMRequestID(request), ChatID: assistantwire.LarkxDMRequestChatID("oc_" + sender), SenderID: assistantwire.LarkxDMSenderID(sender),
		Question: "How is the project?", Mode: mode, Review: "rules", FullSession: true, ExpiresAt: time.Now().Add(time.Hour)}, &out)
}

func (w dmWorld) session(sender string) string {
	w.t.Helper()
	var book map[string]struct {
		SessionID string `json:"session_id"`
	}
	_, err := w.db.Setting(w.t.Context(), "assistant.larkx_dm_sessions", &book)
	must(w.t, err)
	return book[sender+"/oc_"+sender].SessionID
}

// A private-chat visitor's full session starts on the built-in agy runtime (#34993 refused it for its kind): the
// session the runtime answers with is the visitor's, kept under the id the hub gave the start, with the visitor's tools
// alone and the reply back to their chat, also after a restart. An answer naming a session the hub knew before the
// start (the owner's) is refused, with nothing kept, bound or stopped, and the visitor's chat is told so.
func TestVisitorFullSessionStartsOnARuntimeThatPicksItsID(t *testing.T) {
	w, _ := newDMWorld(t)
	given, launcher := "", ""
	w.hub.vmu.Lock()
	w.hub.pick = func(id string) string { given = id; return "agy-visitor" }
	w.hub.vmu.Unlock()
	w.hub.on(func(method, _ string) { launcher = method }, nil)
	if err := w.turn("ou_agy", "req_agy_1", "auto"); err != nil {
		t.Fatalf("a visitor's full session on agy: %v", err)
	}
	w.hub.on(nil, nil)
	if launcher != assistant.DeviceAssistantSend || given == "" || w.session("ou_agy") != "agy-visitor" || w.keptStart("agy-visitor") != given {
		t.Fatalf("started by %q as %q, bound to %q, kept %q", launcher, given, w.session("ou_agy"), w.keptStart("agy-visitor"))
	}
	w.hub.settle()
	c := w.on("the visitor's agy session", "agy-visitor", true)
	w.hub.vmu.Lock()
	sent := w.hub.sent
	w.hub.vmu.Unlock()
	if !slices.Contains(c.Tools(), "larkx_guest_reply") || slices.Contains(c.Tools(), "mail_list") || !refusedMail(w.visitorWorld, c) {
		t.Errorf("the visitor's agy session has the tools %v", c.Tools())
	}
	if out, refused := c.Call("larkx_guest_reply", `{"request_id":"req_agy_1","text":"It is on track."}`); refused {
		t.Errorf("the visitor's agy session could not reply: %s", out)
	}
	w.hub.vmu.Lock()
	replied := w.hub.sent - sent
	w.hub.vmu.Unlock()
	if replied != 1 {
		t.Errorf("the visitor was sent %d replies", replied)
	}

	// The runtime answers another visitor's start with the owner's own Agent.
	w.answersUnder(w.ownAgent)
	stopped := len(w.stoppedNow())
	err := w.turn("ou_other", "req_other_1", "auto")
	var refusal *rpc.Error
	if !errors.As(err, &refusal) || refusal.Code != "guest_start_refused" ||
		refusal.Message != i18n.T("en", "assistant-feishu.larkx_dm_start_refused_answer") || strings.Contains(refusal.Message, w.ownAgent) {
		t.Errorf("a visitor's start answered under the owner's Agent: %v", err)
	}
	if w.keptStart(w.ownAgent) != "" || w.session("ou_other") == w.ownAgent || len(w.stoppedNow()) != stopped || !ranMail(w.on("the owner's Agent", w.ownAgent, false)) {
		t.Errorf("the owner's Agent went to the visitor: kept %q, bound to %q, stopped %v", w.keptStart(w.ownAgent), w.session("ou_other"), w.stoppedNow())
	}
	w.answersUnder("")
	w.bus, w.devices = nil, nil
	w.restart(w.db)
	if c := w.on("the visitor's agy session after a restart", "agy-visitor", true); !refusedMail(w.visitorWorld, c) {
		t.Errorf("%s ran mail_list", c.Who)
	}
	if !ranMail(w.on("the owner's Agent after a restart", w.ownAgent, false)) {
		t.Error("the owner's Agent lost mail_list after a restart")
	}
}

// A private-chat visitor's full session that is still refused says why, in words for the visitor (the owner's language,
// no computer or error named), under the code the chat's extension shows: the computer's sessions cannot be read, whose
// conversation it is cannot be noted, or its record cannot be saved. Nothing is started, and the same request goes
// through once it can be. In shadow mode, where nothing is sent to the visitor, it stays the owner's own error.
func TestVisitorFullSessionRefusalsReachTheirChat(t *testing.T) {
	for _, c := range []struct{ name, text, key string }{ // key: what cannot be saved ("" none: the computer's list is not whole)
		{"the computer's sessions cannot be read", "sessions", ""},
		{"its origin cannot be noted", "record", "assistant.origins"},
		{"its start cannot be kept", "record", "assistant.larkx_dm_visitor_starts"},
		{"its request cannot be saved", "record", "assistant.larkx_dm_sessions"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, book := newDMWorld(t, c.key)
			broken := func(on bool) {
				book.unsaved.Store(on)
				w.hub.fleetTestHub.mu.Lock()
				defer w.hub.fleetTestHub.mu.Unlock()
				w.hub.whole["server"] = !on || c.key != ""
			}
			var started atomic.Int32
			w.hub.on(func(string, string) { started.Add(1) }, nil)
			broken(true)
			shadow := w.turn("ou_shadow", "req_shadow", "shadow")
			err := w.turn("ou_told", "req_1", "auto")
			broken(false)
			var told, owners *rpc.Error
			if !errors.As(err, &told) || told.Code != "guest_start_refused" || told.Message != i18n.T("en", "assistant-feishu.larkx_dm_start_refused_"+c.text) || started.Load() != 0 {
				t.Errorf("the visitor is told %v (%d started)", err, started.Load())
			}
			if !errors.As(shadow, &owners) || owners.Code == "guest_start_refused" {
				t.Errorf("in shadow mode: %v", shadow)
			}
			if err := w.turn("ou_told", "req_1", "auto"); err != nil || started.Load() != 1 {
				t.Errorf("the same request once it can be: %v (%d started)", err, started.Load())
			}
		})
	}
}

// While the guests' records cannot be read, whose tree the owner's to-do is in cannot be told, so its Agent is refused
// with nothing started, Codex as any other; a retry once they read starts it, the owner's.
func TestStartsOfUnknownTreesWait(t *testing.T) {
	w := newVisitorWorld(t)
	down := &toggled{DB: w.db, keys: []string{"assistant.guests"}}
	w.restart(down)
	out, refused := w.on("the owner's Lark chat", w.chat, true).Call("task_plan", `{"tasks":[{"title":"owner-codex","prompt":"Read the report","machine":"server",`+
		`"cwd":"/home/u/work/owner-codex","launcher":"codex","role":"worker","why":"the repository is there","goal":"the report is read",`+
		`"done_when":["the report is summarised"],"owner_step":"irreversible"}]}`)
	plan := ""
	for _, word := range strings.Fields(out) {
		if word = strings.Trim(word, ".,;:()"); strings.HasPrefix(word, "plan_") {
			plan = word
		}
	}
	if refused || plan == "" {
		t.Fatalf("task_plan: %s", out)
	}
	w.restart(down)
	before := len(w.hub.agentStarts())
	todo := func() (id, failed string) {
		todos, err := w.db.ListTodos(t.Context())
		must(t, err)
		for _, row := range todos {
			if row.Title == "owner-codex" {
				id, failed = row.ID, row.StartError
			}
		}
		return id, failed
	}
	down.down.Store(true)
	w.serve("POST", "/api/v1/task-plans/"+plan+"/start", nil)
	if !pollGuidedUntil(time.Minute, func() bool { _, failed := todo(); return failed != "" }) || len(w.hub.agentStarts()) != before {
		t.Fatalf("the owner's codex task was started (%d starts) or never refused", len(w.hub.agentStarts())-before)
	}
	id, failed := todo()
	if !strings.Contains(failed, larkxdm.ErrOwnershipUnavailable.Message) {
		t.Errorf("refused %q", failed)
	}
	down.down.Store(false)
	w.restart(w.db)
	w.serve("POST", "/api/v1/todos/"+id+"/retry", nil)
	if !pollGuidedUntil(time.Minute, func() bool { return len(w.hub.agentStarts()) > before }) {
		_, failed = todo()
		t.Fatalf("the owner's codex task did not start once they read: %q", failed)
	}
	if agent := w.hub.last("server"); w.keptStart(agent) != "" || !ranMail(w.on("the owner's Agent", agent, false)) {
		t.Errorf("the owner's Agent %s is kept as %q, or lost mail_list", agent, w.keptStart(agent))
	}
}

// A visitor's Agent on a runtime that picks its own id, whose start's answer is lost, while the owner starts one by hand
// on the same launcher in the same folder: the owner's is not taken for the visitor's, and keeps mail_list. The owner's
// own start in the same place still finds its session.
func TestVisitorStartsOnAnyRuntimeWhoseAnswerIsLostTakeNoOtherSession(t *testing.T) {
	w := newVisitorWorld(t)
	for _, c := range []struct {
		who, session, hand string
		adopts             bool
	}{{"full session", w.full, "owner-codex-by-hand", false}, {"owner", "owner-main", "owner-codex-lost", true}} {
		dir := "/home/u/work/lost-by-" + c.session
		before := len(w.hub.agentStarts())
		w.hub.vmu.Lock()
		w.hub.pick = func(id string) string { return "slow-" + id } // listed only later
		w.hub.vmu.Unlock()
		w.hub.on(func(string, string) {
			w.hub.list("server", proto.Session{SessionID: c.hand, MachineID: "server", Cwd: dir, Agent: "codex", Launcher: "codex",
				Status: proto.StatusWorking, UpdatedAt: time.Now(), StartedByPersona: true})
		}, func(string, string) error { return context.DeadlineExceeded })
		out, _ := w.on(c.who, c.session, true).Call("agent_start", `{"machine":"server","launcher":"codex","cwd":"`+dir+`","prompt":"build it"}`)
		w.hub.on(nil, nil)
		w.picking(false)
		if len(w.hub.agentStarts()) == before {
			t.Fatalf("%s's Codex start was not sent: %s", c.who, out)
		}
		if strings.Contains(out, c.hand) != c.adopts || w.boundToVisitor(c.hand) || w.keptStart(c.hand) != "" {
			t.Errorf("%s's lost start: took %s %v, bound to the visitor %v, kept %q: %s", c.who, c.hand, strings.Contains(out, c.hand), w.boundToVisitor(c.hand), w.keptStart(c.hand), out)
		}
		if !ranMail(w.on("owner", c.hand, false)) {
			t.Errorf("the owner's %s lost mail_list", c.hand)
		}
	}
}

// A visitor's Codex App start that failed once the app had made the chat (created) leaves a chat that is the visitor's:
// it is kept as theirs and never reads the owner's mail, also after a restart. The owner's own keeps it.
func TestVisitorChatsLeftByAFailedStartAreTheirs(t *testing.T) {
	const chat = "01a19a00-0000-7000-8000-000000000a01"
	for _, visitor := range []bool{true, false} {
		w := newVisitorWorld(t)
		session, root := "owner-main", ""
		if visitor {
			session, root = w.full, w.full
		}
		w.hub.on(nil, func(method, _ string) error {
			if method != assistant.DeviceSessionStart {
				return nil
			}
			w.hub.list("server", w.agentRow(chat))
			return &rpc.Error{Code: "desktop_start_incomplete", Message: "The desktop session was created, but the first message did not complete.",
				Data: json.RawMessage(`{"delivered":"unknown","created":true,"session_id":"` + chat + `","first_message_delivered":"unknown"}`)}
		})
		out, refused := w.on("the starter", session, true).Call("agent_start", `{"machine":"server","launcher":"codex","cwd":"/home/u/work/left","prompt":"build it"}`)
		w.hub.on(nil, nil)
		if len(w.hub.agentStarts()) == 0 || !refused || !strings.Contains(out, "first message did not complete") {
			t.Fatalf("visitor %v: the start: %s", visitor, out)
		}
		for range 2 {
			if ran := ranMail(w.on("the chat it left", chat, false)); ran == visitor || w.keptStart(chat) != root {
				t.Errorf("visitor %v: the chat left ran mail_list %v, kept as %q", visitor, ran, w.keptStart(chat))
			}
			w.restart(w.db)
		}
	}
}

// The thread an app's first message begins from a visitor's waiting Codex is the visitor's: it never reads the owner's
// mail, also after a restart, and no owner's start is noted. The owner's own waiting Codex begins the owner's.
func TestThreadsOfAVisitorsWaitingCodexAreTheirs(t *testing.T) {
	w := newVisitorWorld(t)
	peer := w.overBus()
	for row, thread := range map[string]string{w.agent: "01a19a00-0000-7000-8000-000000000b01", w.ownAgent: "01a19a00-0000-7000-8000-000000000b02"} {
		var f assistantwire.AgentForksResult
		w.waitingCodex(row, thread)
		must(t, peer.Call(t.Context(), assistantwire.MethodAgentForks, map[string]any{"machine_id": "server", "session_id": row, "start": "first-" + row, "first_message": true}, &f))
		w.told(peer, assistantwire.EventStartEnded, map[string]any{"machine_id": "server", "ok": true, "start": "first-" + row, "result": map[string]any{"session_id": thread}})
		w.hub.list("server", proto.Session{SessionID: thread, MachineID: "server", Cwd: "/home/u/work/codex", Agent: "codex", Launcher: "codex",
			Status: proto.StatusIdle, UpdatedAt: w.at, StartedByPersona: true})
	}
	for range 2 {
		if !refusedMail(w, w.on("the visitor's thread", "01a19a00-0000-7000-8000-000000000b01", false)) {
			t.Error("the visitor's thread ran mail_list")
		}
		if !ranMail(w.on("the owner's thread", "01a19a00-0000-7000-8000-000000000b02", false)) {
			t.Error("the owner's thread lost mail_list")
		}
		w.restart(w.db)
	}
}

// asks is what session's computer is answered when the session lists its tools and calls mail_list: the tools' names, and
// whether mail_list ran. visitor: its node keeps it as a visitor's.
func (w *visitorWorld) asks(session string, visitor bool) (tools []string, ran bool) {
	w.t.Helper()
	for method, params := range map[string]map[string]any{assistantwire.NodeMCPTools: {}, "mcp.call": {"name": "mail_list", "args": map[string]any{}}} {
		params["session_id"], params["assistant"], params["guest"] = session, true, false
		if visitor {
			params["visitor"] = true
		}
		raw, err := json.Marshal(params)
		must(w.t, err)
		out, _, err := w.s.NodeRequest(w.t.Context(), "server", method, raw)
		must(w.t, err)
		if reply, ok := out.(map[string]any); ok {
			listed, _ := reply["tools"].([]proto.Tool)
			for _, tool := range listed {
				tools = append(tools, tool.Name)
			}
		} else {
			ran = !out.(proto.ToolResult).IsError
		}
	}
	return tools, ran
}

// notVisitors are the tools listed that a visitor's conversation may not have.
func notVisitors(tools []string) []string {
	return slices.DeleteFunc(slices.Clone(tools), func(name string) bool { return larkxdm.VisitorAllows(name, true) })
}

// While a visitor's conversation starts on a runtime that picks its own id, its tool requests come under the id the hub
// gave the start (its computer sends them so) and get a visitor's tools, its reply tool among them; one under the picked
// id, which the hub does not know yet, gets nothing of the owner's once its computer says it is a visitor's. That holds
// too when the start's answer is lost, also after a restart. An owner's session on that computer meanwhile is the owner's.
func TestVisitorToolRequestsWhileTheirRuntimeStarts(t *testing.T) {
	w, _ := newDMWorld(t)
	for _, c := range []struct {
		sender string
		answer error
	}{{"ou_told", nil}, {"ou_lost", context.DeadlineExceeded}} {
		given, picked, during := "", "picked-for-"+c.sender, 0
		w.hub.vmu.Lock()
		w.hub.pick = func(id string) string { given = id; return picked }
		w.hub.vmu.Unlock()
		w.hub.on(func(method, _ string) {
			if method != assistant.DeviceAssistantSend {
				return
			}
			during++
			w.hub.vmu.Lock()
			id := given
			w.hub.vmu.Unlock()
			if id == "" {
				id = w.session(c.sender)
			}
			if tools, ran := w.asks(id, true); ran || !slices.Contains(tools, "larkx_guest_reply") || len(notVisitors(tools)) != 0 {
				t.Errorf("%s: under the given id %q while it starts: mail_list ran %v, tools %v", c.sender, id, ran, tools)
			}
			if tools, ran := w.asks(picked, true); ran || len(notVisitors(tools)) != 0 {
				t.Errorf("%s: under the picked id while it starts: mail_list ran %v, tools %v", c.sender, ran, tools)
			}
			if _, ran := w.asks("owner-main", false); !ran {
				t.Errorf("%s: the owner's conversation lost mail_list while it starts", c.sender)
			}
		}, func(string, string) error { return c.answer })
		if err := w.turn(c.sender, "req_"+c.sender, "auto"); (err != nil) != (c.answer != nil) || during == 0 {
			t.Fatalf("%s: %v (asked during %d starts)", c.sender, err, during)
		}
		w.hub.on(nil, nil)
		w.picking(false)
	}
	w.bus, w.devices = nil, nil
	for range 2 {
		for _, picked := range []string{"picked-for-ou_told", "picked-for-ou_lost"} {
			if tools, ran := w.asks(picked, true); ran || len(notVisitors(tools)) != 0 {
				t.Errorf("%s after its start: mail_list ran %v, tools %v", picked, ran, tools)
			}
		}
		if _, ran := w.asks("owner-main", false); !ran {
			t.Error("the owner's conversation lost mail_list")
		}
		w.restart(w.db)
	}
}

// The tools a starting conversation is listed are told by its start: an id its runtime picked is taken for the only start
// under way on its computer. When that start is the owner's, a visitor's session the hub does not know yet, asking there
// at that moment, is still listed a visitor's tools alone; the owner's own is listed the owner's.
func TestVisitorListsNoToolsOfAnOwnersStartUnderWay(t *testing.T) {
	w := newVisitorWorld(t)
	asked := false
	w.hub.on(func(method, _ string) {
		if method != assistant.DeviceAssistantSend || asked {
			return
		}
		asked = true
		if tools, ran := w.asks("a-visitors-unknown-session", true); ran || len(notVisitors(tools)) != 0 {
			t.Errorf("the visitor's: mail_list ran %v, listed %v", ran, notVisitors(tools))
		}
		if tools, ran := w.asks("the-owners-new-session", false); !ran || !slices.Contains(tools, "home_terminal_read") {
			t.Errorf("the owner's: mail_list ran %v, listed %v", ran, tools)
		}
	}, nil)
	if _, err := w.s.Start(t.Context(), assistant.StartParams{Text: "look into it", MachineID: "server"}); err != nil || !asked {
		t.Fatalf("the owner's conversation: %v (asked %v)", err, asked)
	}
}

// oldRuntimes is the fleet's devices where every node isolates visitors but does not tell whose the tool requests of a
// session its runtime picked are, as one from before nodeproto.VisitorRuntimeTools.
type oldRuntimes struct{ busDevices }

func (oldRuntimes) NodeAnnounced(_, capability string) bool {
	return capability == nodeproto.StartSessionID || capability == nodeproto.VisitorIsolation
}

// On a computer whose node does not tell which session is a visitor's, no start of theirs runs but Claude Code's, which
// runs under the id the hub gives: another is refused with nothing sent, saying that computer needs an update, also in
// their chat. The owner's go on.
func TestVisitorRuntimeStartsNeedANodeThatTellsTheirSessions(t *testing.T) {
	w, _ := newDMWorld(t)
	devices := oldRuntimes{busDevices{stale410Devices{menuDevices{&fleetTestDevices{hub: w.hub.fleetTestHub}}}, w.hub}}
	w.peer = overBusWithDevices(w.visitorWorld, devices)
	err := w.turn("ou_old", "req_old_1", "auto") // on agy
	var refusal *rpc.Error
	if !errors.As(err, &refusal) || refusal.Code != assistantwire.CodeGuestStartRefused || refusal.Message != i18n.T("en", "assistant-feishu.larkx_dm_start_refused_outdated") {
		t.Errorf("a visitor's full session on agy: %v", err)
	}
	for _, c := range []struct {
		who, session, launcher string
		starts                 bool
	}{{"visitor", w.full, "codex", false}, {"visitor", w.full, "claude", true}, {"owner", "owner-main", "codex", true}} {
		before := len(w.hub.agentStarts())
		out, refused := w.on(c.who, c.session, true).Call("agent_start", `{"machine":"server","launcher":"`+c.launcher+`","cwd":"/home/u/work/old-`+c.who+c.launcher+`","prompt":"build it"}`)
		if sent := len(w.hub.agentStarts()) > before; sent != c.starts || refused == c.starts || !c.starts && !strings.Contains(out, "needs an update") {
			t.Errorf("%s's %s start: sent %v, refused %v: %s", c.who, c.launcher, sent, refused, out)
		}
	}
}

// A tool request whose computer says it is a visitor's but cannot name its session is never the owner's; nor is one of an
// older node, which names a visitor's Agent in a terminal for its tools' visibility alone. An owner's named so is theirs.
func TestVisitorToolRequestsWithoutASession(t *testing.T) {
	w := newVisitorWorld(t)
	call := func(params map[string]any) bool {
		params["name"], params["args"], params["session_id"], params["assistant"], params["guest"] = "mail_list", map[string]any{}, "", false, false
		raw, err := json.Marshal(params)
		must(t, err)
		out, _, err := w.s.NodeRequest(t.Context(), "server", "mcp.call", raw)
		must(t, err)
		return !out.(proto.ToolResult).IsError
	}
	for name, c := range map[string]struct {
		params map[string]any
		runs   bool
	}{
		"said to be a visitor's":             {map[string]any{"visitor": true}, false},
		"a visitor's Agent, an older node's": {map[string]any{"visibility_session_id": w.agent}, false},
		"the owner's Agent":                  {map[string]any{"visibility_session_id": w.ownAgent}, true},
		"nobody's":                           {map[string]any{}, true},
	} {
		if ran := call(c.params); ran != c.runs {
			t.Errorf("%s: mail_list ran %v", name, ran)
		}
	}
	raw, err := json.Marshal(map[string]any{"session_id": "", "assistant": false, "guest": false, "visitor": true})
	must(t, err)
	out, _, err := w.s.NodeRequest(t.Context(), "server", assistantwire.NodeMCPTools, raw)
	must(t, err)
	for _, tool := range out.(map[string]any)["tools"].([]proto.Tool) {
		if !larkxdm.VisitorAllows(tool.Name, false) {
			t.Errorf("listed %s", tool.Name)
		}
	}
}
