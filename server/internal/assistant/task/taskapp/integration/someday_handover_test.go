package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A to-do the owner put off to Someday leaves it when somebody hands it to an Agent without a plan (#39661): an Agent
// that starts another one on it, the app's hand-over, or a link by hand. A link nobody asked for leaves the mark alone.

// startHub answers the start of an Agent through start while a test sets it: a nil answer goes on to the usual one. It
// makes any worktree it is asked for, and calls worktree first.
type startHub struct {
	*reopenDeadlockHub
	start    func() (json.RawMessage, error)
	worktree func()
}

func (h *startHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceSessionStart && h.start != nil {
		if raw, err := h.start(); raw != nil || err != nil {
			return raw, err
		}
	}
	switch p.Method {
	case assistantwire.DeviceWorktreePrepare:
		return json.Marshal(proto.WorktreePrepare{Path: "/code/worktrees"})
	case assistantwire.DeviceWorktreeCreate:
		h.worktree()
		return json.Marshal(proto.WorktreeCreateResult{Path: "/code/worktrees/fence", Branch: "fence"})
	}
	return h.reopenDeadlockHub.DeviceCall(ctx, p)
}

// worker is an Agent on box, in the list its computer sends.
func (h *startHub) worker(id, spawnedFrom string) proto.Session {
	sess := proto.Session{SessionID: id, MachineID: "box", Agent: "claude", Title: "Paint", Status: proto.StatusIdle, State: proto.StateIdle,
		Cwd: "/code/app", SpawnFrom: spawnedFrom, Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: time.Now().UTC(), Rev: 10}
	h.resumeFakeHub.mu.Lock()
	defer h.resumeFakeHub.mu.Unlock()
	h.resumeFakeHub.sessions["box"] = append(h.resumeFakeHub.sessions["box"], sess)
	return sess
}

func startOnFence(t *testing.T, s *assistant.Service, branch ...string) error {
	t.Helper()
	args := map[string]any{"machine": "box", "cwd": "/code/app", "prompt": "Repaint the fence", "todo_id": "todo_fence"}
	for _, name := range branch {
		args["worktree"] = map[string]any{"branch": name}
	}
	_, err := runToolOn(t, s, "server", "main0001", "agent_start", args)
	return err
}

func handToFence(t *testing.T, s *assistant.Service, sid string, started bool) {
	t.Helper()
	if _, err := s.TodoLink(t.Context(), assistant.TodoLinkParams{TodoID: "todo_fence", MachineID: "box", SessionID: sid, Cwd: "/code/app",
		Agent: "claude", Prompt: "Repaint the fence", Started: started}); err != nil {
		t.Fatalf("hand the fence over: %v", err)
	}
}

func linkByHand(t *testing.T, s *assistant.Service, method, sid string) {
	t.Helper()
	if code, out := resumeHTTPJSON(t, s, method, "/api/v1/todos/todo_fence/agents/box/"+sid, nil); code != http.StatusOK {
		t.Fatalf("%s the Agent = %d: %s", method, code, out)
	}
}

func wantFence(t *testing.T, s *assistant.Service, database *db.DB, when, lifecycle, execution string) {
	t.Helper()
	state, mark, body := fence(t, s, database)
	if state.Lifecycle != lifecycle || state.ExecutionState != execution || (mark != nil) != (lifecycle == "someday") {
		t.Fatalf("%s = %+v, someday %v; want %s and %s: %s", when, state, mark, lifecycle, execution, body)
	}
}

func TestHandingAPutOffTodoToAnAgentTakesItOutOfSomeday(t *testing.T) {
	in3 := time.Now().UTC().Add(72 * time.Hour).Truncate(time.Second)
	for _, tc := range []struct {
		name  string
		until *time.Time
		hand  func(*testing.T, *assistant.Service, *startHub)
	}{
		{"an Agent starts one on it, with a date", &in3, func(t *testing.T, s *assistant.Service, _ *startHub) {
			if err := startOnFence(t, s); err != nil {
				t.Fatal(err)
			}
		}},
		{"an Agent starts one on it, without a date", nil, func(t *testing.T, s *assistant.Service, _ *startHub) {
			if err := startOnFence(t, s); err != nil {
				t.Fatal(err)
			}
		}},
		{"the app starts one for it", nil, func(t *testing.T, s *assistant.Service, h *startHub) {
			handToFence(t, s, h.worker("painter1", "").SessionID, true)
		}},
		{"the app hands it to one that runs", &in3, func(t *testing.T, s *assistant.Service, h *startHub) {
			handToFence(t, s, h.worker("painter1", "").SessionID, false)
		}},
		{"a link by hand", nil, func(t *testing.T, s *assistant.Service, h *startHub) {
			linkByHand(t, s, http.MethodPut, h.worker("painter1", "").SessionID)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, open, hub := putOffHub(t)
			s := open()
			putOff(t, s, "todo_fence", tc.until)
			wantFence(t, s, database, "put off", "someday", "idle")
			tc.hand(t, s, hub)
			if n := fenceAgents(t, s); n != 1 {
				t.Fatalf("%d Agents on the fence, want 1", n)
			}
			wantFence(t, s, database, "handed over", "open", "running")
		})
	}
}

// A computer's list can link the new Agent, and so set the to-do to running, before the start's own answer is read.
func TestStartOnAPutOffTodoTakesItOutOfSomedayAfterItsComputerLinkedTheAgent(t *testing.T) {
	database, open, hub := putOffHub(t)
	s := open()
	putOff(t, s, "todo_fence", nil)
	hub.start = func() (json.RawMessage, error) {
		sess := hub.worker("painter1", "todo_fence@box/main0001")
		s.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "box", Connected: time.Now().UTC(), Sessions: []proto.Session{sess}})
		waitUntil(t, "the link by the computer's list", func() bool {
			state, _, _ := fence(t, s, database)
			return state.ExecutionState == "running"
		})
		wantFence(t, s, database, "linked by the list alone", "someday", "running")
		return json.Marshal(map[string]any{"session": sess, "session_id": sess.SessionID})
	}
	if err := startOnFence(t, s); err != nil {
		t.Fatal(err)
	}
	wantFence(t, s, database, "started", "open", "running")
}

func TestAPutOffTodoStaysInSomedayWhenNobodyHandedItOver(t *testing.T) {
	t.Run("the start failed", func(t *testing.T) {
		database, open, hub := putOffHub(t)
		s := open()
		putOff(t, s, "todo_fence", nil)
		hub.start = func() (json.RawMessage, error) {
			return nil, &rpc.Error{Code: "bad_request", Message: "no such directory"}
		}
		if err := startOnFence(t, s); err == nil {
			t.Fatal("the refused start went through")
		}
		if n := fenceAgents(t, s); n != 0 {
			t.Fatalf("%d Agents on the fence after a refused start", n)
		}
		wantFence(t, s, database, "after a refused start", "someday", "idle")
	})
	t.Run("put off while the Agent was starting", func(t *testing.T) {
		database, open, hub := putOffHub(t)
		s := open()
		hub.start = func() (json.RawMessage, error) { putOff(t, s, "todo_fence", nil); return nil, nil }
		if err := startOnFence(t, s); err != nil {
			t.Fatal(err)
		}
		wantFence(t, s, database, "put off during the start", "someday", "running")
	})
	t.Run("put off while the start was prepared", func(t *testing.T) {
		database, open, hub := putOffHub(t)
		s := open()
		made := false
		hub.worktree = func() { made = true; putOff(t, s, "todo_fence", nil) }
		if err := startOnFence(t, s, "fence"); err != nil {
			t.Fatal(err)
		}
		if !made {
			t.Fatal("the start made no worktree: nothing was put off")
		}
		wantFence(t, s, database, "put off before the start went out", "someday", "running")
	})
	t.Run("a link by the computer's list", func(t *testing.T) {
		database, open, hub := putOffHub(t)
		s := open()
		putOff(t, s, "todo_fence", nil)
		sess := hub.worker("painter1", "todo_fence@box/main0001")
		s.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "box", Connected: time.Now().UTC(), Sessions: []proto.Session{sess}})
		waitUntil(t, "the link by the computer's list", func() bool { return fenceAgents(t, s) == 1 })
		waitUntil(t, "the stored link", func() bool { state, _, _ := fence(t, s, database); return state.ExecutionState == "running" })
		wantFence(t, s, database, "linked by the list", "someday", "running")
	})
	t.Run("the same Agent linked by hand again", func(t *testing.T) {
		database, open, hub := putOffHub(t)
		s := open()
		sid := hub.worker("painter1", "").SessionID
		linkByHand(t, s, http.MethodPut, sid)
		putOff(t, s, "todo_fence", nil)
		linkByHand(t, s, http.MethodPut, sid)
		wantFence(t, s, database, "linked again", "someday", "running")
		// taken off and linked anew, it is handed over
		linkByHand(t, s, http.MethodDelete, sid)
		linkByHand(t, s, http.MethodPut, sid)
		wantFence(t, s, database, "linked anew", "open", "running")
	})
}
