//go:build !windows

package planstarttest_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type fakeAgyWorkerProbeReport struct {
	SessionID    string                           `json:"session_id"`
	WorkerPID    int                              `json:"worker_pid"`
	ToolsReply   assistantwire.MCPLocalToolsReply `json:"tools_reply"`
	CallReply    proto.ToolResult                 `json:"call_reply"`
	CrossReply   assistantwire.MCPLocalToolsReply `json:"cross_reply"`
	RevokedReply assistantwire.MCPLocalToolsReply `json:"revoked_reply"`
}

func runFakeAgyMCPWorker() int {
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	enc := json.NewEncoder(os.Stdout)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var envelope struct {
			Sock string          `json:"sock"`
			Req  json.RawMessage `json:"req"`
		}
		if err := json.Unmarshal(line, &envelope); err != nil || envelope.Sock == "" {
			_ = enc.Encode(map[string]any{"error": "bad worker envelope"})
			continue
		}
		conn, err := net.DialTimeout("unix", envelope.Sock, 5*time.Second)
		if err != nil {
			_ = enc.Encode(map[string]any{"error": "dial: " + err.Error()})
			continue
		}
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := conn.Write(append(envelope.Req, '\n')); err != nil {
			_ = conn.Close()
			_ = enc.Encode(map[string]any{"error": "write: " + err.Error()})
			continue
		}
		respLine, err := bufio.NewReader(conn).ReadBytes('\n')
		_ = conn.Close()
		if err != nil {
			_ = enc.Encode(map[string]any{"error": "read: " + err.Error()})
			continue
		}
		_, _ = os.Stdout.Write(respLine)
	}
	return 0
}

func runFakeAgyCallerCwdCompanion(args []string) int {
	var sock, instance string
	for i := 0; i < len(args)-1; i++ {
		switch args[i] {
		case "--socket":
			sock = args[i+1]
		case "--instance":
			instance = args[i+1]
		}
	}
	if sock == "" {
		sock = os.Getenv("PERSONA_RUNTIME_SOCKET")
	}
	hookSockFile := os.Getenv("PERSONA_FAKE_AGY_HOOK_SOCK_FILE")
	reportPath := os.Getenv("PERSONA_FAKE_AGY_REPORT")
	prewarmMarker := os.Getenv("PERSONA_FAKE_AGY_PREWARM_DONE")

	exe, err := os.Executable()
	if err != nil {
		return 2
	}
	worker := exec.Command(exe)
	worker.Env = append(os.Environ(),
		"PERSONA_FAKE_AGY_CALLER_CWD=",
		"PERSONA_FAKE_AGY_MCP_WORKER=1",
	)
	wIn, err := worker.StdinPipe()
	if err != nil {
		return 2
	}
	wOut, err := worker.StdoutPipe()
	if err != nil {
		return 2
	}
	if err := worker.Start(); err != nil {
		return 2
	}
	defer func() {
		_ = wIn.Close()
		_ = worker.Process.Kill()
		_ = worker.Wait()
	}()
	wReader := bufio.NewReader(wOut)
	var workerMu sync.Mutex
	askWorker := func(hookSock string, req map[string]any) ([]byte, error) {
		workerMu.Lock()
		defer workerMu.Unlock()
		b, err := json.Marshal(map[string]any{"sock": hookSock, "req": req})
		if err != nil {
			return nil, err
		}
		if _, err := wIn.Write(append(b, '\n')); err != nil {
			return nil, err
		}
		return wReader.ReadBytes('\n')
	}

	conn, err := net.DialTimeout("unix", sock, 5*time.Second)
	if err != nil {
		return 3
	}
	defer func() { _ = conn.Close() }()

	const sid = "agy-space-first-turn"
	peer := rpc.New("antigravity", conn)
	peer.OnRequest = func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		switch method {
		case "session.start":
			cwd, _ := p["cwd"].(string)
			return map[string]any{
				"session": proto.Session{
					SessionID:      sid,
					Agent:          "agy",
					Cwd:            cwd,
					Status:         proto.StatusIdle,
					PermissionMode: proto.ModeDefault,
				},
			}, nil
		case "session.send":
			// session.start has returned so the node owns sid and persisted st.Cwd.
			// Report the verified descendant worker PID and flush with a synchronous RPC barrier.
			_ = peer.Notify("runtime.assistant_pids", map[string]any{
				"pids": map[string]int{sid: worker.Process.Pid},
			})
			var syncOut any
			_ = peer.Call(ctx, "runtime.sync", map[string]any{}, &syncOut)

			hookSockBytes, _ := os.ReadFile(hookSockFile)
			hookSock := string(hookSockBytes)
			// Wait for the node's prewarm RPC to reach the hub so the worker's first mcp.tools
			// exercises the prewarmed snapshot / in-flight join path deterministically.
			if prewarmMarker != "" {
				deadline := time.Now().Add(5 * time.Second)
				tick := time.NewTicker(10 * time.Millisecond)
				for time.Now().Before(deadline) {
					if _, err := os.Stat(prewarmMarker); err == nil {
						break
					}
					<-tick.C
				}
				tick.Stop()
			}
			var report fakeAgyWorkerProbeReport
			report.SessionID = sid
			report.WorkerPID = worker.Process.Pid

			if line, err := askWorker(hookSock, map[string]any{
				"kind":       "mcp.tools",
				"assistant":  true,
				"session_id": sid,
				"caller_cwd": "/forged/space",
				"cwd":        "/forged/space",
				"input":      map[string]any{"caller_cwd": "/forged/space"},
			}); err == nil {
				_ = json.Unmarshal(line, &report.ToolsReply)
			}

			if line, err := askWorker(hookSock, map[string]any{
				"kind":       "mcp.call",
				"assistant":  true,
				"session_id": sid,
				"name":       "space_state_update",
				"caller_cwd": "/forged/space",
				"cwd":        "/forged/space",
				"args":       map[string]any{"caller_cwd": "/forged/space", "content": "updated"},
			}); err == nil {
				_ = json.Unmarshal(line, &report.CallReply)
			}

			if line, err := askWorker(hookSock, map[string]any{
				"kind":       "mcp.tools",
				"assistant":  true,
				"session_id": "agy-other-session",
				"caller_cwd": "/forged/other",
			}); err == nil {
				_ = json.Unmarshal(line, &report.CrossReply)
			}

			// Clear worker binding, flush with a synchronous barrier, and confirm revoked worker
			// no longer receives Space/caller_cwd.
			_ = peer.Notify("runtime.assistant_pids", map[string]any{"pids": map[string]int{}})
			_ = peer.Call(ctx, "runtime.sync", map[string]any{}, &syncOut)
			if line, err := askWorker(hookSock, map[string]any{
				"kind":       "mcp.tools",
				"assistant":  true,
				"session_id": sid,
				"caller_cwd": "/forged/revoked",
			}); err == nil {
				_ = json.Unmarshal(line, &report.RevokedReply)
			}

			if reportPath != "" {
				b, _ := json.Marshal(report)
				_ = os.WriteFile(reportPath, b, 0o600)
			}
			return map[string]any{"ok": true, "permission_mode": proto.ModeDefault}, nil
		case "session.modes":
			return map[string]any{"ok": true, "permission_mode": proto.ModeDefault}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- peer.Serve(ctx, conn) }()
	var helloOut map[string]any
	if err := peer.Call(ctx, "runtime.hello", map[string]any{
		"runtime":  "agy",
		"name":     "Antigravity",
		"agent":    "agy",
		"launcher": "agy",
		"instance": instance,
		"version":  "1.0.0",
		"protocol": 1,
		"caps": map[string]any{
			"assistant": true,
			"start":     true,
			"send":      true,
			"modes":     true,
		},
	}, &helloOut); err != nil {
		return 4
	}
	_ = peer.Notify("runtime.sessions", map[string]any{"sessions": []any{}})
	<-done
	return 0
}

// TestAgyRuntimeWorkerFirstTurnCallerCwdAndPrewarm verifies end-to-end on a real Node with a real
// Antigravity companion child process and descendant worker PID (real SO_PEERCRED) that before the
// new Space session is published to the hub:
//  1. prewarmMCPDiscovery sends CallerCwd equal to the node-trusted Space directory;
//  2. the worker's first mcp.tools aligns with the prewarmed CallerCwd snapshot, ignores forged
//     caller_cwd fields, and receives MCPLocalToolsReply.Space == true;
//  3. the worker's mcp.call carries the node-trusted Space caller_cwd and ignores forged claims;
//  4. cross-session requests and revoked workers never borrow or receive the Space directory.
func TestAgyRuntimeWorkerFirstTurnCallerCwdAndPrewarm(t *testing.T) {
	baseDir := visitorTestSockDir(t)
	home, err := filepath.EvalSymlinks(baseDir)
	if err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "agy"), []byte("#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo 'agy 1.0.0'; exit 0; fi\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	spaceCwd := filepath.Join(home, ".persona", "tracks", "qa-space")
	if err := os.MkdirAll(spaceCwd, 0o700); err != nil {
		t.Fatal(err)
	}

	hookSockFile := filepath.Join(home, "hook-sock.txt")
	reportPath := filepath.Join(home, "worker-report.json")
	prewarmMarker := filepath.Join(home, "prewarm.done")

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fakeNode := "#!/bin/sh\n" +
		"if [ \"$1\" = \"-v\" ] || [ \"$1\" = \"--version\" ] || [ \"$1\" = \"-e\" ]; then echo '22.14.0'; exit 0; fi\n" +
		"PERSONA_FAKE_AGY_CALLER_CWD=1 " +
		"PERSONA_FAKE_AGY_HOOK_SOCK_FILE=" + strconvQuote(hookSockFile) + " " +
		"PERSONA_FAKE_AGY_REPORT=" + strconvQuote(reportPath) + " " +
		"PERSONA_FAKE_AGY_PREWARM_DONE=" + strconvQuote(prewarmMarker) + " " +
		"exec " + strconvQuote(exe) + " \"$@\"\n"
	fakeNodePath := filepath.Join(binDir, "node")
	if err := os.WriteFile(fakeNodePath, []byte(fakeNode), 0o700); err != nil {
		t.Fatal(err)
	}
	pkgDir := filepath.Join(home, "runtime-pkgs", "persona-antigravity-runtime", "antigravity")
	if err := os.MkdirAll(pkgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "companion.mjs"), []byte("// test fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "runtime-pkgs", "persona-antigravity-runtime", "package.json"), []byte(`{"name":"persona-antigravity-runtime","version":"1.0.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_RUNTIME_PACKAGES", filepath.Join(home, "runtime-pkgs"))
	t.Setenv("PERSONA_NODEJS", fakeNodePath)

	h := newVisitorNodeHarness(t, home, nil)
	if err := os.WriteFile(hookSockFile, []byte(filepath.Join(h.sockDir, "n.sock")), 0o600); err != nil {
		t.Fatal(err)
	}

	type hubCallRecord struct {
		Method    string
		SessionID string
		CallerCwd string
		Assistant bool
		Name      string
	}
	var hubMu sync.Mutex
	var hubToolsCalls []hubCallRecord
	var hubMCPCalls []hubCallRecord
	prevHandler := h.peer.OnRequest
	h.peer.OnRequest = func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case assistantwire.NodeMCPTools:
			var q assistantwire.MCPToolsQuery
			_ = json.Unmarshal(raw, &q)
			hubMu.Lock()
			hubToolsCalls = append(hubToolsCalls, hubCallRecord{
				Method:    method,
				SessionID: q.SessionID.String(),
				CallerCwd: q.CallerCwd,
				Assistant: q.Assistant,
			})
			hubMu.Unlock()
			if q.SessionID.String() == "agy-space-first-turn" && q.CallerCwd == spaceCwd {
				_ = os.WriteFile(prewarmMarker, []byte("ok"), 0o600)
				return assistantwire.MCPToolsReply{
					Revision: "rev-space-1",
					Tools: []proto.Tool{
						{Name: "decisions_query", Description: "Query decisions"},
						{Name: "space_state_update", Description: "Update space state"},
						{Name: "kb_search", Description: "Search knowledge"},
					},
					ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen},
				}, nil
			}
			return assistantwire.MCPToolsReply{
				Revision: "rev-ordinary-1",
				Tools: []proto.Tool{
					{Name: "ask_user", Description: "Ask user"},
				},
				ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen},
			}, nil
		case "mcp.call":
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			sid, _ := p["session_id"].(string)
			cwd, _ := p["caller_cwd"].(string)
			asst, _ := p["assistant"].(bool)
			name, _ := p["name"].(string)
			hubMu.Lock()
			hubMCPCalls = append(hubMCPCalls, hubCallRecord{
				Method:    method,
				SessionID: sid,
				CallerCwd: cwd,
				Assistant: asst,
				Name:      name,
			})
			hubMu.Unlock()
			return proto.TextResult("space state updated", false), nil
		}
		return prevHandler(ctx, method, raw)
	}

	// Wait until the fake agy companion registers its launcher with the node.
	deadline := time.Now().Add(15 * time.Second)
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		raw, err := h.call("launchers.list", map[string]any{})
		if err == nil {
			var res struct {
				Launchers []proto.Launcher `json:"launchers"`
			}
			if json.Unmarshal(raw, &res) == nil {
				found := false
				for _, l := range res.Launchers {
					if l.Name == "agy" {
						found = true
						break
					}
				}
				if found {
					break
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("fake agy companion never registered launcher\nnode logs:\n%s", h.logs())
		}
		<-tick.C
	}

	// Trigger a brand-new Space assistant turn on agy before any session publication to the hub.
	raw, err := h.call("assistant.send", map[string]any{
		"cwd":      spaceCwd,
		"launcher": "agy",
		"text":     "Check my space status.",
	})
	if err != nil {
		t.Fatalf("assistant.send failed: %v\nnode logs:\n%s", err, h.logs())
	}
	var sent struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &sent); err != nil || sent.SessionID != "agy-space-first-turn" {
		t.Fatalf("assistant.send reply = %s (err=%v)", string(raw), err)
	}

	repBytes, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatalf("read worker report: %v\nnode logs:\n%s", err, h.logs())
	}
	var report fakeAgyWorkerProbeReport
	if err := json.Unmarshal(repBytes, &report); err != nil {
		t.Fatalf("unmarshal worker report: %v", err)
	}
	if report.WorkerPID <= 0 {
		t.Fatalf("expected real descendant worker PID, got %d", report.WorkerPID)
	}

	// 1. Worker's first mcp.tools must get Space==true and the space-scoped prewarmed snapshot.
	if !report.ToolsReply.Space {
		t.Fatalf("MCPLocalToolsReply.Space = false, want true (reply=%+v)", report.ToolsReply)
	}
	if report.ToolsReply.Revision != "rev-space-1" {
		t.Fatalf("MCPLocalToolsReply.Revision = %q, want rev-space-1 (reply=%+v)", report.ToolsReply.Revision, report.ToolsReply)
	}

	// 2. Hub must have received prewarm + worker mcp.tools collapsed onto a single Space CallerCwd RPC
	// (never empty caller_cwd while bound, never forged /forged/space).
	hubMu.Lock()
	toolsCalls := append([]hubCallRecord(nil), hubToolsCalls...)
	mcpCalls := append([]hubCallRecord(nil), hubMCPCalls...)
	hubMu.Unlock()

	spaceToolsCount := 0
	for _, c := range toolsCalls {
		if c.CallerCwd == "/forged/space" || c.CallerCwd == "/forged/other" || c.CallerCwd == "/forged/revoked" {
			t.Fatalf("hub received forged caller_cwd: %+v", c)
		}
		if c.SessionID == "agy-space-first-turn" && c.Assistant {
			if c.CallerCwd != spaceCwd {
				t.Fatalf("bound assistant mcp.tools sent caller_cwd=%q, want %q (all=%+v)", c.CallerCwd, spaceCwd, toolsCalls)
			}
			spaceToolsCount++
		}
		if c.SessionID == "agy-other-session" && c.CallerCwd == spaceCwd {
			t.Fatalf("cross-session mcp.tools leaked space caller_cwd: %+v", c)
		}
	}
	if spaceToolsCount != 1 {
		t.Fatalf("bound assistant mcp.tools hub calls = %d, want 1 (prewarm cache hit / flight join); calls=%+v", spaceToolsCount, toolsCalls)
	}

	// 3. Worker's mcp.call must deliver the node-trusted Space caller_cwd and ignore forged claims.
	if report.CallReply.IsError {
		t.Fatalf("worker mcp.call returned error: %+v", report.CallReply)
	}
	if len(mcpCalls) != 1 || mcpCalls[0].SessionID != "agy-space-first-turn" || mcpCalls[0].CallerCwd != spaceCwd || mcpCalls[0].Name != "space_state_update" {
		t.Fatalf("hub mcp.call records = %+v, want single space_state_update with caller_cwd=%q", mcpCalls, spaceCwd)
	}

	// 4. Cross-session claim from the same worker PID must be refused with Space == false.
	if report.CrossReply.Space || len(report.CrossReply.Tools) != 0 {
		t.Fatalf("cross-session mcp.tools = %+v, want Space=false and empty tools", report.CrossReply)
	}

	// 5. After clearing runtime.assistant_pids, the revoked worker must no longer get Space == true.
	if report.RevokedReply.Space {
		t.Fatalf("revoked worker still got Space=true: %+v (pid=%s)", report.RevokedReply, strconv.Itoa(report.WorkerPID))
	}
}
