package sessionspatch_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/sessionspatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Which to-dos extensions may be told of goes with the list or by itself, and each time only when it changed.
func TestWhatExtensionsMayBeToldOfGoesWithTheListOrAlone(t *testing.T) {
	list := assistantwire.FleetSessions{MachineID: "box", Sessions: []proto.Session{{SessionID: "a"}, {SessionID: "b"}}, Muted: []string{"a"}}
	with := func(ids ...wireids.TodoID) assistantwire.FleetSessions {
		next := list
		next.TodosTold = ids
		return next
	}
	patch := func(event string, payload []byte, base int) assistantwire.FleetSessionsPatch {
		t.Helper()
		var p assistantwire.FleetSessionsPatch
		if err := json.Unmarshal(payload, &p); err != nil || event != assistantwire.EventFleetSessionsPatch || p.Base == nil || *p.Base != base ||
			p.MachineID != "box" || p.Order != nil || p.Muted != nil {
			t.Fatalf("a patch on %d: %q %s, %v", base, event, payload, err)
		}
		return p
	}
	var h sessionspatch.History
	if event, _, whole := h.Retell("box", []wireids.TodoID{"t1"}); event != "" || !whole {
		t.Fatalf("a hub that has no list yet was sent %q, and is to be told one: %v", event, whole)
	}
	event, payload := h.Prepare(with("t1", "t2"), true)
	whole, _ := json.Marshal(with("t1", "t2"))
	if event != assistantwire.EventFleetSessions || string(payload) != string(whole) {
		t.Fatalf("the first list goes whole, as it encodes: %q\n got %s\nwant %s", event, payload, whole)
	}
	if event, _ := h.Prepare(with("t1", "t2"), true); event != "" {
		t.Fatalf("the same again was sent: %q", event)
	}
	if event, _, whole := h.Retell("box", []wireids.TodoID{"t1", "t2"}); event != "" || whole {
		t.Fatalf("the same to-dos again were sent: %q, %v", event, whole)
	}
	event, payload, again := h.Retell("box", nil)
	if p := patch(event, payload, 0); again || p.TodosTold == nil || len(*p.TodosTold) != 0 || len(p.Rows) != 0 || !strings.Contains(string(payload), `"todos_told":[]`) {
		t.Fatalf("none may be told of now: %s", payload)
	}
	if event, _ := h.Prepare(with(), true); event != "" {
		t.Fatalf("the list did not change since, and was sent: %q", event)
	}
	next := with("t2")
	next.Sessions = []proto.Session{{SessionID: "a"}, {SessionID: "b", Title: "new"}}
	event, payload = h.Prepare(next, true)
	if p := patch(event, payload, 1); p.TodosTold == nil || !slices.Equal(*p.TodosTold, []wireids.TodoID{"t2"}) || len(p.Rows) != 1 {
		t.Fatalf("a changed row and a to-do that may be told of: %s", payload)
	}
	next.Sessions = []proto.Session{{SessionID: "a"}, {SessionID: "b", Title: "newer"}}
	event, payload = h.Prepare(next, true)
	if p := patch(event, payload, 2); p.TodosTold != nil {
		t.Fatalf("a changed row alone says the to-dos again: %s", payload)
	}
	h.Forget("box")
	if event, _, whole := h.Retell("box", nil); event != "" || !whole {
		t.Fatalf("a list the hub may not have: %q, and is to be told whole: %v", event, whole)
	}
	// One no patch can follow, as with an id twice, still names what it named.
	next.Sessions = []proto.Session{{SessionID: "a"}, {SessionID: "a"}}
	if event, _ := h.Prepare(next, true); event != assistantwire.EventFleetSessions {
		t.Fatalf("not sent whole: %q", event)
	}
	if event, _, whole := h.Retell("box", nil); event != "" || !whole {
		t.Fatalf("a to-do of a list no patch can follow is taken back: %q, whole %v", event, whole)
	}
	if event, _, whole := h.Retell("box", []wireids.TodoID{"t2"}); event != "" || whole {
		t.Fatalf("the same to-dos of it again: %q, whole %v", event, whole)
	}
}

// A hub that takes no patches does not read them: a change of them alone does not send it the whole list again.
func TestAnOlderHubIsNotSentWhatExtensionsMayBeToldOf(t *testing.T) {
	var h sessionspatch.History
	list := assistantwire.FleetSessions{MachineID: "box", Sessions: []proto.Session{{SessionID: "a"}}, TodosTold: []wireids.TodoID{"t1"}}
	if event, payload := h.Prepare(list, false); event != assistantwire.EventFleetSessions || strings.Contains(string(payload), "todos_told") {
		t.Fatalf("%q %s", event, payload)
	}
	list.TodosTold = nil
	if event, _ := h.Prepare(list, false); event != "" {
		t.Fatalf("the same rows were sent again: %q", event)
	}
	if event, _, _ := h.Retell("box", []wireids.TodoID{"t2"}); event != "" {
		t.Fatalf("an older hub was sent a patch: %q", event)
	}
}

// A message the hub did not get leaves it to be told the whole list, which the next one then is.
func TestTellAgainAfterAFailedWrite(t *testing.T) {
	var h sessionspatch.History
	list := assistantwire.FleetSessions{MachineID: "box", Sessions: []proto.Session{{SessionID: "a"}}, TodosTold: []wireids.TodoID{"t1"}}
	h.Prepare(list, true)
	var sent []string
	fails := errors.New("the connection is gone")
	tell := func(event string, _ any) error { sent = append(sent, event); return fails }
	if h.TellAgain("box", nil, false, tell) || len(sent) != 0 {
		t.Fatalf("an older hub was told %v", sent)
	}
	if !h.TellAgain("box", nil, true, tell) || len(sent) != 1 {
		t.Fatalf("a write that failed: %v", sent)
	}
	list.TodosTold = nil
	if event, _ := h.Prepare(list, true); event != assistantwire.EventFleetSessions {
		t.Fatalf("the next list is %q, want whole", event)
	}
	if fails = nil; h.TellAgain("box", []wireids.TodoID{"t1"}, true, tell) || len(sent) != 2 || h.TellAgain("box", []wireids.TodoID{"t1"}, true, tell) || len(sent) != 2 {
		t.Fatalf("told once: %v", sent)
	}
}
