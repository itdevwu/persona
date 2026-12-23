package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dbpools"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt/integration"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type startupPoolHub struct {
	webpublishadapt.HubClient
	cfg assistantwire.ArtifactBusConfig
}

func (startupPoolHub) Hello(context.Context) (assistantwire.Hello, error) {
	return assistantwire.Hello{Locale: "en"}, nil
}
func (startupPoolHub) DeviceCall(context.Context, assistantwire.DeviceCall) (json.RawMessage, error) {
	return json.RawMessage(`{"devices":[]}`), nil
}
func (startupPoolHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (startupPoolHub) AppCall(context.Context, assistantwire.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (startupPoolHub) NotifyRequest(context.Context, assistantwire.NotifyRequest) (assistantwire.NotifyResult, error) {
	return assistantwire.NotifyResult{OK: true}, nil
}
func (startupPoolHub) Broadcast(context.Context, assistantwire.Broadcast) {}
func (startupPoolHub) Snapshot(context.Context, assistantwire.Snapshot) (assistantwire.SnapshotResult, error) {
	return assistantwire.SnapshotResult{}, nil
}
func (startupPoolHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (startupPoolHub) Tell(string, any) error                                   { return nil }
func (h startupPoolHub) ArtifactsConfig(context.Context) (assistantwire.ArtifactBusConfig, error) {
	return h.cfg, nil
}

type startupQueryCounters struct {
	*repositorystore.Store
	taskPlan               atomic.Int64
	taskPlansByID          atomic.Int64
	taskPlansConv          atomic.Int64
	taskPlansMadeSince     atomic.Int64
	taskPlansMadeWindow    atomic.Int64
	startedForTodo         atomic.Int64
	startedForTodos        atomic.Int64
	todoDetailsByID        atomic.Int64
	todoDetailsMaxBatchLen atomic.Int64
}

func (c *startupQueryCounters) TaskPlan(ctx context.Context, id string) (*db.TaskPlanRow, error) {
	c.taskPlan.Add(1)
	return c.Store.TaskPlan(ctx, id)
}

func (c *startupQueryCounters) TaskPlansByID(ctx context.Context, ids []string) ([]db.TaskPlanRow, error) {
	c.taskPlansByID.Add(1)
	return c.Store.TaskPlansByID(ctx, ids)
}

func (c *startupQueryCounters) TaskPlans(ctx context.Context, conv string) ([]db.TaskPlanRow, error) {
	c.taskPlansConv.Add(1)
	return c.Store.TaskPlans(ctx, conv)
}

func (c *startupQueryCounters) TaskPlansMadeSince(ctx context.Context, since time.Time) ([]db.TaskPlanRow, error) {
	c.taskPlansMadeSince.Add(1)
	return c.Store.TaskPlansMadeSince(ctx, since)
}

func (c *startupQueryCounters) TaskPlansMadeSinceWindow(ctx context.Context, since time.Time, limit int) ([]db.TaskPlanRow, error) {
	c.taskPlansMadeWindow.Add(1)
	return c.Store.TaskPlansMadeSinceWindow(ctx, since, limit)
}

func (c *startupQueryCounters) StartedTaskPlansForTodo(ctx context.Context, todoID string) ([]db.TaskPlanRow, error) {
	c.startedForTodo.Add(1)
	return c.Store.StartedTaskPlansForTodo(ctx, todoID)
}

func (c *startupQueryCounters) StartedTaskPlansForTodos(ctx context.Context, todoIDs []string) ([]db.TaskPlanRow, error) {
	if batch, ok := any(c.Store).(interface {
		StartedTaskPlansForTodos(context.Context, []string) ([]db.TaskPlanRow, error)
	}); ok {
		c.startedForTodos.Add(1)
		return batch.StartedTaskPlansForTodos(ctx, todoIDs)
	}
	return nil, nil
}

func (c *startupQueryCounters) TodoDetailsByID(ctx context.Context, ids []string) ([]db.TodoDetail, error) {
	c.todoDetailsByID.Add(1)
	n := int64(len(ids))
	for {
		cur := c.todoDetailsMaxBatchLen.Load()
		if n <= cur || c.todoDetailsMaxBatchLen.CompareAndSwap(cur, n) {
			break
		}
	}
	return c.Store.TodoDetailsByID(ctx, ids)
}

func (c *startupQueryCounters) totalPlanQueries() int64 {
	return c.taskPlan.Load() + c.taskPlansByID.Load() + c.taskPlansConv.Load() +
		c.taskPlansMadeSince.Load() + c.taskPlansMadeWindow.Load() +
		c.startedForTodo.Load() + c.startedForTodos.Load()
}

func TestStartupMCPDiscoveryBoundedPlanAndHistoryQueries(t *testing.T) {
	baseDSN := os.Getenv(dbtest.Env)
	if baseDSN == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	ownDSN, drop, err := dbtest.Own(ctx, baseDSN)
	if err != nil {
		t.Fatalf("dbtest.Own: %v", err)
	}
	t.Cleanup(drop)

	limits, err := dbpools.LoadManagerLimits()
	if err != nil {
		t.Fatalf("LoadManagerLimits: %v", err)
	}
	database, err := db.Open(ctx, ownDSN, db.ManagerSet, limits.Options(func(string, ...any) {})...)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(database.Close)

	rawStore := repositorystore.New(database)
	const (
		machine    = "desk-mac"
		totalTodos = 300
		openTodos  = 24
		agentCount = 24
		inboxWS    = "/work/ws-cold-inbox"
		ownerWS    = "/work/ws-open-owner"
	)
	if err := rawStore.PutSetting(ctx, "assistant", map[string]any{
		"tasks_kernel": true,
		"main":         "conv_main",
		"machine_id":   machine,
	}); err != nil {
		t.Fatalf("PutSetting: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Microsecond)
	planTasks := map[string][]map[string]any{}
	planTimes := map[string]time.Time{}
	planConvs := map[string]string{}

	for i := range totalTodos {
		id := fmt.Sprintf("todo_sp_%04d", i)
		var createdAt time.Time
		var doneAt *time.Time
		doneBy := ""
		switch {
		case i < openTodos:
			createdAt = now.Add(-time.Duration(i+1) * time.Hour)
		case i < openTodos+40:
			createdAt = now.Add(-time.Duration(2+i%4) * 24 * time.Hour)
			d := createdAt.Add(time.Hour)
			doneAt, doneBy = &d, db.DoneByReview
		case i < openTodos+100:
			createdAt = now.Add(-time.Duration(10+i%12) * 24 * time.Hour)
			d := createdAt.Add(time.Hour)
			doneAt, doneBy = &d, db.DoneByReview
		default:
			createdAt = now.Add(-time.Duration(35+i%45) * 24 * time.Hour)
			d := createdAt.Add(time.Hour)
			doneAt, doneBy = &d, db.DoneByReview
		}

		origin := "conv_main"
		inboxItem := ""
		planID := ""
		sup := "conv_main"
		supSource := "plan"

		switch {
		case i == 0:
			// Owner-origin open task with a dedicated workspace.
			planID = "plan_owner_ws"
			planTasks[planID] = append(planTasks[planID], map[string]any{
				"todo_id":            id,
				"title":              "Owner dedicated workspace",
				"machine":            machine,
				"cwd":                ownerWS,
				"workspace":          map[string]any{"mode": "new"},
				"workspace_resolved": map[string]any{"path": ownerWS, "created": true},
			})
			planTimes[planID], planConvs[planID] = createdAt, origin
		case i == totalTodos-1:
			// Cold (>30d), handed-off (no PlanID on todo, different supervisor), Inbox-origin dedicated workspace:
			// web_publish discovery must still resolve it via cold started-plan bindings and deny web_publish.
			inboxItem = "inbox_item_cold"
			sup = "conv_other_sup"
			planID = ""
			const coldPlanID = "plan_cold_inbox_ws"
			planTasks[coldPlanID] = append(planTasks[coldPlanID], map[string]any{
				"todo_id":            id,
				"title":              "Cold inbox workspace",
				"machine":            machine,
				"cwd":                inboxWS,
				"workspace":          map[string]any{"mode": "new"},
				"workspace_resolved": map[string]any{"path": inboxWS, "created": true},
			})
			planTimes[coldPlanID], planConvs[coldPlanID] = createdAt, origin
		default:
			if i%5 != 0 {
				planID = fmt.Sprintf("plan_sp_%04d", i/2)
				pt := map[string]any{
					"todo_id": id,
					"title":   fmt.Sprintf("Task %d", i),
					"machine": machine,
					"cwd":     fmt.Sprintf("/work/repo-%04d", i),
				}
				if i%4 == 0 {
					pt["workspace"] = map[string]any{"mode": "new"}
					pt["workspace_resolved"] = map[string]any{"path": fmt.Sprintf("/work/ws-%04d", i), "created": true}
				}
				planTasks[planID] = append(planTasks[planID], pt)
				if existing, ok := planTimes[planID]; !ok || createdAt.After(existing) {
					planTimes[planID] = createdAt
				}
				planConvs[planID] = origin
			}
			if i%7 == 0 {
				sup = "conv_other_sup"
			}
			if i >= openTodos+100 && i%5 == 0 {
				supSource = "" // legacy pre-#13346 unmarked supervision row
			}
		}

		if err := database.CreateTodo(ctx, db.TodoRow{
			ID:        id,
			Title:     fmt.Sprintf("Task %d", i),
			Notes:     strings.Repeat("historical task notes ", 20),
			Origin:    origin,
			InboxItem: inboxItem,
			PlanID:    planID,
			ItemType:  db.ItemTypeTask,
			DoneAt:    doneAt,
			DoneBy:    doneBy,
			CreatedAt: createdAt,
			UpdatedAt: createdAt.Add(time.Hour),
		}); err != nil {
			t.Fatalf("CreateTodo %d: %v", i, err)
		}
		state := ""
		if doneAt != nil {
			state = "accepted"
		}
		if err := database.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID:           id,
			Supervisor:       sup,
			SupervisorSource: supSource,
			DoneWhen:         []string{"Criterion 1"},
			State:            state,
			Round:            1,
			Reviews:          json.RawMessage(`[{"at":"2026-11-01T00:00:00Z","verdict":"accepted","round":1,"note":"ok"}]`),
			UpdatedAt:        createdAt.Add(time.Hour),
		}); err != nil {
			t.Fatalf("PutTodoSupervision %d: %v", i, err)
		}
	}
	for pid, tasks := range planTasks {
		raw, _ := json.Marshal(tasks)
		at := planTimes[pid]
		if err := database.CreateTaskPlan(ctx, db.TaskPlanRow{
			ID:           pid,
			Conversation: planConvs[pid],
			Tasks:        raw,
			State:        "started",
			CreatedAt:    at,
			UpdatedAt:    at.Add(time.Minute),
		}); err != nil {
			t.Fatalf("CreateTaskPlan %s: %v", pid, err)
		}
	}

	sessions := make([]proto.Session, 0, agentCount)
	sessions = append(sessions,
		proto.Session{MachineID: machine, SessionID: "agent-inbox-ws", Title: "Inbox WS Agent", Cwd: inboxWS, Status: proto.StatusWorking},
		proto.Session{MachineID: machine, SessionID: "agent-owner-ws", Title: "Owner WS Agent", Cwd: ownerWS, Status: proto.StatusWorking},
	)
	for i := 2; i < agentCount; i++ {
		sessions = append(sessions, proto.Session{
			MachineID: machine,
			SessionID: fmt.Sprintf("agent-plain-%03d", i),
			Title:     fmt.Sprintf("Plain Agent %d", i),
			Cwd:       fmt.Sprintf("/work/unrelated-%03d", i),
			Status:    proto.StatusWorking,
		})
	}
	devs := &desktopDiscoveryDevices{machine: machine, sessions: sessions}

	counters := &startupQueryCounters{Store: rawStore}
	svc := assistant.New(assistant.Options{
		Hub:     startupPoolHub{cfg: assistantwire.ArtifactBusConfig{Enabled: true, PublicOrigin: "https://pages.example.com"}},
		Devices: devs,
		Store:   func() assistant.Store { return counters },
		Logf:    func(string, ...any) {},
	})
	svc.SetExtensions(integration.Manager(t))

	runCtx, cancelRun := context.WithCancel(ctx)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		svc.Run(runCtx)
	}()

	hasWebPublish := make([]bool, agentCount)
	var wg sync.WaitGroup
	errs := make(chan error, agentCount)
	for i := range agentCount {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			raw, _ := json.Marshal(assistantwire.MCPToolsQuery{
				SessionID:      wireids.SessionID(sessions[idx].SessionID),
				Assistant:      false,
				Guest:          false,
				WithVisibility: true,
			})
			res, handled, err := svc.NodeRequest(ctx, machine, assistantwire.NodeMCPTools, raw)
			if err != nil || !handled {
				errs <- fmt.Errorf("session %s: handled=%v err=%v", sessions[idx].SessionID, handled, err)
				return
			}
			b, err := json.Marshal(res)
			if err != nil {
				errs <- err
				return
			}
			var reply assistantwire.MCPToolsReply
			if err := json.Unmarshal(b, &reply); err != nil {
				errs <- err
				return
			}
			hasWebPublish[idx] = slices.ContainsFunc(reply.Tools, func(tool proto.Tool) bool {
				return tool.Name == assistantwire.ArtifactToolName
			})
		}(i)
	}
	wg.Wait()
	cancelRun()
	<-runDone
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	// Permission and behavior checks:
	if hasWebPublish[0] {
		t.Fatalf("agent in cold handed-off Inbox-origin dedicated workspace was offered %s; want denied", assistantwire.ArtifactToolName)
	}
	if !hasWebPublish[1] {
		t.Fatalf("agent in owner-origin dedicated workspace was denied %s; want allowed", assistantwire.ArtifactToolName)
	}
	for i := 2; i < agentCount; i++ {
		if !hasWebPublish[i] {
			t.Fatalf("unrelated agent %s was denied %s; want allowed", sessions[i].SessionID, assistantwire.ArtifactToolName)
		}
	}

	// Query bound checks: must not scale linearly with totalTodos * agentCount.
	if got := counters.taskPlan.Load(); got != 0 {
		t.Fatalf("per-task TaskPlan queries = %d, want 0", got)
	}
	if got := counters.startedForTodo.Load(); got != 0 {
		t.Fatalf("per-task StartedTaskPlansForTodo queries = %d, want 0", got)
	}
	if got := counters.totalPlanQueries(); got > 8 {
		t.Fatalf("total task_plans queries = %d (TaskPlan=%d ByID=%d Conv=%d Since=%d Window=%d ForTodo=%d ForTodos=%d), want <= 8",
			got, counters.taskPlan.Load(), counters.taskPlansByID.Load(), counters.taskPlansConv.Load(),
			counters.taskPlansMadeSince.Load(), counters.taskPlansMadeWindow.Load(),
			counters.startedForTodo.Load(), counters.startedForTodos.Load())
	}
	// At most 1 single-row TodoDetailsByID hydrate for the 1 cold matched winner (never a full cold-history batch).
	if got, maxBatch := counters.todoDetailsByID.Load(), counters.todoDetailsMaxBatchLen.Load(); got > 1 || maxBatch > 1 {
		t.Fatalf("TodoDetailsByID calls = %d (max batch = %d), want <= 1 call of <= 1 row", got, maxBatch)
	}
}

func TestConcurrentColdTodoListCoalescesHistoryReads(t *testing.T) {
	baseDSN := os.Getenv(dbtest.Env)
	if baseDSN == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	ownDSN, drop, err := dbtest.Own(ctx, baseDSN)
	if err != nil {
		t.Fatalf("dbtest.Own: %v", err)
	}
	t.Cleanup(drop)

	database, err := db.Open(ctx, ownDSN, db.ManagerSet)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(database.Close)

	rawStore := repositorystore.New(database)
	if err := rawStore.PutSetting(ctx, "assistant", map[string]any{"tasks_kernel": true}); err != nil {
		t.Fatalf("PutSetting: %v", err)
	}

	const closedCount = 60
	oldAt := time.Now().UTC().Add(-30 * 24 * time.Hour).Truncate(time.Microsecond)
	doneAt := oldAt.Add(time.Hour)
	for i := range closedCount {
		id := fmt.Sprintf("todo_cold_%03d", i)
		if err := database.CreateTodo(ctx, db.TodoRow{
			ID:        id,
			Title:     "Cold task " + id,
			Notes:     fmt.Sprintf("notes for %s", id),
			ItemType:  db.ItemTypeTask,
			DoneAt:    &doneAt,
			DoneBy:    db.DoneByReview,
			CreatedAt: oldAt,
			UpdatedAt: doneAt,
		}); err != nil {
			t.Fatal(err)
		}
		if err := database.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID:    id,
			State:     "accepted",
			Round:     1,
			Reviews:   json.RawMessage(`[{"at":"2026-11-01T00:00:00Z","verdict":"accepted","round":1,"note":"cold review"}]`),
			UpdatedAt: doneAt,
		}); err != nil {
			t.Fatal(err)
		}
	}

	counters := &startupQueryCounters{Store: rawStore}
	svc := assistant.New(assistant.Options{
		Hub:   startupPoolHub{},
		Store: func() assistant.Store { return counters },
		Logf:  func(string, ...any) {},
	})

	// Warm inventory first so all concurrent GET /api/v1/todos race on the cold history cache.
	// Send 16 concurrent full-list requests and confirm TodoDetailsByID executes once.
	const callers = 16
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
			req.Header.Set(assistantwire.RoleHeader, "full")
			res := httptest.NewRecorder()
			svc.ServeHTTP(res, req)
			if res.Code != http.StatusOK {
				errs <- fmt.Errorf("status %d: %.200s", res.Code, res.Body.String())
				return
			}
			var out struct {
				Todos []struct {
					ID, Notes string
				}
			}
			if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
				errs <- err
				return
			}
			if len(out.Todos) != closedCount {
				errs <- fmt.Errorf("got %d todos, want %d", len(out.Todos), closedCount)
				return
			}
			for _, td := range out.Todos {
				if td.Notes != "notes for "+td.ID {
					errs <- fmt.Errorf("todo %s notes = %q, want %q", td.ID, td.Notes, "notes for "+td.ID)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := counters.todoDetailsByID.Load(); got != 1 {
		t.Fatalf("concurrent cold GET /api/v1/todos TodoDetailsByID calls = %d, want 1", got)
	}
}
