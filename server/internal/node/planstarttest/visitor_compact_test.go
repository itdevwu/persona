//go:build !windows

package planstarttest_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A visitor's conversation on the built-in agy whose compaction comes back in another permission mode than the default is
// closed, as it is when a message does: it no longer runs as a visitor's. It stays marked theirs. One that comes back in
// the default mode, and the owner's in any, goes on.
func TestVisitorCompactionInAnotherModeClosesTheirSession(t *testing.T) {
	for _, c := range []struct {
		name, mode      string
		visitor, closed bool
	}{{"visitor escalated", proto.ModeBypass, true, true}, {"visitor", proto.ModeDefault, true, false}, {"owner", proto.ModeBypass, false, false}} {
		t.Run(c.name, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(visitorTestSockDir(t))
			if err != nil {
				t.Fatal(err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			bin, runtimes, record := filepath.Join(home, ".local", "bin"), filepath.Join(home, "runtime-pkgs"), filepath.Join(home, "agy-compact.jsonl")
			fakeNode := filepath.Join(bin, "node")
			for path, body := range map[string]string{
				filepath.Join(bin, "agy"): "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo 'agy 1.0.0'; fi\nexit 0\n",
				fakeNode: "#!/bin/sh\ncase \"$1\" in -v|--version|-e) echo '22.14.0'; exit 0;; esac\nPERSONA_FAKE_AGY_COMPANION=1 PERSONA_FAKE_AGY_LOG=" +
					strconvQuote(record) + " exec " + strconvQuote(exe) + " \"$@\"\n",
				filepath.Join(runtimes, "persona-antigravity-runtime", "antigravity", "companion.mjs"): "// fixture\n",
				filepath.Join(runtimes, "persona-antigravity-runtime", "package.json"):                 `{"name":"persona-antigravity-runtime","version":"1.0.0"}`,
				record + ".compacted": c.mode,
			} {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PERSONA_RUNTIME_PACKAGES", runtimes)
			t.Setenv("PERSONA_NODEJS", fakeNode)
			h := newVisitorNodeHarness(t, home, nil)
			until := func(what string, ok func() bool) {
				t.Helper()
				tick := time.NewTicker(25 * time.Millisecond)
				defer tick.Stop()
				for end := time.Now().Add(30 * time.Second); !ok(); <-tick.C {
					if time.Now().After(end) {
						t.Fatalf("%s: never: %s", what, h.logs())
					}
				}
			}
			until("the companion registers", func() bool {
				raw, _ := h.call("launchers.list", map[string]any{})
				var res struct {
					Launchers []proto.Launcher `json:"launchers"`
				}
				_ = json.Unmarshal(raw, &res)
				return slices.ContainsFunc(res.Launchers, func(l proto.Launcher) bool { return l.Name == "agy" && l.GuestIsolation })
			})
			send := map[string]any{"cwd": filepath.Join(h.dir, "assistant"), "launcher": "agy", "text": "hi", "origin": "channel", "origin_known": true}
			if c.visitor {
				send["visitor"] = true
			}
			raw, err := h.call("assistant.send", send)
			if err != nil {
				t.Fatalf("the conversation: %v", err)
			}
			var started struct {
				ID string `json:"session_id"`
			}
			if err := json.Unmarshal(raw, &started); err != nil || started.ID == "" {
				t.Fatalf("the conversation: %s, %v", raw, err)
			}
			closed := func() bool {
				b, _ := os.ReadFile(record)
				return slices.ContainsFunc(strings.Split(strings.TrimSpace(string(b)), "\n"), func(line string) bool {
					var r fakeAgyRecord
					return json.Unmarshal([]byte(line), &r) == nil && r.Method == "session.close" && r.Params["session_id"] == started.ID
				})
			}
			until("its turn ends", func() bool {
				raw, _ := h.call("sessions.list", map[string]any{})
				var res struct {
					Sessions []proto.Session `json:"sessions"`
				}
				_ = json.Unmarshal(raw, &res)
				return slices.ContainsFunc(res.Sessions, func(s proto.Session) bool { return s.SessionID == started.ID && s.Status == proto.StatusIdle })
			})
			if _, err := h.call("assistant.compact", map[string]any{"session_id": started.ID}); (err != nil) != c.closed {
				t.Errorf("the compaction: %v", err)
			}
			if c.closed {
				until("the runtime's session is closed", closed)
			} else if <-time.After(200 * time.Millisecond); closed() {
				t.Error("the runtime's session was closed")
			}
			if marked := strings.Contains(string(h.state(started.ID)), `"visitor":true`); marked != c.visitor {
				t.Errorf("marked a visitor's: %v", marked)
			}
		})
	}
}
