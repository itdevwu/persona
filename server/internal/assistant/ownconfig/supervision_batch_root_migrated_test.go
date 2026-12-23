package ownconfig_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/ownconfig"
)

// Both manager-config readers enforce the supervision-batch bound the assistant root passes.
func TestOwnConfigReadsWithTheSupervisionBatchBound(t *testing.T) {
	const minutesBound = 1440 // root supervise_batch.go: maxSupervisionBatchMinutes
	file := filepath.Join(t.TempDir(), "manager.json")
	for _, minutes := range []int{minutesBound, minutesBound + 1} {
		if err := os.WriteFile(file, []byte(fmt.Sprintf(`{"assistant":{"supervision_batch_minutes":%d}}`, minutes)), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := ownconfig.Read(file, minutesBound)
		_, gateErr := ownconfig.ReadCommandGatePolicy(file, minutesBound)
		if want := minutes <= minutesBound; (err == nil) != want || (gateErr == nil) != want {
			t.Fatalf("supervision_batch_minutes %d: %v, %v", minutes, err, gateErr)
		}
	}
}
