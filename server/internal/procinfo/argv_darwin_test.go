package procinfo

import (
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

func TestUserArgvRetry(t *testing.T) {
	for _, persistent := range []bool{false, true} {
		table := make([]unix.KinfoProc, 5)
		for i := range table {
			table[i].Proc.P_pid = int32(i + 1)
		}
		table[4].Proc.P_stat = szomb
		calls := [6]int{}
		read := func(pid int) ([]string, error) {
			calls[pid]++
			switch pid {
			case 2:
				if calls[pid] == 1 {
					return nil, unix.EIO
				}
			case 3:
				return nil, unix.EINVAL
			case 4:
				if persistent {
					return nil, unix.EPERM
				}
			}
			return []string{"codex"}, nil
		}
		got, complete := collectArgv(table, read, func(pid int) bool { return pid != 3 || calls[pid] < 2 })
		if complete == persistent || !slices.Equal(got[1], []string{"codex"}) || !slices.Equal(got[2], []string{"codex"}) || got[3] != nil || (got[4] == nil) != persistent || got[5] != nil {
			t.Fatalf("persistent=%v: got %v, complete=%v", persistent, got, complete)
		}
		if calls[1] != 1 || calls[2] != 2 || calls[3] != 2 || calls[4] > 2 || calls[5] != 0 {
			t.Fatalf("reads per PID: %v", calls)
		}
	}
}

func TestDarwinProcessLiveness(t *testing.T) {
	rows := make([]unix.KinfoProc, 1)
	rows[0].Proc.P_stat = 2
	if !mayBeLive(rows, nil) || !mayBeLive(nil, unix.EPERM) || !mayBeLive(nil, unix.EIO) {
		t.Fatal("a live or unreadable process was treated as gone")
	}
	rows[0].Proc.P_stat = szomb
	if mayBeLive(rows, nil) || mayBeLive(nil, nil) || mayBeLive(nil, unix.ESRCH) {
		t.Fatal("a zombie or departed process blocked the walk")
	}
}
