package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// closeoutOwnerReply is a closeout stopping on the owner: the shape the pending-approval sweep forces (#35740).
const closeoutOwnerReply = "Plan drafted.\n<closeout status=\"blocked\">\nunblock: user\n" +
	"waiting: the owner approves docs/plan.md\n</closeout>"

// closeoutSnapshotHub accumulates work_ cards across snapshots. Devices are intentionally absent in the env so
// fleet mode is off and the snapshot carries Interactions to the hub (fleet mode hands cards to the fleet channel).
type closeoutSnapshotHub struct {
	*settleIntegrationHub
	mu        sync.Mutex
	workCards []proto.Interaction
	workDone  <-chan struct{}
}

func (h *closeoutSnapshotHub) Snapshot(ctx context.Context, snap assistant.Snapshot) (assistant.SnapshotResult, error) {
	h.mu.Lock()
	for _, ix := range snap.Interactions {
		if strings.HasPrefix(ix.ID, "work_") {
			h.workCards = append(h.workCards, ix)
		}
	}
	h.mu.Unlock()
	return h.settleIntegrationHub.Snapshot(ctx, snap)
}

func (h *closeoutSnapshotHub) workCardIDs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	seen := map[string]bool{}
	var ids []string
	for _, ix := range h.workCards {
		if !seen[ix.ID] {
			seen[ix.ID] = true
			ids = append(ids, ix.ID)
		}
	}
	return ids
}

func waitCloseoutTriage(t *testing.T, hub *closeoutSnapshotHub) {
	t.Helper()
	select {
	case <-hub.workDone:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for closeout triage")
	}
}

type closeoutWorkStore struct {
	*dispositionTestStore
	mu     sync.Mutex
	rows   map[[2]string]db.SessionWork
	workCh chan struct{}
}

func newCloseoutWorkStore() *closeoutWorkStore {
	return &closeoutWorkStore{
		dispositionTestStore: newDispositionTestStore(),
		rows:                 map[[2]string]db.SessionWork{},
		workCh:               make(chan struct{}, 4),
	}
}

func (s *closeoutWorkStore) PutSessionWork(_ context.Context, w db.SessionWork) error {
	s.mu.Lock()
	s.rows[[2]string{w.MachineID, w.SessionID}] = w
	s.mu.Unlock()
	select {
	case s.workCh <- struct{}{}:
	default:
	}
	return nil
}

func (s *closeoutWorkStore) SessionWorks(_ context.Context, _ time.Time) ([]db.SessionWork, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows := make([]db.SessionWork, 0, len(s.rows))
	for _, row := range s.rows {
		rows = append(rows, row)
	}
	return rows, nil
}

func (s *closeoutWorkStore) PruneSessionWork(context.Context, time.Time) error { return nil }
func (s *closeoutWorkStore) AddWorkEvent(context.Context, db.WorkEvent) error  { return nil }
func (s *closeoutWorkStore) WorkEvents(context.Context, time.Time) ([]db.WorkEvent, error) {
	return nil, nil
}

func newCloseoutCardEnv(t *testing.T, supervised, background bool) (*assistant.Service, *closeoutSnapshotHub) {
	t.Helper()
	ctx := t.Context()
	base := newSettleIntegrationHub(t, `{"verdict":"waiting","reason":"supervisor will decide"}`)
	base.hello.Agents.Triage.SettleSeconds = 1
	st := newCloseoutWorkStore()
	hub := &closeoutSnapshotHub{settleIntegrationHub: base, workDone: st.workCh}
	if err := st.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": "owner"}); err != nil {
		t.Fatal(err)
	}
	const todoID = "todo_closeout_card"
	now := time.Now().UTC().Add(-time.Minute)
	if supervised {
		if err := st.CreateTodo(ctx, db.TodoRow{
			ID: todoID, Title: "Fix the closeout card", Origin: "owner", ItemType: db.ItemTypeTask,
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.LinkTodoAgentWithSource(ctx, todoID, "box", "s1", "Fix", "/code/app", "claude", "", "", "", now); err != nil {
			t.Fatal(err)
		}
		if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID: todoID, Supervisor: "owner", SupervisorSource: "manual", State: "pending_review",
			Reviews: json.RawMessage(`[]`), UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	sess := proto.Session{SessionID: "s1", MachineID: "box", Agent: "claude", Cwd: "/code/app",
		Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: time.Now().UTC()}
	if background {
		sess.Background = []proto.BackgroundTask{{ID: "bg1", Kind: "shell", Description: "batch job"}}
	}
	hub.setSessions("box", sess)
	hub.setItems("s1", proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: closeoutOwnerReply, TS: time.Now()})
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
	t.Cleanup(svc.Close)
	if code, body := resumeHTTPJSON(t, svc, "PUT", "/api/v1/agents/triage", map[string]any{
		"enabled": true, "auto_continue": true, "wake": true, "decide": true,
	}); code != 200 {
		t.Fatalf("put triage switches: %d %s", code, body)
	}
	return svc, hub
}

func waitWorkCardCount(t *testing.T, hub *closeoutSnapshotHub, want int) []string {
	t.Helper()
	waitSettleUntil(t, "work card count", 10*time.Second, func() bool {
		return len(hub.workCardIDs()) == want
	})
	return hub.workCardIDs()
}

// Supervised open task: the closeout owner hold stays with the supervisor delivery_hold pipeline; the generic
// work_ card must never reach the owner (#13191). The delivery_hold signal is covered by the root package's
// TestDeliveryHoldGoesToItsSupervisorOnce.
func TestCloseoutOwnerCardSupervisedGoesToSupervisor(t *testing.T) {
	svc, hub := newCloseoutCardEnv(t, true, false)
	svc.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: "s1"})
	waitCloseoutTriage(t, hub)
	if ids := hub.workCardIDs(); len(ids) != 0 {
		t.Fatalf("supervised closeout opened work cards %v", ids)
	}
}

// Running background jobs: a closeout forced by a PENDING-APPROVAL marker in a draft file (#35740) must not push the
// generic owner card while the session's own background work is still running.
func TestCloseoutOwnerCardBackgroundStillRunning(t *testing.T) {
	svc, hub := newCloseoutCardEnv(t, false, true)
	svc.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: "s1"})
	waitCloseoutTriage(t, hub)
	if ids := hub.workCardIDs(); len(ids) != 0 {
		t.Fatalf("background closeout opened work cards %v", ids)
	}
}

// Positive control: a bare terminal session with no supervisor and no background work still gets the closeout card.
func TestCloseoutOwnerCardBareTerminalOpens(t *testing.T) {
	svc, hub := newCloseoutCardEnv(t, false, false)
	svc.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: "s1"})
	waitCloseoutTriage(t, hub)
	if ids := waitWorkCardCount(t, hub, 1); len(ids) != 1 {
		t.Fatalf("bare terminal closeout cards = %v, want one", ids)
	}
}
