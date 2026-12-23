package node

import (
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
)

// The node knows its own program two ways (#10365): exe is the file itself, links followed, and bin is the spelling
// given to processes it starts. See localpath.AgentProgram for the visible-home rules.

func agentProgram(exe, home, dir string) string {
	return localpath.AgentProgram(exe, home, dir)
}

func homeSpelling(p, home string) string {
	return localpath.HomeSpelling(p, home)
}

func (n *Node) visiblePath(p string) string {
	return localpath.VisiblePath(p, n.home)
}

// selfProgram is this program's file, links followed (exe), and agentProgram's spelling of it (bin) for the data
// directory dir of home. Tests replace it.
var selfProgram = func(home, dir string) (exe, bin string, err error) {
	exe, err = os.Executable()
	if err != nil {
		return "", "", err
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	return exe, agentProgram(exe, home, dir), nil
}

func ownProgram() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	_, bin, err := selfProgram(home, identity.DataDir(home))
	if err != nil {
		return ""
	}
	return bin
}
