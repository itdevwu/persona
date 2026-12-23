package node

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/t3code"
	"github.com/nwverse/persona/server/internal/node/codexrewrite"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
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
// visitor's while their session, which can run commands, is there.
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
			all("after the start, unknown", unknown, true)
		})
	}
}

// The first message to a visitor's Codex waiting in a terminal begins a thread nothing else ties to them yet: what it asks
// the hub for is asked as the waiting row's, whether the node has listed the thread or not, and as the thread's, theirs
// too, once it is attached.
func TestVisitorsWaitingCodexAsksAsTheVisitorsFromItsFirstMessage(t *testing.T) {
	n, f, cwd, _ := codexWaitHerdr(t)
	if n.codices == nil {
		n.codices = newCodexRegistry()
	}
	n.codices.config.LegacyHome = filepath.Join(filepath.Dir(cwd), ".codex") // a thread's session is its own id
	hub := withFakeHub(t, n)
	raw, err := request(t, n, "session.start", map[string]any{"cwd": cwd, "launcher": "codex", "prompt": "", "session_id": "9e1a2b3c-4d5e-4f6a-8b9c-0d1e2f3a4b5c", "visitor": true})
	if err != nil {
		t.Fatal(err)
	}
	row := decodeSessions(t, []any{raw["session"]})[0].SessionID
	asked := func(when, pane, as string) {
		for _, line := range []string{`{"kind":"mcp.tools",`, `{"kind":"mcp.call","name":"mail_list","args":{},`} {
			caller, node := net.Pipe()
			go n.serveSock(t.Context(), node)
			_ = caller.SetDeadline(time.Now().Add(10 * time.Second))
			_, _ = caller.Write([]byte(line + `"pane":"` + pane + `","codex_thread_id":"` + startThread + "\"}\n"))
			_, _ = bufio.NewReader(caller).ReadBytes('\n')
			_ = caller.Close()
		}
		hub.mu.Lock()
		defer hub.mu.Unlock()
		if len(hub.mcp) < 2 {
			t.Errorf("%s: the hub was asked %d times", when, len(hub.mcp))
		}
		for _, p := range hub.mcp {
			if as != "" && p["session_id"] != as || p["visitor"] != true {
				t.Errorf("%s: want it asked as %s of the visitor's: %v", when, as, p)
			}
		}
		hub.mcp = nil
	}
	f.after(func(c herdrCall) {
		if c.Method == "pane.send_keys" && slices.Equal(keysOf(c), []string{"enter"}) {
			asked("before its thread is listed", "w1:p2", row)
			writeWaitRollout(t, filepath.Dir(cwd), cwd, startThread, time.Now(), "work")
			n.codices.mu.Lock()
			n.codices.threads[startThread] = codexSource{home: n.codices.config.LegacyHome, thread: startThread}
			n.codices.mu.Unlock()
			asked("before its thread is attached", "w1:p2", row)
			asked("before its thread is attached, naming no terminal", "", "")
			f.setScreen("w1:p2", "› work\n\n• Working (0s • esc to interrupt)\n\n› Ask Codex to do anything\n")
		} else if c.Method == "pane.send_text" {
			f.setScreen("w1:p2", "› work\n\n  gpt-6 xhigh · /tmp/proj\n")
		}
	})
	if _, err := request(t, n, "session.send", map[string]any{"session_id": row, "text": "work"}); err != nil {
		t.Fatal(err)
	}
	asked("after it", "w1:p2", startThread)
	if n.starts.visitors.Of("w1:p2") != "" {
		t.Error("the terminal is still a start's once its thread is attached")
	}
}

// Whose tools a process on this computer is given, by where a visitor's session is live (the columns) and what the process
// is and says of itself (the rows): v a visitor's, o the owner's. A visitor's is told by its processes whatever it says. The
// owner's own are told by theirs wherever a visitor's is; one the node cannot place is a visitor's while one of theirs is
// where it may come from, and the owner's again when none is.
func TestWhoseToolsAProcessGets(t *testing.T) {
	const owners, visitors = "01a19a00-0000-7000-8000-0000000000a1", "01a19a00-0000-7000-8000-0000000000b1"
	places := []string{"nowhere", "terminal", "codex-app", "own", "pinned", "unsaid", "daemon"}
	launchKeyHome(t)
	held, env := codexrewrite.ScanOpenRollouts, paneEnvOfPID
	t.Cleanup(func() { codexrewrite.ScanOpenRollouts, paneEnvOfPID = held, env })
	var open atomic.Value
	codexrewrite.ScanOpenRollouts = func([]int, func() (map[int][]string, bool)) (map[int][]string, bool) {
		paths, _ := open.Load().([]string)
		return map[int][]string{9032: paths}, true
	}
	paneEnvOfPID = func(pid int) map[string]string {
		return map[int]map[string]string{9012: {"HERDR_PANE_ID": "w1:p9"}, 9022: {"HERDR_PANE_ID": "w1:p2"}, 9082: {"HERDR_PANE_ID": "w1:p9", "CODEX_THREAD_ID": owners}}[pid]
	}
	n, _ := runtimeNode(t)
	home := n.home
	if _, err := ensureLaunchKey(nodeclient.LaunchKeyPath()); err != nil {
		t.Fatal(err)
	}
	claude := map[string]int{}
	for name, entrypoint := range map[string]string{"cli": "cli", "sdk": "sdk-ts", "t3": "sdk-ts"} {
		cmd := exec.Command("sleep", "600")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		claude[name] = cmd.Process.Pid
		writeClaudeSession(t, home, cmd.Process.Pid, "claude-"+name, entrypoint)
	}
	codexHome := filepath.Join(home, ".codex")
	n.codices = newCodexRegistry()
	n.codices.config.LegacyHome = codexHome
	n.codices.threads = map[string]codexSource{owners: {home: codexHome, thread: owners}, visitors: {home: codexHome, thread: visitors}}
	n.codices.checked = func() ([]codexProcess, bool) { return []codexProcess{{pid: 9032, home: codexHome}}, true }
	n.codices.byPanePID = map[string]int{"w1:p9": 9012}
	rollout := func(id string) string { return writeWaitRollout(t, home, home, id, time.Now(), "work") }
	n.bindPane("w1:p9", owners)
	n.bindPane("w1:p2", visitors)
	parents := map[int]int{9011: 9012, 9021: 9022, 9031: 9032, 9041: 9042, 9042: 9040, 9043: 9044, 9044: 9040, 9051: 9050, 9061: 9060,
		9071: claude["cli"], 9072: claude["sdk"], 9073: claude["t3"], claude["t3"]: 9100, 9081: 9082}
	parent := func(pid int) (int, error) { return cmp.Or(parents[pid], 1), nil }
	t3 := t.TempDir()
	t.Setenv("T3CODE_HOME", t3)
	if err := os.WriteFile(filepath.Join(mkdir(t, filepath.Join(t3, "userdata")), "server-runtime.json"), []byte(`{"version":1,"pid":9100,"port":1,"origin":"http://127.0.0.1:1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	swap(t, &t3code.Alive, func(int) bool { return true })
	ticket := map[string]string{}
	for runtime, pid := range map[string]int{"own": 9050, "pinned": 9040, "unsaid": 9090, "daemon": 9069, t3codeRuntimeID: 0} {
		rt, err := helloAt(t, n.runtimeHost.path, map[string]any{"runtime": runtime, "agent": runtime, "version": "1", "caps": map[string]any{"start": true, "send": true}})
		if err != nil {
			t.Fatal(err)
		}
		publishRuntimeSessions(t, n, rt, runtime+"-owners", runtime+"-visitors")
		h := setRuntimeConnPID(t, n, runtime, pid)
		switch runtime {
		case "own":
			n.runtimes.setAgentPIDs(h, []int{})
		case t3codeRuntimeID:
			h.mu.Lock()
			h.transcripts = map[string]string{runtime + "-owners": "claude-t3"}
			h.mu.Unlock()
		case "daemon":
			n.runtimes.setAgentPIDs(h, []int{9060})
		case "pinned":
			n.runtimes.setSessionPIDs(h, map[string]int{"pinned-owners": 9042, "pinned-visitors": 9044})
		}
		token, err := a2aMCPDigest(runtime, runtime+"-owners")
		if err != nil {
			t.Fatal(err)
		}
		ticket[runtime] = runtime + ":" + token
	}
	session := map[string]string{"terminal": visitors, "codex-app": visitors, "own": "own-visitors", "pinned": "pinned-visitors", "unsaid": "unsaid-visitors", "daemon": "daemon-visitors"}
	for _, row := range []struct {
		who  string
		pid  int
		says sockRequest
		want string // by place
	}{
		{"the owner's Codex in a terminal", 9011, sockRequest{Pane: "w1:p9"}, "ooooooo"},
		{"the owner's Codex in a terminal, unnamed", 9011, sockRequest{}, "ooooooo"},
		{"the owner's Claude Code", 9071, sockRequest{SessionID: "claude-cli"}, "ooooooo"},
		{"the owner's thread in the Codex App", 9031, sockRequest{CodexThreadID: owners}, "oovoovo"},
		{"the owner's session a runtime pinned", 9041, sockRequest{}, "ooooooo"},
		{"the owner's session a daemon runs, with its ticket", 9061, sockRequest{SessionID: "daemon-owners", SessionTicket: ticket["daemon"]}, "ooooooo"},
		{"the owner's session a daemon runs, by its word alone", 9061, sockRequest{SessionID: "daemon-owners"}, "oooooov"},
		{"another's ticket", 9061, sockRequest{SessionID: "daemon-visitors", SessionTicket: ticket["daemon"]}, "oooooov"},
		{"a process of a runtime that names no session", 9051, sockRequest{}, "ooovooo"},
		{"a process of a runtime that names the owner's", 9051, sockRequest{SessionID: "own-owners"}, "ooovooo"},
		{"the owner's thread in T3 Code", 9073, sockRequest{SessionID: "claude-t3"}, "ooooooo"},
		{"a program's Claude Code", 9072, sockRequest{SessionID: "claude-sdk"}, "ovvoovo"},
		{"a process of nothing the node knows", 9091, sockRequest{}, "ovvoovo"},
		{"one that sets the owner's terminal and thread itself", 9081, sockRequest{Pane: "w1:p9", CodexThreadID: owners}, "ovvoovo"},
		{"the visitor's Codex in a terminal", 9021, sockRequest{}, "-v-----"},
		{"the visitor's Codex, naming the owner's thread", 9021, sockRequest{CodexThreadID: owners, SessionID: owners}, "-v-----"},
		{"the visitor's Codex, in an invented terminal", 9021, sockRequest{Pane: "fake:p1"}, "-v-----"},
		{"the visitor's thread in the Codex App", 9031, sockRequest{CodexThreadID: visitors}, "--v----"},
		{"the visitor's session a runtime pinned, naming the owner's", 9043, sockRequest{SessionID: "pinned-owners"}, "----v--"},
	} {
		for i, place := range places {
			if row.want[i] == '-' {
				continue
			}
			n.state.mu.Lock()
			n.state.Sessions = map[string]sessionState{owners: {Launcher: "codex"}, session[place]: {Visitor: place != "nowhere", VisitorOpen: place != "nowhere", StartedAt: time.Now()}}
			n.state.mu.Unlock()
			if open.Store([]string{rollout(owners)}); place == "codex-app" {
				open.Store([]string{rollout(owners), rollout(visitors)})
			}
			if _, theirs := n.whoseProcess(t.Context(), row.pid, nil, parent, row.says, row.says.SessionID, nil); theirs != (row.want[i] == 'v') {
				t.Errorf("a visitor's session %s: %s: given a visitor's tools %v", place, row.who, theirs)
			}
		}
	}
	// On the runtime's own connection: what it owns is told by its name, and nothing else while a visitor's is there.
	h := n.runtimes.byRuntime("own")
	asks := func(when string, want map[string]bool) {
		t.Helper()
		for session, visitor := range want {
			if _, got := n.runtimeVisitor(h, session, false); got != visitor {
				t.Errorf("%s: %q asked as a visitor's %v", when, session, got)
			}
		}
	}
	n.state.Sessions = map[string]sessionState{"own-visitors": {Visitor: true, VisitorOpen: true}}
	asks("beside a visitor's", map[string]bool{"own-owners": false, "own-visitors": true, "": true, "made-up": true})
	n.state.Sessions = map[string]sessionState{}
	asks("with none", map[string]bool{"own-owners": false, "": false, "made-up": false})
	theirs := n.starts.visitors.Begin("own", "given", map[string]bool{"own-owners": true}, true)
	mine := n.starts.visitors.Begin("own", "mine", nil, false)
	asks("while both start", map[string]bool{"own-owners": false, "own-visitors": true, "": true, "given": true, "mine": false})
	mine.End(false, false)
	theirs.End(false, false)
	stuck := n.starts.visitors.Begin("", "given", map[string]bool{}, true) // never answered: held until its terminal closes
	n.starts.visitors.Opened(stuck.With(t.Context()), "w1:p2")
	if _, theirs := n.whoseProcess(t.Context(), 9011, nil, parent, sockRequest{}, "", nil); theirs {
		t.Error("the owner's Codex in a terminal of its own, begun since a visitor's start that is held, is given a visitor's tools")
	}
}

// Until the node has read its records, whether a visitor's session is on a runtime is not known: a request that names none
// waits for them, and is not answered as the owner's.
func TestUnnamedToolRequestWaitsForTheRecords(t *testing.T) {
	n := &Node{state: &stateFile{}, runtimes: newRuntimeRegistry(), stateReady: make(chan struct{})}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if res, err := n.runtimeTools(ctx, n.runtimes, &runtimeConn{}, nil); err == nil {
		t.Errorf("listed %v", res)
	}
	if res, err := n.callRuntimeTool(ctx, n.runtimes, &runtimeConn{}, runtimeToolCall{Name: "mail_list"}); err != nil || !res.(proto.ToolResult).IsError {
		t.Errorf("mail_list: %v, %v", res, err)
	}
}
