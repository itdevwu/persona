package nodekit

import (
	"os"
	"path/filepath"
	"testing"
)

func TestClaudeSessionIDInUse(t *testing.T) {
	const id = "a5500000-0000-4000-8000-000000000501"
	const refusal = "Error: Session ID " + id + " is already in use."
	if !ClaudeSessionIDInUse(id, []string{"shell warning", refusal}) {
		t.Fatal("missed Claude's refusal")
	}
	for _, line := range []string{
		"Error: Session ID a5500000-0000-4000-8000-000000000502 is already in use.",
		"wrapper quoted: " + refusal,
		refusal + " More details.",
	} {
		if ClaudeSessionIDInUse(id, []string{line}) {
			t.Errorf("matched %q", line)
		}
	}
}

func TestClaudeProfileHasTranscript(t *testing.T) {
	const id = "a5500000-0000-4000-8000-000000000501"
	profile := filepath.Join(t.TempDir(), "profile [local]")
	project := filepath.Join(profile, "projects", "work")
	path := filepath.Join(project, id+".jsonl")
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	allow := func(p string) bool { return p == path }
	if ClaudeProfileHasTranscript(profile, id, allow) {
		t.Fatal("a directory is not a transcript")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !ClaudeProfileHasTranscript(profile, id, allow) {
		t.Fatal("missed a transcript in the selected profile")
	}
	if ClaudeProfileHasTranscript(profile, id, func(string) bool { return false }) {
		t.Fatal("a rejected transcript cannot be resumed")
	}
	other := filepath.Join(profile, "projects", "work-copy")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, id+".jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if ClaudeProfileHasTranscript(profile, id, allow) {
		t.Fatal("an allowed copy cannot vouch for a rejected copy")
	}
}
