package codexrewrite

import (
	"context"
	"slices"
	"testing"
)

func TestLsofCommand(t *testing.T) {
	wantArgs := []string{"-n", "-P", "-a", "-p", "101,202", "-Fn"}
	if bin, args := lsofCommand("darwin", []string{"101", "202"}); bin != "/usr/sbin/lsof" || !slices.Equal(args, wantArgs) {
		t.Fatalf("darwin lsofCommand = (%q, %v), want (%q, %v)", bin, args, "/usr/sbin/lsof", wantArgs)
	}
	if bin, args := lsofCommand("freebsd", []string{"101", "202"}); bin != "lsof" || !slices.Equal(args, wantArgs) {
		t.Fatalf("non-darwin lsofCommand = (%q, %v), want (%q, %v)", bin, args, "lsof", wantArgs)
	}
}

func TestLsofBatchCompleteIgnoresExitedPID(t *testing.T) {
	ids := []string{"101", "202"}
	seen := map[int]bool{101: true}
	exited := func(pid int) bool { return false }
	if !lsofBatchComplete(nil, 1, nil, seen, ids, exited) {
		t.Fatal("a disappeared process made an otherwise readable lsof batch incomplete")
	}
}
func TestLsofBatchCompleteFailsForUnreadableLivePID(t *testing.T) {
	ids := []string{"101", "202"}
	seen := map[int]bool{101: true}
	alive := func(pid int) bool { return pid == 202 }
	if lsofBatchComplete(nil, 1, nil, seen, ids, alive) {
		t.Fatal("an omitted live process was treated as a complete lsof batch")
	}
}
func TestLsofBatchCompleteFailsOnDiagnostic(t *testing.T) {
	ids := []string{"101"}
	if lsofBatchComplete(nil, 1, []byte("permission denied"), map[int]bool{}, ids, func(int) bool { return false }) {
		t.Fatal("lsof diagnostics were treated as an exited process")
	}
}
func TestLsofBatchCompleteAcceptsSuccessWithoutProcessProbe(t *testing.T) {
	called := false
	if !lsofBatchComplete(nil, 0, nil, nil, []string{"101"}, func(int) bool {
		called = true
		return true
	}) {
		t.Fatal("successful lsof batch was rejected")
	}
	if called {
		t.Fatal("successful lsof batch probed process liveness")
	}
}
func TestLsofBatchCompleteRejectsTimeout(t *testing.T) {
	if lsofBatchComplete(context.DeadlineExceeded, 1, nil, map[int]bool{101: true}, []string{"101"}, func(int) bool { return false }) {
		t.Fatal("a timed out lsof command was treated as complete")
	}
}
func TestLsofBatchCompleteRejectsSignalAbort(t *testing.T) {
	if lsofBatchComplete(context.Canceled, 1, nil, map[int]bool{101: true}, []string{"101"}, func(int) bool { return false }) {
		t.Fatal("a signal-aborted lsof command was treated as complete")
	}
}

func TestLsofBatchCompleteRejectsNonOneExit(t *testing.T) {
	for _, exitCode := range []int{2, -1, 137} {
		if lsofBatchComplete(nil, exitCode, nil, map[int]bool{101: true}, []string{"101"}, func(int) bool { return false }) {
			t.Fatalf("non-one lsof exit %d was treated as a disappeared process", exitCode)
		}
	}
}
