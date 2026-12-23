package nodekit

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
)

// WriteTaskInstructionFile keeps instructions outside shell command lines and user messages.
// The file is shared by content and retained for later starts and terminal restores.
func WriteTaskInstructionFile(dataDir, text string) (string, error) {
	dir := taskInstructionDir(dataDir)
	if err := prepareTaskInstructionDir(dir); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(text))
	path := filepath.Join(dir, hex.EncodeToString(sum[:])+".txt")
	if matchesPrivateTaskInstruction(path, text) {
		return path, nil
	}
	f, err := os.CreateTemp(dir, ".instructions-")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	if _, err = f.WriteString(text); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if err = os.Rename(f.Name(), path); err != nil {
		// A concurrent start can have published the same file and already opened it on Windows.
		if matchesPrivateTaskInstruction(path, text) {
			return path, nil
		}
		return "", err
	}
	return path, nil
}

func taskInstructionDir(dataDir string) string { return filepath.Join(dataDir, "task-instructions") }

func matchesPrivateTaskInstruction(path, text string) bool {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || !privateTaskInstructionPath(path, st) {
		return false
	}
	kept, err := os.ReadFile(path)
	return err == nil && string(kept) == text
}

// TaskFallback appends the rules to the prompt ahead of any trailing image attachments.
func TaskFallback(prompt, rules string) string {
	if strings.TrimSpace(rules) == "" {
		return prompt
	}
	// Keep an image block at the end so terminal senders still recognize attachments.
	if i := strings.LastIndex(prompt, "\n\n<attached_images>"); i >= 0 && strings.HasSuffix(strings.TrimSpace(prompt), "</attached_images>") {
		return strings.TrimSpace(prompt[:i]) + "\n\n" + rules + prompt[i:]
	}
	return strings.TrimSpace(prompt) + "\n\n" + rules
}
