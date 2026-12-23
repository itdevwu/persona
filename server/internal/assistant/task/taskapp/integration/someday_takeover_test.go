package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// A to-do the owner put off to Someday leaves it when a plan that takes it over is started (#39648), whether its Agent
// starts at once or has to wait. What the owner puts off after that stays put off.

// putOffHub is a manager over its own database, with a paint to-do and a fence to-do of the main conversation, and the
// hub it talks to.
func putOffHub(t *testing.T) (*db.DB, func() *assistant.Service, *startHub) {
	t.Helper()
	database := openIsolatedManagerDB(t)
	ctx, at := t.Context(), time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	if err := database.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	for _, row := range []db.TodoRow{
		{ID: "todo_paint", Title: "Buy the paint", Origin: "main0001", CreatedAt: at, UpdatedAt: at},
		{ID: "todo_fence", Title: "Repaint the fence", Origin: "main0001", CreatedAt: at, UpdatedAt: at},
	} {
		if err := database.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	hub := &startHub{reopenDeadlockHub: &reopenDeadlockHub{settleIntegrationHub: newSettleIntegrationHub(t, "")}}
	hub.setSessions("server", proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"})
	return database, func() *assistant.Service {
		s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return database }, Logf: safeTestLogf(t),
			Devices: &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}})
		t.Cleanup(s.Close)
		return s
	}, hub
}

func putOffEnv(t *testing.T) (*db.DB, func() *assistant.Service) {
	t.Helper()
	database, open, _ := putOffHub(t)
	return database, open
}

func putOff(t *testing.T, s *assistant.Service, id string, until *time.Time) {
	t.Helper()
	body := map[string]any{}
	if until != nil {
		body["until"] = until.Format(time.RFC3339)
	}
	if code, out := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/todos/"+id+"/someday", body); code != http.StatusOK {
		t.Fatalf("put %s off = %d: %s", id, code, out)
	}
}

// planOn plans work on the to-do as the main conversation does, and presses Start when the plan waits for it.
func planOn(t *testing.T, s *assistant.Service, on map[string]any) {
	t.Helper()
	task := map[string]any{"title": "Repaint the fence", "goal": "Repaint the fence", "prompt": "Repaint the fence", "role": "worker", "machine": "box",
		"cwd": "/code/app", "workspace": "none", "why": "repo lives on box", "done_when": []string{"it is green"}, "expect_minutes": 30}
	for k, v := range on {
		task[k] = v
	}
	out, err := runToolOn(t, s, "server", "main0001", "task_plan", map[string]any{"tasks": []map[string]any{task}})
	if err != nil {
		t.Fatalf("task_plan: %v (%s)", err, out)
	}
	if id := cleanupPlanID.FindString(out); id != "" {
		if code, body := resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+id+"/start", map[string]any{}); code != http.StatusOK && code != http.StatusConflict {
			t.Fatalf("start %s = %d: %s", id, code, body)
		}
	}
}

// fence is the to-do as stored, and as the app reads it.
func fence(t *testing.T, s *assistant.Service, database *db.DB) (state db.TodoStateRecord, someday *time.Time, served string) {
	t.Helper()
	row, err := database.GetTodo(t.Context(), "todo_fence")
	if err != nil {
		t.Fatal(err)
	}
	stored, err := database.ReadTodoState(t.Context(), "todo_fence")
	if err != nil {
		t.Fatal(err)
	}
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos/todo_fence", nil)
	var out struct {
		Todo struct {
			SomedayUntil *time.Time `json:"someday_until"`
		} `json:"todo"`
	}
	if code != http.StatusOK || json.Unmarshal(body, &out) != nil {
		t.Fatalf("read the fence = %d: %s", code, body)
	}
	if (out.Todo.SomedayUntil == nil) != (row.SomedayUntil == nil) {
		t.Fatalf("the app reads someday_until %v, the store has %v", out.Todo.SomedayUntil, row.SomedayUntil)
	}
	return stored.State, row.SomedayUntil, string(body)
}

func fenceAgents(t *testing.T, s *assistant.Service) int {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos/todo_fence", nil)
	var out struct {
		Todo struct {
			Agents []json.RawMessage `json:"agents"`
		} `json:"todo"`
	}
	if code != http.StatusOK || json.Unmarshal(body, &out) != nil {
		t.Fatalf("read the fence = %d: %s", code, body)
	}
	return len(out.Todo.Agents)
}

func TestStartedPlanTakesAPutOffTodoOutOfSomeday(t *testing.T) {
	in3 := time.Now().UTC().Add(72 * time.Hour).Truncate(time.Second)
	for _, tc := range []struct {
		name  string
		until *time.Time
		on    map[string]any
	}{
		{"todo_id with a date", &in3, map[string]any{"todo_id": "todo_fence"}},
		{"todo_id without a date", nil, map[string]any{"todo_id": "todo_fence"}},
		{"continues without a date", nil, map[string]any{"continues": "todo_fence", "continues_why": "Take it up again"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, open := putOffEnv(t)
			s := open()
			putOff(t, s, "todo_fence", tc.until)
			if state, mark, _ := fence(t, s, database); state.Lifecycle != "someday" || mark == nil {
				t.Fatalf("put off = %+v, %v", state, mark)
			}
			planOn(t, s, tc.on)
			waitUntil(t, "the Agent on the fence", func() bool { return fenceAgents(t, s) == 1 })
			if state, mark, body := fence(t, s, database); state.Lifecycle != "open" || state.ExecutionState != "running" || mark != nil {
				t.Fatalf("started = %+v, someday %v: %s", state, mark, body)
			}
		})
	}
}

func TestWaitingPlanTakesAPutOffTodoOutOfSomedayOnce(t *testing.T) {
	database, open := putOffEnv(t)
	s := open()
	// linked as the app does it: the store's row alone would leave out the edge the start waits for
	if code, out := resumeHTTPJSON(t, s, http.MethodPatch, "/api/v1/todos/todo_fence", map[string]any{"after": []string{"todo_paint"}}); code != http.StatusOK {
		t.Fatalf("link the fence to the paint = %d: %s", code, out)
	}
	putOff(t, s, "todo_fence", nil)
	planOn(t, s, map[string]any{"todo_id": "todo_fence"})
	waits := func(when string) {
		t.Helper()
		if plans, err := database.TaskPlansQueuedForTodo(t.Context(), "todo_fence"); err != nil || len(plans) != 1 || fenceAgents(t, s) != 0 {
			t.Fatalf("%s the start does not wait for the paint: %d queued plans, %v, %d Agents", when, len(plans), err, fenceAgents(t, s))
		}
	}
	waits("once planned,")
	state, mark, body := fence(t, s, database)
	if state.Lifecycle != "open" || state.ExecutionState != "queued" || mark != nil {
		t.Fatalf("waiting for the paint = %+v, someday %v: %s", state, mark, body)
	}

	// The owner puts it off again while it waits. Neither a restarted manager nor the start itself takes that back
	// (whether the start should still go ahead is #39660).
	putOff(t, s, "todo_fence", nil)
	s.Close()
	s = open()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	if state, mark, _ := fence(t, s, database); state.Lifecycle != "someday" || state.ExecutionState != "queued" || mark == nil {
		t.Fatalf("after a restart = %+v, someday %v", state, mark)
	}
	waits("after a restart")
	if code, out := resumeHTTPJSON(t, s, http.MethodPatch, "/api/v1/todos/todo_paint", map[string]any{"done": true}); code != http.StatusOK {
		t.Fatalf("finish the paint = %d: %s", code, out)
	}
	waitSettleUntil(t, "the queued start of the fence", 90*time.Second, func() bool { return fenceAgents(t, s) == 1 })
	if state, mark, _ := fence(t, s, database); mark == nil || state.Lifecycle != "someday" {
		t.Fatalf("the queued start took the owner's later mark: %+v, someday %v", state, mark)
	}
}
