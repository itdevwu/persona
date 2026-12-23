package devices

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/rpc"
)

// logLines collects what d logs.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

// with is the lines that contain every one of parts.
func (l *logLines) with(parts ...string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
next:
	for _, line := range l.lines {
		for _, p := range parts {
			if !strings.Contains(line, p) {
				continue next
			}
		}
		out = append(out, line)
	}
	return out
}

func TestCallResult(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{nil, callOK},
		{context.DeadlineExceeded, callDeadline},
		{fmt.Errorf("start: %w", context.DeadlineExceeded), callDeadline},
		{&rpc.Error{Message: "context deadline exceeded"}, callDeadline},
		{context.Canceled, callCanceled},
		{fmt.Errorf("m1: %w", errOffline), callOffline},
		{rpc.ErrClosed, callClosed},
		{rpc.ErrDropped, callClosed},
		{rpc.ErrSuspended, callClosed},
		{&rpc.Error{Message: "rpc: connection closed"}, callClosed},
		{&rpc.Error{Code: "terminal_not_ready", Message: "no"}, callError},
		{errors.New("boom"), callError},
	} {
		if got := callResult(c.err); got != c.want {
			t.Errorf("callResult(%v) = %s, want %s", c.err, got, c.want)
		}
	}
}

// A failed call always leaves a line with its machine, method, time and kind of failure; a quick one that worked
// does not (unless sampled), a session start always does (#7509).
func TestMachineCallLogsFailures(t *testing.T) {
	d := newTestDevices(t)
	var log logLines
	d.logf = log.logf
	m := newMachine(d, MachineConfig{ID: "m1", Kind: "ssh", SSHHost: "m1"})
	m.firstTried()
	err := m.call(context.Background(), "session.start", map[string]any{}, nil)
	if !errors.Is(err, errOffline) {
		t.Fatalf("call to an unconnected machine: %v", err)
	}
	lines := log.with("[m1] rpc call method=session.start result=offline took=", `err="`)
	if len(lines) != 1 {
		t.Fatalf("log: %q", log.lines)
	}

	// Offline calls: the first in a minute is logged, the rest not (a start always is); the next line after the minute
	// counts them.
	m.logCall("node.configure", errOffline, time.Millisecond, 1)
	m.logCall("usage.read", errOffline, time.Millisecond, 1)
	m.logCall("session.start", errOffline, time.Millisecond, 1)
	if len(log.with("result=offline")) != 3 || len(log.with("method=session.start result=offline")) != 2 {
		t.Fatalf("offline calls within the minute: %q", log.lines)
	}
	m.callLogMu.Lock()
	m.offlineLogged = time.Now().Add(-callOfflineEvery)
	m.callLogMu.Unlock()
	m.logCall("node.configure", errOffline, time.Millisecond, 1)
	if len(log.with("method=node.configure result=offline", "offline_not_logged=1")) != 1 {
		t.Fatalf("the offline line after the minute: %q", log.lines)
	}

	m.logCall("ping", nil, time.Millisecond, 1)
	if got := log.with("method=ping"); len(got) != 0 {
		t.Fatalf("a quick ping that worked was logged: %q", got)
	}
	m.logCall("session.start", nil, time.Second, 1)
	m.logCall("ping", nil, 3*time.Second, 1)
	if len(log.with("method=session.start result=ok took=1s")) != 1 || len(log.with("method=ping result=ok took=3s")) != 1 {
		t.Fatalf("a start or a slow call that worked was not logged: %q", log.lines)
	}
	m.logCall("session.start", rpc.ErrDropped, time.Minute, 2)
	if len(log.with("method=session.start result=closed took=1m0s sent=true tries=2", `err="rpc: connection closed"`)) != 1 {
		t.Fatalf("dropped start: %q", log.lines)
	}
	m.logCall("session.watch", context.Canceled, time.Millisecond, 1)
	if len(log.with("method=session.watch")) != 0 {
		t.Fatalf("a quick cancel was logged: %q", log.lines)
	}
	m.logCall("session.send", &rpc.Error{Code: "busy", Message: "the agent is busy"}, time.Millisecond, 1)
	if len(log.with("method=session.send result=error", "code=busy")) != 1 {
		t.Fatalf("an answered error: %q", log.lines)
	}
}

func TestCallLogRepeatedRefusalRate(t *testing.T) {
	const method, code = "codex.answer", "codex_answer_busy"
	start := time.Unix(0, 0)
	var m Machine
	lines, repeats := 0, 0
	for elapsed := time.Duration(0); elapsed <= time.Hour; elapsed += time.Second {
		if ok, suppressed := m.shouldLogCall(method, callError, code, time.Millisecond, start.Add(elapsed)); ok {
			lines++
			repeats += suppressed
		}
	}
	if lines != 61 || repeats != 3540 {
		t.Fatalf("one hour of refusals yielded %d lines and %d suppressed, want 61 and 3540", lines, repeats)
	}

	var backingOff Machine
	lines = 0
	delay := time.Second
	for elapsed := time.Duration(0); elapsed <= time.Hour; {
		if ok, _ := backingOff.shouldLogCall(method, callError, code, time.Millisecond, start.Add(elapsed)); ok {
			lines++
		}
		elapsed += delay
		delay = min(2*delay, 30*time.Second)
	}
	if lines == 0 || lines > 61 {
		t.Fatalf("one hour of refusals with backoff yielded %d lines, want 1–61", lines)
	}
}

func TestCallLogRefusalKeysAndExceptions(t *testing.T) {
	start := time.Unix(0, 0)
	var m Machine
	for _, tc := range []struct {
		method string
		result string
		code   string
		took   time.Duration
		second bool
	}{
		{"codex.answer", callError, "busy", time.Millisecond, false},
		{"codex.answer", callError, "unavailable", time.Millisecond, false},
		{"session.send", callError, "busy", time.Millisecond, false},
		{"codex.answer", callError, "", time.Millisecond, true},
		{"codex.answer", callDeadline, "busy", time.Millisecond, true},
		{"codex.answer", callClosed, "busy", time.Millisecond, true},
		{"codex.answer", callCanceled, "busy", callSlow, true},
		{"session.start", callError, "busy", time.Millisecond, true},
		{"session.start.work", callError, "busy", time.Millisecond, true},
		{"session.start.backend_workspace", callError, "busy", time.Millisecond, true},
	} {
		if ok, suppressed := m.shouldLogCall(tc.method, tc.result, tc.code, tc.took, start); !ok || suppressed != 0 {
			t.Errorf("first %s %s %q: log=%v suppressed=%d, want true and 0", tc.method, tc.result, tc.code, ok, suppressed)
		}
		if ok, suppressed := m.shouldLogCall(tc.method, tc.result, tc.code, tc.took, start); ok != tc.second || suppressed != 0 {
			t.Errorf("second %s %s %q: log=%v suppressed=%d, want %v and 0", tc.method, tc.result, tc.code, ok, suppressed, tc.second)
		}
	}
	var other Machine
	if ok, suppressed := other.shouldLogCall("codex.answer", callError, "busy", time.Millisecond, start); !ok || suppressed != 0 {
		t.Fatalf("first refusal on another machine: log=%v suppressed=%d, want true and 0", ok, suppressed)
	}
}

func TestCallLogRefusalKeyLimit(t *testing.T) {
	start := time.Unix(0, 0)
	var m Machine
	for i := 0; i <= callRepeatKeys; i++ {
		code := fmt.Sprintf("refusal_%d", i)
		if ok, suppressed := m.shouldLogCall("codex.answer", callError, code, time.Millisecond, start); !ok || suppressed != 0 {
			t.Fatalf("new code %q: log=%v suppressed=%d, want true and 0", code, ok, suppressed)
		}
		if n := len(m.refusalLog); n > callRepeatKeys {
			t.Fatalf("remembered %d refusal keys, want at most %d", n, callRepeatKeys)
		}
	}
}

func TestCallLogReportsSuppressedRefusals(t *testing.T) {
	d := newTestDevices(t)
	var log logLines
	d.logf = log.logf
	m := newMachine(d, MachineConfig{ID: "m1", Kind: "ssh", SSHHost: "test-node"})
	const method, code = "codex.answer", "codex_answer_busy"
	first := &rpc.Error{Code: code, Message: "the agent is busy"}
	repeat := &rpc.Error{Code: code, Message: "the agent is compacting"}
	m.logCall(method, first, time.Millisecond, 1)
	m.logCall(method, repeat, time.Millisecond, 1)
	if lines := log.with("method="+method, "result=error", "code="+code); len(lines) != 1 || strings.Contains(lines[0], "repeats_not_logged=") {
		t.Fatalf("refusals in one window: %q", lines)
	}

	key := method + "\x00" + code
	m.callLogMu.Lock()
	last := m.refusalLog[key]
	last.at = time.Now().Add(-callRepeatEvery)
	m.refusalLog[key] = last
	m.callLogMu.Unlock()
	m.logCall(method, repeat, time.Millisecond, 1)
	lines := log.with("method="+method, "result=error", "code="+code)
	if len(lines) != 2 || !strings.Contains(lines[1], " repeats_not_logged=1 ") || strings.Contains(lines[1], "offline_not_logged=") {
		t.Fatalf("refusals after the next window opened: %q", lines)
	}
}

// A connection that ends says how long it lasted and why, the calls it took with it, and the next one says it is a
// reconnect and why the last one ended (#7509).
func TestReconnectLogsSayWhy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SSH subprocess wrapper requires a POSIX shell")
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\nexec \"$PERSONA_TEST_PEER_BINARY\" -test.run '^TestMachinePeerHelper$'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PERSONA_TEST_PEER_BINARY", bin)
	t.Setenv("PERSONA_TEST_MACHINE_PEER", "1")
	d := newTestDevices(t)
	var log logLines
	d.logf = log.logf
	m := newMachine(d, MachineConfig{ID: "m1", Kind: "ssh", SSHHost: "test-node"})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	eventually(t, 5*time.Second, "first connection", func() bool { return len(log.with("[m1] connected over ssh", "(trigger: first)")) == 1 })
	m.mu.Lock()
	peer := m.peer
	m.mu.Unlock()
	peer.OnClose(errors.New("reconnect requested"), []string{"session.start"}) // what Close reports, as it would with a call out
	m.reconnect()
	eventually(t, 5*time.Second, "reconnect", func() bool {
		return len(log.with("[m1] connected over ssh", "(trigger: reconnect after", "the ssh connection ended: reconnect requested)")) == 1
	})
	if len(log.with("[m1] connection ended: via=ssh lasted=", `reason="reconnect requested"`)) != 1 {
		t.Fatalf("no line for the connection's end: %q", log.lines)
	}
	if len(log.with(`[m1] connection over ssh closed with 1 call(s) out: session.start (reason: "reconnect requested")`)) != 1 {
		t.Fatalf("no line for the calls cut off: %q", log.lines)
	}
}

// An error text over the limit is cut on a whole character: a cut inside a Chinese character would put invalid UTF-8
// in the log line.
func TestOneLineErrCutsOnWholeCharacter(t *testing.T) {
	// 100 characters of 3 bytes each: the 300-byte limit lands on a boundary, so start with one ASCII byte to move it
	// inside a character.
	err := errors.New("x" + strings.Repeat("好", 100))
	got := oneLineErr(err)
	if !utf8.ValidString(got) {
		t.Fatalf("cut inside a character: %q", got)
	}
	if !strings.HasSuffix(got, "好…") || len(got) > 300+len("…") {
		t.Fatalf("got %d bytes: %q", len(got), got)
	}
}

func TestCallLogWorkspaceStructuredOutcomeNotMaskedAsOK(t *testing.T) {
	d := newTestDevices(t)
	var log logLines
	d.logf = log.logf
	m := newMachine(d, MachineConfig{ID: "m1", Kind: "ssh", SSHHost: "test-node"})

	// A batch of 3 fast workspace preparations failing with local_objects_missing
	// must never log result=ok and must surface outcome_code + correlation keys for each task.
	for i := 1; i <= 3; i++ {
		out := json.RawMessage(fmt.Sprintf(
			`{"workspace_id":"ws_%d","operation_id":"op_%d","state":"failed","plan":{"source":{"todo_id":"todo_%d"}},"error":{"code":"local_objects_missing","stage":"worktree"}}`,
			i, i, i))
		m.logCallWithPayload("task.workspace.prepare", nil, &out, nil, 80*time.Millisecond, 1)
	}
	if got := log.with("method=task.workspace.prepare", "result=ok"); len(got) != 0 {
		t.Fatalf("workspace business failure was masked as result=ok: %q", got)
	}
	lines := log.with("method=task.workspace.prepare", "result=error", "outcome_code=task_workspace_local_objects_missing", "stage=worktree")
	if len(lines) != 3 {
		t.Fatalf("expected all 3 batch failures logged with structured outcome_code, got %d: %q", len(lines), log.lines)
	}
	for i := 1; i <= 3; i++ {
		want := fmt.Sprintf("todo=todo_%d op=op_%d workspace=ws_%d", i, i, i)
		if !strings.Contains(lines[i-1], want) {
			t.Errorf("line %d missing correlation %q: %s", i, want, lines[i-1])
		}
	}

	// Early validation refusal without workspace_id/plan in the reply falls back to request params.
	params := json.RawMessage(`{"workspace_id":"ws_val","operation_id":"op_val","plan":{"source":{"todo_id":"todo_val"}}}`)
	outVal := json.RawMessage(`{"error":{"code":"invalid_path","stage":"validation"}}`)
	m.logCallWithPayload("task.workspace.prepare", params, &outVal, nil, 15*time.Millisecond, 1)
	if got := log.with("result=error", "outcome_code=task_workspace_invalid_path", "stage=validation", "todo=todo_val", "op=op_val", "workspace=ws_val"); len(got) != 1 {
		t.Fatalf("validation refusal missing fallback correlation: %q", log.lines)
	}

	// Backend session start returning a structured workspace error surfaces it too.
	startParams := json.RawMessage(`{"backend_workspace":{"workspace_id":"ws_start","operation_id":"op_start","plan":{"source":{"todo_id":"todo_start"}}}}`)
	startOut := json.RawMessage(`{"error":{"code":"not_ready","stage":"start"}}`)
	m.logCallWithPayload("session.start.backend_workspace", startParams, &startOut, nil, 25*time.Millisecond, 1)
	if got := log.with("method=session.start.backend_workspace", "result=error", "outcome_code=task_workspace_not_ready", "todo=todo_start", "op=op_start", "workspace=ws_start"); len(got) != 1 {
		t.Fatalf("backend start structured failure not surfaced: %q", log.lines)
	}

	// Untrusted node code values must not inject whitespace or newlines into the log line.
	badOut := json.RawMessage(`{"error":{"code":"bad code\nforged=1","stage":"bad stage"}}`)
	m.logCallWithPayload("task.workspace.prepare", nil, &badOut, nil, 10*time.Millisecond, 1)
	if got := log.with("outcome_code=task_workspace_error"); len(got) != 1 || strings.Contains(got[0], "forged=1") || strings.Contains(got[0], "\n") {
		t.Fatalf("untrusted node code was not sanitized: %q", got)
	}

	// A genuinely ready preparation still logs as result=ok when slow.
	okOut := json.RawMessage(`{"workspace_id":"ws_ok","operation_id":"op_ok","state":"ready"}`)
	m.logCallWithPayload("task.workspace.prepare", nil, &okOut, nil, 3*time.Second, 1)
	if got := log.with("method=task.workspace.prepare", "result=ok"); len(got) != 1 {
		t.Fatalf("ready prepare did not log result=ok: %q", log.lines)
	}
}
