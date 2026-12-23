package larkxdm

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A visitor's start that failed after its app made the session (created) leaves that session kept as theirs, its error
// going on to the caller; one that names a session the hub knew is refused with nothing kept or named, and one that
// cannot be kept is stopped. An owner's failed start keeps nothing.
func TestVisitorStartsThatFailOnceTheirSessionIsMade(t *testing.T) {
	store := &flakyStore{testStore: &testStore{}}
	h := &stopHost{testHost: &testHost{store: store.testStore}, stopped: &[]string{}}
	s := &Service{newID: h.allocSessionID}
	s.Bind(storeHost{*h, store})
	known := func(id string) (bool, error) { return id == "owner-agent", nil }
	failed := func(root, data string) error {
		t.Helper()
		asked := &rpc.Error{Code: "desktop_start_incomplete", Message: "the first message did not go in", Data: json.RawMessage(data)}
		res, err := s.KeepAnswer(t.Context(), root, "mac", assistantwire.DeviceSessionStart, map[string]any{"session_id": "given"}, nil, asked, known)
		if err == nil || res != nil {
			t.Errorf("a failed start answered %s, %v", res, err)
		}
		if errors.Is(err, asked) {
			return nil
		}
		return err
	}
	kept := func(id, root string) {
		t.Helper()
		if r, err := s.VisitorKept(t.Context(), id); r != root || err != nil {
			t.Errorf("%s is kept as %q (%v), want %q", id, r, err, root)
		}
	}
	if err := failed("full", `{"created":true,"session_id":"made"}`); err != nil {
		t.Errorf("the start's own error did not go on: %v", err)
	}
	kept("made", "full")
	if err := failed("full", `{"session_id":"named-only"}`); err != nil {
		t.Errorf("an error naming a session it did not make: %v", err)
	}
	kept("named-only", "")
	var told *rpc.Error
	if err := failed("full", `{"created":true,"session_id":"owner-agent"}`); !errors.As(err, &told) || told.Data != nil {
		t.Errorf("a start that failed under the owner's session: %v", err)
	}
	kept("owner-agent", "")
	if err := failed("", `{"created":true,"session_id":"owners"}`); err != nil {
		t.Errorf("the owner's failed start: %v", err)
	}
	kept("owners", "")
	if len(*h.stopped) != 0 {
		t.Errorf("stopped %v", *h.stopped)
	}
	store.unsaved = true
	if err := failed("full", `{"created":true,"session_id":"unsaved"}`); err == nil || len(*h.stopped) != 1 || (*h.stopped)[0] != "mac/unsaved" {
		t.Errorf("a session that could not be kept: %v, stopped %v", err, *h.stopped)
	}
}

// The thread the first message to a visitor's waiting row begins is that visitor's, whoever sends the message: the hub
// for an app (agents.forks, then start_ended; the manager may restart in between) or this manager. No owner's start is
// noted. While whose row it is cannot be told, the thread is kept as come from it. The owner's row begins the owner's.
func TestThreadsBegunFromAVisitorsWaitingRow(t *testing.T) {
	h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
	var s *Service
	restart := func() {
		s = &Service{newID: h.allocSessionID}
		s.Bind(h)
	}
	restart()
	for _, way := range []string{"hub", "manager"} {
		for name, root := range map[string]string{"visitors": "full", "untold": Unsure, "owners": ""} {
			row := way + "-row-" + name
			thread := "thread-of-" + row
			if way == "hub" {
				start := assistantwire.StartKey("start-of-" + row)
				if forks := s.OwnerForks(assistantwire.AgentForksParams{SessionRef: assistantwire.SessionRef{MachineID: "mac", SessionID: row}, Start: start,
					FirstMessage: true}, root); forks != (root == "") {
					t.Errorf("agents.forks of %s: %v", row, forks)
				}
				restart()
				if under, err := s.starts.ownerUnderWay(h, "mac"); under != (root == "") || err != nil {
					t.Errorf("an owner's start is under way for %s: %v (%v)", row, under, err)
				}
				s.OwnerStartEnded(assistantwire.StartEnded{MachineID: "mac", OK: true, Start: start, Result: &assistantwire.AgentStartResult{SessionID: wireids.SessionID(thread)}})
			} else {
				_, err := s.FirstMessage("mac", assistantwire.DeviceSessionSend, map[string]any{"session_id": row},
					func(string, string) (proto.Session, bool) { return proto.Session{AwaitingFirstMessage: true}, true },
					func(string) string { return root },
					func() (json.RawMessage, error) {
						if under, _ := s.starts.ownerUnderWay(h, "mac"); under != (root == "") {
							t.Errorf("an owner's start is under way for %s: %v", row, under)
						}
						return json.RawMessage(`{"session":{"session_id":"` + thread + `"}}`), nil
					})
				if err != nil {
					t.Error(err)
				}
			}
			want := map[string]string{"visitors": "full", "untold": startedFrom + "mac/" + row}[name]
			if kept, err := s.VisitorKept(context.Background(), thread); kept != want || err != nil {
				t.Errorf("%s is kept as %q (%v), want %q", thread, kept, err, want)
			}
			if gave, _ := s.starts.gave(h, thread); gave != (root == "") {
				t.Errorf("%s is noted as an owner's start's: %v", thread, gave)
			}
		}
	}
	if len(s.starts.Firsts)+len(s.starts.Owners)+len(*h.stopped) != 0 {
		t.Errorf("left over: %v %v, stopped %v", s.starts.Firsts, s.starts.Owners, *h.stopped)
	}
}

// Two starts answered under one session id at once: one alone has it, the other is refused as answered under a session
// already known, with nothing stopped. So with two visitors' starts, and with a visitor's and an owner's.
func TestOneStartAloneHasTheSessionTwoAreAnsweredUnder(t *testing.T) {
	for _, second := range []string{"other-visitor", ""} {
		for round := range 50 {
			h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
			s := &Service{newID: h.allocSessionID}
			s.Bind(h)
			unknown := func(string) (bool, error) { return false, nil }
			start := func(root string) func() error {
				known := unknown
				if root == "" {
					_, answered, err := s.KeepStart(t.Context(), "", "", "mac", assistantwire.DeviceSessionStart, map[string]any{}, nil, nil)
					if err != nil {
						t.Fatal(err)
					}
					known = answered
				}
				return func() error {
					_, err := s.KeepAnswer(t.Context(), root, "mac", assistantwire.DeviceSessionStart, map[string]any{"session_id": "given-" + root}, json.RawMessage(`{"session":{"session_id":"shared"}}`), nil, known)
					return err
				}
			}
			answers, errs, gate := []func() error{start("visitor"), start(second)}, make([]error, 2), make(chan struct{})
			var wg sync.WaitGroup
			for i, answer := range answers {
				wg.Go(func() { <-gate; errs[i] = answer() })
			}
			close(gate)
			wg.Wait()
			kept, err := s.VisitorKept(t.Context(), "shared")
			if err != nil {
				t.Fatal(err)
			}
			if second == "" { // the visitor's meets the owner's under way (stopped, both refused), or answered (the owner's)
				if errs[0] == nil || kept != "" || errs[1] != nil && len(*h.stopped) != 1 {
					t.Fatalf("round %d, a visitor's and an owner's: %v, kept %q, stopped %v", round, errs, kept, *h.stopped)
				}
			} else if (errs[0] == nil) == (errs[1] == nil) || kept != map[bool]string{true: "visitor", false: second}[errs[0] == nil] || len(*h.stopped) != 0 {
				t.Fatalf("round %d, two visitors': %v, kept %q, stopped %v", round, errs, kept, *h.stopped)
			}
		}
	}
}
