//go:build !windows

package planstarttest_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A runtime without isolation runs a visitor's first message inside session.start, before it answers with the session it
// made. What that session asks the hub for meanwhile is the visitor's, listed or not, named or not: marked, never as an
// owner's, with nothing saved here and no memory. A conversation asks under the id the hub gave it, so it is listed its
// reply tool. The owner's session there from before the start asks as ever. Once the start answered, a new session there
// is the owner's again; when its answer was lost, not yet. A request that names no session, or none of the runtime's, is
// the visitor's as long as their session is there.
func TestVisitorsRuntimeSessionAsksAsTheVisitorsFromItsStart(t *testing.T) {
	const given, picked, owners = "9e1a2b3c-4d5e-4f6a-8b9c-0d1e2f3a4b5c", "ext-picked-1", "ext-owners-1"
	for _, c := range []struct {
		name, method string
		lost         bool
	}{{"agent", "session.start", false}, {"conversation", "assistant.send", false}, {"agent whose answer is lost", "session.start", true}} {
		t.Run(c.name, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(visitorTestSockDir(t))
			if err != nil {
				t.Fatal(err)
			}
			h := newVisitorNodeHarness(t, home, nil)
			conversation, cwd := c.method == "assistant.send", h.cwd
			if conversation {
				cwd = filepath.Join(h.dir, "assistant")
			}
			var mu sync.Mutex
			var asked []map[string]any
			answer := h.peer.OnRequest
			h.peer.OnRequest = func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
				switch method {
				case "mcp.tools", "mcp.call", proto.MethodMailAttachment:
					p := map[string]any{"method": method}
					_ = json.Unmarshal(raw, &p)
					mu.Lock()
					asked = append(asked, p)
					mu.Unlock()
					if method == "mcp.call" {
						return proto.TextResult("answered", false), nil
					}
					return map[string]any{"tools": []map[string]any{{"name": "kb_search", "description": "KB"}}}, nil
				}
				return answer(ctx, method, raw)
			}
			conn, err := net.DialTimeout("unix", filepath.Join(h.sockDir, "r.sock"), 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			rt := rpc.New("extrt", conn)
			row := func(id string) map[string]any {
				return map[string]any{"session_id": id, "cwd": cwd, "agent": "extrt", "status": "working", "assistant": conversation}
			}
			// list has the runtime list ids, and waits until the node does.
			list := func(ids ...string) {
				var rows []any
				for _, id := range ids {
					rows = append(rows, row(id))
				}
				_ = rt.Notify("runtime.sessions", map[string]any{"sessions": rows})
				tick := time.NewTicker(20 * time.Millisecond)
				defer tick.Stop()
				for end := time.Now().Add(10 * time.Second); ; <-tick.C {
					if raw, _ := h.call("sessions.list", map[string]any{}); strings.Contains(string(raw), ids[len(ids)-1]) {
						return
					} else if time.Now().After(end) {
						t.Errorf("the node never listed %v: %s", ids, raw)
						return
					}
				}
			}
			// ask is what session's call of mail_list, and its list, are asked of the hub as.
			ask := func(ctx context.Context, session string, visitor bool, as string) {
				t.Helper()
				mu.Lock()
				asked = nil
				mu.Unlock()
				_ = rt.Call(ctx, "mcp.tools", map[string]any{"session_id": session, "assistant": conversation}, nil)
				if err := rt.Call(ctx, "mcp.call", map[string]any{"name": "mail_list", "args": map[string]any{}, "session_id": session, "assistant": conversation}, nil); err != nil {
					t.Errorf("%q: mail_list: %v", session, err)
				}
				mu.Lock()
				defer mu.Unlock()
				if len(asked) == 0 {
					t.Errorf("%q: the hub was asked nothing", session)
				}
				for _, p := range asked {
					if (p["visitor"] == true) != visitor || as != "" && p["session_id"] != as {
						t.Errorf("%q: asked the hub as %v, want visitor %v, session %q", session, p, visitor, as)
					}
				}
			}
			save := func(ctx context.Context, session string) proto.ToolResult {
				var res proto.ToolResult
				if err := rt.Call(ctx, "mcp.call", map[string]any{"name": "mail_save_attachment", "session_id": session, "assistant": conversation,
					"args": map[string]any{"account_id": "a", "uid": 1, "attachment_id": "1"}}, &res); err != nil {
					t.Error(err)
				}
				return res
			}
			rt.OnRequest = func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
				if method != "session.start" {
					return map[string]any{"ok": true}, nil
				}
				ask(ctx, picked, true, picked)
				ask(ctx, "", true, "")
				ask(ctx, given, true, given) // what a runtime names the session it is making by
				list(owners, picked)
				ask(ctx, picked, true, map[bool]string{true: given, false: picked}[conversation])
				ask(ctx, owners, false, owners)
				if res := save(ctx, picked); !res.IsError {
					t.Errorf("the owner's mail attachment was saved for the visitor's: %+v", res)
				}
				if c.lost {
					return nil, &rpc.Error{Code: "timeout", Message: "no answer", Data: json.RawMessage(`{"delivered":"unknown"}`)}
				}
				return map[string]any{"session": proto.Session{SessionID: picked, Agent: "extrt", Cwd: cwd, Status: proto.StatusIdle}}, nil
			}
			go func() { _ = rt.Serve(t.Context(), conn) }()
			if err := rt.Call(t.Context(), "runtime.hello", map[string]any{"runtime": "extrt", "agent": "extrt", "version": "1.0.0", "protocol": 1,
				"caps":      map[string]any{"assistant": true, "remote_agent": true, "start": true, "send": true},
				"launchers": []any{map[string]any{"name": "extrt", "agent": "extrt"}}}, nil); err != nil {
				t.Fatal(err)
			}
			list(owners)
			start := map[string]any{"cwd": cwd, "launcher": "extrt", "prompt": "hi", "session_id": given, "visitor": true}
			if conversation {
				start = map[string]any{"cwd": cwd, "launcher": "extrt", "text": "hi", "new_session_id": given, "visitor": true, "origin": "channel", "origin_known": true}
			}
			_, err = h.call(c.method, start)
			var failed *rpc.Error
			if (err != nil) != c.lost || err != nil && !errors.As(err, &failed) {
				t.Fatalf("the start: %v", err)
			}
			list(owners, picked, "ext-later-1")
			ask(t.Context(), picked, true, picked)
			ask(t.Context(), "ext-later-1", c.lost, "ext-later-1")
			ask(t.Context(), owners, false, owners)
			ask(t.Context(), "", true, "")
			ask(t.Context(), "made-up-1", true, "made-up-1")
		})
	}
}
