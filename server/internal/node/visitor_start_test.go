package node

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

// What a visitor's Codex in a terminal asks the hub for its tools is the visitor's from the moment it runs: under the id
// the hub gave its start until the start answers, then under its thread, with the visitor's mark on each, a call that
// names the thread for its tools' visibility alone included. The owner's asks as it did, unmarked.
func TestVisitorTerminalCodexAsksAsTheVisitor(t *testing.T) {
	const given, prompt = "9e1a2b3c-4d5e-4f6a-8b9c-0d1e2f3a4b5c", "look into it"
	for _, visitor := range []bool{true, false} {
		t.Run(map[bool]string{true: "visitor", false: "owner"}[visitor], func(t *testing.T) {
			n, f := stalledCodexNode(t)
			withCodexWaits(t)
			codexStartWait = 5 * time.Second
			hub := withFakeHub(t, n)
			home := filepath.Dir(n.dir)
			cwd := filepath.Join(home, "proj")
			ask := func() (asked []map[string]any) {
				for _, line := range []string{`{"kind":"mcp.tools","pane":"w1:p2"}`, `{"kind":"mcp.call","pane":"w1:p2","name":"mail_list","args":{}}`,
					`{"kind":"mcp.call","pane":"w1:p2","codex_thread_id":"` + startThread + `","name":"todo_decisions","args":{}}`} {
					caller, node := net.Pipe()
					go n.serveSock(t.Context(), node)
					_ = caller.SetDeadline(time.Now().Add(10 * time.Second))
					_, _ = caller.Write([]byte(line + "\n"))
					_, _ = bufio.NewReader(caller).ReadBytes('\n')
					_ = caller.Close()
				}
				hub.mu.Lock()
				defer hub.mu.Unlock()
				asked, hub.mcp = hub.mcp, nil
				return asked
			}
			var starting []map[string]any
			f.after(func(c herdrCall) {
				if c.Method == "pane.send_input" && strings.Contains(str(c.Params["text"]), "codex-start") {
					starting = ask()
					writeWaitRollout(t, home, cwd, startThread, time.Now(), prompt)
					f.setScreen("w1:p2", cxReady)
				}
			})
			start := map[string]any{"cwd": cwd, "launcher": "codex", "prompt": prompt, "session_id": given}
			if visitor {
				start["visitor"] = true
			}
			if _, err := request(t, n, "session.start", start); err != nil {
				t.Fatal(err)
			}
			for when, asked := range map[string][]map[string]any{given: starting, startThread: ask()} {
				if len(asked) < 2 {
					t.Fatalf("asked the hub %d times", len(asked))
				}
				for _, p := range asked {
					if b, _ := json.Marshal(p); visitor && (p["session_id"] != when || p["visitor"] != true) || !visitor && (p["visitor"] != nil || p["session_id"] == given) {
						t.Errorf("want it asked as %s: %s", when, b)
					}
				}
			}
			caller, node := net.Pipe()
			go n.serveSock(t.Context(), node)
			_ = caller.SetDeadline(time.Now().Add(10 * time.Second))
			_, _ = caller.Write([]byte(`{"kind":"mcp.call","pane":"w1:p2","name":"mail_save_attachment","args":{"account_id":"a","uid":1,"attachment_id":"1"}}` + "\n"))
			answer, _ := bufio.NewReader(caller).ReadString('\n')
			_ = caller.Close()
			if denied, _ := json.Marshal(toolVisibilityDenied()); (strings.TrimSpace(answer) == string(denied)) != visitor {
				t.Errorf("saving the owner's mail attachment answered %s", answer)
			}
			if n.starts.visitors.Of("w1:p2") != "" {
				t.Error("the terminal is still a start's once it answered")
			}
		})
	}
}

// A visitor's start on a desktop app that failed once the app had made the session (created) leaves that session marked
// theirs, and its error still names it, so the hub can keep it as theirs too. The owner's stays unmarked.
func TestVisitorAppStartThatFailedLeavesItsSessionMarked(t *testing.T) {
	apps := map[string]func(t *testing.T, visitor bool) (*Node, error){
		"codex-app": func(t *testing.T, visitor bool) (*Node, error) {
			n, _, _, _ := codexAppNode(t)
			openCodexThread = func(string) error { return errors.New("the App did not open the chat") } // restored by codexAppNode
			_, err := startCodexApp(t, n, map[string]any{"cwd": t.TempDir(), "launcher": "codex-app", "prompt": "work", "visitor": visitor})
			return n, err
		},
		"claude-desktop": func(t *testing.T, visitor bool) (*Node, error) {
			n, home := testNode(t)
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			app := newFakeDesktopApp(t, home)
			fakeClaudeOnPath(t)
			shellLaunchers(t)
			app.mu.Lock()
			app.noImport = true
			app.mu.Unlock()
			wait := desktopImportWait
			desktopImportWait = 300 * time.Millisecond
			t.Cleanup(func() { desktopImportWait = wait })
			_, err := startDesktop(t, n, map[string]any{"cwd": filepath.Join(t.TempDir(), "p"), "launcher": "claude-desktop", "prompt": "work", "visitor": visitor})
			return n, err
		},
	}
	for name, start := range apps {
		for _, visitor := range []bool{true, false} {
			t.Run(name+map[bool]string{true: "/visitor", false: "/owner"}[visitor], func(t *testing.T) {
				n, err := start(t, visitor)
				var failed *rpc.Error
				var made struct {
					Created bool   `json:"created"`
					ID      string `json:"session_id"`
				}
				if !errors.As(err, &failed) || json.Unmarshal(failed.Data, &made) != nil || !made.Created || made.ID == "" {
					t.Fatalf("the start did not fail with its session made: %v", err)
				}
				if st, known := n.state.get(made.ID); !known || st.Visitor != visitor {
					t.Errorf("the session it left: known %v, marked a visitor's %v", known, st.Visitor)
				}
			})
		}
	}
}

// A visitor's session in a desktop app is marked before the app runs its first message, so what that asks the hub for is
// the visitor's, during the start and after it: for the Codex App too, whose calls name their thread alone, whatever
// terminal its environment holds. The owner's thread from before asks as ever, and one the node cannot tell is the
// visitor's only while their start is under way.
func TestVisitorsAppSessionAsksAsTheVisitorsFromItsStart(t *testing.T) {
	const owners, unknown = "01a19a00-0000-7000-8000-00000000d001", "01a19a00-0000-7000-8000-00000000d002"
	for _, app := range []string{"codex-app", "claude-desktop"} {
		t.Run(app, func(t *testing.T) {
			var n *Node
			var hub *fakeHub
			// ask says whether what line asks the hub for is asked as a visitor's; every request alike.
			ask := func(line string) (visitor bool) {
				caller, node := net.Pipe()
				go n.serveSock(t.Context(), node)
				_ = caller.SetDeadline(time.Now().Add(10 * time.Second))
				_, _ = caller.Write([]byte(line + "\n"))
				_, _ = bufio.NewReader(caller).ReadBytes('\n')
				_ = caller.Close()
				hub.mu.Lock()
				defer hub.mu.Unlock()
				for i, p := range hub.mcp {
					if v := p["visitor"] == true; i > 0 && v != visitor {
						t.Errorf("%s: asked as a visitor's and not: %v", line, hub.mcp)
					} else {
						visitor = v
					}
				}
				if len(hub.mcp) == 0 {
					t.Errorf("%s: the hub was asked nothing", line)
				}
				hub.mcp = nil
				return visitor
			}
			names := map[string]string{"codex-app": "codex_thread_id", "claude-desktop": "session_id"}[app]
			all := func(when, session string, want bool) {
				t.Helper()
				for _, line := range []string{`{"kind":"mcp.tools","` + names + `":"` + session + `"}`, `{"kind":"mcp.call","name":"mail_list","args":{},"` + names + `":"` + session + `"}`,
					`{"kind":"mcp.call","name":"mail_list","args":{},"pane":"w1:p9","` + names + `":"` + session + `"}`} {
					if got := ask(line); got != want {
						t.Errorf("%s: %s: asked as a visitor's %v, want %v", when, line, got, want)
					}
				}
			}
			started, during := "", 0
			first := func(session string) {
				started = session
				during++
				all("during the start", session, true)
				all("during the start, the owner's", owners, false)
				all("during the start, unknown", unknown, true)
			}
			start := map[string]any{"cwd": filepath.Join(t.TempDir(), "p"), "launcher": app, "prompt": "work", "session_id": "9e1a2b3c-4d5e-4f6a-8b9c-0d1e2f3a4b5c", "visitor": true}
			run := startDesktop
			if app == "codex-app" {
				n, _, _, _ = codexAppNode(t)
				start["cwd"], run = t.TempDir(), startCodexApp
				open := openCodexThread // restored by codexAppNode
				openCodexThread = func(thread string) error { first(thread); return open(thread) }
			} else {
				var home string
				n, home = testNode(t)
				t.Setenv("CLAUDE_CONFIG_DIR", "")
				newFakeDesktopApp(t, home)
				fakeClaudeOnPath(t)
				shellLaunchers(t)
				delete(start, "prompt") // the app opening it is when it runs
				open := openDesktopLink
				t.Cleanup(func() { openDesktopLink = open })
				openDesktopLink = func(ctx context.Context, link string) error {
					err := open(ctx, link)
					if _, session, ok := strings.Cut(link, "session="); ok && during == 0 {
						first(session)
						n.peer = nil // no list to push at the start's end: this fixture has no transcripts to scan
					}
					return err
				}
			}
			hub = withFakeHub(t, n)
			peer := n.peer
			n.state.put(owners, sessionState{Launcher: "codex"})
			n.bindPane("w1:p9", owners)
			if n.codices == nil {
				n.codices = newCodexRegistry()
			}
			n.codices.threads = map[string]codexSource{owners: {thread: owners}}
			if _, err := run(t, n, start); err != nil || during == 0 {
				t.Fatalf("the start: %v (asked %d times)", err, during)
			}
			n.peer = peer
			all("after the start", started, true)
			all("after the start, the owner's", owners, false)
			all("after the start, unknown", unknown, false)
		})
	}
}
