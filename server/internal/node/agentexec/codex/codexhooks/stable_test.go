package codexhooks

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

func homeSpellingForTest(p, home string) string {
	return localpath.HomeSpelling(p, home)
}

func TestCommandStableAcrossDeploymentsAndHomeSpellings(t *testing.T) {
	home, real := linkedHome(t)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // Windows os.UserHomeDir ignores HOME.
	oldAccountHome := accountHome
	accountHome = func() string { return real }
	t.Cleanup(func() { accountHome = oldAccountHome })
	dir := filepath.Join(real, ".persona")
	visibleDir := filepath.Join(home, ".persona")
	binA := writeProgram(t, filepath.Join(dir, "bin", ".deploy-local-aaaaaaaaaaaa.aaaaaa", "personad"))
	binB := writeProgram(t, filepath.Join(dir, "bin", ".deploy-local-bbbbbbbbbbbb.bbbbbb", "personad"))

	commandA, err := StableCommand(real, dir, binA)
	if err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(visibleDir, "bin", launcherDir, launcherName())
	launcherBefore, err := os.ReadFile(launcher)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Unix(1_700_000_000, 0)
	if err := os.Chtimes(launcher, old, old); err != nil {
		t.Fatal(err)
	}
	commandB, err := StableCommand(home, visibleDir, homeSpellingForTest(binB, home))
	if err != nil {
		t.Fatal(err)
	}
	if commandA != commandB {
		t.Fatalf("command changed with the deployment/home spelling:\nA: %s\nB: %s", commandA, commandB)
	}
	commandPath := filepath.Join(visibleDir, "bin", launcherDir, commandName())
	if strings.Contains(commandA, real) || !strings.Contains(commandA, commandPath) || !strings.Contains(commandA, visibleDir) {
		t.Fatalf("command does not use stable visible paths: %s (real %q, commandPath %q)", commandA, real, commandPath)
	}
	words := osproc.ShellWords(commandA)
	program := 0
	if runtime.GOOS != "windows" {
		if len(words) < 2 || words[0] != "exec" {
			t.Fatalf("command has no POSIX exec prefix: %v", words)
		}
		program = 1
	}
	if len(words) < program+2 || !Binary(words[program]) {
		t.Fatalf("command is not recognized by N-1 Persona hook cleanup: %v", words)
	}
	launcherAfter, err := os.ReadFile(launcher)
	if err != nil || !bytes.Equal(launcherBefore, launcherAfter) {
		t.Fatalf("launcher content changed: %v", err)
	}
	if st, err := os.Stat(launcher); err != nil || !st.ModTime().Equal(old) {
		t.Fatalf("unchanged launcher was rewritten: %v, %v", st, err)
	}
	targetBody, err := os.ReadFile(filepath.Join(visibleDir, "bin", launcherDir, targetName))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(string(targetBody)), homeSpellingForTest(binB, home); got != want {
		t.Fatalf("target = %q, want %q", got, want)
	}
}

func TestCommandPrefersInstalledNodeBinary(t *testing.T) {
	dir := t.TempDir()
	configured := writeProgram(t, filepath.Join(dir, "bin", ".deploy-local-aaaaaaaaaaaa.aaaaaa", "personad"))
	installed := writeProgram(t, filepath.Join(dir, "bin", "persona-node"+programExeSuffix()))
	if _, err := StableCommand(dir, dir, configured); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(dir, "bin", launcherDir, targetName))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(string(body)), installed; got != want {
		t.Fatalf("target = %q, want installed node %q", got, want)
	}
}

func TestVisiblePathBeforeDataDirExists(t *testing.T) {
	home, real := linkedHome(t)
	dir := filepath.Join(real, ".persona")
	if got, want := visiblePath(dir, home), filepath.Join(home, ".persona"); got != want {
		t.Fatalf("missing data dir = %q, want %q", got, want)
	}
	outside := filepath.Join(t.TempDir(), "personad")
	if got := visiblePath(outside, home); got != outside {
		t.Fatalf("outside-home executable moved: %q -> %q", outside, got)
	}
}

func TestLauncherForwardsArguments(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell test; the Windows batch path is covered by command generation tests")
	}
	dir := filepath.Join(t.TempDir(), "home with spaces")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	received := filepath.Join(t.TempDir(), "received args")
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := fakeexe.Write(t, filepath.Join(dir, "bin", "personad"),
		"#!/bin/sh\nprintf '%s\\n' \"$@\" > "+osproc.ShellQuote(received)+"\n")
	command, err := StableCommand(dir, dir, bin)
	if err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("/bin/sh", "-c", command).CombinedOutput(); err != nil {
		t.Fatalf("launcher failed: %v\n%s", err, output)
	}
	body, err := os.ReadFile(received)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(body)), "\n")
	wantDir := visiblePath(dir, preferredHome(dir))
	want := []string{Command, "--persona-home", wantDir}
	if len(got) != len(want) {
		t.Fatalf("forwarded args = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("forwarded args = %q, want %q", got, want)
		}
	}
}

func linkedHome(t *testing.T) (home, real string) {
	t.Helper()
	base := t.TempDir()
	real = filepath.Join(base, "data", "home", "u")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "home"), 0o700); err != nil {
		t.Fatal(err)
	}
	home = filepath.Join(base, "home", "u")
	if err := os.Symlink(real, home); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	return home, resolved
}

func writeProgram(t *testing.T, p string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	return fakeexe.Write(t, p, "#!/bin/sh\n")
}
