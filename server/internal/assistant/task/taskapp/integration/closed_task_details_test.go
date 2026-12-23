package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// detailReads tells of each read of closed tasks' details.
type detailReads struct {
	*repositorystore.Store
	read func(ids []string)
}

func (s detailReads) TodoDetailsByID(ctx context.Context, ids []string) ([]db.TodoDetail, error) {
	s.read(ids)
	return s.Store.TodoDetailsByID(ctx, ids)
}

// closedTasksHub is a manager with open tasks at work and closed ones, closed a month ago after six reviews each. The
// details of those are not in its book: a list reads them from the database, which read is told of. notes is how long each
// task's notes are.
func closedTasksHub(t testing.TB, open, closed, notes int, read func(ids []string)) func(method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	database, err := db.Open(ctx, dsn, db.ManagerSet)
	must("open", err)
	t.Cleanup(database.Close)
	must("empty", database.TruncateForTest(ctx))
	store := repositorystore.New(database)
	must("settings", store.PutSetting(ctx, "assistant", map[string]any{"tasks_kernel": true}))
	at := time.Now().UTC().Add(-30 * 24 * time.Hour).Truncate(time.Microsecond)
	words := func(n int, of string) string { return strings.TrimSpace(strings.Repeat(of+" ", n/(len(of)+1)+1))[:n] }
	doneWhen := make([]string, 5)
	for i := range doneWhen {
		doneWhen[i] = fmt.Sprintf("Check %d of the example works as the request says it should, on every page", i)
	}
	for i := range open + closed {
		id := fmt.Sprintf("todo_%04d", i)
		row := db.TodoRow{ID: id, Title: "Example task " + id, Notes: words(notes, "a line of notes"), ItemType: db.ItemTypeTask, CreatedAt: at, UpdatedAt: at}
		state, rounds := "", 1
		if i >= open {
			done := at.Add(time.Hour)
			row.DoneAt, row.DoneBy, state, rounds = &done, db.DoneByReview, "accepted", 6
		}
		must("create", database.CreateTodo(ctx, row))
		var reviews []map[string]any
		var criteria []db.TodoCriterion
		for n := range rounds {
			var checks []map[string]any
			for _, c := range doneWhen {
				checks = append(checks, map[string]any{"criterion": c, "met": n == rounds-1, "evidence": words(200, "what the reviewer saw")})
			}
			verdict := "rework"
			if n == rounds-1 {
				verdict = "accepted"
			}
			reviews = append(reviews, map[string]any{"at": at.Add(time.Duration(n) * time.Minute), "verdict": verdict, "round": n, "checks": checks, "note": words(900, "what to change next")})
		}
		if state == "" {
			reviews = nil
		}
		for _, c := range doneWhen {
			criteria = append(criteria, db.TodoCriterion{Criterion: c, State: "met", Evidence: words(300, "where to see it")})
		}
		raw, err := json.Marshal(reviews)
		must("reviews", err)
		if reviews == nil {
			raw = []byte("[]")
		}
		must("supervise", database.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: id, Supervisor: "dir_example", DoneWhen: doneWhen, Criteria: criteria, State: state, Round: rounds - 1, Reviews: raw, UpdatedAt: at}))
		brief, err := json.Marshal(map[string]any{"id": "brief_" + id, "created_at": at, "started_by": "owner", "goal": "The example works", "done_when": doneWhen, "request": map[string]any{"at": at, "text": words(1500, "what the owner asked for")}})
		must("brief", err)
		_, err = database.CreateTaskBrief(ctx, db.TaskBriefRow{ID: "brief_" + id, CreatedAt: at, UpdatedAt: at, Brief: brief})
		must("create brief", err)
		_, err = database.LinkTaskBriefTodo(ctx, db.TaskBriefTodoRow{TodoID: id, BriefID: "brief_" + id, LinkedAt: at})
		must("link brief", err)
	}
	quiet := func(string, ...any) {} // not t.Logf: what a write starts can end after the test
	svc := assistant.New(assistant.Options{Hub: &inboxHub{}, Store: func() assistant.Store { return detailReads{store, read} }, Logf: quiet})
	return func(method, target, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set(w.RoleHeader, "full")
		res := httptest.NewRecorder()
		svc.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %.300s", method, target, res.Code, res.Body)
		}
		return res
	}
}

// What was read of a closed task and kept for the next list never outlives a change of it.
func TestClosedTaskReadsAsItWasLastWritten(t *testing.T) {
	do := closedTasksHub(t, 1, 3, 1500, func([]string) {})
	type row struct {
		ID, Title, Notes string
		DoneAt           *time.Time `json:"done_at"`
		Supervision      struct {
			State   string
			Reviews []struct{ Note string }
		}
	}
	list := func() map[string]row {
		t.Helper()
		var out struct{ Todos []row }
		if err := json.Unmarshal(do(http.MethodGet, "/api/v1/todos", "").Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		rows := map[string]row{}
		for _, r := range out.Todos {
			rows[r.ID] = r
		}
		return rows
	}
	whole := func(when string, r row) {
		t.Helper()
		if len(r.Supervision.Reviews) != 6 || slices.ContainsFunc(r.Supervision.Reviews, func(v struct{ Note string }) bool { return len(v.Note) != 900 }) {
			t.Errorf("%s: the reviews of %s are not whole: %+v", when, r.ID, r.Supervision)
		}
	}
	for range 2 { // the second is read from what the first kept
		rows := list()
		for _, id := range []string{"todo_0001", "todo_0002", "todo_0003"} {
			whole("before", rows[id])
			if len(rows[id].Notes) != 1500 {
				t.Fatalf("the notes of %s: %d", id, len(rows[id].Notes))
			}
		}
		do(http.MethodPatch, "/api/v1/todos/todo_0000", `{"title":"Another title"}`) // the next list is built anew
	}
	do(http.MethodPatch, "/api/v1/todos/todo_0001", `{"notes":"Written later"}`)
	do(http.MethodPatch, "/api/v1/todos/todo_0002", `{"done":false}`)
	for range 2 {
		rows := list()
		if rows["todo_0001"].Notes != "Written later" {
			t.Errorf("the list shows old notes: %.40q", rows["todo_0001"].Notes)
		}
		if r := rows["todo_0002"]; r.DoneAt != nil || len(r.Notes) != 1500 {
			t.Errorf("the reopened task reads as done, or without its notes: %+v", r.DoneAt)
		}
		if rows["todo_0003"].DoneAt == nil || len(rows["todo_0003"].Notes) != 1500 {
			t.Error("a task nobody touched changed")
		}
		for _, id := range []string{"todo_0001", "todo_0002", "todo_0003"} {
			whole("after", rows[id])
		}
		do(http.MethodPatch, "/api/v1/todos/todo_0000", `{"title":"A third title"}`)
	}
}

// More closed tasks than there is room to keep (32 MiB, here 40 with a megabyte of notes each): the ones that fit are kept,
// each list reads the others alone, and it has all of them whole.
func TestClosedTasksOverTheLimitAreReadAgainAlone(t *testing.T) {
	const closed, megabyte = 40, 1 << 20
	var mu sync.Mutex
	asked := map[string]int{}
	do := closedTasksHub(t, 1, closed, megabyte, func(ids []string) {
		mu.Lock()
		defer mu.Unlock()
		for _, id := range ids {
			asked[id]++
		}
	})
	for round := range 3 {
		do(http.MethodPatch, "/api/v1/todos/todo_0000", fmt.Sprintf(`{"title":"Title %d"}`, round)) // the next list is built anew
		mu.Lock()
		if round > 0 { // everything that fits has been read by now
			clear(asked)
		}
		mu.Unlock()
		var out struct {
			Todos []struct{ ID, Notes string }
		}
		if err := json.Unmarshal(do(http.MethodGet, "/api/v1/todos", "").Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Todos) != closed+1 || slices.ContainsFunc(out.Todos, func(r struct{ ID, Notes string }) bool { return len(r.Notes) != megabyte }) {
			t.Fatalf("round %d: %d tasks, or one without its notes", round, len(out.Todos))
		}
		mu.Lock()
		if n := len(asked); round == 0 && n != closed || round > 0 && (n < closed-32 || n > closed-30) {
			t.Errorf("round %d: %d of %d closed tasks were read", round, n, closed)
		}
		mu.Unlock()
	}
}

// BenchmarkTaskListWithClosedTasks: a list after a change of one task, with 700 tasks in the book and closed ones that
// are not. heap-MB is what the manager holds after the lists, its book and its last answer included.
func BenchmarkTaskListWithClosedTasks(b *testing.B) {
	for _, target := range []string{"/api/v1/tasks?filter=active&limit=200", "/api/v1/todos"} {
		for _, closed := range []int{0, 200, 500, 1000} {
			b.Run(fmt.Sprintf("%s/closed=%d", strings.Trim(strings.SplitN(target, "?", 2)[0], "/api/v1"), closed), func(b *testing.B) {
				heap := func() float64 {
					var m runtime.MemStats
					runtime.GC()
					runtime.GC()
					runtime.ReadMemStats(&m)
					return float64(m.HeapAlloc) / (1 << 20)
				}
				empty := heap()
				do := closedTasksHub(b, 700, closed, 1500, func([]string) {})
				change := func(i int) {
					do(http.MethodPatch, "/api/v1/todos/todo_0000", fmt.Sprintf(`{"title":"Title %d"}`, i))
				}
				b.ReportAllocs()
				var size int
				for i := range b.N {
					b.StopTimer()
					change(i)
					b.StartTimer()
					size = do(http.MethodGet, target, "").Body.Len()
				}
				b.StopTimer()
				b.ReportMetric(heap()-empty, "heap-MB")
				b.ReportMetric(float64(size)/(1<<20), "answer-MB")
			})
		}
	}
}
