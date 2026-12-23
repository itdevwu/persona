package localpath

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHomeSpellingAndAgentProgram(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "data", "home", "u")
	if err := os.MkdirAll(filepath.Join(real, ".persona", "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home", "u")
	if err := os.MkdirAll(filepath.Dir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, home); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(real, ".persona", "bin", "personad")
	if err := os.WriteFile(exe, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, ".persona", "bin", "personad")
	if got := HomeSpelling(exe, home); got != want {
		t.Fatalf("HomeSpelling = %q, want %q", got, want)
	}
	if got := AgentProgram(exe, home, filepath.Join(home, ".persona")); got != want {
		t.Fatalf("AgentProgram = %q, want %q", got, want)
	}
}
