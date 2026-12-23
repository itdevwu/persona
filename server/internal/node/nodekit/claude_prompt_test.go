package nodekit

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestLauncherArgsBesidePromptFile(t *testing.T) {
	data := t.TempDir()
	own := filepath.Join(data, "task-instructions", "prompt.txt")
	split := []string{"--append-system-prompt", "launcher prompt", "--verbose", "--", "--append-system-prompt=text"}
	joined := []string{"--append-system-prompt=launcher prompt", "--verbose"}
	for _, tc := range []struct {
		name                 string
		goos                 string
		launcher, args, want []string
	}{
		{"split flag", "windows", split, []string{"-p", "--append-system-prompt-file", own}, split[2:]},
		{"joined flag", "windows", joined, []string{"-p", "--append-system-prompt-file", own}, joined[1:]},
		{"inline prompt", "windows", split, []string{"-p", "--append-system-prompt", "text"}, split},
		{"the user's own file", "windows", split, []string{"-p", "--append-system-prompt-file", filepath.Join(data, "project.txt")}, split},
		{"terminal task", "windows", split, []string{"--append-system-prompt-file", own}, split},
		{"another platform", "linux", split, []string{"-p", "--append-system-prompt-file", own}, split},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := LauncherArgsBesidePromptFile(tc.goos, data, tc.launcher, tc.args); !slices.Equal(got, tc.want) {
				t.Fatalf("launcher arguments = %q, want %q", got, tc.want)
			}
		})
	}
}
