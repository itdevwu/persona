package taskfiles

import (
	"strings"
	"testing"
)

func TestTaskFilePaths(t *testing.T) {
	reply := "做完了。\nfile: /tmp/report.md\n文件：`~/manual.pdf`\nfile: relative.txt\nfile: /tmp/report.md\nfile: \"/tmp/chart.png\"\n" +
		"<closeout status=\"done\" merged=\"n/a\" deployed=\"n/a\">\nartifact: file /tmp/extra.zip\n</closeout>"
	got := Paths(reply)
	want := []string{"/tmp/report.md", "~/manual.pdf", "/tmp/chart.png", "/tmp/extra.zip"}
	if len(got) != len(want) {
		t.Fatalf("paths: %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("paths: %q, want %q", got, want)
		}
	}
}

func TestTaskFilePathsMost(t *testing.T) {
	var b strings.Builder
	for i := 0; i < Most+3; i++ {
		b.WriteString("file: /tmp/f" + string(rune('a'+i)) + "\n")
	}
	if got := Paths(b.String()); len(got) != Most {
		t.Fatalf("paths: %d, want %d", len(got), Most)
	}
}
