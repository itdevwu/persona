//go:build darwin || linux

package integration_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/usagezst/zsttest"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testhome"
)

// Forward only the two inventory reads. The manager owns a synthetic task,
// and the node owns a temporary home with no configured terminal engines.
type parkArchiveHub struct {
	*readonlyFollowupHub
	peer  *rpc.Peer
	proof atomic.Pointer[devicewire.SessionStopCheck]
}

func (h *parkArchiveHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Device == "box" && (p.Method == "session.info" || p.Method == assistantwire.DeviceSessionsList) {
		var raw json.RawMessage
		err := h.peer.Call(ctx, p.Method, p.Params, &raw)
		if err == nil && p.Method == "session.info" {
			var reply devicewire.SessionStopCheck
			if json.Unmarshal(raw, &reply) == nil {
				h.proof.Store(&reply)
			}
		}
		return raw, err
	}
	return h.readonlyFollowupHub.DeviceCall(ctx, p)
}

func TestParkAdmissionCompressedArchive(t *testing.T) {
	check, file := parkArchiveFixture(t)
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	check(true)
}

func TestParkAdmissionWriterScanRecovery(t *testing.T) {
	var scans atomic.Int32
	var complete atomic.Bool
	var lockOnRecovery atomic.Pointer[os.File]
	check, file := parkArchiveFixture(t, node.WithCodexScanForTest(func() bool {
		scans.Add(1)
		// A writer can acquire the lock between the initial check and the
		// end of the first successful scan.
		if f := lockOnRecovery.Swap(nil); f != nil {
			if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				t.Error(err)
			}
		}
		return complete.Load()
	}))
	review := func(recovered, want bool) {
		t.Helper()
		before := scans.Load()
		complete.Store(recovered)
		check(want)
		if scans.Load() != before+1 {
			t.Fatal("expected a fresh process scan for each review")
		}
	}
	review(false, false)
	review(false, false)
	lockOnRecovery.Store(file)
	review(true, false)
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	review(false, false)
	review(true, true)
}

func parkArchiveFixture(t *testing.T, options ...any) (func(bool), *os.File) {
	t.Helper()
	const id = "019a0000-2000-7000-8000-333333333309"
	home := testhome.ShortTempDir(t)
	codex := filepath.Join(home, ".codex")
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", codex)
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(home, "herdr.sock"))
	t.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")
	t.Setenv("PATH", os.Getenv("PATH"))
	old := time.Now().Add(-8 * 24 * time.Hour)
	archive := filepath.Join(codex, "archived_sessions", "rollout-test-"+id+".jsonl.zst")
	zsttest.WriteRollout(t, archive, zsttest.SyntheticCodexRollout(id, home, old, "test", 1, time.Second), true, old)
	native, err := node.New("test", options...)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	local, remote := net.Pipe()
	peer := rpc.New("test", remote)
	peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "state.load" {
			return map[string]any{"sessions": map[string]any{}}, nil
		}
		return struct{}{}, nil
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = native.Serve(ctx, local, local, nil) }()
	go func() { _ = peer.Serve(ctx, remote) }()
	t.Cleanup(func() { cancel(); remote.Close(); local.Close(); <-done })
	configure := map[string]any{"machine_id": "box", "herdr_autostart": false, "herdr_autoinstall": false, "botmux": false, "codex": map[string]any{"discovery": false}}
	if err := peer.Call(ctx, "node.configure", configure, nil); err != nil {
		t.Fatal(err)
	}
	if err := peer.Call(ctx, "engine.use", map[string]any{"hosts": []string{}}, nil); err != nil {
		t.Fatal(err)
	}
	const todo = "todo_park_archive"
	f := newDispositionFixture(t)
	f.seedParentWithReport(todo, id, "Verify the build", []string{"Build finished"}, "Waiting for the build")
	f.hub.setSessions("box")
	hub := &parkArchiveHub{readonlyFollowupHub: f.hub, peer: peer}
	f.s = assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return f.store }})
	check := func(want bool) {
		t.Helper()
		hub.proof.Store(nil)
		result := f.tool("conv1", "task_review", map[string]any{
			"todo_id": todo, "verdict": "parked", "waiting_on": "external_event", "until": "1h", "reason": "The build is still running",
			"evidence": map[string]any{"kind": "external_event", "next_actor": "external", "target": "Build", "url": "https://example.com/build/1", "wake": "Build finishes"},
		})
		proof := hub.proof.Load()
		if proof == nil || string(proof.SessionID) != id || proof.ConfirmedStopped != want || (proof.History != nil) != want ||
			result.IsError == want || !want && !strings.Contains(toolResultText(result), "cannot confirm") {
			t.Fatalf("want accepted=%v, proof=%+v, result=%s", want, proof, toolResultText(result))
		}
	}
	locks := filepath.Join(codex, "thread-writer-locks")
	if err := os.MkdirAll(locks, 0700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(locks, id+".lock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	return check, file
}
