package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/tray"
	"github.com/nwverse/persona/server/internal/assistant/traytell"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

type recountHub struct {
	inboxHub
	mu         sync.Mutex
	views      []assistantwire.CountsView
	trays      []assistantwire.ConversationTrayEvent
	notify     chan struct{}
	trayNotify chan struct{}
}

func newRecountHub() *recountHub {
	return &recountHub{notify: make(chan struct{}, 32), trayNotify: make(chan struct{}, 32)}
}

func (h *recountHub) Tell(event string, body any) error {
	if event != assistantwire.EventCountsView {
		return nil
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	var v assistantwire.CountsView
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	h.mu.Lock()
	h.views = append(h.views, v)
	h.mu.Unlock()
	select {
	case h.notify <- struct{}{}:
	default:
	}
	return nil
}

func (h *recountHub) Broadcast(_ context.Context, msg assistantwire.Broadcast) {
	if len(msg.Message) == 0 {
		return
	}
	var ev assistantwire.ConversationTrayEvent
	if json.Unmarshal(msg.Message, &ev) == nil && ev.Type == assistantwire.ConversationTrayChanged {
		h.mu.Lock()
		h.trays = append(h.trays, ev)
		h.mu.Unlock()
		select {
		case h.trayNotify <- struct{}{}:
		default:
		}
	}
}

func (h *recountHub) latestCounts() (assistantwire.CountsView, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.views) == 0 {
		return assistantwire.CountsView{}, false
	}
	return h.views[len(h.views)-1], true
}

func (h *recountHub) waitTodosNeedsYou(t *testing.T, want int, timeout time.Duration) assistantwire.CountsView {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		if v, ok := h.latestCounts(); ok && v.Counts.TodosNeedsYou != nil && v.Counts.TodosNeedsYou.N == want {
			return v
		}
		select {
		case <-h.notify:
		case <-deadline.C:
			v, ok := h.latestCounts()
			t.Fatalf("timed out waiting for todos_needs_you=%d; latest=%+v (ok=%v)", want, v.Counts.TodosNeedsYou, ok)
		}
	}
}

type recountGuardStore struct {
	*repositorystore.Store
	detailsCalls   atomic.Int32
	lifecycleCalls atomic.Int32
}

func (s *recountGuardStore) TodoDetailsByID(ctx context.Context, ids []string) ([]db.TodoDetail, error) {
	s.detailsCalls.Add(1)
	return s.Store.TodoDetailsByID(ctx, ids)
}

func (s *recountGuardStore) ListOpenTodoLifecycle(ctx context.Context) ([]db.TodoLifecycleColumns, error) {
	s.lifecycleCalls.Add(1)
	return s.Store.ListOpenTodoLifecycle(ctx)
}

// TestLightweightRecountMatchesFullListAcrossTransitions verifies that background recounts
// skip cold TodoDetailsByID and full-table ListOpenTodoLifecycle scans while keeping badge counts
// identical to GET /api/v1/todos across create, fail-start, review/needs_user, parked, close,
// and delete transitions.
func TestLightweightRecountMatchesFullListAcrossTransitions(t *testing.T) {
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	database, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	store := &recountGuardStore{Store: repositorystore.New(database)}
	if err := store.PutSetting(ctx, "assistant", map[string]any{"main": "main-chat"}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	coldDone := now.Add(-14 * 24 * time.Hour)
	for i := range 25 {
		id := fmt.Sprintf("todo_cold_%02d", i)
		if err := database.CreateTodo(ctx, db.TodoRow{
			ID:        id,
			Title:     fmt.Sprintf("Cold historical item %d", i),
			Origin:    "main-chat",
			Notes:     "historical details that must not be hydrated during lightweight recount",
			CreatedAt: coldDone.Add(-time.Hour),
			UpdatedAt: coldDone,
			DoneAt:    &coldDone,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Active to-dos covering failed starts (needs_you), parked, and pending_review.
	for _, row := range []db.TodoRow{
		{ID: "todo_needs_user", Title: "Failed launch needing owner", Origin: "main-chat", StartError: "sandbox unavailable", CreatedAt: now, UpdatedAt: now, DoneAt: &now},
		{ID: "todo_parked", Title: "Parked on external check", Origin: "main-chat", CreatedAt: now, UpdatedAt: now},
		{ID: "todo_review", Title: "Waiting supervisor review", Origin: "main-chat", CreatedAt: now, UpdatedAt: now},
		{ID: "todo_failed", Title: "Failed start task", Origin: "main-chat", StartError: "computer offline", CreatedAt: now, UpdatedAt: now, DoneAt: &now},
	} {
		if err := database.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	for _, sup := range []db.TodoSupervisionRow{
		{TodoID: "todo_parked", Supervisor: "main-chat", State: "parked", UpdatedAt: now},
		{TodoID: "todo_review", Supervisor: "main-chat", State: "pending_review", UpdatedAt: now},
	} {
		if err := database.PutTodoSupervision(ctx, sup); err != nil {
			t.Fatal(err)
		}
	}

	hub := newRecountHub()
	devs := devices.New(devices.Options{})
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})

	runCtx, cancel := context.WithCancel(ctx)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		svc.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancel()
		<-runDone
	})
	svc.FleetUp(runCtx)

	// Cold-start background recount must compute needs_you without touching cold TodoDetailsByID or ListOpenTodoLifecycle.
	initial := hub.waitTodosNeedsYou(t, 2, 10*time.Second)
	if initial.Counts.TodosNeedsYou == nil || initial.Counts.TodosNeedsYou.N != 2 {
		t.Fatalf("cold-start todos_needs_you = %+v, want 2 (todo_needs_user + todo_failed)", initial.Counts.TodosNeedsYou)
	}
	if calls := store.detailsCalls.Load(); calls != 0 {
		t.Fatalf("lightweight recount called TodoDetailsByID %d times, want 0", calls)
	}
	if calls := store.lifecycleCalls.Load(); calls != 0 {
		t.Fatalf("lightweight recount called ListOpenTodoLifecycle %d times, want 0", calls)
	}

	readFullCounts := func() assistantwire.TodoCounts {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
		req.Header.Set(assistant.RoleHeader, "full")
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos = %d %s", rec.Code, rec.Body)
		}
		var out struct {
			Counts assistantwire.TodoCounts `json:"counts"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Counts
	}

	fullInitial := readFullCounts()
	if fullInitial.NeedsYou != initial.Counts.TodosNeedsYou.N {
		t.Fatalf("full list NeedsYou=%d != lightweight recount=%d", fullInitial.NeedsYou, initial.Counts.TodosNeedsYou.N)
	}
	if fullInitial.Sections.Done < 25 {
		t.Fatalf("full list Sections.Done=%d, want >= 25 cold items", fullInitial.Sections.Done)
	}

	// Transition 1: close todo_needs_user via PATCH /api/v1/todos/{id} and verify background recount drops needs_you from 2 to 1.
	closeReq := httptest.NewRequest(http.MethodPatch, "/api/v1/todos/todo_needs_user", strings.NewReader(`{"done":true}`))
	closeReq.Header.Set(assistant.RoleHeader, "full")
	closeRec := httptest.NewRecorder()
	svc.ServeHTTP(closeRec, closeReq)
	if closeRec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/v1/todos/todo_needs_user = %d %s", closeRec.Code, closeRec.Body)
	}
	detailsBefore := store.detailsCalls.Load()
	lifecycleBefore := store.lifecycleCalls.Load()

	afterClose := hub.waitTodosNeedsYou(t, 1, 10*time.Second)
	if afterClose.Rev <= initial.Rev {
		t.Fatalf("counts view rev did not advance after close: %d -> %d", initial.Rev, afterClose.Rev)
	}
	if store.detailsCalls.Load() != detailsBefore {
		t.Fatalf("recount after close called TodoDetailsByID")
	}
	if store.lifecycleCalls.Load() != lifecycleBefore {
		t.Fatalf("recount after close called ListOpenTodoLifecycle")
	}
	if fullAfterClose := readFullCounts(); fullAfterClose.NeedsYou != 1 {
		t.Fatalf("full list after close NeedsYou=%d, want 1", fullAfterClose.NeedsYou)
	}

	// Transition 2: delete/cancel todo_failed and verify background recount drops needs_you from 1 to 0.
	delReq := httptest.NewRequest(http.MethodDelete, "/api/v1/todos/todo_failed", http.NoBody)
	delReq.Header.Set(assistant.RoleHeader, "full")
	delRec := httptest.NewRecorder()
	svc.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK && delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE /api/v1/todos/todo_failed = %d %s", delRec.Code, delRec.Body)
	}
	hub.waitTodosNeedsYou(t, 0, 10*time.Second)
	if fullAfterCancel := readFullCounts(); fullAfterCancel.NeedsYou != 0 {
		t.Fatalf("full list after delete NeedsYou=%d, want 0", fullAfterCancel.NeedsYou)
	}

	// Transition 3: create a new to-do and confirm recount + full list still agree.
	createReq := httptest.NewRequest(http.MethodPost, "/api/v1/todos", strings.NewReader(`{"title":"Fresh task"}`))
	createReq.Header.Set(assistant.RoleHeader, "full")
	createRec := httptest.NewRecorder()
	svc.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated && createRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/todos = %d %s", createRec.Code, createRec.Body)
	}
	fullAfterCreate := readFullCounts()
	if fullAfterCreate.NeedsYou != 0 {
		t.Fatalf("full list after create NeedsYou=%d, want 0", fullAfterCreate.NeedsYou)
	}
}

func (h *recountHub) waitTray(t *testing.T, conv wireids.ConversationID, timeout time.Duration) assistantwire.ConversationTray {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		h.mu.Lock()
		for i := len(h.trays) - 1; i >= 0; i-- {
			if h.trays[i].Conversation == conv {
				tr := h.trays[i].Tray
				h.mu.Unlock()
				return tr
			}
		}
		h.mu.Unlock()
		select {
		case <-h.trayNotify:
		case <-deadline.C:
			t.Fatalf("timed out waiting for tray broadcast for conversation %s", conv)
		}
	}
}

// TestTrayAndRecountEquivalenceWithFullList verifies on real Postgres-backed assistant.Service
// that the live conversation tray produced by the zero-JSON FromProjection + applyTrayExtra path
// matches sorting the legacy GET /api/v1/todos JSON output decoded into []assistantwire.TrayTodo,
// including parent/child rollups for both open and recently closed parents, linked agents,
// supervision reviews, and cold historical done items.
func TestTrayAndRecountEquivalenceWithFullList(t *testing.T) {
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	database, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	store := &recountGuardStore{Store: repositorystore.New(database)}
	if err := store.PutSetting(ctx, "assistant", map[string]any{"main": "main-chat"}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	coldDone := now.Add(-10 * 24 * time.Hour)
	recentDone := now.Add(-2 * time.Hour)

	for i := range 8 {
		if err := database.CreateTodo(ctx, db.TodoRow{
			ID:        fmt.Sprintf("todo_cold_hist_%02d", i),
			Title:     fmt.Sprintf("Cold history %d", i),
			Origin:    "main-chat",
			CreatedAt: coldDone.Add(-time.Hour),
			UpdatedAt: coldDone,
			DoneAt:    &coldDone,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Open parent with active child and old done child, plus a recently closed parent with an old done child.
	for _, row := range []db.TodoRow{
		{ID: "todo_parent_open", Title: "Open parent goal", Origin: "main-chat", CreatedAt: now.Add(-4 * time.Hour), UpdatedAt: now},
		{ID: "todo_child_active", Title: "Active child step", Origin: "main-chat", PartOf: "todo_parent_open", CreatedAt: now.Add(-3 * time.Hour), UpdatedAt: now},
		{ID: "todo_child_old_done", Title: "Old done child of open parent", Origin: "main-chat", PartOf: "todo_parent_open", CreatedAt: coldDone.Add(-time.Hour), UpdatedAt: coldDone, DoneAt: &coldDone},
		{ID: "todo_parent_recent", Title: "Recently closed parent", Origin: "main-chat", CreatedAt: coldDone.Add(-2 * time.Hour), UpdatedAt: recentDone, DoneAt: &recentDone, DoneBy: "review"},
		{ID: "todo_child_of_recent", Title: "Old done child of recently closed parent", Origin: "main-chat", PartOf: "todo_parent_recent", CreatedAt: coldDone.Add(-time.Hour), UpdatedAt: coldDone, DoneAt: &coldDone},
		{ID: "todo_needs_owner", Title: "Complex supervised ask", Origin: "main-chat", After: []string{"todo_parent_recent"}, Audience: "autonomous", StartError: "computer offline", CreatedAt: now.Add(-time.Hour), UpdatedAt: now, DoneAt: &now},
	} {
		if err := database.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.LinkTodoAgent(ctx, "todo_child_active", "box-1", "sess-1", "Worker", "/tmp", "claude", "", now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	reviewsJSON := json.RawMessage(fmt.Sprintf(`[{"at":%q,"verdict":"changes","by":"main-chat"}]`, now.Add(-20*time.Minute).Format(time.RFC3339)))
	if err := database.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID:     "todo_child_active",
		Supervisor: "main-chat",
		State:      "pending_review",
		Reviews:    reviewsJSON,
		UpdatedAt:  now,
	}); err != nil {
		t.Fatal(err)
	}

	hub := newRecountHub()
	devs := devices.New(devices.Options{})
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})

	runCtx, cancel := context.WithCancel(ctx)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		svc.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancel()
		<-runDone
	})
	svc.FleetUp(runCtx)

	// Wait for the lightweight background recount to publish counts and the conversation tray.
	hub.waitTodosNeedsYou(t, 1, 10*time.Second)
	gotTray := hub.waitTray(t, "main-chat", 10*time.Second)
	if store.detailsCalls.Load() != 0 || store.lifecycleCalls.Load() != 0 {
		t.Fatalf("lightweight recount hit cold stores: details=%d lifecycle=%d", store.detailsCalls.Load(), store.lifecycleCalls.Load())
	}

	// Read the full legacy HTTP JSON response from GET /api/v1/todos and decode it directly into []TrayTodo.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d %s", rec.Code, rec.Body)
	}
	var resp struct {
		Todos  json.RawMessage          `json:"todos"`
		Counts assistantwire.TodoCounts `json:"counts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	var legacyTodos []assistantwire.TrayTodo
	if err := json.Unmarshal(resp.Todos, &legacyTodos); err != nil {
		t.Fatal(err)
	}

	// Verify the legacy JSON decode via tray.Sort produces the exact same tray sections and entries
	// as the live zero-JSON traytell path.
	wantEntries := tray.Sort(assistantwire.TrayInput{
		Conversation: "main-chat",
		Main:         "main-chat",
		Todos:        legacyTodos,
		Now:          time.Now(),
	}, time.UTC)

	if !reflect.DeepEqual(gotTray.Entries, wantEntries) {
		gotJSON, _ := json.Marshal(gotTray.Entries)
		wantJSON, _ := json.Marshal(wantEntries)
		t.Fatalf("live zero-JSON tray diverged from legacy GET /api/v1/todos JSON -> tray.Sort:\ngot:  %s\nwant: %s", gotJSON, wantJSON)
	}

	// Verify recently closed parent kept its child rollup and cold historical items counted into Sections.Done.
	var foundRecentParent bool
	for _, td := range legacyTodos {
		if td.ID == "todo_parent_recent" {
			foundRecentParent = true
			if td.View == nil || td.View.Steps == nil || td.View.Steps.Total != 1 || td.View.Steps.Done != 1 {
				t.Fatalf("recently closed parent steps = %+v, want 1/1", td.View)
			}
		}
	}
	if !foundRecentParent {
		t.Fatal("todo_parent_recent missing from GET /api/v1/todos")
	}
	if resp.Counts.Sections.Done < 8 {
		t.Fatalf("Sections.Done = %d, want >= 8 (cold historical items)", resp.Counts.Sections.Done)
	}
}

// TestLightweightRecountRetainsDeliveredBeyondLiveWindow verifies against real Postgres that a to-do
// with done_at older than LiveWindow (48h) and canonical lifecycle="delivered" is NOT pruned as
// coldDone by countTodosLight / ListNonClosedCanonicalLifecycles, while closed and cancelled rows
// beyond LiveWindow continue to be pruned as coldDone.
func TestLightweightRecountRetainsDeliveredBeyondLiveWindow(t *testing.T) {
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	database, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	store := &recountGuardStore{Store: repositorystore.New(database)}
	if err := store.PutSetting(ctx, "assistant", map[string]any{"main": "main-chat"}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	oldDone := now.Add(-10 * 24 * time.Hour)
	for _, row := range []db.TodoRow{
		{ID: "todo_old_delivered", Title: "Delivered over 48h ago", Origin: "main-chat", DoneBy: "review", CreatedAt: oldDone.Add(-time.Hour), UpdatedAt: oldDone, DoneAt: &oldDone},
		{ID: "todo_old_closed", Title: "Closed over 48h ago", Origin: "main-chat", DoneBy: "user", CreatedAt: oldDone.Add(-time.Hour), UpdatedAt: oldDone, DoneAt: &oldDone},
		{ID: "todo_old_cancelled", Title: "Cancelled over 48h ago", Origin: "main-chat", DoneBy: "cancelled", CreatedAt: oldDone.Add(-time.Hour), UpdatedAt: oldDone, DoneAt: &oldDone},
		{ID: "todo_active_need", Title: "Active owner ask", Origin: "main-chat", StartError: "computer offline", CreatedAt: now, UpdatedAt: now, DoneAt: &now},
	} {
		if err := database.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.Transaction(ctx, func(tx pgx.Tx) error {
		for _, spec := range []struct {
			id, lifecycle, closeReason string
		}{
			{"todo_old_delivered", "delivered", ""},
			{"todo_old_closed", "closed", "user_done"},
			{"todo_old_cancelled", "cancelled", ""},
		} {
			if _, err := tx.Exec(ctx, `UPDATE todos SET lifecycle = $2, close_reason = NULLIF($3, ''), execution_state = 'idle' WHERE id = $1`, spec.id, spec.lifecycle, spec.closeReason); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	nonClosed, err := store.ListNonClosedCanonicalLifecycles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if nonClosed["todo_old_delivered"] != "delivered" {
		t.Fatalf("ListNonClosedCanonicalLifecycles missing todo_old_delivered: %+v", nonClosed)
	}
	if _, ok := nonClosed["todo_old_closed"]; ok {
		t.Fatalf("closed row should not appear in ListNonClosedCanonicalLifecycles: %+v", nonClosed)
	}
	if _, ok := nonClosed["todo_old_cancelled"]; ok {
		t.Fatalf("cancelled row should not appear in ListNonClosedCanonicalLifecycles: %+v", nonClosed)
	}

	liveIDs, coldDone := traytell.SelectLiveIDs(4, now, func(yield func(string, bool, *time.Time, string, bool, string, []string)) {
		yield("todo_old_delivered", traytell.CanonicalClosed(nonClosed["todo_old_delivered"], true), &oldDone, "main-chat", false, "", nil)
		yield("todo_old_closed", traytell.CanonicalClosed(nonClosed["todo_old_closed"], true), &oldDone, "main-chat", false, "", nil)
		yield("todo_old_cancelled", traytell.CanonicalClosed(nonClosed["todo_old_cancelled"], true), &oldDone, "main-chat", false, "", nil)
		yield("todo_active_need", traytell.CanonicalClosed(nonClosed["todo_active_need"], false), nil, "main-chat", false, "", nil)
	})
	if !liveIDs["todo_old_delivered"] {
		t.Fatalf("todo_old_delivered (lifecycle=delivered, done_at>48h) was pruned from liveIDs: %+v", liveIDs)
	}
	if liveIDs["todo_old_closed"] || liveIDs["todo_old_cancelled"] || coldDone != 2 {
		t.Fatalf("unexpected pruning result: liveIDs=%+v coldDone=%d want 2", liveIDs, coldDone)
	}

	// Verify live lightweight recount on real Postgres keeps counts identical to GET /api/v1/todos without touching cold stores.
	hub := newRecountHub()
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: devices.New(devices.Options{}),
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	runCtx, cancel := context.WithCancel(ctx)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		svc.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancel()
		<-runDone
	})
	svc.FleetUp(runCtx)

	initial := hub.waitTodosNeedsYou(t, 1, 10*time.Second)
	if store.detailsCalls.Load() != 0 || store.lifecycleCalls.Load() != 0 {
		t.Fatalf("lightweight recount hit cold stores: details=%d lifecycle=%d", store.detailsCalls.Load(), store.lifecycleCalls.Load())
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Counts assistantwire.TodoCounts `json:"counts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Counts.NeedsYou != initial.Counts.TodosNeedsYou.N {
		t.Fatalf("GET /api/v1/todos NeedsYou=%d != lightweight recount=%d", out.Counts.NeedsYou, initial.Counts.TodosNeedsYou.N)
	}
}
