package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type projectionHub struct{}

type sessionProbeKey struct{}
type sessionProbe struct {
	reads  atomic.Int32
	onRead func()
}

func (*projectionHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Owner: "owner", Assistant: assistant.Placement{MachineID: "box", Machines: []string{"box"}}}, nil
}
func (*projectionHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method != assistantwire.DeviceSessionsList {
		return json.RawMessage(`{}`), nil
	}
	now := time.Now()
	run := proto.Session{MachineID: "box", SessionID: "run", State: proto.StateWorking, Status: proto.StatusWorking, UpdatedAt: now, StateSince: now}
	// Background refreshes and linking the agent are separate reads from the detail request.
	if probe, ok := ctx.Value(sessionProbeKey{}).(*sessionProbe); ok {
		if probe.reads.Add(1) > 1 {
			run.State, run.Status, run.TurnError = proto.StateIdle, proto.StatusIdle, "stopped"
		}
		if probe.onRead != nil {
			probe.onRead()
		}
	}
	return json.Marshal(map[string]any{"sessions": []proto.Session{run}})
}
func (*projectionHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (*projectionHub) Broadcast(context.Context, assistant.Broadcast) {}
func (*projectionHub) Tell(string, any) error                         { return nil }
func (*projectionHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (*projectionHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*projectionHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*projectionHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}

type projectionStore struct {
	*platformtest.MemStore
	rolepipeline.PipelineStore
	queueErr, pipelineErr error
	pipeline              json.RawMessage
}

func (s *projectionStore) TaskPlansQueued(context.Context, time.Time) ([]db.TaskPlanRow, error) {
	return nil, s.queueErr
}
func (s *projectionStore) TaskPlansQueuedForTodos(context.Context, []string) ([]db.TaskPlanRow, error) {
	return nil, s.queueErr
}
func (s *projectionStore) TodoRolePipeline(context.Context, string) (*db.TodoRolePipelineRow, error) {
	if s.pipelineErr != nil {
		return nil, s.pipelineErr
	}
	if s.pipeline == nil {
		return nil, db.ErrTodoRolePipelineNotFound
	}
	return &db.TodoRolePipelineRow{TodoID: "todo_release", Pipeline: s.pipeline, Revision: 1}, nil
}

type batchStore struct{ *projectionStore }

func (s batchStore) TodoRolePipelines(ctx context.Context, ids []string) ([]*db.TodoRolePipelineRow, error) {
	row, err := s.TodoRolePipeline(ctx, ids[0])
	if errors.Is(err, db.ErrTodoRolePipelineNotFound) {
		return nil, nil
	}
	return []*db.TodoRolePipelineRow{row}, err
}

type deletingStore struct {
	batchStore
	afterRead func()
}

func (s *deletingStore) TodoRolePipelines(ctx context.Context, ids []string) ([]*db.TodoRolePipelineRow, error) {
	rows, err := s.batchStore.TodoRolePipelines(ctx, ids)
	if f := s.afterRead; f != nil {
		s.afterRead = nil
		f()
	}
	return rows, err
}

func (s *deletingStore) DeleteTodoRolePipeline(context.Context, string) error {
	s.pipeline = nil
	return nil
}

func newProjectionService(t *testing.T, hub *projectionHub, store assistant.Store) *assistant.Service {
	t.Helper()
	enabled := true
	if err := store.PutSetting(t.Context(), "assistant", assistant.Settings{CollaborationRoles: &enabled}); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}})
	createRelease(t, svc)
	return svc
}

func createRelease(t *testing.T, svc *assistant.Service) {
	t.Helper()
	now := time.Now().UTC()
	_, err := svc.CommitInboxTask(t.Context(), db.TodoRow{ID: "todo_release", Title: "Prepare release", Origin: "main", CreatedAt: now, UpdatedAt: now}, func(context.Context, db.TodoRow) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
}

func request(ctx context.Context, svc *assistant.Service, method, path string) *httptest.ResponseRecorder {
	res := httptest.NewRecorder()
	svc.ServeHTTP(res, httptest.NewRequestWithContext(ctx, method, path, nil))
	return res
}

const todos = "/api/v1/todos"

func TestProjectionLateBatchDoesNotRestoreDeletedPipeline(t *testing.T) {
	st := &deletingStore{batchStore: batchStore{&projectionStore{MemStore: &platformtest.MemStore{}}}}
	svc := newProjectionService(t, &projectionHub{}, st)
	st.pipeline = json.RawMessage(`{"todo_id":"todo_release","state":"running","stages":[{"role":"@dev","prompt":"Implement"}]}`)
	st.afterRead = func() {
		if res := request(t.Context(), svc, http.MethodDelete, todos+"/todo_release"); res.Code != http.StatusOK {
			t.Fatalf("delete: %d %s", res.Code, res.Body)
		}
	}
	request(t.Context(), svc, http.MethodGet, todos)
	if st.afterRead != nil || st.pipeline != nil {
		t.Fatal("delete did not run during the read")
	}
	createRelease(t, svc)
	res := request(t.Context(), svc, http.MethodGet, todos+"/todo_release")
	var body struct {
		Todo struct {
			Pipeline *assistantwire.RolePipelineSummary `json:"role_pipeline"`
		}
	}
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if res.Code != http.StatusOK || body.Todo.Pipeline != nil {
		t.Fatalf("new task inherited a deleted pipeline: %d %+v", res.Code, body.Todo.Pipeline)
	}
}

func TestProjectionQueueFailureRejectsFullAndBoundedReads(t *testing.T) {
	st := &projectionStore{MemStore: &platformtest.MemStore{}, queueErr: errors.New("queue unavailable")}
	svc := newProjectionService(t, &projectionHub{}, st)
	for _, path := range []string{todos, todos + "/todo_release"} {
		res := request(t.Context(), svc, http.MethodGet, path)
		if res.Code != http.StatusServiceUnavailable || res.Header().Get(assistantwire.TodoRevisionHeader) != "" {
			t.Errorf("GET %s: %d %s", path, res.Code, res.Body)
		}
	}
}

func TestProjectionPipelineReadFailureIsNotAbsence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		raw    json.RawMessage
		err    error
		status int
	}{
		{"absent", nil, nil, 200},
		{"unavailable", nil, errors.New("pipeline read failed"), 503},
		{"invalid", json.RawMessage("{"), nil, 503},
		{"null", json.RawMessage("null"), nil, 503},
	} {
		for _, mode := range []string{"batch", "single"} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				st := &projectionStore{MemStore: &platformtest.MemStore{}, pipelineErr: tc.err, pipeline: tc.raw}
				var store assistant.Store = st
				if mode == "batch" {
					store = batchStore{st}
				}
				svc := newProjectionService(t, &projectionHub{}, store)
				res := request(t.Context(), svc, http.MethodGet, todos)
				if res.Code != tc.status || tc.status != 200 && res.Header().Get(assistantwire.TodoRevisionHeader) != "" {
					t.Fatalf("got %d, want %d: %s", res.Code, tc.status, res.Body)
				}
			})
		}
	}
}

func TestProjectionPipelineAndTaskUseOneSessionSnapshot(t *testing.T) {
	for _, cancelRead := range []bool{false, true} {
		st := &projectionStore{MemStore: &platformtest.MemStore{}}
		svc := newProjectionService(t, &projectionHub{}, batchStore{st})
		res := request(t.Context(), svc, http.MethodPut, todos+"/todo_release/agents/box/run")
		if res.Code != http.StatusOK {
			t.Fatalf("link: %d %s", res.Code, res.Body)
		}
		st.pipeline = json.RawMessage(`{"todo_id":"todo_release","state":"running","stages":[{"role":"@dev","prompt":"Implement"}]}`)
		probe := &sessionProbe{}
		ctx, cancel := context.WithCancel(context.WithValue(t.Context(), sessionProbeKey{}, probe))
		if cancelRead {
			probe.onRead = cancel
		}
		res = request(ctx, svc, http.MethodGet, todos+"/todo_release")
		cancel()
		if probe.reads.Load() != 1 {
			t.Fatalf("session reads = %d", probe.reads.Load())
		}
		if cancelRead {
			if res.Code != http.StatusServiceUnavailable {
				t.Fatalf("cancelled projection: %d %s", res.Code, res.Body)
			}
			continue
		}
		var body struct {
			Todo struct {
				View     assistantwire.TodoSummary
				Pipeline *assistantwire.RolePipelineSummary `json:"role_pipeline"`
			}
		}
		if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if res.Code != http.StatusOK || body.Todo.Pipeline == nil || body.Todo.Pipeline.EffectiveState != assistantwire.RolePipelineEffectiveStateRunning || body.Todo.View.Section != assistantwire.TodoListSectionWorking {
			t.Fatalf("inconsistent pipeline and view: %d %s", res.Code, res.Body)
		}
	}
}
