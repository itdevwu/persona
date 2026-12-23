package nodekit

import (
	"os"
	"path/filepath"
	"slices"
)

// ClaudeSessionIDInUse matches Claude's refusal for id in the normalized stderr lines.
func ClaudeSessionIDInUse(id string, lines []string) bool {
	return slices.Contains(lines, "Error: Session ID "+id+" is already in use.")
}

// ClaudeProfileHasTranscript checks projects in a single selected profile for a validated session ID.
// When allow is set, every matching copy must pass because Claude chooses which copy to resume.
func ClaudeProfileHasTranscript(configDir, id string, allow func(string) bool) bool {
	projects := filepath.Join(configDir, "projects")
	entries, err := os.ReadDir(projects)
	if err != nil && allow != nil {
		return false
	}
	found := false
	for _, entry := range entries {
		path := filepath.Join(projects, entry.Name(), id+".jsonl")
		if st, err := os.Stat(path); err == nil && !st.IsDir() {
			if allow == nil {
				return true
			}
			if !allow(path) {
				return false
			}
			found = true
		}
	}
	return found
}
