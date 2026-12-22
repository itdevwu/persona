package integration_test

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
)

const toolSockEnv = "PERSONA_FAKE_CODEX_TOOL_SOCK"

// earlyToolCalls has the fake Codex list Persona's tools and call one as its MCP server does while the thread has no id
// yet, for a test that sets toolSockEnv.
func earlyToolCalls() *struct{ Message string } {
	sock := os.Getenv(toolSockEnv)
	if sock == "" {
		return nil
	}
	for _, line := range []string{
		`{"kind":"mcp.tools","assistant":true,"session_id":"proc-early"}`,
		`{"kind":"mcp.call","assistant":true,"session_id":"proc-early","name":"bot_group_reply","args":{"text":"hi"}}`,
	} {
		conn, err := net.Dial("unix", sock)
		if err == nil {
			_, _ = conn.Write([]byte(line + "\n"))
			_, err = bufio.NewReader(conn).ReadBytes('\n')
			_ = conn.Close()
		}
		if err != nil {
			return &struct{ Message string }{line + ": " + err.Error()}
		}
	}
	return nil
}

// A group visitor's conversation on Codex, which names its own thread, asks for Persona's tools under the guest the hub
// registered from the first request on, while the thread has no id yet; an owner's conversation asks as its own.
func TestCodexGroupVisitorToolsUseTheRegisteredGuest(t *testing.T) {
	const registered = "5e0c1f6a-0b1d-4c39-9d54-0a8f1c2d3e4f"
	for _, visitor := range []bool{true, false} {
		t.Run(fmt.Sprintf("visitor=%v", visitor), func(t *testing.T) {
			harness := newCatalogHarness(t, "one", false)
			t.Setenv(toolSockEnv, filepath.Join(os.Getenv("HOME"), ".persona", "node.sock"))
			t.Setenv("PERSONA_FAKE_CODEX_LAZY", "")
			t.Setenv("PERSONA_FAKE_CODEX_LOOKUP_HOME", "1")
			send := map[string]any{"cwd": harness.cwd, "launcher": "codex", "text": "a group's question", "public": true, "new_session_id": registered}
			if visitor {
				send["guest_tool_session"] = registered
			}
			var reply struct {
				SessionID string `json:"session_id"`
			}
			if err := harness.call("assistant.send", send, &reply); err != nil || reply.SessionID != rawThread {
				t.Fatalf("started %q, %v", reply.SessionID, err)
			}
			harness.mu.Lock()
			defer harness.mu.Unlock()
			seen := map[string]bool{}
			for _, p := range harness.asked {
				seen[p["method"].(string)] = true
				if guest := p["guest"] == true; guest != visitor || (p["session_id"] == registered) != visitor {
					t.Errorf("%v asked under %v, guest %v", p["method"], p["session_id"], guest)
				}
			}
			if !seen["mcp.tools"] || !seen["mcp.call"] {
				t.Errorf("the hub was asked %v", harness.asked)
			}
		})
	}
}
