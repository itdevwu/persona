package integration_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

const askingCodexSock = "PERSONA_FAKE_CODEX_ASKS_SOCK"

// TestFakeCodexAskingForTools is the process of a Codex app-server whose MCP server lists and calls Persona's tools at
// every step of its start: before thread/start is answered, after it (while Persona lists the models), and in its turn.
func TestFakeCodexAskingForTools(t *testing.T) {
	sock := os.Getenv(askingCodexSock)
	if sock == "" {
		return
	}
	thread, home := os.Getenv("PERSONA_FAKE_CODEX_THREAD"), os.Getenv("CODEX_HOME")
	if err := os.WriteFile(filepath.Join(os.Getenv("PERSONA_FAKE_CODEX_TRACE"), "process"), []byte(fmt.Sprint(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	ask := func(step string) {
		for _, line := range []string{`{"kind":"mcp.tools","assistant":true}`,
			`{"kind":"mcp.call","assistant":true,"name":"mail_list","args":{"step":"` + step + `"}}`,
			`{"kind":"cli.call","name":"todo_decisions","args":{"step":"` + step + `"}}`} {
			if conn, err := net.Dial("unix", sock); err == nil {
				_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
				_, _ = conn.Write([]byte(line + "\n"))
				_, _ = bufio.NewReader(conn).ReadBytes('\n')
				_ = conn.Close()
			}
		}
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 64<<10), 1<<20)
	for in.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Cwd string `json:"cwd"`
			} `json:"params"`
		}
		if json.Unmarshal(in.Bytes(), &m) != nil || len(m.ID) == 0 || m.Method == "" {
			continue
		}
		var result any = map[string]any{}
		switch m.Method {
		case "initialize":
			result = map[string]any{"codexHome": home}
		case "thread/start":
			now := time.Now()
			path := filepath.Join(home, "sessions", filepath.FromSlash(now.Format("2006/01/02")), "rollout-"+now.Format("2006-01-02T15-04-05")+"-"+thread+".jsonl")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			writeHeader(t, path, thread, m.Params.Cwd)
			ask("starting")
			result = map[string]any{"thread": map[string]any{"id": thread, "path": path}}
		case "model/list":
			ask("named")
			result = map[string]any{"data": []any{}}
		case "mcpServerStatus/list":
			result = map[string]any{"data": []any{map[string]any{"name": "persona", "tools": map[string]any{"kb_search": 1, "kb_get": 1, "decisions_query": 1}}}}
		case "thread/backgroundTerminals/list":
			result = map[string]any{"data": []any{}}
		case "turn/start":
			ask("turn")
			result = map[string]any{"turn": map[string]any{"id": "turn-1"}}
		}
		answer, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
		fmt.Println(string(answer))
		if m.Method == "turn/start" {
			done, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "turn/completed", "params": map[string]any{
				"threadId": thread, "turn": map[string]any{"id": "turn-1", "status": "completed"}}})
			fmt.Println(string(done))
		}
	}
	os.Exit(0)
}

// A private-chat visitor's conversation on Codex, which picks its thread's id, asks the hub for its tools under the id
// the hub gave the start until the start is answered, and always as the visitor's: the hub knows that id as theirs, and
// no request names the thread as one of the owner's. The owner's Codex asks as it did.
func TestVisitorCodexAsksAsTheVisitorWhileItStarts(t *testing.T) {
	const given = "9e1a2b3c-4d5e-4f6a-8b9c-0d1e2f3a4b5c"
	for _, visitor := range []bool{true, false} {
		t.Run(map[bool]string{true: "visitor", false: "owner"}[visitor], func(t *testing.T) {
			harness := newCatalogHarness(t, "one", false)
			home := os.Getenv("HOME")
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			fakeexe.Write(t, filepath.Join(home, "bin", "codex"), "#!/bin/sh\nexec '"+strings.ReplaceAll(executable, "'", "'\\''")+"' -test.run='^TestFakeCodexAskingForTools$'\n")
			t.Setenv(askingCodexSock, filepath.Join(home, ".persona", "node.sock"))
			t.Setenv("PERSONA_FAKE_CODEX_LAZY", "")
			t.Setenv("PERSONA_FAKE_CODEX_LOOKUP_HOME", "1")
			send := map[string]any{"cwd": harness.cwd, "launcher": "codex", "text": "how is the project?"}
			if visitor {
				send["new_session_id"], send["visitor"] = given, true
			}
			var reply struct {
				SessionID string `json:"session_id"`
			}
			if err := harness.call("assistant.send", send, &reply); err != nil || reply.SessionID != rawThread {
				t.Fatalf("assistant.send: %q, %v", reply.SessionID, err)
			}
			steps := map[string]bool{}
			for _, asked := range harness.took() {
				id, _ := asked["session_id"].(string)
				args, _ := asked["args"].(map[string]any)
				if step, _ := args["step"].(string); step != "" {
					steps[step] = true
				}
				if visitor && (id != given || asked["visitor"] != true) {
					t.Errorf("asked the hub as %q, visitor %v, while the visitor's start was under way: %v", id, asked["visitor"], asked)
				}
				if !visitor && asked["visitor"] != nil {
					t.Errorf("the owner's asked as a visitor's: %v", asked)
				}
			}
			if visitor { // answered: under its thread from the next turn on, without the hub's word that it is a visitor's
				if err := harness.call("assistant.send", map[string]any{"session_id": rawThread, "cwd": harness.cwd, "launcher": "codex", "text": "and now?"}, nil); err != nil {
					t.Fatalf("the next message: %v", err)
				}
				later := harness.took()
				if len(later) == 0 {
					t.Error("the next turn asked for no tools")
				}
				for _, asked := range later {
					if asked["session_id"] != rawThread || asked["visitor"] != true {
						t.Errorf("the next turn asked the hub as: %v", asked)
					}
				}
			}
			for _, step := range []string{"starting", "named", "turn"} {
				if !steps[step] {
					t.Errorf("no tool was called while the start was %q", step)
				}
			}
		})
	}
}
