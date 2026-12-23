package codexhooks

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestEditSettingsSkipsIdenticalSerialization(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hooks.json")
	original := []byte("{\n  \"hooks\": {\n    \"SessionStart\": []\n  }\n}\n")
	if err := os.WriteFile(path, original, 0o640); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	changed, err := EditSettings(path, true, func(top *JSONObject) (bool, error) {
		// Simulate a callback that marks its work done even though the ordered
		// document and every raw JSON value are unchanged.
		return true, nil
	})
	if err != nil || changed {
		t.Fatalf("EditSettings = %v, %v; want false, nil", changed, err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !before.ModTime().Equal(after.ModTime()) || !os.SameFile(before, after) {
		t.Fatalf("identical output replaced the file: before=%v after=%v same_file=%v",
			before.ModTime(), after.ModTime(), os.SameFile(before, after))
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(body, original) {
		t.Fatal("original bytes changed")
	}
	backups, err := filepath.Glob(path + ".persona-bak-*")
	if err != nil {
		t.Fatal(err)
	}
	if len(backups) != 0 {
		t.Fatalf("backups created for identical output: %v", backups)
	}
}
