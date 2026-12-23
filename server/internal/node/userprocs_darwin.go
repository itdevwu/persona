//go:build darwin

package node

import (
	"io/fs"
	"strconv"

	"github.com/nwverse/persona/server/internal/procinfo"
	"golang.org/x/sys/unix"
)

// readProcArgv is readProcArgvChecked's map.
func readProcArgv(root string, uid uint32) map[int][]string {
	out, _ := readProcArgvChecked(root, uid)
	return out
}

// readProcArgvChecked is macOS's walk of the user's processes (the Linux one reads root, procfs; there is none here):
// kern.proc.uid lists the processes whose effective user is uid, as /proc's entries are owned on Linux, and
// kern.procargs2 reads each one's arguments, in-process. It replaced two `ps -E -U <uid>` runs, one per scan, that
// printed every process's whole environment (~0.29 s of CPU and ~23 MB of garbage each on a Mac with ~1,600
// processes; #19113). A zombie has no arguments and is left out; a process that exited while the walk read it is
// complete knowledge; any other process whose arguments cannot be read makes the walk incomplete. The map is nil when
// the process table cannot be listed at all: the scans then ask ps, as they did before.
func readProcArgvChecked(_ string, uid uint32) (map[int][]string, bool) {
	return procinfo.UserArgv(uid, updateProcessArgv)
}

// readProcEnviron is pid's environment, NAME=value strings each ending in a NUL as Linux's /proc/<pid>/environ holds
// them (procargsEnviron), and fs.ErrNotExist when the process has exited. The Claude and Codex scans read it only for
// their own processes; it is never logged.
func readProcEnviron(pid int) (string, error) {
	data, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		if !procinfo.MayBeLive(pid) {
			return "", fs.ErrNotExist
		}
		return "", &fs.PathError{Op: "read environment", Path: "pid " + strconv.Itoa(pid), Err: err}
	}
	return procargsEnviron(data)
}
