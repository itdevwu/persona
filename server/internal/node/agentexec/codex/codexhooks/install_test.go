package codexhooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRollbackCleanupRecognizesCompatibleLauncher(t *testing.T) {
	command := `exec '/home/u/.persona/bin/codex-hook/personad' codex-hook --persona-home '/home/u/.persona'`
	raw, err := MarshalPlain(Handler{Command: command, Type: "command"})
	if err != nil {
		t.Fatal(err)
	}
	words := shellWords(command)
	if len(words) < 2 || words[0] != "exec" || !Binary(words[1]) {
		t.Fatalf("N-1 would not recognize %v", words)
	}
	groups := []json.RawMessage{json.RawMessage(`{"hooks":[` + string(raw) + `]}`)}
	kept := slices.DeleteFunc([]json.RawMessage{raw}, func(h json.RawMessage) bool {
		var hook struct{ Command string }
		if json.Unmarshal(h, &hook) != nil {
			return false
		}
		w := shellWords(hook.Command)
		if len(w) > 0 && w[0] == "exec" {
			w = w[1:]
		}
		return len(w) >= 2 && Binary(w[0]) && w[1] == Command
	})
	if len(kept) != 0 {
		t.Fatalf("N-1 rollback would retain the launcher: %s", kept)
	}
	clean := ReplaceHookGroups(groups, json.RawMessage(`{"hooks":[]}`))
	if len(clean) != 1 {
		t.Fatalf("replacement groups = %d, want one canonical group", len(clean))
	}
}

func TestIsPersonaHookRecognizesStableLauncher(t *testing.T) {
	for _, command := range []string{
		`exec '/home/u/.persona/bin/persona-codex-hook' codex-hook --persona-home '/home/u/.persona'`,
		`"C:\Users\用户\.persona\bin\persona-codex-hook.cmd" codex-hook --persona-home "C:\Users\用户\.persona"`,
	} {
		raw, err := json.Marshal(struct {
			Command string `json:"command"`
		}{Command: command})
		if err != nil {
			t.Fatal(err)
		}
		if !IsPersonaHook(raw) {
			t.Errorf("Persona launcher was not recognized: %s", command)
		}
	}
}

func TestCodexHookInstallKeepsUserHooks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hooks.json")
	const user = `{"command":"user-hook --tag codex-hook","type":"command","future":{"n":9007199254740993}}`
	const original = `{
		"future":{"n":9007199254740993},
		"hooks":{
			"PermissionRequest":[{"matcher":"Bash","future":true,"hooks":[` + user + `,
				{"command":"\"C:\\Program Files\\Persona\\persona-node.exe\" codex-hook","async":false}]}],
			"SessionStart":[{"hooks":[{"command":"exec '/old directory/bin/personad' codex-hook","async":false}]},{"hooks":[` + user + `]}],
			"SessionEnd":[{"hooks":[{"command":"/old/personad hook --persona-home '/old directory' --codex"}]}]
		}}`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	const command = `exec '/new directory/bin/persona-codex-hook' codex-hook`
	if changed, err := InstallHooks(path, command); err != nil || !changed {
		t.Fatalf("initial install = %v, %v", changed, err)
	}
	before, _ := os.Stat(path)
	old := time.Unix(1_700_000_000, 0)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	bodyBefore, _ := os.ReadFile(path)
	backupsBefore, _ := filepath.Glob(path + ".persona-bak-*")
	if changed, err := InstallHooks(path, command); err != nil || changed {
		t.Fatalf("repeat install = %v, %v", changed, err)
	}
	after, _ := os.Stat(path)
	bodyAfter, _ := os.ReadFile(path)
	backupsAfter, _ := filepath.Glob(path + ".persona-bak-*")
	if !os.SameFile(before, after) || !after.ModTime().Equal(old) || string(bodyBefore) != string(bodyAfter) || len(backupsAfter) != len(backupsBefore) {
		t.Fatalf("identical install rewrote hooks.json: same=%v mtime=%v backups=%d->%d", os.SameFile(before, after), after.ModTime(), len(backupsBefore), len(backupsAfter))
	}
	var file struct {
		Future json.RawMessage
		Hooks  map[string][]struct {
			Matcher string
			Future  bool
			Hooks   []json.RawMessage
		}
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &file); err != nil {
		t.Fatal(err)
	}
	perm := file.Hooks["PermissionRequest"]
	if !SameGroups([]json.RawMessage{file.Future}, []json.RawMessage{json.RawMessage(`{"n":9007199254740993}`)}) ||
		len(perm) != 1 || !perm[0].Future || perm[0].Matcher != "Bash" || !SameGroups(perm[0].Hooks, []json.RawMessage{json.RawMessage(user)}) {
		t.Fatalf("user configuration changed: %s", body)
	}
	if _, exists := file.Hooks["SessionEnd"]; exists {
		t.Fatalf("stale Persona event remains: %s", body)
	}
	for event, groups := range file.Hooks {
		timeout := 5
		if event == EventInterrupt {
			timeout = 3
		}
		managed := 0
		for _, group := range groups {
			for _, raw := range group.Hooks {
				if !IsPersonaHook(raw) {
					continue
				}
				managed++
				var handler struct {
					Type, Command string
					Async         bool
					Timeout       int
				}
				if json.Unmarshal(raw, &handler) != nil || handler.Type != "command" ||
					handler.Command != command || !handler.Async || handler.Timeout != timeout {
					t.Fatalf("unexpected %s handler: %s", event, raw)
				}
				if strings.HasSuffix(event, "ToolUse") && group.Matcher != "request_user_input" {
					t.Fatalf("%s matcher = %q", event, group.Matcher)
				}
			}
		}
		if event == "PermissionRequest" && managed != 0 || event != "PermissionRequest" && managed != 1 {
			t.Fatalf("%s has %d Persona hooks", event, managed)
		}
	}
	if len(file.Hooks) != 9 {
		t.Fatalf("unexpected hook events: %s", body)
	}
}
