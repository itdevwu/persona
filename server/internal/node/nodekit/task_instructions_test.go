package nodekit

import (
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/osproc"
)

func TestTaskInstructionFileReuseAndRecreate(t *testing.T) {
	dir := t.TempDir()
	rules := "Keep scope.\n<closeout status=\"done\">\n</closeout>"
	file, err := WriteTaskInstructionFile(dir, rules)
	if err != nil {
		t.Fatal(err)
	}
	again, err := WriteTaskInstructionFile(dir, rules)
	if err != nil || again != file {
		t.Fatalf("file=%q, %v", again, err)
	}
	raw, err := os.ReadFile(file)
	if err != nil || string(raw) != rules {
		t.Fatalf("policy=%q %v", raw, err)
	}
	if info, err := os.Stat(file); err != nil || (osproc.PosixFileMode && info.Mode().Perm() != 0o600) {
		t.Fatalf("instructions are not private: %v, %v", info, err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if restored, err := WriteTaskInstructionFile(dir, rules); err != nil || restored != file {
		t.Fatalf("recreate instructions: %q, %v", restored, err)
	}
	if raw, err := os.ReadFile(file); err != nil || string(raw) != rules {
		t.Fatalf("recreated instructions changed: %v", err)
	}
}

func TestTaskInstructionsFallbackKeepsAssignmentAndImages(t *testing.T) {
	prompt := "Summarize the checks\n\n<attached_images>\n/image.png\n</attached_images>"
	got := TaskFallback(prompt, "Keep scope")
	if !strings.HasPrefix(got, "Summarize the checks") || !strings.HasSuffix(got, "</attached_images>") || strings.Count(got, "Keep scope") != 1 {
		t.Fatal(got)
	}
}
