//go:build !windows

package node

import (
	"context"
	"os/exec"
	"runtime"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// probeAgentScope looks once whether Agent scopes can be made here (agentscope.go): Linux, a reachable systemd user
// manager, busctl and grep; and which systemd it is.
var probeAgentScope = sync.OnceValues(func() (bool, int) {
	if runtime.GOOS != "linux" || !systemdUserManagerAvailable() {
		return false, 0
	}
	for _, bin := range []string{"busctl", "grep"} {
		if _, err := exec.LookPath(bin); err != nil {
			return false, 0
		}
	}
	return true, systemdVersionOf()
})

// systemdVersionOf is the user manager's systemd version from `systemctl --version`, bounded; 0 when unknown.
func systemdVersionOf() int {
	bin, err := exec.LookPath("systemctl")
	if err != nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--version").Output()
	if err != nil {
		return 0
	}
	return nodekit.ParseSystemdVersion(string(out))
}
