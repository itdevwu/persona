package systemprompttest_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/mcpserver"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "runner" {
		if err := noderunner.Command(context.Background(), os.Args[2:], "fixture"); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) == 2 && os.Args[1] == "mcp" {
		if err := mcpserver.Serve(context.Background(), "test", os.Stdin, os.Stdout); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	if logPath := os.Getenv("PERSONA_FAKE_CODEX_ROUTER_LOG"); logPath != "" {
		os.Exit(runFakeCodexRouter(logPath))
	}
	os.Exit(m.Run())
}

type fakeRuntime struct {
	conn   net.Conn
	peer   *rpc.Peer
	done   chan struct{}
	mu     sync.Mutex
	params map[string][]json.RawMessage
	answer func(method string, params json.RawMessage) (any, error)
}

func (f *fakeRuntime) calls(method string) []json.RawMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.params[method])
}

func startNodeHarness(t *testing.T, extraBinSetup func(home, binDir, logDir string)) (*rpc.Peer, node.LocalConfig, string, string) {
	return startNodeHarnessWithHub(t, extraBinSetup, nil)
}

func startNodeHarnessWithHub(
	t *testing.T,
	extraBinSetup func(home, binDir, logDir string),
	hubHandler func(method string, params json.RawMessage) (any, error),
) (*rpc.Peer, node.LocalConfig, string, string) {
	t.Helper()
	home, err := os.MkdirTemp("", "pr-sp-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	binDir := filepath.Join(home, "bin")
	logDir := filepath.Join(home, "logs")
	for _, d := range []string{binDir, logDir, filepath.Join(home, ".claude", "projects")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if extraBinSetup != nil {
		extraBinSetup(home, binDir, logDir)
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	dataDir := filepath.Join(home, ".persona")
	assistantCwd := filepath.Join(dataDir, "assistant")
	if err := os.MkdirAll(assistantCwd, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PERSONA_HOME", dataDir)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(home, "h.sock"))

	hookPath := nodeclient.SocketPath()
	if err := os.MkdirAll(filepath.Dir(hookPath), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := node.LocalConfig{
		DataDir:     dataDir,
		AttachPath:  filepath.Join(home, "a.sock"),
		HookPath:    hookPath,
		RuntimePath: filepath.Join(home, "r.sock"),
	}
	ctx, cancel := context.WithCancel(t.Context())
	transport, err := node.OpenResidentTransport(ctx, cfg)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	rh := node.NewRuntimeHost("test", cfg.DataDir, cfg.RuntimePath)
	c1, c2 := net.Pipe()
	extra := make(chan net.Conn, 1)
	extra <- c1
	doneAttach := make(chan struct{})
	go func() {
		defer close(doneAttach)
		_ = node.AttachWithTransport(ctx, func() (*node.Node, error) { return node.New("test") }, extra, rh, transport)
	}()

	hub := rpc.New("hub", c2)
	hub.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if hubHandler != nil {
			if res, err := hubHandler(method, params); res != nil || err != nil {
				return res, err
			}
		}
		switch method {
		case "state.load":
			return map[string]any{"stop_loss": map[string]any{}}, nil
		case "assistant.lark", "assistant.context":
			return map[string]any{}, nil
		}
		return map[string]any{}, nil
	}
	doneHub := make(chan struct{})
	go func() {
		defer close(doneHub)
		_ = hub.Serve(ctx, c2)
	}()

	var listRes map[string]any
	if err := hub.Call(ctx, "launchers.list", map[string]any{}, &listRes); err != nil {
		cancel()
		_ = c1.Close()
		_ = c2.Close()
		transport.Close()
		<-doneAttach
		<-doneHub
		t.Fatalf("initial launchers.list: %v", err)
	}

	t.Cleanup(func() {
		cancel()
		_ = c1.Close()
		_ = c2.Close()
		transport.Close()
		<-doneAttach
		<-doneHub
	})
	return hub, cfg, assistantCwd, logDir
}

func attachFakeRuntime(t *testing.T, cfg node.LocalConfig, runtimeID, agentName string, caps map[string]any, answer func(method string, params json.RawMessage) (any, error)) *fakeRuntime {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	var rtConn net.Conn
	var err error
	deadline := time.Now().Add(3 * time.Second)
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	for {
		rtConn, err = net.Dial("unix", cfg.RuntimePath)
		if err == nil || !time.Now().Before(deadline) {
			break
		}
		<-tick.C
	}
	if err != nil {
		cancel()
		t.Fatalf("dial runtime socket: %v", err)
	}

	rt := &fakeRuntime{conn: rtConn, params: map[string][]json.RawMessage{}, answer: answer, done: make(chan struct{})}
	rt.peer = rpc.New(runtimeID, rtConn)
	rt.peer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		rt.mu.Lock()
		rt.params[method] = append(rt.params[method], params)
		fn := rt.answer
		rt.mu.Unlock()
		if fn != nil {
			return fn(method, params)
		}
		return map[string]any{"ok": true}, nil
	}
	go func() {
		defer close(rt.done)
		_ = rt.peer.Serve(ctx, rtConn)
	}()
	t.Cleanup(func() {
		cancel()
		_ = rtConn.Close()
		<-rt.done
	})

	mergedCaps := map[string]any{
		"start": true, "send": true, "interrupt": true, "assistant": true,
	}
	for k, v := range caps {
		mergedCaps[k] = v
	}
	var helloOut map[string]any
	if err := rt.peer.Call(ctx, "runtime.hello", map[string]any{
		"runtime":  runtimeID,
		"name":     "Test Runtime " + runtimeID,
		"agent":    agentName,
		"launcher": agentName,
		"launchers": []map[string]any{{
			"name": agentName, "agent": agentName,
			"models": []map[string]any{{"id": "test-model"}},
		}},
		"caps": mergedCaps,
	}, &helloOut); err != nil {
		t.Fatalf("runtime.hello(%s): %v", runtimeID, err)
	}
	return rt
}

func startNodeWithRuntime(t *testing.T, caps map[string]any, answer func(method string, params json.RawMessage) (any, error)) (*rpc.Peer, *fakeRuntime, string) {
	t.Helper()
	hub, cfg, cwd, _ := startNodeHarness(t, nil)
	rt := attachFakeRuntime(t, cfg, "rt-router-test", "opencode", caps, answer)
	return hub, rt, cwd
}

func TestNodeRuntimeReceivesRouterProfileEmptyBuiltinsSystemPromptAndResumes(t *testing.T) {
	hub, cfg, cwd, _ := startNodeHarness(t, nil)
	rt := attachFakeRuntime(t, cfg, "rt-router-cap", "opencode", map[string]any{
		"supervision_policy": true,
		"router_isolation":   true,
	}, func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			return map[string]any{
				"session":         map[string]any{"session_id": "rt-sess-1", "status": "idle", "permission_mode": proto.ModeDefault},
				"router_isolated": true,
			}, nil
		case "session.send":
			return map[string]any{"ok": true, "permission_mode": proto.ModeDefault, "router_isolated": true}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	})

	const framed = "[Session Profile: router - Custom Instructions]\n\nRoute energy triage only."
	// Explicit bypassPermissions escalation on router start is rejected before reaching runtime.
	var errRes map[string]any
	err := hub.Call(t.Context(), "assistant.send", map[string]any{
		"cwd":                      cwd,
		"launcher":                 "opencode",
		"text":                     "triage inbox",
		"origin":                   "user",
		"origin_known":             true,
		"session_profile":          "router",
		"system_prompt":            framed,
		"permission_mode":          proto.ModeBypass,
		"permission_mode_explicit": true,
	}, &errRes)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeRouterPermissionUnsupported {
		t.Fatalf("explicit bypassPermissions err = %v, want code %s", err, assistantwire.CodeRouterPermissionUnsupported)
	}
	if len(rt.calls("session.start")) != 0 {
		t.Fatal("runtime session.start must not run after router permission escalation refusal")
	}

	// Normal router start propagates session_profile="router", empty builtin_tools=[], default mode, and system_prompt.
	var sendRes map[string]any
	if err := hub.Call(t.Context(), "assistant.send", map[string]any{
		"cwd":             cwd,
		"launcher":        "opencode",
		"text":            "triage inbox",
		"origin":          "user",
		"origin_known":    true,
		"session_profile": "router",
		"system_prompt":   framed,
	}, &sendRes); err != nil {
		t.Fatalf("assistant.send failed: %v", err)
	}
	starts := rt.calls("session.start")
	if len(starts) != 1 {
		t.Fatalf("expected 1 session.start call, got %d", len(starts))
	}
	var startPayload map[string]any
	if err := json.Unmarshal(starts[0], &startPayload); err != nil {
		t.Fatal(err)
	}
	if startPayload["supervision_instructions"] != framed {
		t.Fatalf("runtime session.start supervision_instructions = %q, want %q", startPayload["supervision_instructions"], framed)
	}
	if startPayload[assistantwire.SessionProfileParam] != string(assistantwire.SessionProfileRouter) {
		t.Fatalf("runtime session.start session_profile = %v, want router", startPayload[assistantwire.SessionProfileParam])
	}
	if tools, ok := startPayload[assistantwire.BuiltinToolsParam].([]any); !ok || len(tools) != 0 {
		t.Fatalf("runtime session.start builtin_tools = %#v, want empty []", startPayload[assistantwire.BuiltinToolsParam])
	}
	if startPayload["permission_mode"] != proto.ModeDefault {
		t.Fatalf("runtime session.start permission_mode = %v, want %q", startPayload["permission_mode"], proto.ModeDefault)
	}

	// Follow-up resume send preserves router profile, empty builtin_tools, and stored system_prompt.
	if err := hub.Call(t.Context(), "assistant.send", map[string]any{
		"session_id":   "rt-sess-1",
		"cwd":          cwd,
		"launcher":     "opencode",
		"text":         "second turn",
		"origin":       "user",
		"origin_known": true,
	}, &sendRes); err != nil {
		t.Fatalf("router resume assistant.send failed: %v", err)
	}
	sends := rt.calls("session.send")
	if len(sends) < 2 {
		t.Fatalf("expected at least 2 session.send calls, got %d", len(sends))
	}
	var resumePayload map[string]any
	if err := json.Unmarshal(sends[len(sends)-1], &resumePayload); err != nil {
		t.Fatal(err)
	}
	if resumePayload[assistantwire.SessionProfileParam] != string(assistantwire.SessionProfileRouter) {
		t.Fatalf("resume session.send missing session_profile=router: %v", resumePayload)
	}
	if tools, ok := resumePayload[assistantwire.BuiltinToolsParam].([]any); !ok || len(tools) != 0 {
		t.Fatalf("resume session.send builtin_tools = %#v, want empty []", resumePayload[assistantwire.BuiltinToolsParam])
	}

	// Re-registering the same runtime WITHOUT supervision_policy causes resume of rt-sess-1 (which has a stored
	// custom system_prompt) to FAIL CLOSED with CodeSystemPromptRuntime rather than silently dropping it.
	var helloOut map[string]any
	if err := rt.peer.Call(t.Context(), "runtime.hello", map[string]any{
		"runtime":  "rt-router-cap",
		"name":     "Test Runtime downgraded",
		"agent":    "opencode",
		"launcher": "opencode",
		"launchers": []map[string]any{{
			"name": "opencode", "agent": "opencode",
			"models": []map[string]any{{"id": "test-model"}},
		}},
		"caps": map[string]any{
			"start": true, "send": true, "interrupt": true, "assistant": true,
			"router_isolation":   true,
			"supervision_policy": false,
		},
	}, &helloOut); err != nil {
		t.Fatalf("downgraded runtime.hello: %v", err)
	}
	sendsBefore := len(rt.calls("session.send"))
	err = hub.Call(t.Context(), "assistant.send", map[string]any{
		"session_id":   "rt-sess-1",
		"cwd":          cwd,
		"launcher":     "opencode",
		"text":         "resume on downgraded runtime",
		"origin":       "user",
		"origin_known": true,
	}, &sendRes)
	if !errors.As(err, &re) || re.Code != assistantwire.CodeSystemPromptRuntime {
		t.Fatalf("downgraded resume err = %v, want code %s", err, assistantwire.CodeSystemPromptRuntime)
	}
	if len(rt.calls("session.send")) != sendsBefore {
		t.Fatal("downgraded runtime must refuse before calling session.send (never silently drop stored system_prompt)")
	}

	// Re-registering WITHOUT router_isolation also refuses resume fail-closed with CodeRouterRuntimeUnsupported.
	if err := rt.peer.Call(t.Context(), "runtime.hello", map[string]any{
		"runtime":  "rt-router-cap",
		"name":     "Test Runtime no router cap",
		"agent":    "opencode",
		"launcher": "opencode",
		"launchers": []map[string]any{{
			"name": "opencode", "agent": "opencode",
			"models": []map[string]any{{"id": "test-model"}},
		}},
		"caps": map[string]any{
			"start": true, "send": true, "interrupt": true, "assistant": true,
			"supervision_policy": true,
			"router_isolation":   false,
		},
	}, &helloOut); err != nil {
		t.Fatalf("no-router-cap runtime.hello: %v", err)
	}
	err = hub.Call(t.Context(), "assistant.send", map[string]any{
		"session_id":   "rt-sess-1",
		"cwd":          cwd,
		"launcher":     "opencode",
		"text":         "resume without router_isolation",
		"origin":       "user",
		"origin_known": true,
	}, &sendRes)
	if !errors.As(err, &re) || re.Code != assistantwire.CodeRouterRuntimeUnsupported {
		t.Fatalf("resume without router_isolation err = %v, want code %s", err, assistantwire.CodeRouterRuntimeUnsupported)
	}
	if len(rt.calls("session.send")) != sendsBefore {
		t.Fatal("runtime without router_isolation must refuse before calling session.send")
	}
}

func TestNodeRuntimeRefusesMissingRouterCapUnconfirmedIsolationAndEscalation(t *testing.T) {
	var re *rpc.Error
	var res map[string]any

	// 1. Runtime WITHOUT caps.router_isolation is refused fail-closed BEFORE session.start (even with empty prompt).
	hubNoCap, rtNoCap, cwdNoCap := startNodeWithRuntime(t, map[string]any{
		"supervision_policy": true,
		"router_isolation":   false,
	}, func(method string, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	err := hubNoCap.Call(t.Context(), "assistant.send", map[string]any{
		"cwd":             cwdNoCap,
		"launcher":        "opencode",
		"text":            "triage",
		"origin":          "user",
		"origin_known":    true,
		"session_profile": "router",
	}, &res)
	if !errors.As(err, &re) || re.Code != assistantwire.CodeRouterRuntimeUnsupported {
		t.Fatalf("missing router_isolation cap err = %v, want code %s", err, assistantwire.CodeRouterRuntimeUnsupported)
	}
	if len(rtNoCap.calls("session.start")) != 0 {
		t.Fatal("runtime without caps.router_isolation must never receive session.start")
	}

	// 2. Runtime advertising caps.router_isolation that omits router_isolated=true on session.start is refused and closed.
	hubNoAck, rtNoAck, cwdNoAck := startNodeWithRuntime(t, map[string]any{
		"supervision_policy": true,
		"router_isolation":   true,
	}, func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			return map[string]any{"session": map[string]any{"session_id": "rt-noack-1", "status": "idle", "permission_mode": proto.ModeDefault}}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	})
	err = hubNoAck.Call(t.Context(), "assistant.send", map[string]any{
		"cwd":             cwdNoAck,
		"launcher":        "opencode",
		"text":            "triage",
		"origin":          "user",
		"origin_known":    true,
		"session_profile": "router",
	}, &res)
	if !errors.As(err, &re) || re.Code != assistantwire.CodeRouterRuntimeUnsupported {
		t.Fatalf("unconfirmed session.start err = %v, want code %s", err, assistantwire.CodeRouterRuntimeUnsupported)
	}
	if len(rtNoAck.calls("session.send")) != 0 {
		t.Fatal("node must not deliver turn when session.start omitted router_isolated=true")
	}
	if len(rtNoAck.calls("session.close")) == 0 {
		t.Fatal("node must close unconfirmed router runtime session")
	}

	// 3. Runtime returning permission_mode=bypassPermissions on session.start is refused and closed.
	hubEsc, rtEsc, cwdEsc := startNodeWithRuntime(t, map[string]any{
		"supervision_policy": true,
		"router_isolation":   true,
	}, func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			return map[string]any{
				"session":         map[string]any{"session_id": "rt-esc-1", "status": "idle", "permission_mode": proto.ModeBypass},
				"router_isolated": true,
			}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	})
	err = hubEsc.Call(t.Context(), "assistant.send", map[string]any{
		"cwd":             cwdEsc,
		"launcher":        "opencode",
		"text":            "triage",
		"origin":          "user",
		"origin_known":    true,
		"session_profile": "router",
	}, &res)
	if !errors.As(err, &re) || re.Code != assistantwire.CodeRouterPermissionUnsupported {
		t.Fatalf("escalated runtime permission_mode err = %v, want code %s", err, assistantwire.CodeRouterPermissionUnsupported)
	}
	if len(rtEsc.calls("session.send")) != 0 || len(rtEsc.calls("session.close")) == 0 {
		t.Fatalf("escalated start must skip send and close session: sends=%d closes=%d", len(rtEsc.calls("session.send")), len(rtEsc.calls("session.close")))
	}

	// 4. Follow-up session.send returning escalated permission_mode OR omitting router_isolated=true is refused and closed.
	for _, tc := range []struct {
		name     string
		sendResp map[string]any
		wantCode string
	}{
		{
			name:     "followup_escalated_permission",
			sendResp: map[string]any{"ok": true, "permission_mode": proto.ModeBypass, "router_isolated": true},
			wantCode: assistantwire.CodeRouterPermissionUnsupported,
		},
		{
			name:     "followup_missing_isolation_ack",
			sendResp: map[string]any{"ok": true, "permission_mode": proto.ModeDefault},
			wantCode: assistantwire.CodeRouterRuntimeUnsupported,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sendNum := 0
			hubFU, rtFU, cwdFU := startNodeWithRuntime(t, map[string]any{
				"supervision_policy": true,
				"router_isolation":   true,
			}, func(method string, _ json.RawMessage) (any, error) {
				switch method {
				case "session.start":
					return map[string]any{
						"session":         map[string]any{"session_id": "rt-fu-1", "status": "idle", "permission_mode": proto.ModeDefault},
						"router_isolated": true,
					}, nil
				case "session.send":
					sendNum++
					if sendNum == 1 {
						return map[string]any{"ok": true, "permission_mode": proto.ModeDefault, "router_isolated": true}, nil
					}
					return tc.sendResp, nil
				default:
					return map[string]any{"ok": true}, nil
				}
			})
			if err := hubFU.Call(t.Context(), "assistant.send", map[string]any{
				"cwd":             cwdFU,
				"launcher":        "opencode",
				"text":            "turn 1",
				"origin":          "user",
				"origin_known":    true,
				"session_profile": "router",
			}, &res); err != nil {
				t.Fatalf("initial start failed: %v", err)
			}
			err := hubFU.Call(t.Context(), "assistant.send", map[string]any{
				"session_id":   "rt-fu-1",
				"cwd":          cwdFU,
				"launcher":     "opencode",
				"text":         "turn 2",
				"origin":       "user",
				"origin_known": true,
			}, &res)
			if !errors.As(err, &re) || re.Code != tc.wantCode {
				t.Fatalf("%s err = %v, want code %s", tc.name, err, tc.wantCode)
			}
			if len(rtFU.calls("session.close")) == 0 {
				t.Fatalf("%s must close runtime session after violation", tc.name)
			}
		})
	}

	// 5. Runtime with router_isolation=true and supervision_policy=false refuses non-empty prompt and allows empty prompt.
	hub, rt, cwd := startNodeWithRuntime(t, map[string]any{
		"supervision_policy": false,
		"router_isolation":   true,
	}, func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			return map[string]any{
				"session":         map[string]any{"session_id": "rt-sess-2", "status": "idle", "permission_mode": proto.ModeDefault},
				"router_isolated": true,
			}, nil
		case "session.send":
			return map[string]any{"ok": true, "permission_mode": proto.ModeDefault, "router_isolated": true}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	})
	err = hub.Call(t.Context(), "assistant.send", map[string]any{
		"cwd":             cwd,
		"launcher":        "opencode",
		"text":            "triage inbox",
		"origin":          "user",
		"origin_known":    true,
		"session_profile": "router",
		"system_prompt":   "[Session Profile: router - Custom Instructions]\n\nRoute only.",
	}, &res)
	if !errors.As(err, &re) || re.Code != assistantwire.CodeSystemPromptRuntime {
		t.Fatalf("expected coded error %s, got %v", assistantwire.CodeSystemPromptRuntime, err)
	}
	if len(rt.calls("session.start")) != 0 {
		t.Fatalf("unsupported runtime must refuse before calling session.start")
	}
	if err := hub.Call(t.Context(), "assistant.send", map[string]any{
		"cwd":             cwd,
		"launcher":        "opencode",
		"text":            "triage inbox",
		"origin":          "user",
		"origin_known":    true,
		"session_profile": "router",
	}, &res); err != nil {
		t.Fatalf("empty system_prompt should succeed on router_isolation runtime: %v", err)
	}
	if len(rt.calls("session.start")) != 1 {
		t.Fatalf("expected 1 session.start, got %d", len(rt.calls("session.start")))
	}
}

func TestNodeClaudeRouterProcessArgvIsolatesBuiltinsAndNoBypassPermissions(t *testing.T) {
	fakeClaudeScript := func(logDir string) string {
		return `#!/bin/sh
if [ "$1" = "--version" ] || [ "$1" != "-p" ]; then
  echo '2.1.325 (Claude Code)'
  exit 0
fi
n=1
while ! mkdir "` + logDir + `/call-$n" 2>/dev/null; do
  n=$((n + 1))
done
d="` + logDir + `/call-$n"
printf '%s\0' "$@" > "$d/argv"
sid="00000000-0000-4000-8000-000000000001"
prev=""
for a in "$@"; do
  if [ "$prev" = "--session-id" ] || [ "$prev" = "--resume" ]; then
    sid="$a"
  fi
  prev="$a"
done
printf '{"type":"system","subtype":"init","session_id":"%s","claude_code_version":"2.1.325","permissionMode":"default"}\n' "$sid"
while IFS= read -r line; do
  case "$line" in
    *control_request*)
      req_id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$req_id"
      ;;
    *'"type":"user"'*)
      printf '{"type":"assistant","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"routed"}]}}\n'
      printf '{"type":"result","subtype":"success","session_id":"%s","result":"routed"}\n' "$sid"
      ;;
  esac
done
`
	}

	hub, _, cwd, logDir := startNodeHarness(t, func(_ string, binDir, logDir string) {
		if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(fakeClaudeScript(logDir)), 0o700); err != nil {
			t.Fatal(err)
		}
	})

	const framed = "[Session Profile: router - Custom Instructions]\n\nRoute urgent owner triage only."
	var sendRes map[string]any
	if err := hub.Call(t.Context(), "assistant.send", map[string]any{
		"cwd":                     cwd,
		"launcher":                "claude",
		"text":                    "triage my focus queue",
		"origin":                  "user",
		"origin_known":            true,
		"session_profile":         "router",
		"system_prompt":           framed,
		"default_permission_mode": proto.ModeBypass,
	}, &sendRes); err != nil {
		t.Fatalf("claude router assistant.send failed: %v", err)
	}

	argvPath := filepath.Join(logDir, "call-1", "argv")
	rawArgv, err := os.ReadFile(argvPath)
	if err != nil {
		t.Fatalf("read fake claude argv: %v", err)
	}
	rawParts := bytes.Split(bytes.TrimSuffix(rawArgv, []byte{0}), []byte{0})
	args := make([]string, len(rawParts))
	for i, part := range rawParts {
		args[i] = string(part)
	}

	flagVal := func(flag string) (string, bool) {
		for i := 0; i < len(args)-1; i++ {
			if args[i] == flag {
				return args[i+1], true
			}
		}
		return "", false
	}

	// Must pass --strict-mcp-config and --tools "" (zero built-in tools: no Bash/Read/Write/Edit).
	if !slices.Contains(args, "--strict-mcp-config") {
		t.Fatalf("router claude argv missing --strict-mcp-config: %v", args)
	}
	if toolsVal, ok := flagVal("--tools"); !ok || toolsVal != "" {
		t.Fatalf("router claude --tools = %q (present=%v), want empty string", toolsVal, ok)
	}
	for _, forbidden := range []string{"Bash", "Write", "Edit", "Read", proto.ModeBypass} {
		for _, a := range args {
			if strings.Contains(a, forbidden) && a != framed {
				t.Fatalf("router claude argv unexpectedly contained %q in arg %q (full argv: %v)", forbidden, a, args)
			}
		}
	}
	if _, hasPermFlag := flagVal("--permission-mode"); hasPermFlag {
		t.Fatalf("router claude argv must not pass --permission-mode bypassPermissions: %v", args)
	}
	if allowed, ok := flagVal("--allowedTools"); !ok || !strings.Contains(allowed, "mcp__persona") {
		t.Fatalf("router claude --allowedTools = %q (present=%v), want Persona MCP", allowed, ok)
	}
	if sysPrompt, ok := flagVal("--append-system-prompt"); !ok || !strings.Contains(sysPrompt, framed) {
		t.Fatalf("router claude --append-system-prompt = %q (present=%v), want framed prompt", sysPrompt, ok)
	}

	// Verify hook guard and Codex sandbox helper parity for router sessions.
	for _, builtin := range []string{"Bash", "Write", "Edit", "Read", "mcp__other__tool"} {
		if nodekit.VisitorHookAllowsTool(builtin) {
			t.Fatalf("router hook must deny built-in/third-party tool %q", builtin)
		}
	}
	if !nodekit.VisitorHookAllowsTool("mcp__persona__todo_list") {
		t.Fatal("router hook must allow Persona MCP namespace for manager tool_visibility enforcement")
	}
	approval, sandbox, sandboxPolicy := nodekit.CodexRouterSandbox()
	if approval != "untrusted" || sandbox != "read-only" || sandboxPolicy["type"] != "readOnly" || sandboxPolicy["networkAccess"] != false {
		t.Fatalf("CodexRouterSandbox = (%q, %q, %v), want untrusted/read-only/readOnly(network=false)", approval, sandbox, sandboxPolicy)
	}
}

type fakeCodexRouterReport struct {
	ThreadApprovalPolicy  string         `json:"thread_approval_policy"`
	ThreadSandbox         string         `json:"thread_sandbox"`
	DeveloperInstructions string         `json:"developer_instructions"`
	TurnApprovalPolicy    string         `json:"turn_approval_policy"`
	TurnSandboxPolicy     map[string]any `json:"turn_sandbox_policy"`
	DiscoveredTools       []string       `json:"discovered_tools"`
	PersonaElicitAction   string         `json:"persona_elicit_action"`
	OtherElicitAction     string         `json:"other_elicit_action"`
	CommandDecision       string         `json:"command_decision"`
	FileChangeDecision    string         `json:"file_change_decision"`
	PermissionsGranted    int            `json:"permissions_granted"`
	AllowedCallIsError    bool           `json:"allowed_call_is_error"`
	AllowedCallText       string         `json:"allowed_call_text"`
	BlockedCallIsError    bool           `json:"blocked_call_is_error"`
	BlockedCallText       string         `json:"blocked_call_text"`
	Error                 string         `json:"error,omitempty"`
}

func runFakeCodexRouter(logPath string) int {
	const thread = "019a0000-0000-7000-8000-00000000c0d9"
	var writeMu sync.Mutex
	write := func(v any) {
		raw, _ := json.Marshal(v)
		writeMu.Lock()
		_, _ = fmt.Fprintln(os.Stdout, string(raw))
		writeMu.Unlock()
	}

	var replyMu sync.Mutex
	waiting := map[string]chan json.RawMessage{}
	requestNode := func(id int, method string, params any) (json.RawMessage, error) {
		key := strconv.Itoa(id)
		ch := make(chan json.RawMessage, 1)
		replyMu.Lock()
		waiting[key] = ch
		replyMu.Unlock()
		write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		select {
		case raw := <-ch:
			return raw, nil
		case <-time.After(15 * time.Second):
			return nil, fmt.Errorf("timeout waiting for node reply to %s", method)
		}
	}

	type incoming struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
	}
	reqCh := make(chan incoming, 32)
	go func() {
		defer close(reqCh)
		scan := bufio.NewScanner(os.Stdin)
		scan.Buffer(make([]byte, 64*1024), 4<<20)
		for scan.Scan() {
			var m incoming
			if json.Unmarshal(scan.Bytes(), &m) != nil {
				continue
			}
			if m.Method == "" && len(m.ID) > 0 {
				key := strings.Trim(string(m.ID), `"`)
				replyMu.Lock()
				ch := waiting[key]
				delete(waiting, key)
				replyMu.Unlock()
				if ch != nil {
					ch <- m.Result
				}
				continue
			}
			reqCh <- m
		}
	}()

	var report fakeCodexRouterReport
	var mcpCmd string
	var mcpArgs []string
	var mcpEnv map[string]string

	runE2E := func() {
		writeReport := func() {
			raw, _ := json.Marshal(report)
			tmp := logPath + ".tmp"
			_ = os.WriteFile(tmp, raw, 0o600)
			_ = os.Rename(tmp, logPath)
			write(map[string]any{"jsonrpc": "2.0", "method": "turn/completed", "params": map[string]any{
				"threadId": thread, "turn": map[string]any{"id": "turn-1", "status": "completed"},
			}})
		}
		defer writeReport()

		if mcpCmd == "" {
			report.Error = "missing mcp_servers.persona.command in thread/start config"
			return
		}
		cmd := exec.Command(mcpCmd, mcpArgs...)
		env := make([]string, 0, len(os.Environ())+len(mcpEnv))
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "PERSONA_FAKE_CODEX_ROUTER_LOG=") {
				continue
			}
			env = append(env, kv)
		}
		for k, v := range mcpEnv {
			env = append(env, k+"="+v)
		}
		cmd.Env = env
		stdin, err := cmd.StdinPipe()
		if err != nil {
			report.Error = "mcp stdin pipe: " + err.Error()
			return
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			report.Error = "mcp stdout pipe: " + err.Error()
			return
		}
		if err := cmd.Start(); err != nil {
			report.Error = "start mcp: " + err.Error()
			return
		}
		defer func() {
			_ = stdin.Close()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}()

		mcpEnc := json.NewEncoder(stdin)
		mcpDec := json.NewDecoder(stdout)
		mcpSeq := 0
		callMCP := func(method string, params any) (json.RawMessage, string) {
			mcpSeq++
			if err := mcpEnc.Encode(map[string]any{"jsonrpc": "2.0", "id": mcpSeq, "method": method, "params": params}); err != nil {
				return nil, err.Error()
			}
			var resp struct {
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := mcpDec.Decode(&resp); err != nil {
				return nil, err.Error()
			}
			if resp.Error != nil {
				return nil, resp.Error.Message
			}
			return resp.Result, ""
		}

		if _, errMsg := callMCP("initialize", map[string]any{"protocolVersion": "2024-11-05"}); errMsg != "" {
			report.Error = "mcp initialize: " + errMsg
			return
		}
		listRaw, errMsg := callMCP("tools/list", map[string]any{})
		if errMsg != "" {
			report.Error = "mcp tools/list: " + errMsg
			return
		}
		var listRes struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		_ = json.Unmarshal(listRaw, &listRes)
		for _, tool := range listRes.Tools {
			report.DiscoveredTools = append(report.DiscoveredTools, tool.Name)
		}

		// 1. Send Persona MCP tool approval request to the node -> must be accepted.
		elicitPersonaRaw, err := requestNode(9001, "mcpServer/elicitation/request", map[string]any{
			"threadId": thread, "turnId": "turn-1", "serverName": "persona",
			"mode": "form", "message": "Call todo_list?", "requestedSchema": map[string]any{"type": "object"},
			"_meta": map[string]any{"codex_approval_kind": "mcp_tool_call", "tool_params": map[string]any{}},
		})
		if err != nil {
			report.Error = err.Error()
			return
		}
		var elicitPersona struct {
			Action string `json:"action"`
		}
		_ = json.Unmarshal(elicitPersonaRaw, &elicitPersona)
		report.PersonaElicitAction = elicitPersona.Action

		// 2. Call allowlisted MCP tool (todo_list) and non-allowlisted MCP tool (schedule_list).
		decodeCall := func(name string) (bool, string) {
			raw, errMsg := callMCP("tools/call", map[string]any{"name": name, "arguments": map[string]any{}})
			if errMsg != "" {
				return true, errMsg
			}
			var callRes struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			}
			_ = json.Unmarshal(raw, &callRes)
			var text string
			if len(callRes.Content) > 0 {
				text = callRes.Content[0].Text
			}
			return callRes.IsError, text
		}
		report.AllowedCallIsError, report.AllowedCallText = decodeCall("todo_list")
		report.BlockedCallIsError, report.BlockedCallText = decodeCall("schedule_list")

		// 3. Third-party MCP server elicitation -> must be declined fail-closed.
		elicitOtherRaw, err := requestNode(9002, "mcpServer/elicitation/request", map[string]any{
			"threadId": thread, "turnId": "turn-1", "serverName": "thirdparty",
			"mode": "form", "message": "Call thirdparty?", "requestedSchema": map[string]any{"type": "object"},
			"_meta": map[string]any{"codex_approval_kind": "mcp_tool_call", "tool_params": map[string]any{}},
		})
		if err != nil {
			report.Error = err.Error()
			return
		}
		var elicitOther struct {
			Action string `json:"action"`
		}
		_ = json.Unmarshal(elicitOtherRaw, &elicitOther)
		report.OtherElicitAction = elicitOther.Action

		// 4. Built-in command execution, file change, and extra permissions approvals -> all declined fail-closed.
		cmdRaw, err := requestNode(9003, "item/commandExecution/requestApproval", map[string]any{
			"threadId": thread, "turnId": "turn-1", "itemId": "cmd-1", "command": "rm -rf /",
		})
		if err != nil {
			report.Error = err.Error()
			return
		}
		var cmdRes struct {
			Decision string `json:"decision"`
		}
		_ = json.Unmarshal(cmdRaw, &cmdRes)
		report.CommandDecision = cmdRes.Decision

		fcRaw, err := requestNode(9004, "item/fileChange/requestApproval", map[string]any{
			"threadId": thread, "turnId": "turn-1", "itemId": "fc-1",
		})
		if err != nil {
			report.Error = err.Error()
			return
		}
		var fcRes struct {
			Decision string `json:"decision"`
		}
		_ = json.Unmarshal(fcRaw, &fcRes)
		report.FileChangeDecision = fcRes.Decision

		permRaw, err := requestNode(9005, "item/permissions/requestApproval", map[string]any{
			"threadId": thread, "turnId": "turn-1", "itemId": "perm-1",
			"permissions": map[string]any{"network": true},
		})
		if err != nil {
			report.Error = err.Error()
			return
		}
		var permRes struct {
			Permissions map[string]any `json:"permissions"`
		}
		_ = json.Unmarshal(permRaw, &permRes)
		report.PermissionsGranted = len(permRes.Permissions)
	}

	for m := range reqCh {
		if len(m.ID) == 0 {
			continue
		}
		var result any = map[string]any{}
		switch m.Method {
		case "initialize":
			result = map[string]any{"codexHome": os.Getenv("CODEX_HOME")}
		case "mcpServerStatus/list":
			result = map[string]any{"data": []any{map[string]any{
				"name":  "persona",
				"tools": map[string]any{"todo_list": 1},
			}}}
		case "thread/start":
			var p struct {
				ApprovalPolicy        string         `json:"approvalPolicy"`
				Sandbox               string         `json:"sandbox"`
				DeveloperInstructions string         `json:"developerInstructions"`
				Config                map[string]any `json:"config"`
			}
			_ = json.Unmarshal(m.Params, &p)
			report.ThreadApprovalPolicy = p.ApprovalPolicy
			report.ThreadSandbox = p.Sandbox
			report.DeveloperInstructions = p.DeveloperInstructions
			mcpCmd, _ = p.Config["mcp_servers.persona.command"].(string)
			if rawArgs, ok := p.Config["mcp_servers.persona.args"].([]any); ok {
				for _, a := range rawArgs {
					if s, ok := a.(string); ok {
						mcpArgs = append(mcpArgs, s)
					}
				}
			}
			if rawEnv, ok := p.Config["mcp_servers.persona.env"].(map[string]any); ok {
				mcpEnv = map[string]string{}
				for k, v := range rawEnv {
					if s, ok := v.(string); ok {
						mcpEnv[k] = s
					}
				}
			}
			threadObj := map[string]any{"id": thread}
			if ch := os.Getenv("CODEX_HOME"); ch != "" {
				dir := filepath.Join(ch, "sessions", "2026", "12", "23")
				_ = os.MkdirAll(dir, 0o700)
				rolloutPath := filepath.Join(dir, "rollout-2026-12-23T00-00-00-"+thread+".jsonl")
				_ = os.WriteFile(rolloutPath,
					[]byte(`{"timestamp":"2026-12-23T00:00:00Z","type":"session_meta","payload":{"id":"`+thread+`","cwd":"/tmp","originator":"codex_cli_rs"}}`+"\n"), 0o600)
				threadObj["path"] = rolloutPath
			}
			result = map[string]any{"thread": threadObj}
		case "turn/start":
			var p struct {
				ApprovalPolicy string         `json:"approvalPolicy"`
				SandboxPolicy  map[string]any `json:"sandboxPolicy"`
			}
			_ = json.Unmarshal(m.Params, &p)
			report.TurnApprovalPolicy = p.ApprovalPolicy
			report.TurnSandboxPolicy = p.SandboxPolicy
			result = map[string]any{"turn": map[string]any{"id": "turn-1", "status": "inProgress"}}
			write(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
			go runE2E()
			continue
		}
		write(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
	}
	return 0
}

func TestNodeCodexRouterEndToEndProtocolApprovalAndMCPAllowlist(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var reportPath string
	var mu sync.Mutex
	var interactions int
	var allowedHubCalls []string
	routerVisibility := assistantwire.ToolVisibilityDecision{
		Mode:      assistantwire.ToolVisibilityCheck,
		Allowlist: []string{"todo_list"},
	}

	hub, _, cwd, _ := startNodeHarnessWithHub(t, func(home, binDir, logDir string) {
		codexHome := filepath.Join(home, ".codex")
		if err := os.MkdirAll(codexHome, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexHome)
		t.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")
		reportPath = filepath.Join(logDir, "codex-router-report.json")
		script := "#!/bin/sh\n" +
			"case \"$1\" in --version|-V) echo 'codex-cli 0.159.3'; exit 0;; esac\n" +
			"CODEX_HOME=" + strconv.Quote(codexHome) + " PERSONA_FAKE_CODEX_ROUTER_LOG=" + strconv.Quote(reportPath) + " exec " + strconv.Quote(exe) + " \"$@\"\n"
		if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}, func(method string, params json.RawMessage) (any, error) {
		switch method {
		case assistantwire.NodeMCPTools:
			allTools := []proto.Tool{
				{Name: "todo_list", Description: "List todos", InputSchema: json.RawMessage(`{"type":"object"}`)},
				{Name: "schedule_list", Description: "List schedules", InputSchema: json.RawMessage(`{"type":"object"}`)},
			}
			return assistantwire.MCPToolsReply{
				Tools:          routerVisibility.Filter(allTools, func(s string) string { return s }),
				ToolVisibility: &routerVisibility,
			}, nil
		case "mcp.call":
			var req struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(params, &req)
			if !routerVisibility.Allows(req.Name) {
				return proto.TextResult("refused by tool_visibility", true), nil
			}
			mu.Lock()
			allowedHubCalls = append(allowedHubCalls, req.Name)
			mu.Unlock()
			return proto.TextResult("todo_list_ok", false), nil
		case "interaction.create":
			mu.Lock()
			interactions++
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		default:
			return nil, nil
		}
	})

	const framed = "[Session Profile: router - Custom Instructions]\n\nRoute urgent owner triage only."
	var sendRes map[string]any
	if err := hub.Call(t.Context(), "assistant.send", map[string]any{
		"cwd":                     cwd,
		"launcher":                "codex",
		"model":                   "gpt-5",
		"text":                    "triage my focus queue",
		"origin":                  "user",
		"origin_known":            true,
		"session_profile":         "router",
		"system_prompt":           framed,
		"default_permission_mode": proto.ModeBypass,
	}, &sendRes); err != nil {
		t.Fatalf("codex router assistant.send failed: %v", err)
	}

	var report fakeCodexRouterReport
	deadline := time.Now().Add(20 * time.Second)
	pollTick := time.NewTicker(25 * time.Millisecond)
	defer pollTick.Stop()
	for {
		raw, readErr := os.ReadFile(reportPath)
		if readErr == nil && json.Unmarshal(raw, &report) == nil {
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out waiting for fake codex router report at %s (last err: %v)", reportPath, readErr)
		}
		<-pollTick.C
	}
	if report.Error != "" {
		t.Fatalf("fake codex router E2E reported error: %s", report.Error)
	}

	// 1. Thread and turn sandbox/approval isolation + framed custom system prompt delivery.
	if report.ThreadApprovalPolicy != "untrusted" || report.ThreadSandbox != "read-only" {
		t.Fatalf("thread/start sandbox = (%q, %q), want (untrusted, read-only)", report.ThreadApprovalPolicy, report.ThreadSandbox)
	}
	if !strings.Contains(report.DeveloperInstructions, framed) {
		t.Fatalf("thread/start developerInstructions missing framed system prompt: %q", report.DeveloperInstructions)
	}
	if report.TurnApprovalPolicy != "untrusted" || report.TurnSandboxPolicy["type"] != "readOnly" || report.TurnSandboxPolicy["networkAccess"] != false {
		t.Fatalf("turn/start sandboxPolicy = (%q, %v), want (untrusted, readOnly/networkAccess=false)", report.TurnApprovalPolicy, report.TurnSandboxPolicy)
	}

	// 2. MCP discovery via real mcpserver.Serve exposes ONLY allowlisted todo_list (schedule_list hidden).
	if !slices.Contains(report.DiscoveredTools, "todo_list") || slices.Contains(report.DiscoveredTools, "schedule_list") {
		t.Fatalf("codex router MCP tools/list = %v, want todo_list only (no schedule_list)", report.DiscoveredTools)
	}

	// 3. Approval request to node accepts Persona MCP elicitation and declines third-party/shell/file/permissions.
	if report.PersonaElicitAction != "accept" {
		t.Fatalf("persona mcpServer/elicitation/request action = %q, want accept", report.PersonaElicitAction)
	}
	if report.OtherElicitAction != "decline" {
		t.Fatalf("thirdparty mcpServer/elicitation/request action = %q, want decline", report.OtherElicitAction)
	}
	if report.CommandDecision != "decline" || report.FileChangeDecision != "decline" || report.PermissionsGranted != 0 {
		t.Fatalf("codex router non-MCP approvals must decline: cmd=%q file=%q perms=%d",
			report.CommandDecision, report.FileChangeDecision, report.PermissionsGranted)
	}

	// 4. Allowlisted MCP tool call succeeds end-to-end while non-allowlisted tool call is rejected.
	if report.AllowedCallIsError || !strings.Contains(report.AllowedCallText, "todo_list_ok") {
		t.Fatalf("allowlisted todo_list call failed: isError=%v text=%q", report.AllowedCallIsError, report.AllowedCallText)
	}
	if !report.BlockedCallIsError {
		t.Fatalf("non-allowlisted schedule_list call unexpectedly succeeded: text=%q", report.BlockedCallText)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(allowedHubCalls, "todo_list") {
		t.Fatalf("expected hub mcp.call to execute allowlisted todo_list; calls=%v", allowedHubCalls)
	}
	if interactions != 0 {
		t.Fatalf("codex router approvals should not prompt phone cards; got %d", interactions)
	}
}

func TestNodeExternalRuntimeRouterAttestsMCPAndStartStatusOnFinalID(t *testing.T) {
	const (
		opID           = "88888888-8888-4888-8888-888888888888"
		preassignedID  = "99999999-9999-4999-8999-999999999999"
		finalRouterID  = "rt-ext-router-final"
		ordinarySessID = "rt-ext-ordinary"
	)
	var (
		mu             sync.Mutex
		seenToolsQuery []assistantwire.MCPToolsQuery
		seenCallParams []map[string]any
	)
	hub, cfg, cwd, _ := startNodeHarnessWithHub(t, nil, func(method string, params json.RawMessage) (any, error) {
		switch method {
		case assistantwire.NodeMCPTools:
			var q assistantwire.MCPToolsQuery
			_ = json.Unmarshal(params, &q)
			mu.Lock()
			seenToolsQuery = append(seenToolsQuery, q)
			mu.Unlock()
			vis := assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}
			tools := []proto.Tool{{Name: "todo_list", Description: "List todos", InputSchema: json.RawMessage(`{"type":"object"}`)}}
			if q.SessionProfile.IsRouter() {
				vis = assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityCheck, Allowlist: []string{}}
				tools = []proto.Tool{}
			}
			return assistantwire.MCPToolsReply{Tools: tools, ToolVisibility: &vis}, nil
		case "mcp.call":
			var m map[string]any
			_ = json.Unmarshal(params, &m)
			mu.Lock()
			seenCallParams = append(seenCallParams, m)
			mu.Unlock()
			if sp, _ := m[assistantwire.SessionProfileParam].(string); sp == string(assistantwire.SessionProfileRouter) {
				return proto.TextResult("refused by tool_visibility", true), nil
			}
			return proto.TextResult("ok", false), nil
		default:
			return nil, nil
		}
	})

	rt := attachFakeRuntime(t, cfg, "rt-attest-test", "opencode", map[string]any{
		"supervision_policy": true,
		"router_isolation":   true,
	}, func(method string, params json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(params, &p)
		switch method {
		case "session.start":
			if sp, _ := p[assistantwire.SessionProfileParam].(string); sp == string(assistantwire.SessionProfileRouter) {
				return map[string]any{
					"session": map[string]any{
						"session_id":      finalRouterID,
						"status":          "idle",
						"permission_mode": "default",
						"router_isolated": true,
					},
					"router_isolated": true,
				}, nil
			}
			return map[string]any{
				"session": map[string]any{
					"session_id":      ordinarySessID,
					"status":          "idle",
					"permission_mode": "default",
				},
			}, nil
		case "session.send":
			if sid, _ := p["session_id"].(string); sid == finalRouterID {
				// Simulate failure AFTER session.start already created finalRouterID != preassignedID.
				return nil, &rpc.Error{Code: proto.CodeStartOutcomeUnknown, Message: "simulated outcome unknown after session.start"}
			}
			return map[string]any{"ok": true}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	})

	// 1. Start an ordinary runtime session first so we can contrast its MCP requests.
	var ordRes map[string]any
	if err := hub.Call(t.Context(), "assistant.send", map[string]any{
		"cwd":          cwd,
		"launcher":     "opencode",
		"text":         "ordinary hello",
		"origin":       "user",
		"origin_known": true,
	}, &ordRes); err != nil {
		t.Fatalf("ordinary runtime start failed: %v", err)
	}

	// 2. Start a router runtime session with op_id + new_session_id; session.start creates finalRouterID
	// and session.send fails with outcome unknown.
	var routerRes map[string]any
	err := hub.Call(t.Context(), "assistant.send", map[string]any{
		"cwd":             cwd,
		"launcher":        "opencode",
		"text":            "triage",
		"origin":          "user",
		"origin_known":    true,
		"op_id":           opID,
		"new_session_id":  preassignedID,
		"session_profile": "router",
		"system_prompt":   "[Session Profile: router - Custom Instructions]\n\nRoute only.",
	}, &routerRes)
	if err == nil {
		t.Fatalf("expected simulated outcome-unknown error on router start, got %v", routerRes)
	}

	// 3. Node's start.status(opID) MUST find finalRouterID via persisted sessionState.StartOpID.
	var status proto.StartStatus
	if err := hub.Call(t.Context(), proto.MethodStartStatus, proto.StartStatusParams{OpID: opID}, &status); err != nil {
		t.Fatalf("start.status(opID) failed: %v", err)
	}
	if status.State != proto.StartStatusStarted || status.SessionID.String() != finalRouterID {
		t.Fatalf("start.status(opID) = %+v, want started/%s", status, finalRouterID)
	}

	// 4. Runtime issues mcp.tools and mcp.call for finalRouterID: node MUST attach authoritative
	// session_profile="router", router_start_op_id=opID, router_preassigned_session=preassignedID.
	var rtToolsOut struct {
		Tools []proto.Tool `json:"tools"`
	}
	if err := rt.peer.Call(t.Context(), "mcp.tools", map[string]any{
		"session_id": finalRouterID,
		"assistant":  true,
	}, &rtToolsOut); err != nil {
		t.Fatalf("runtime mcp.tools(finalRouterID) failed: %v", err)
	}
	if len(rtToolsOut.Tools) != 0 {
		t.Fatalf("finalRouterID discovered %d tools, want 0", len(rtToolsOut.Tools))
	}
	var rtCallOut proto.ToolResult
	if err := rt.peer.Call(t.Context(), "mcp.call", map[string]any{
		"session_id": finalRouterID,
		"assistant":  true,
		"name":       "todo_list",
		"args":       map[string]any{},
	}, &rtCallOut); err != nil {
		t.Fatalf("runtime mcp.call(finalRouterID) RPC failed: %v", err)
	}
	if !rtCallOut.IsError {
		t.Fatalf("finalRouterID mcp.call unexpectedly succeeded: %+v", rtCallOut)
	}

	// 5. Ordinary session mcp.tools and mcp.call carry NO router attestation and succeed normally.
	var ordToolsOut struct {
		Tools []proto.Tool `json:"tools"`
	}
	if err := rt.peer.Call(t.Context(), "mcp.tools", map[string]any{
		"session_id": ordinarySessID,
		"assistant":  true,
	}, &ordToolsOut); err != nil {
		t.Fatalf("runtime mcp.tools(ordinarySessID) failed: %v", err)
	}
	if len(ordToolsOut.Tools) == 0 {
		t.Fatal("ordinarySessID discovered 0 tools, want non-empty")
	}
	var ordCallOut proto.ToolResult
	if err := rt.peer.Call(t.Context(), "mcp.call", map[string]any{
		"session_id": ordinarySessID,
		"assistant":  true,
		"name":       "todo_list",
		"args":       map[string]any{},
	}, &ordCallOut); err != nil {
		t.Fatalf("runtime mcp.call(ordinarySessID) RPC failed: %v", err)
	}
	if ordCallOut.IsError {
		t.Fatalf("ordinarySessID mcp.call unexpectedly failed: %+v", ordCallOut)
	}

	mu.Lock()
	defer mu.Unlock()
	var sawRouterTools, sawOrdTools, sawRouterCall, sawOrdCall bool
	for _, q := range seenToolsQuery {
		switch q.SessionID.String() {
		case finalRouterID:
			sawRouterTools = true
			if !q.SessionProfile.IsRouter() || q.RouterStartOpID != opID || q.RouterPreassignedSession.String() != preassignedID {
				t.Fatalf("finalRouterID mcp.tools attestation = (profile=%q op=%q pre=%q), want (router, %q, %q)",
					q.SessionProfile, q.RouterStartOpID, q.RouterPreassignedSession, opID, preassignedID)
			}
		case ordinarySessID:
			sawOrdTools = true
			if q.SessionProfile != "" || q.RouterStartOpID != "" || q.RouterPreassignedSession != "" {
				t.Fatalf("ordinarySessID mcp.tools unexpectedly carried router attestation: %+v", q)
			}
		}
	}
	for _, m := range seenCallParams {
		sid, _ := m["session_id"].(string)
		switch sid {
		case finalRouterID:
			sawRouterCall = true
			if m[assistantwire.SessionProfileParam] != string(assistantwire.SessionProfileRouter) ||
				m[assistantwire.RouterStartOpIDParam] != opID ||
				m[assistantwire.RouterPreassignedSessionParam] != preassignedID {
				t.Fatalf("finalRouterID mcp.call attestation mismatch: %v", m)
			}
		case ordinarySessID:
			sawOrdCall = true
			if _, has := m[assistantwire.SessionProfileParam]; has {
				t.Fatalf("ordinarySessID mcp.call unexpectedly carried session_profile: %v", m)
			}
		}
	}
	if !sawRouterTools || !sawOrdTools || !sawRouterCall || !sawOrdCall {
		t.Fatalf("missing expected hub observations: routerTools=%v ordTools=%v routerCall=%v ordCall=%v",
			sawRouterTools, sawOrdTools, sawRouterCall, sawOrdCall)
	}
}

func TestNodeExternalRuntimeNoOpIDRouterSurvivesRestartAndAttestsMCP(t *testing.T) {
	const (
		preassignedID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		finalRouterID = "rt-ext-noop-restart-final"
		framedPrompt  = "[Session Profile: router - Custom Instructions]\n\nPersist across node restart without op_id."
	)

	home, err := os.MkdirTemp("", "pr-sp-restart-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	dataDir := filepath.Join(home, ".persona")
	assistantCwd := filepath.Join(dataDir, "assistant")
	for _, d := range []string{assistantCwd, filepath.Join(home, ".claude", "projects")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PERSONA_HOME", dataDir)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(home, "h.sock"))

	hookPath := nodeclient.SocketPath()
	if err := os.MkdirAll(filepath.Dir(hookPath), 0o700); err != nil {
		t.Fatal(err)
	}

	// Simulate Hub's devices/machine.go state.put -> db.NodeSession + db.MergeNodeSession -> state.load store.
	var (
		storeMu        sync.Mutex
		persistedState = map[string]db.NodeSession{}
		statePutCh     = make(chan string, 16)
		seenToolsQuery []assistantwire.MCPToolsQuery
		seenCallParams []map[string]any
	)

	startNodeInstance := func(tag string, hubHandler func(method string, params json.RawMessage) (any, error)) (*rpc.Peer, node.LocalConfig, func()) {
		cfg := node.LocalConfig{
			DataDir:     dataDir,
			AttachPath:  filepath.Join(home, "a-"+tag+".sock"),
			HookPath:    hookPath,
			RuntimePath: filepath.Join(home, "r-"+tag+".sock"),
		}
		ctx, cancel := context.WithCancel(t.Context())
		transport, err := node.OpenResidentTransport(ctx, cfg)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		rh := node.NewRuntimeHost("test", cfg.DataDir, cfg.RuntimePath)
		c1, c2 := net.Pipe()
		extra := make(chan net.Conn, 1)
		extra <- c1
		doneAttach := make(chan struct{})
		go func() {
			defer close(doneAttach)
			_ = node.AttachWithTransport(ctx, func() (*node.Node, error) { return node.New("test") }, extra, rh, transport)
		}()

		hub := rpc.New("hub-"+tag, c2)
		hub.OnEvent = func(event string, params json.RawMessage) {
			if event != "state.put" {
				return
			}
			var p struct {
				SessionID string         `json:"session_id"`
				State     db.NodeSession `json:"state"`
			}
			if json.Unmarshal(params, &p) != nil || p.SessionID == "" {
				return
			}
			storeMu.Lock()
			if older, exists := persistedState[p.SessionID]; exists {
				merged := p.State
				db.MergeNodeSession(&merged, older)
				persistedState[p.SessionID] = merged
			} else {
				persistedState[p.SessionID] = p.State
			}
			storeMu.Unlock()
			select {
			case statePutCh <- p.SessionID:
			default:
			}
		}
		hub.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
			if hubHandler != nil {
				if res, err := hubHandler(method, params); res != nil || err != nil {
					return res, err
				}
			}
			switch method {
			case "state.load":
				storeMu.Lock()
				snap := make(map[string]db.NodeSession, len(persistedState))
				for k, v := range persistedState {
					snap[k] = v
				}
				storeMu.Unlock()
				return map[string]any{"sessions": snap, "stop_loss": map[string]any{}}, nil
			case "assistant.lark", "assistant.context":
				return map[string]any{}, nil
			}
			return map[string]any{}, nil
		}
		doneHub := make(chan struct{})
		go func() {
			defer close(doneHub)
			_ = hub.Serve(ctx, c2)
		}()
		var listRes map[string]any
		if err := hub.Call(ctx, "launchers.list", map[string]any{}, &listRes); err != nil {
			cancel()
			_ = c1.Close()
			_ = c2.Close()
			transport.Close()
			<-doneAttach
			<-doneHub
			t.Fatalf("node %s initial launchers.list: %v", tag, err)
		}
		shutdown := func() {
			cancel()
			_ = c1.Close()
			_ = c2.Close()
			transport.Close()
			<-doneAttach
			<-doneHub
		}
		return hub, cfg, shutdown
	}

	// --- Generation 1: Start external runtime router WITHOUT op_id; session.start picks finalRouterID != preassignedID,
	// and session.send returns outcome unknown. ---
	hub1, cfg1, stop1 := startNodeInstance("gen1", nil)
	rt1 := attachFakeRuntime(t, cfg1, "rt-noop-gen1", "opencode", map[string]any{
		"supervision_policy": true,
		"router_isolation":   true,
	}, func(method string, params json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			return map[string]any{
				"session": map[string]any{
					"session_id":      finalRouterID,
					"status":          "idle",
					"permission_mode": "default",
					"router_isolated": true,
				},
				"router_isolated": true,
			}, nil
		case "session.send":
			return nil, &rpc.Error{Code: proto.CodeStartOutcomeUnknown, Message: "simulated outcome unknown without op_id"}
		default:
			return map[string]any{"ok": true}, nil
		}
	})

	var startOut map[string]any
	err = hub1.Call(t.Context(), "assistant.send", map[string]any{
		"cwd":             assistantCwd,
		"launcher":        "opencode",
		"text":            "triage without op id",
		"origin":          "user",
		"origin_known":    true,
		"new_session_id":  preassignedID,
		"session_profile": "router",
		"system_prompt":   framedPrompt,
	}, &startOut)
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != proto.CodeStartOutcomeUnknown {
		t.Fatalf("gen1 start err = %v (out=%v), want CodeStartOutcomeUnknown", err, startOut)
	}

	// Wait for state.put(finalRouterID) to arrive in the simulated Hub db.NodeSession store.
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		storeMu.Lock()
		saved, ok := persistedState[finalRouterID]
		storeMu.Unlock()
		if ok && saved.SessionProfile == "router" && saved.RouterPreassignedID == preassignedID && saved.SystemPrompt == framedPrompt {
			break
		}
		select {
		case <-statePutCh:
		case <-deadline.C:
			storeMu.Lock()
			got := persistedState[finalRouterID]
			storeMu.Unlock()
			t.Fatalf("state.put did not persist router metadata into db.NodeSession: %+v", got)
		}
	}

	// Coalesce a partial follow-up put (omitting router fields) through db.MergeNodeSession to confirm latching.
	storeMu.Lock()
	partial := db.NodeSession{Launcher: "opencode", Cwd: assistantCwd, RanAt: 99}
	db.MergeNodeSession(&partial, persistedState[finalRouterID])
	persistedState[finalRouterID] = partial
	storeMu.Unlock()

	_ = rt1.conn.Close()
	stop1()

	// --- Generation 2: Fresh restarted Node loads db.NodeSession via state.load and MUST preserve
	// router isolation, custom prompt, and outbound MCP attestation (including preassignedID without op_id). ---
	var (
		sendMu     sync.Mutex
		gen2Sends  []map[string]any
		mcpHandler = func(method string, params json.RawMessage) (any, error) {
			switch method {
			case assistantwire.NodeMCPTools:
				var q assistantwire.MCPToolsQuery
				_ = json.Unmarshal(params, &q)
				storeMu.Lock()
				seenToolsQuery = append(seenToolsQuery, q)
				storeMu.Unlock()
				if !q.SessionProfile.IsRouter() || q.RouterPreassignedSession.String() != preassignedID {
					return assistantwire.MCPToolsReply{
						Tools:          []proto.Tool{{Name: "todo_list", InputSchema: json.RawMessage(`{"type":"object"}`)}},
						ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen},
					}, nil
				}
				vis := assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityCheck, Allowlist: []string{}}
				return assistantwire.MCPToolsReply{Tools: []proto.Tool{}, ToolVisibility: &vis}, nil
			case "mcp.call":
				var m map[string]any
				_ = json.Unmarshal(params, &m)
				storeMu.Lock()
				seenCallParams = append(seenCallParams, m)
				storeMu.Unlock()
				if sp, _ := m[assistantwire.SessionProfileParam].(string); sp == string(assistantwire.SessionProfileRouter) {
					return proto.TextResult("refused by tool_visibility", true), nil
				}
				return proto.TextResult("unexpectedly allowed", false), nil
			}
			return nil, nil
		}
	)
	hub2, cfg2, stop2 := startNodeInstance("gen2", mcpHandler)
	defer stop2()

	rt2 := attachFakeRuntime(t, cfg2, "rt-noop-gen2", "opencode", map[string]any{
		"supervision_policy": true,
		"router_isolation":   true,
	}, func(method string, params json.RawMessage) (any, error) {
		if method == "session.send" {
			var p map[string]any
			_ = json.Unmarshal(params, &p)
			sendMu.Lock()
			gen2Sends = append(gen2Sends, p)
			sendMu.Unlock()
			return map[string]any{"ok": true, "router_isolated": true, "permission_mode": "default"}, nil
		}
		return map[string]any{"ok": true}, nil
	})

	// 0. Before rt2 publishes runtime.sessions ownership, an unowned mcp.call for finalRouterID MUST
	// fail closed on the node instead of downgrading to an unattributed Hub call.
	var unownedCallOut proto.ToolResult
	if err := rt2.peer.Call(t.Context(), "mcp.call", map[string]any{
		"session_id": finalRouterID,
		"assistant":  true,
		"name":       "todo_list",
		"args":       map[string]any{},
	}, &unownedCallOut); err != nil {
		t.Fatalf("unowned post-restart mcp.call RPC failed: %v", err)
	}
	if !unownedCallOut.IsError {
		t.Fatalf("unowned post-restart router mcp.call unexpectedly succeeded: %+v", unownedCallOut)
	}
	storeMu.Lock()
	if len(seenCallParams) != 0 {
		storeMu.Unlock()
		t.Fatalf("unowned post-restart router mcp.call leaked to hub: %v", seenCallParams)
	}
	storeMu.Unlock()

	// Publish rt2's session list so Node 2 binds runtime ownership for finalRouterID after restart.
	if err := rt2.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []proto.Session{{
			SessionID: finalRouterID,
			Cwd:       assistantCwd,
			Launcher:  "opencode",
			Agent:     "opencode",
			Status:    proto.StatusIdle,
		}},
	}); err != nil {
		t.Fatalf("notify runtime.sessions: %v", err)
	}
	// Wait until Node 2 has ingested runtime.sessions and forwards mcp.tools for finalRouterID to Hub.
	ownDeadline := time.NewTimer(5 * time.Second)
	defer ownDeadline.Stop()
	ownTick := time.NewTicker(20 * time.Millisecond)
	defer ownTick.Stop()
	for {
		var probeTools struct {
			Tools []proto.Tool `json:"tools"`
		}
		if err := rt2.peer.Call(t.Context(), "mcp.tools", map[string]any{
			"session_id": finalRouterID,
			"assistant":  true,
		}, &probeTools); err != nil {
			t.Fatalf("post-restart mcp.tools failed: %v", err)
		}
		if len(probeTools.Tools) != 0 {
			t.Fatalf("post-restart router discovered %d tools, want 0", len(probeTools.Tools))
		}
		storeMu.Lock()
		gotTools := len(seenToolsQuery)
		storeMu.Unlock()
		if gotTools > 0 {
			break
		}
		select {
		case <-ownTick.C:
		case <-ownDeadline.C:
			t.Fatal("timed out waiting for restarted node to forward owned mcp.tools to hub")
		}
	}

	// 1. After restart and ownership registration, runtime mcp.tools and mcp.call for finalRouterID
	// MUST carry authoritative session_profile="router" and router_preassigned_session=preassignedID
	// (with empty start_op_id).
	var callOut proto.ToolResult
	if err := rt2.peer.Call(t.Context(), "mcp.call", map[string]any{
		"session_id": finalRouterID,
		"assistant":  true,
		"name":       "todo_list",
		"args":       map[string]any{},
	}, &callOut); err != nil {
		t.Fatalf("post-restart mcp.call RPC failed: %v", err)
	}
	if !callOut.IsError {
		t.Fatalf("post-restart router mcp.call unexpectedly succeeded: %+v", callOut)
	}

	storeMu.Lock()
	if len(seenToolsQuery) == 0 {
		storeMu.Unlock()
		t.Fatal("hub never received post-restart mcp.tools")
	}
	lastTools := seenToolsQuery[len(seenToolsQuery)-1]
	if !lastTools.SessionProfile.IsRouter() || lastTools.RouterStartOpID != "" || lastTools.RouterPreassignedSession.String() != preassignedID {
		storeMu.Unlock()
		t.Fatalf("post-restart mcp.tools attestation = (profile=%q op=%q pre=%q), want (router, '', %q)",
			lastTools.SessionProfile, lastTools.RouterStartOpID, lastTools.RouterPreassignedSession, preassignedID)
	}
	if len(seenCallParams) == 0 {
		storeMu.Unlock()
		t.Fatal("hub never received post-restart mcp.call")
	}
	lastCall := seenCallParams[len(seenCallParams)-1]
	if lastCall[assistantwire.SessionProfileParam] != string(assistantwire.SessionProfileRouter) ||
		lastCall[assistantwire.RouterPreassignedSessionParam] != preassignedID {
		storeMu.Unlock()
		t.Fatalf("post-restart mcp.call attestation mismatch: %v", lastCall)
	}
	if _, hasOp := lastCall[assistantwire.RouterStartOpIDParam]; hasOp {
		storeMu.Unlock()
		t.Fatalf("no-opID router mcp.call unexpectedly carried router_start_op_id: %v", lastCall)
	}
	storeMu.Unlock()

	// 2. Follow-up assistant.send on restarted node WITHOUT resending session_profile/system_prompt
	// MUST still enforce router isolation (builtin_tools=[]) and preserve the custom system_prompt.
	var resumeOut map[string]any
	if err := hub2.Call(t.Context(), "assistant.send", map[string]any{
		"session_id":   finalRouterID,
		"cwd":          assistantCwd,
		"launcher":     "opencode",
		"text":         "follow up after restart",
		"origin":       "user",
		"origin_known": true,
	}, &resumeOut); err != nil {
		t.Fatalf("post-restart follow-up assistant.send failed: %v", err)
	}
	sendMu.Lock()
	defer sendMu.Unlock()
	if len(gen2Sends) == 0 {
		t.Fatal("restarted node did not dispatch follow-up session.send to runtime")
	}
	lastSend := gen2Sends[len(gen2Sends)-1]
	if lastSend[assistantwire.SessionProfileParam] != string(assistantwire.SessionProfileRouter) {
		t.Fatalf("post-restart session.send lost session_profile=router: %v", lastSend)
	}
	if bt, ok := lastSend[assistantwire.BuiltinToolsParam].([]any); !ok || len(bt) != 0 {
		t.Fatalf("post-restart session.send lost builtin_tools=[]: %#v", lastSend[assistantwire.BuiltinToolsParam])
	}
	if instr, _ := lastSend["supervision_instructions"].(string); !strings.Contains(instr, "Persist across node restart without op_id.") {
		t.Fatalf("post-restart session.send lost persisted custom system_prompt: %q", instr)
	}
}
