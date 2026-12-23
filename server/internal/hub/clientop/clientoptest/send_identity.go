package clientoptest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/clientop"
	"github.com/nwverse/persona/server/internal/hub/updateprogram/upgradetest"
	"github.com/nwverse/persona/server/internal/rpc"
)

// SentMessages keeps sent_messages like the table does.
type SentMessages struct {
	mu   sync.Mutex
	rows map[string]SentRow
}

type SentRow struct {
	machine, session, state string
}

func (s *SentMessages) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rows[args[0].(string)]
}

func (r SentRow) Scan(dest ...any) error {
	if r.state == "" {
		return pgx.ErrNoRows
	}
	*dest[0].(*string), *dest[1].(*string), *dest[2].(*string) = r.machine, r.session, r.state
	return nil
}

func (s *SentMessages) ClaimSend(_ context.Context, id, machine, session string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rows == nil {
		s.rows = map[string]SentRow{}
	}
	if st, ok := s.rows[id]; ok {
		return st.state, nil
	}
	s.rows[id] = SentRow{machine, session, db.SendStateSending}
	return "", nil
}

func (s *SentMessages) SettleSend(_ context.Context, id, state string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if state == "" {
		delete(s.rows, id)
	} else {
		row := s.rows[id]
		row.state = state
		s.rows[id] = row
	}
	return nil
}

type SendToTarget func(machine, session, body string) *httptest.ResponseRecorder
type ReceiptStore interface {
	clientop.SendClaimer
	SettleSend(context.Context, string, string) error
}

const identityMessage = `{"text":"hello","client_msg_id":"identity-1"}`

func CheckSendOwnerChange(t *testing.T, store clientop.SendClaimer, open func(*rpc.Peer, *rpc.Peer) (func(string) *httptest.ResponseRecorder, func())) {
	entered, resume := make(chan struct{}), make(chan struct{})
	var dispatched, notified atomic.Int32
	a, _ := upgradetest.TestRPCPair(t, nil, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == assistantwire.MethodSendParams {
			var p assistantwire.SendParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			close(entered)
			<-resume
			return map[string]any{"params": p.Params}, nil
		}
		if method == devicewire.MethodCall {
			dispatched.Add(1)
		}
		return map[string]any{}, nil
	}, nil)
	b, _ := upgradetest.TestRPCPair(t, nil, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == devicewire.MethodCall || method == assistantwire.MethodKeepUndelivered {
			dispatched.Add(1)
		}
		return map[string]any{}, nil
	}, func(event string, _ json.RawMessage) {
		if event == assistantwire.EventConversationSent {
			notified.Add(1)
		}
	})
	send, move := open(a, b)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- send(identityMessage) }()
	select {
	case <-entered:
	case w := <-done:
		t.Fatalf("send ended before SendParams: %d %s", w.Code, w.Body)
	}
	move()
	close(resume)
	w := <-done
	// A reply on the same pipe follows all earlier events.
	if err := b.Call(t.Context(), "barrier", nil, nil); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if json.Unmarshal(w.Body.Bytes(), &body) != nil || body["delivered"] != "none" || w.Code != http.StatusConflict ||
		dispatched.Load() != 0 || notified.Load() != 0 {
		t.Fatalf("moved send: %d %s dispatches=%d new manager notices=%d", w.Code, w.Body, dispatched.Load(), notified.Load())
	}
	if state, err := store.ClaimSend(t.Context(), "identity-1", "box", "s1"); err != nil || state != "" {
		t.Fatalf("undelivered claim blocks a safe retry: %q, %v", state, err)
	}
}

func CheckFlightTarget(t *testing.T, open func(*testing.T, rpc.Handler) SendToTarget) {
	synctest.Test(t, func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		send := open(t, func(context.Context, string, json.RawMessage) (any, error) {
			close(entered)
			<-release
			return map[string]any{}, nil
		})
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- send("box", "s1", identityMessage) }()
		<-entered
		conflict := make(chan *httptest.ResponseRecorder, 1)
		go func() { conflict <- send("other", "s1", identityMessage) }()
		synctest.Wait()
		select {
		case w := <-conflict:
			checkSendConflict(t, w)
		default:
			t.Error("a different machine waited for the original flight")
		}
		close(release)
		if w := <-done; w.Code != http.StatusOK {
			t.Fatalf("original send: %d %s", w.Code, w.Body)
		}
		checkSendConflict(t, send("box", "other", identityMessage))
	})
}

func checkSendConflict(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	var body map[string]any
	if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &body) != nil || body["delivered"] != "none" {
		t.Errorf("target reuse: %d %s", w.Code, w.Body)
	}
}

func CheckReceiptTarget(t *testing.T, store ReceiptStore, id string, send SendToTarget) {
	t.Helper()
	if state, err := store.ClaimSend(t.Context(), id, "box", "s1"); state != "" || err != nil {
		t.Fatalf("first claim: %q, %v", state, err)
	}
	if err := store.SettleSend(t.Context(), id, db.SendStateDelivered); err != nil {
		t.Fatal(err)
	}
	for _, target := range [][2]string{{"other", "s1"}, {"box", "other"}, {"box", "s1"}} {
		w := send(target[0], target[1], `{"text":"retry","client_msg_id":"`+id+`"}`)
		if target == [2]string{"box", "s1"} {
			if w.Code != http.StatusOK {
				t.Errorf("original receipt: %d %s", w.Code, w.Body)
			}
		} else {
			checkSendConflict(t, w)
		}
	}
}

func CheckRestartReplay(t *testing.T, restart func(*rpc.Peer, func(context.Context) error, string) *httptest.ResponseRecorder) {
	var prepared, spoke, sent atomic.Int32
	send := func() {
		peer, _ := upgradetest.TestRPCPair(t, nil, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			if method != assistantwire.MethodSendParams {
				return map[string]any{}, nil
			}
			prepared.Add(1)
			var p assistantwire.SendParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			return map[string]any{"params": p.Params}, nil
		}, func(event string, _ json.RawMessage) {
			if event == assistantwire.EventUserSpoke {
				spoke.Add(1)
			}
		})
		if w := restart(peer, func(context.Context) error { sent.Add(1); return nil }, identityMessage); w.Code != http.StatusOK {
			t.Fatalf("send: %d %s", w.Code, w.Body)
		}
		if err := peer.Call(t.Context(), "barrier", nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	send()
	send() // a fresh Hub with the same receipt and a newer question waiting
	if spoke.Load() != 1 || prepared.Load() != 1 || sent.Load() != 1 {
		t.Fatalf("including restart retry: user_spoke=%d preparations=%d node sends=%d", spoke.Load(), prepared.Load(), sent.Load())
	}
}
