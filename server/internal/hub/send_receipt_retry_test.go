package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/clientop/clientoptest"
)

// receiptSentStore is sentStore with the apps' operation receipts (client_ops) as db.DB keeps them.
type receiptSentStore struct {
	*sentStore
	ops *clientOpsStore
}

func newReceiptSentStore() *receiptSentStore {
	return &receiptSentStore{sentStore: newSentStore(), ops: &clientOpsStore{ops: map[string]db.ClientOp{}}}
}

func (s *receiptSentStore) BeginClientOp(ctx context.Context, op db.ClientOp) (*db.ClientOp, bool, error) {
	return s.ops.BeginClientOp(ctx, op)
}
func (s *receiptSentStore) ClientOp(ctx context.Context, id string) (*db.ClientOp, error) {
	return s.ops.ClientOp(ctx, id)
}
func (s *receiptSentStore) FinishClientOp(ctx context.Context, id, state string, result json.RawMessage) error {
	s.ops.mu.Lock()
	defer s.ops.mu.Unlock()
	if op, ok := s.ops.ops[id]; ok && op.State == "pending" { // WHERE state = 'pending'
		op.State, op.Result = state, result
		s.ops.ops[id] = op
	}
	return nil
}
func (s *receiptSentStore) ForgetClientOp(_ context.Context, id string) error {
	s.ops.mu.Lock()
	defer s.ops.mu.Unlock()
	if op, ok := s.ops.ops[id]; ok && op.State == "pending" {
		delete(s.ops.ops, id)
	}
	return nil
}
func (s *receiptSentStore) ReopenClientOp(_ context.Context, id, state string) (bool, error) {
	s.ops.mu.Lock()
	defer s.ops.mu.Unlock()
	op, ok := s.ops.ops[id]
	if !ok || op.State != state || state == "pending" {
		return false, nil
	}
	op.State, op.Result = "pending", nil
	s.ops.ops[id] = op
	return true, nil
}

func TestMessageRetryAfterRefusalWithOpIDIsSent(t *testing.T) {
	clientoptest.CheckRetryWithOpID(t, func(reply func(context.Context) error) (http.Handler, string, clientoptest.OpReader) {
		store := newReceiptSentStore()
		h := newTestHub(t)
		h.store = store
		pipeNode(t, h, "box", reply)
		return h.routes(), h.cfg.Token, store
	})
}

// Only a recorded failure that reached no session is reopened by its retry; one that may have typed something, a
// delivered message, and a receipt a restart left without an answer are answered from their receipt.
func TestMessageReceiptReopensOnlyWhatTypedNothing(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   bool
	}{
		{http.StatusOK, `{}`, false},
		{http.StatusAccepted, `{"delivered":"later"}`, false},
		{http.StatusConflict, `{"code":"runtime_error","error":"x"}`, true},
		{http.StatusConflict, `{"code":"input_draft","delivered":"none"}`, true},
		{http.StatusServiceUnavailable, `{"code":"node_unreachable"}`, true},
		{http.StatusBadGateway, `{"code":"timeout","delivered":"unknown"}`, false},
		{http.StatusConflict, `{"delivered":"yes"}`, false},
	} {
		if got := messageTypedNothing(tc.status, []byte(tc.body)); got != tc.want {
			t.Errorf("typed nothing(%d, %s) = %v, want %v", tc.status, tc.body, got, tc.want)
		}
	}
	// A receipt a restart left without an answer is not reopened: its outcome stays unknown.
	store := newReceiptSentStore()
	h := &Hub{store: store}
	store.ops.ops["x"] = db.ClientOp{ID: "x", Kind: "message", State: "unknown"}
	if h.reopenMessageOp(&db.ClientOp{ID: "x", Kind: "message", State: "unknown"}) {
		t.Fatal("reopened a receipt with no recorded answer")
	}
	if h.reopenMessageOp(&db.ClientOp{ID: "x", Kind: "message", State: "done", Result: json.RawMessage(`{"status":200,"body":"e30="}`)}) {
		t.Fatal("reopened a delivered message")
	}
}
