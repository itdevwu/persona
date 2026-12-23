//go:build !windows

package modelpool

import (
	"os/exec"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
)

// StartAgyProcess starts a grouped command. Call the returned function immediately
// after Wait, even on a clean exit, while descendants may still hold the pipes.
func StartAgyProcess(cmd *exec.Cmd) (func(), error) {
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return func() { osproc.SweepGroup(cmd.Process.Pid, time.Second) }, nil
}
