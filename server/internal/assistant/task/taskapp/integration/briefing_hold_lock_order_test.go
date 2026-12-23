package integration_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
)

// holdAcceptanceWriteStore stops the first acceptance book write after it is armed until release. The manager holds
// s.accept.mu across that write, as it does across every write of the book.
type holdAcceptanceWriteStore struct {
	*db.DB
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *holdAcceptanceWriteStore) PutAcceptanceSettings(ctx context.Context, asks, outside any) error {
	if s.armed.CompareAndSwap(true, false) {
		s.once.Do(func() { close(s.entered) })
		<-s.release
	}
	return s.DB.PutAcceptanceSettings(ctx, asks, outside)
}

// goroutineID is the calling goroutine's id, from the first line of its own stack.
func goroutineID() string {
	buf := make([]byte, 64)
	buf = buf[:runtime.Stack(buf, false)]
	id, _, _ := strings.Cut(strings.TrimPrefix(string(buf), "goroutine "), " ")
	return id
}

// blockedStack waits until goroutine id is blocked on a mutex and returns its stack.
func blockedStack(t *testing.T, what, id string) string {
	t.Helper()
	head := regexp.MustCompile(`(?m)^goroutine ` + regexp.QuoteMeta(id) + ` \[([^\]]*)\]:\n`)
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		buf := make([]byte, 1<<22)
		all := string(buf[:runtime.Stack(buf, true)])
		if loc := head.FindStringSubmatchIndex(all); loc != nil {
			stack := all[loc[1]:]
			if end := strings.Index(stack, "\n\ngoroutine "); end >= 0 {
				stack = stack[:end]
			}
			if state := all[loc[2]:loc[3]]; (strings.Contains(state, "sync") || strings.Contains(state, "semacquire")) &&
				strings.Contains(stack, "sync.(*") {
				return stack
			}
		}
		runtime.Gosched()
	}
	t.Fatalf("%s never blocked on a mutex", what)
	return ""
}

// createTodo creates a to-do over HTTP in a goroutine; it reports its goroutine id and closes done when it returns.
func createTodo(s *assistant.Service, title string) (id <-chan string, done <-chan struct{}) {
	ids, finished := make(chan string, 1), make(chan struct{})
	go func() {
		defer close(finished)
		ids <- goroutineID()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos", strings.NewReader(fmt.Sprintf(`{"title":%q}`, title)))
		s.ServeHTTP(httptest.NewRecorder(), req)
	}()
	return ids, finished
}

// While the acceptance book is being written (s.accept.mu held), a to-do write that recounts the conversations' work
// waits for the book's held decisions before it takes s.todos.mu, never under it, so another to-do write can still
// take s.todos.mu: the order that keeps a write of the book that then takes s.todos.mu (an outside decision with an
// action) from deadlocking against it (#39237). loadedTodoReport reads that work through the same withTodoWorkSource.
func TestTodoWritesWaitForTheAcceptanceBookOutsideTheTodoLock(t *testing.T) {
	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	hub := newStopGateHub(t)
	st := &holdAcceptanceWriteStore{DB: database, entered: make(chan struct{}), release: make(chan struct{})}
	s := newStopGateService(t, hub, st, nil, nil)
	todoID := createStopGateTodo(t, s, hub, "01a27901-lock-a", "Acceptance lock order task")
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(st.release) }) }
	t.Cleanup(release)

	st.armed.Store(true)
	asked := make(chan error, 1)
	go func() { // an owner decision: posting it writes the acceptance book
		_, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
			"todo_id": todoID, "verdict": "needs_user", "prior_decision": "none", "why_owner": "irreversible",
			"new_context": "The rollout plan needs the owner's approval", "headline": "Approve the rollout plan",
			"reason": "Approve the rollout plan before the cutover", "recommend": "Approve the rollout", "cost_of_waiting": "The rollout stays paused",
			"options": []map[string]string{{"label": "Approve the rollout", "leads_to": "Proceed with the cutover"}, {"label": "Hold the rollout", "leads_to": "Keep the current version"}},
		})
		asked <- err
	}()
	waitChan(t, "the acceptance book's write", 8*time.Second, st.entered)

	firstID, firstDone := createTodo(s, "First to-do while the book is written")
	first := blockedStack(t, "the first to-do write", <-firstID)
	if !strings.Contains(first, "briefingHolds") || strings.Contains(first, "todoWorkSource") {
		t.Fatalf("the first to-do write waits for the acceptance book under s.todos.mu:\n%s", first)
	}
	secondID, secondDone := createTodo(s, "Second to-do while the book is written")
	if second := blockedStack(t, "the second to-do write", <-secondID); strings.Contains(second, "sync.(*RWMutex).Lock") {
		t.Fatalf("the second to-do write is held off s.todos.mu by a write waiting for the acceptance book:\n%s", second)
	}

	release()
	waitChan(t, "the first to-do write", 8*time.Second, firstDone)
	waitChan(t, "the second to-do write", 8*time.Second, secondDone)
	select {
	case err := <-asked:
		if err != nil {
			t.Fatalf("needs_user: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("the decision did not finish after its write was released")
	}
}
