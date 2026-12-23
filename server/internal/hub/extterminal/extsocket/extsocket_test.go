package extsocket_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/extterminal/extsocket"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

type fakeWorld struct {
	owners     map[string]string
	sessions   map[[2]string]proto.Session
	subscribed map[[2]string]bool
}

func (w fakeWorld) newState(manager string, scopes []string, spacesHidden bool) extsocket.State {
	return extsocket.New(manager, scopes, spacesHidden,
		func(machine string) string { return w.owners[machine] },
		func(machine, sid string) (bool, bool) {
			s, ok := w.sessions[[2]string{machine, sid}]
			return ok, ok && sessionlist.SpaceSession(&s)
		},
		func(machine, sid string) bool { return w.subscribed[[2]string{machine, sid}] }, nil)
}

// TestExtensionSocketFramesAreProjected: an extension's socket sees its own manager's machines and visible
// conversations only, never a hidden space's conversation or a private card, only subscribed conversations' events,
// and the live_calls message only with agents.control. Everything else is dropped.
func TestExtensionSocketFramesAreProjected(t *testing.T) {
	w := fakeWorld{
		owners: map[string]string{"mb": "assistant", "other": "m-other"},
		sessions: map[[2]string]proto.Session{
			{"mb", "b1"}: {MachineID: "mb", SessionID: "b1", Title: "B-SESSION", Cwd: "/work"},
			{"mb", "bh"}: {MachineID: "mb", SessionID: "bh", Title: "HEALTH-SESSION", Cwd: "/home/me/.persona/health", Space: "health"},
		},
		subscribed: map[[2]string]bool{{"mb", "b1"}: true},
	}
	s := w.newState("assistant", []string{extwire.ScopeAgentsRead, extwire.ScopeMachinesRead, extwire.ScopeAgentsControl}, true)
	frame := func(raw string) []byte { return s.Frame([]byte(raw)) }
	if got := frame(`{"type":"hello","locale":"en","hub_id":"h1","endpoints":[],"features":[]}`); got == nil {
		t.Fatal("hello dropped")
	} else {
		var out map[string]any
		_ = json.Unmarshal(got, &out)
		if out["locale"] != "en" || out["hub_id"] != "h1" || out["endpoints"] != nil || out["features"] != nil {
			t.Fatalf("hello projection: %s", got)
		}
	}
	if got := frame(`{"type":"machines","machines":[{"id":"mb","name":"mb","manager":"assistant"},{"id":"other","name":"other","manager":"m-other"}]}`); got == nil || !containsMachine(got, "mb") || containsMachine(got, "other") {
		t.Fatalf("machines projection: %s", got)
	}
	if got := frame(`{"type":"sessions","machine_id":"mb","sessions":[{"machine_id":"mb","session_id":"b1","title":"B-SESSION"},{"machine_id":"mb","session_id":"bh","title":"HEALTH-SESSION","space":"health"}]}`); got == nil || !containsSession(got, "b1") || containsSession(got, "bh") {
		t.Fatalf("sessions projection: %s", got)
	}
	if got := frame(`{"type":"items","machine_id":"mb","session_id":"b1","items":[]}`); got == nil {
		t.Fatal("a subscribed conversation's items dropped")
	}
	if got := frame(`{"type":"delta","machine_id":"mb","session_id":"b1","text":""}`); got == nil {
		t.Fatal("a subscribed conversation's delta dropped")
	}
	if got := frame(`{"type":"items","machine_id":"mb","session_id":"bh","items":[]}`); got != nil {
		t.Fatal("a hidden space's items reached the extension")
	}
	if got := frame(`{"type":"hook_event","machine_id":"mb","session_id":"b2","event":"Stop"}`); got != nil {
		t.Fatal("an unsubscribed conversation's event reached the extension")
	}
	if got := frame(`{"type":"hook_event","machine_id":"mb","session_id":"b1","event":"Stop"}`); got == nil {
		t.Fatal("a subscribed conversation's hook_event dropped")
	}
	if got := frame(`{"type":"interaction","interaction":{"id":"ix_ok","machine_id":"mb","session_id":"b1","cwd":"/work","manager":"assistant"}}`); got == nil {
		t.Fatal("a visible card dropped")
	}
	if got := frame(`{"type":"interaction","interaction":{"id":"ix_private","machine_id":"mb","session_id":"b1","cwd":"/work","private":true,"manager":"assistant"}}`); got != nil {
		t.Fatal("a private card reached the extension")
	}
	if got := frame(`{"type":"interaction","interaction":{"id":"ix_other","machine_id":"mb","session_id":"b1","cwd":"/work","manager":"m-other"}}`); got != nil {
		t.Fatal("another manager's card reached the extension")
	}
	if got := frame(`{"type":"live_calls","end":["voice-1"]}`); got == nil {
		t.Fatal("live_calls dropped with agents.control")
	}
	noReport := w.newState("assistant", []string{extwire.ScopeAgentsRead}, true)
	if got := noReport.Frame([]byte(`{"type":"live_calls","end":["voice-1"]}`)); got != nil {
		t.Fatal("live_calls reached an extension without agents.control")
	}
	if got := frame(`{"type":"todos","todos":[]}`); got != nil {
		t.Fatal("an unrelated event reached the extension")
	}
	if !extsocket.Command("subscribe") || !extsocket.Command("unsubscribe") || !extsocket.Command("ping") || extsocket.Command("terminal_input") {
		t.Fatal("extension socket command allowlist")
	}
}

// TestExtensionSocketForwardsOnlySeenInteractionResolutions: a resolution reaches an extension's socket only for a
// card it previously received (its manager's, not private, not in a hidden space), and carries only type, id and
// created_at, never the answers, reason or answerer.
func TestExtensionSocketForwardsOnlySeenInteractionResolutions(t *testing.T) {
	s := fakeWorld{}.newState("assistant", []string{extwire.ScopeAgentsRead}, true)
	frame := func(raw string) []byte { return s.Frame([]byte(raw)) }
	resolved := func(id string) string {
		return `{"type":"interaction_resolved","id":"` + id + `","created_at":"2026-12-03T09:00:00Z","answers":{"q":"a"},"reason":"answered","answered_by":"assistant","answer_delivery":"pending"}`
	}
	for _, raw := range []string{
		`{"type":"interaction","interaction":{"id":"ix_private","machine_id":"mb","session_id":"b1","cwd":"/work","private":true,"manager":"assistant"}}`,
		`{"type":"interaction","interaction":{"id":"ix_other","machine_id":"mb","session_id":"b1","cwd":"/work","manager":"m-other"}}`,
	} {
		if got := frame(raw); got != nil {
			t.Fatalf("card not visible to the extension was forwarded: %s", got)
		}
	}
	if got := frame(resolved("ix_private")); got != nil {
		t.Fatalf("a private card's resolution reached the extension: %s", got)
	}
	if got := frame(resolved("ix_other")); got != nil {
		t.Fatalf("another manager's card resolution reached the extension: %s", got)
	}
	if got := frame(resolved("ix_never")); got != nil {
		t.Fatalf("a resolution of a card never received reached the extension: %s", got)
	}
	if got := frame(`{"type":"interaction","interaction":{"id":"ix_ok","machine_id":"mb","session_id":"b1","cwd":"/work","manager":"assistant"}}`); got == nil {
		t.Fatal("a visible card dropped")
	}
	got := frame(resolved("ix_ok"))
	if got == nil {
		t.Fatal("a visible card's resolution dropped")
	}
	var out map[string]any
	if json.Unmarshal(got, &out) != nil {
		t.Fatalf("resolution is not JSON: %s", got)
	}
	if out["type"] != "interaction_resolved" || out["id"] != "ix_ok" || out["created_at"] != "2026-12-03T09:00:00Z" {
		t.Fatalf("resolution lost type, id or created_at: %s", got)
	}
	for _, key := range []string{"answers", "reason", "answered_by", "answer_delivery"} {
		if _, ok := out[key]; ok {
			t.Fatalf("resolution leaked %q: %s", key, got)
		}
	}
	if len(out) != 3 {
		t.Fatalf("resolution carries fields beyond type, id and created_at: %s", got)
	}
	if got := frame(resolved("ix_ok")); got != nil {
		t.Fatalf("a repeated resolution of a card already withdrawn reached the extension: %s", got)
	}
}

func containsMachine(data []byte, id string) bool {
	var ev proto.MachinesEvent
	if json.Unmarshal(data, &ev) != nil {
		return false
	}
	for _, m := range ev.Machines {
		if m.ID == id {
			return true
		}
	}
	return false
}

func containsSession(data []byte, id string) bool {
	var ev proto.SessionsEvent
	if json.Unmarshal(data, &ev) != nil {
		return false
	}
	for _, s := range ev.Sessions {
		if s.SessionID == id {
			return true
		}
	}
	return false
}

func TestExtensionSocketSessionsFrameManagerIsolation(t *testing.T) {
	w := fakeWorld{
		owners: map[string]string{"mb": "assistant", "other": "m-other"},
	}
	s := w.newState("assistant", []string{extwire.ScopeAgentsRead, extwire.ScopeMachinesRead}, true)

	// Frames scoped to another manager's machine_id must be dropped rather than leaking its machine_id with an empty sessions slice.
	for _, raw := range []string{
		`{"type":"sessions","machine_id":"other","sessions":[{"machine_id":"other","session_id":"o1","title":"OTHER"}]}`,
		`{"type":"sessions","machine_id":"other","sessions":[]}`,
	} {
		if got := s.Frame([]byte(raw)); got != nil {
			t.Fatalf("other manager's sessions frame reached extension: %s", got)
		}
	}

	// Rows omitting per-row machine_id inherit the envelope machine_id for ownership checks while space filtering still applies.
	got := s.Frame([]byte(`{"type":"sessions","machine_id":"mb","sessions":[{"session_id":"b1","title":"B-SESSION"},{"session_id":"bh","title":"HEALTH-SESSION","space":"health"}]}`))
	if got == nil || !containsSession(got, "b1") || containsSession(got, "bh") {
		t.Fatalf("envelope-scoped own sessions frame projection = %s", got)
	}
}

// onlyTold names the to-dos in it.
type onlyTold map[string]bool

func (o onlyTold) ToldRow(_ string, row proto.Session) (proto.Session, bool) {
	if row.Todo == nil || o[row.Todo.ID] {
		return row, false
	}
	row.Todo = nil
	return row, true
}

func (o onlyTold) ToldCard(ix proto.Interaction) (proto.Interaction, bool) {
	if ix.TodoID == "" || o[ix.TodoID.String()] {
		return ix, false
	}
	ix.TodoID = ""
	return ix, true
}

func (o onlyTold) ToldItems(items []proto.Item) ([]proto.Item, bool) {
	return sessioncache.ToldItems(items, func(id string) bool { return o[id] })
}

// A frame about to-dos the extension may be told of is the one the apps get, byte for byte. Of any other it says nothing.
func TestExtensionSocketFramesNameTheTodosItMayBeToldOf(t *testing.T) {
	w := fakeWorld{owners: map[string]string{"mb": "assistant"}, sessions: map[[2]string]proto.Session{{"mb", "s1"}: {MachineID: "mb", SessionID: "s1", Cwd: "/work"}},
		subscribed: map[[2]string]bool{{"mb", "s1"}: true}}
	frames := map[string]string{
		"a list":       `{"type":"sessions", "machine_id":"mb","sessions":[{"machine_id":"mb","session_id":"s1","cwd":"/work","todo":{"id":"todo_a1","title":"Count the chairs"}}]}`,
		"a card":       `{"event_seq":7, "type":"interaction", "interaction":{"id":"ix1","machine_id":"mb","session_id":"s1","cwd":"/work","kind":"question","summary":"Now?","todo_id":"todo_a1"}}`,
		"a transcript": `{"type":"items", "machine_id":"mb","session_id":"s1","items":[{"id":"1","role":"user","kind":"text","injected":{"kind":"task_notice","todo_id":"todo_a1","line":"Done"}},{"id":"2","role":"assistant","kind":"text","text":"ok"}]}`,
	}
	for name, frame := range frames {
		read := func(told extsocket.TodosTold) string {
			s := extsocket.New("assistant", []string{extwire.ScopeAgentsRead}, true, func(machine string) string { return w.owners[machine] },
				func(machine, sid string) (bool, bool) { _, ok := w.sessions[[2]string{machine, sid}]; return ok, false },
				func(machine, sid string) bool { return w.subscribed[[2]string{machine, sid}] }, told)
			return string(s.Frame([]byte(frame)))
		}
		if got := read(onlyTold{"todo_a1": true}); got != frame {
			t.Errorf("%s about a to-do it may be told of:\n got %s\nwant %s", name, got, frame)
		}
		if got := read(nil); got != frame {
			t.Errorf("%s to an extension told of every to-do: %s", name, got)
		}
		if got := read(onlyTold{}); got == "" || strings.Contains(got, "todo_a1") || strings.Contains(got, "chairs") || !strings.Contains(got, `"s1"`) {
			t.Errorf("%s about a to-do it may not be told of: %s", name, got)
		} else if strings.Contains(frame, `"event_seq":7`) != strings.Contains(got, `"event_seq":7`) {
			t.Errorf("%s without its place among the events, where a socket that comes back goes on: %s", name, got)
		}
	}
}
