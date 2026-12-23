package node

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
)

func TestGrokSettingsOnTheNode(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GROK_HOME", "")
	n := &Node{home: home}
	path := filepath.Join(home, ".grok", "config.toml")

	// No file: the whitelist with defaults, nothing set.
	list, err := n.getGrokSettings()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != len(grokSettings) {
		t.Fatalf("%v", list)
	}
	for _, s := range list {
		if s.Value != nil {
			t.Fatalf("%s should be unset: %v", s.Key, s.Value)
		}
	}

	// The first write creates the file.
	if err := n.setGrokSetting("ui.permission_mode", "always-approve"); err != nil {
		t.Fatal(err)
	}
	if err := n.setGrokSetting("ui.yolo", true); err != nil {
		t.Fatal(err)
	}
	if err := n.setGrokSetting("models.default", "grok-x"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := "[ui]\npermission_mode = \"always-approve\"\nyolo = true\n\n[models]\ndefault = \"grok-x\"\n"; string(b) != want {
		t.Fatalf("got %q", b)
	}

	// Refused: unknown keys, values outside an enum, wrong types; the file is untouched.
	for _, c := range []struct {
		key   string
		value any
	}{{"ui.theme", "dark"}, {"models.allowed_models", "x"}, {"ui.permission_mode", "yolo"}, {"ui.yolo", "yes"}, {"models.default", true}} {
		if err := n.setGrokSetting(c.key, c.value); err == nil {
			t.Fatalf("%s = %v should be refused", c.key, c.value)
		}
	}
	if after, _ := os.ReadFile(path); string(after) != string(b) {
		t.Fatalf("a refused change wrote the file: %q", after)
	}

	got := map[string]any{}
	list, _ = n.getGrokSettings()
	for _, s := range list {
		got[s.Key] = s.Value
	}
	if got["ui.permission_mode"] != "always-approve" || got["ui.yolo"] != true || got["models.default"] != "grok-x" || got["ui.compact_mode"] != nil {
		t.Fatalf("%v", got)
	}

	// Back to the default removes the key.
	if err := n.setGrokSetting("ui.yolo", nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); strings.Contains(string(b), "yolo") {
		t.Fatalf("yolo should be gone: %q", b)
	}
}

func TestGrokSettingsFollowGrokHome(t *testing.T) {
	home := t.TempDir()
	grokHome := filepath.Join(t.TempDir(), "grok")
	t.Setenv("GROK_HOME", grokHome)
	n := &Node{home: home}
	if err := n.setGrokSetting("ui.compact_mode", true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(grokHome, "config.toml")); err != nil {
		t.Fatalf("GROK_HOME's config.toml: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".grok")); !os.IsNotExist(err) {
		t.Fatalf("~/.grok should be left alone when GROK_HOME is set: %v", err)
	}
}

func TestGrokPermissionDetailsSayTheyApproveEverything(t *testing.T) {
	for _, s := range grokSettings {
		switch s.Key {
		case "ui.permission_mode":
			if !strings.Contains(s.Detail, "always-approve approves every tool call") {
				t.Fatalf("%q", s.Detail)
			}
		case "ui.yolo":
			if !strings.Contains(s.Detail, "Always approves tool calls") {
				t.Fatalf("%q", s.Detail)
			}
		}
	}
}

func TestAgentSettingsSavedTogetherKeepEachOther(t *testing.T) {
	grokHome := filepath.Join(t.TempDir(), "grok")
	t.Setenv("GROK_HOME", grokHome)
	n := &Node{home: t.TempDir()}
	path := filepath.Join(grokHome, "config.toml")
	if err := os.MkdirAll(grokHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("theme = \"dark\"\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	// WriteFile's mode goes through the umask (0600 under umask 077, #8723): set it, so the check below is of the save.
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	keys := []string{"ui.yolo", "ui.compact_mode"}
	for round := 0; round < 50; round++ {
		want := round%2 == 0
		var wg sync.WaitGroup
		errs := make(chan error, len(keys))
		for _, k := range keys {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs <- n.setGrokSetting(k, want)
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		v := codexmodel.TomlValues(string(b))
		for _, k := range keys {
			if v[k] != want {
				t.Fatalf("round %d: two saves at once lost %s:\n%s", round, k, b)
			}
		}
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o640 {
		t.Fatalf("the file keeps its mode: %v %v", st.Mode(), err)
	}
	left, _ := filepath.Glob(filepath.Join(grokHome, "*.tmp"))
	if more, _ := filepath.Glob(filepath.Join(grokHome, ".*.tmp")); len(left)+len(more) > 0 {
		t.Fatalf("temp files left behind: %v %v", left, more)
	}
}
