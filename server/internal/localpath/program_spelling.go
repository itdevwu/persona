package localpath

import (
	"os"
	"path/filepath"
)

// AgentProgram chooses the data-directory or visible-home spelling of exe when either names the same file.
func AgentProgram(exe, home, dir string) string {
	st, err := os.Stat(exe)
	if err != nil {
		return exe
	}
	var candidates []string
	if dir != "" {
		candidates = append(candidates, filepath.Join(dir, "bin", filepath.Base(exe)))
	}
	candidates = append(candidates, HomeSpelling(exe, home))
	for _, c := range candidates {
		if c == "" || c == exe {
			continue
		}
		if cst, err := os.Stat(c); err == nil && os.SameFile(st, cst) {
			return c
		}
	}
	return exe
}
