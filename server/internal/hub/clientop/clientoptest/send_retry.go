package clientoptest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

const sendPath = "/api/v1/sessions/box/s1/messages"

type OpReader interface {
	ClientOp(context.Context, string) (*db.ClientOp, error)
}

type ConnectManager func(func(string, json.RawMessage) (any, error))

// A node delivery refusal (dialog_open or not_delivered with delivered=none) maps to HTTP 409 and records the
// client_ops receipt as "failed" instead of 502 + "unknown".
func CheckDeliveryRefusal(t *testing.T, open func(*testing.T, rpc.Handler) (http.Handler, string, OpReader)) {
	for _, tc := range []struct {
		name, opID, code, data, dialog string
		screenReads                    int32
	}{
		{name: "named dialog", opID: "00000000-0000-4000-8000-000000000502", code: "dialog_open", data: `{"delivered":"none","dialog":"Choose a workspace"}`, dialog: "Choose a workspace"},
		{name: "host dialog", opID: "00000000-0000-4000-8000-000000000503", code: "dialog_open", data: `{"delivered":"none"}`, dialog: "Select a model", screenReads: 1},
		{name: "other refusal", opID: "00000000-0000-4000-8000-000000000504", code: "not_delivered", data: `{"delivered":"none"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads atomic.Int32
			handler, token, store := open(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				switch method {
				case "session.send":
					return nil, &rpc.Error{Code: tc.code, Message: "refused", Data: json.RawMessage(tc.data)}
				case "session.screen":
					reads.Add(1)
					return map[string]string{"text": "Select a model\n❯ 1. Default\n  2. Other\nEnter to select · Esc to cancel\n"}, nil
				default:
					return map[string]any{}, nil
				}
			})
			req := httptest.NewRequest(http.MethodPost, sendPath, strings.NewReader(`{"text":"hello"}`))
			req.RemoteAddr = "127.0.0.1:12345"
			req.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}, "X-Persona-Op-Id": {tc.opID}}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			var out map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatalf("decode response %d %q: %v", w.Code, w.Body.String(), err)
			}
			if w.Code != http.StatusConflict || out["code"] != tc.code || out["delivered"] != "none" {
				t.Fatalf("response = %d %v, want 409 code=%q delivered=none", w.Code, out, tc.code)
			}
			if tc.dialog != "" && (out["dialog"] != tc.dialog || out["machine_id"] != "box" || out["session_id"] != "s1") {
				t.Fatalf("response = %v, want dialog %q on box/s1", out, tc.dialog)
			}
			if n := reads.Load(); n != tc.screenReads {
				t.Fatalf("read the terminal %d time(s), want %d", n, tc.screenReads)
			}
			op, err := store.ClientOp(context.Background(), tc.opID)
			if err != nil || op == nil || op.State != "failed" {
				t.Fatalf("client_op = %+v (err=%v), want state=failed", op, err)
			}
		})
	}
}

// #15251: 503 assistant_offline from sendMessageOnce (assistantSend or todoHandoff) happens before ClaimSend / deliverOnce,
// so the response carries delivered:"none" and retryable:true, ForgetClientOp drops the receipt, and retrying with the
// same X-Persona-Op-Id succeeds once the assistant reconnects.
func CheckOfflineRetry(t *testing.T, open func(*testing.T, bool) (http.Handler, string, OpReader, func() int32, ConnectManager)) {
	for _, tc := range []struct {
		name      string
		opID      string
		assistant bool
		body      string
	}{
		{
			name:      "assistant_send",
			opID:      "00000000-0000-4000-8000-000000000511",
			assistant: true,
			body:      `{"text":"hello assistant"}`,
		},
		{
			name:      "todo_handoff",
			opID:      "00000000-0000-4000-8000-000000000512",
			assistant: false,
			body:      `{"text":"work on todo","todo_id":"todo-1"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, token, store, typed, connect := open(t, tc.assistant)
			post := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, sendPath, strings.NewReader(tc.body))
				req.RemoteAddr = "127.0.0.1:12345"
				req.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}, "X-Persona-Op-Id": {tc.opID}}
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, req)
				return w
			}

			// 1. While the assistant is offline, return 503 with delivered:"none", retryable:true and release client_ops.
			w := post()
			var out map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatalf("decode offline response %d %q: %v", w.Code, w.Body.String(), err)
			}
			if w.Code != http.StatusServiceUnavailable || out["code"] != assistantwire.CodeAssistantOffline ||
				out["delivered"] != "none" || out["retryable"] != true {
				t.Fatalf("offline response = %d %v, want 503 assistant_offline delivered=none retryable=true", w.Code, out)
			}
			if typed() != 0 {
				t.Fatalf("node was called while assistant was offline: %d", typed())
			}
			if op, err := store.ClientOp(context.Background(), tc.opID); err != nil || op != nil {
				t.Fatalf("client_op after assistant_offline = %+v (err=%v), want forgotten (nil)", op, err)
			}

			// 2. Reconnect the assistant manager and retry with the exact same X-Persona-Op-Id.
			connect(func(method string, raw json.RawMessage) (any, error) {
				switch method {
				case assistantwire.MethodSendParams:
					var p assistantwire.SendParams
					_ = json.Unmarshal(raw, &p)
					return map[string]any{"params": p.Params}, nil
				case assistantwire.MethodTodoHandoff:
					var p assistantwire.TodoHandoff
					_ = json.Unmarshal(raw, &p)
					return assistantwire.TodoHandoffResult{Found: true, Text: p.Text}, nil
				default:
					return map[string]any{"ok": true}, nil
				}
			})

			w = post()
			if w.Code != http.StatusOK {
				t.Fatalf("retry after reconnect = %d %s, want 200", w.Code, w.Body.String())
			}
			if typed() != 1 {
				t.Fatalf("node typed = %d, want 1", typed())
			}
		})
	}
}

// postOp sends a message as the iOS app does: the message's id is its op id (X-Persona-Op-Id) and its client_msg_id.
func postOp(t *testing.T, token string, mux http.Handler, opID, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest("POST", sendPath, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "X-Persona-Op-Id": {opID}}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	out := map[string]any{}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

// The main chat's Agent refused a message before typing anything (2026-12-14: Antigravity's sign-in had expired, the
// runtime answered a coded error with no "delivered"); once it was signed in again, the iPhone's retry of that red
// message, under the same op id, came back with the recorded 409 in a millisecond without reaching the computer, while
// the same words as a new message went. The refusal stays recorded (a client that lost the answer reads it), but the
// same request asked again is sent, once. A send whose outcome is unknown is answered from its receipt, never typed twice.
func CheckRetryWithOpID(t *testing.T, open func(func(context.Context) error) (http.Handler, string, OpReader)) {
	var typed atomic.Int32
	var fail atomic.Pointer[rpc.Error] // the node's next answer: a refusal, or nil to type the message
	mux, token, store := open(func(context.Context) error {
		if err := fail.Swap(nil); err != nil {
			return err
		}
		typed.Add(1)
		return nil
	})
	body := `{"text":"今天天气怎么样"}`

	for _, tc := range []struct {
		name, id string
		refusal  *rpc.Error
		status   int
		state    string
	}{
		{"runtime error without delivered", "8a67d787-0000-4000-8000-000000000001",
			&rpc.Error{Code: "runtime_error", Message: "Native Antigravity automatic sign-in recovery is paused"}, http.StatusConflict, "failed"},
		{"computer away, delivered none", "8a67d787-0000-4000-8000-000000000002",
			&rpc.Error{Code: "runtime_away", Message: "not connected", Data: json.RawMessage(`{"delivered":"none"}`)}, http.StatusConflict, "failed"},
	} {
		before := typed.Load()
		fail.Store(tc.refusal)
		if code, _ := postOp(t, token, mux, tc.id, body); code != tc.status {
			t.Fatalf("%s: refused send = %d", tc.name, code)
		}
		if op, _ := store.ClientOp(context.Background(), tc.id); op == nil || op.State != tc.state {
			t.Fatalf("%s: the refusal's receipt = %+v, want it kept %s", tc.name, op, tc.state)
		}
		if code, out := postOp(t, token, mux, tc.id, body); code != http.StatusOK || typed.Load() != before+1 {
			t.Fatalf("%s: retry after the refusal = %d %v, typed %d", tc.name, code, out, typed.Load()-before)
		}
		if op, _ := store.ClientOp(context.Background(), tc.id); op == nil || op.State != "done" {
			t.Fatalf("%s: receipt after the retry = %+v", tc.name, op)
		}
		if code, _ := postOp(t, token, mux, tc.id, body); code != http.StatusOK || typed.Load() != before+1 {
			t.Fatalf("%s: a delivered message was typed again: %d", tc.name, code)
		}
		if code, _ := postOp(t, token, mux, tc.id, `{"text":"another"}`); code != http.StatusConflict || typed.Load() != before+1 {
			t.Fatalf("%s: other words under a used id = %d", tc.name, code)
		}
	}

	// It may have been typed: the retry gets the recorded answer and nothing is typed.
	const maybe = "8a67d787-0000-4000-8000-000000000003"
	before := typed.Load()
	fail.Store(&rpc.Error{Code: "send_now_in_doubt", Message: "in doubt", Data: json.RawMessage(`{"delivered":"unknown"}`)})
	code, first := postOp(t, token, mux, maybe, body)
	if first["delivered"] != "unknown" {
		t.Fatalf("in-doubt send = %d %v", code, first)
	}
	if again, out := postOp(t, token, mux, maybe, body); again == http.StatusOK || typed.Load() != before {
		t.Fatalf("retry of an in-doubt send = %d %v, typed %d", again, out, typed.Load()-before)
	}
}
