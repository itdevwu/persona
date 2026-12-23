package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

type failingEdges struct {
	*prereqTestStore
	err error
}

func (s *failingEdges) ListTodoReadinessBlockers(ctx context.Context, ids []string) ([]db.TodoBlockerRow, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.prereqTestStore.ListTodoReadinessBlockers(ctx, ids)
}

func TestProjectionDegradedReadPreservesPublishedViews(t *testing.T) {
	st := &failingEdges{prereqTestStore: newPrereqTestStore()}
	svc := assistant.New(assistant.Options{Hub: prereqTestHub{}, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	get := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		res := httptest.NewRecorder()
		svc.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/v1/"+path, nil))
		if res.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, res.Code, res.Body)
		}
		return res
	}
	now := time.Now().UTC()
	_, err := svc.CommitInboxTask(t.Context(), db.TodoRow{ID: "todo_a", Title: "Release", CreatedAt: now, UpdatedAt: now}, func(context.Context, db.TodoRow) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	st.plans["plan_1"] = db.TaskPlanRow{ID: "plan_1", Conversation: "conv1", State: "started", Tasks: json.RawMessage(`[{"title":"Release","todo_id":"todo_a","after":["todo_b"]},{"title":"Prior task","todo_id":"todo_b"}]`), CreatedAt: now, UpdatedAt: now}
	st.feed = []db.FeedRow{{ID: "feed_1", Conversation: "conv1", Kind: "plan", Ref: "plan_1", At: now}}
	readPlan := func() []assistantwire.PlanTaskPrerequisite {
		var feed struct {
			Plans map[string]struct {
				Tasks []struct {
					Prerequisites []assistantwire.PlanTaskPrerequisite
				}
			}
		}
		if err := json.Unmarshal(get("assistant/conversations/conv1/feed").Body.Bytes(), &feed); err != nil {
			t.Fatal(err)
		}
		tasks := feed.Plans["plan_1"].Tasks
		if len(tasks) != 2 {
			t.Fatalf("missing plan tasks: %+v", tasks)
		}
		return tasks[0].Prerequisites
	}
	if got := readPlan(); len(got) != 1 {
		t.Fatalf("expected prerequisite: %+v", got)
	}
	before := get("todos").Header().Get(assistantwire.TodoRevisionHeader)
	if before == "" {
		t.Fatal("no complete revision")
	}
	st.err = errors.New("edges unavailable")
	if got := readPlan(); len(got) != 0 {
		t.Errorf("invented prerequisite on read failure: %+v", got)
	}
	res := get("todos")
	var list struct {
		Todos         []struct{ View assistantwire.TodoSummary }
		CountRevision string `json:"count_revision"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Todos) != 1 || list.Todos[0].View.Section != assistantwire.TodoListSectionWaiting {
		t.Fatalf("missing temporary waiting state: %+v", list.Todos)
	}
	if res.Header().Get(assistantwire.TodoRevisionHeader) != "" || list.CountRevision != "" || get("todos/revision").Header().Get(assistantwire.TodoRevisionHeader) != before {
		t.Fatal("degraded read replaced a published view or issued a revision")
	}
}
