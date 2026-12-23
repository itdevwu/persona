//go:build windows

package codexhooks

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

const recordArgsEnv = "PERSONA_CODEXHOOK_TEST_RECORD_ARGS"

func TestMain(m *testing.M) {
	if path := os.Getenv(recordArgsEnv); path != "" {
		_ = os.WriteFile(path, []byte(strings.Join(os.Args[1:], "\n")), 0o600)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestWindowsJunctionHomeSpelling(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "data", "home", "user")
	if err := os.MkdirAll(filepath.Join(real, ".persona", "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "home-user")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, real).CombinedOutput(); err != nil {
		t.Skipf("no junctions here: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = os.Remove(link) })
	bin := filepath.Join(real, ".persona", "bin", "personad.exe")
	if err := os.WriteFile(bin, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := homeSpellingForTest(bin, link); got != filepath.Join(link, ".persona", "bin", "personad.exe") {
		t.Fatalf("junction home spelling = %q", got)
	}
}

func TestWindowsLauncherForwardsArgumentsWithNonASCIIHome(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "用户 数据")
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	received := filepath.Join(t.TempDir(), "received args.txt")
	t.Setenv(recordArgsEnv, received)
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command, err := StableCommand(dir, dir, bin)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine:       `cmd.exe /C "` + command + `"`,
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("hidden Codex-style launcher failed: %v\n%s", err, output)
	}
	body, err := os.ReadFile(received)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(body)), "\n")
	want := []string{Command, "--persona-home", dir}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("forwarded args = %q, want %q", got, want)
	}
}
