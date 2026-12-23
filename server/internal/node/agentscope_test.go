//go:build !windows

package node

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func withAgentScopeSupport(t *testing.T, ok bool, version int) {
	t.Helper()
	old := agentScopeSupport
	agentScopeSupport = func() (bool, int) { return ok, version }
	t.Cleanup(func() { agentScopeSupport = old })
}

func TestAgentScopeUnitName(t *testing.T) {
	a := agentScopeUnit("0b7d-session.id/x", "1")
	b := agentScopeUnit("0b7d-session.id/x", "2")
	if a == b {
		t.Fatalf("two starts share a unit: %s", a)
	}
	for _, u := range []string{a, b, agentScopeUnit("", "1"), agentScopeUnit(strings.Repeat("s", 300), "1")} {
		if !strings.HasPrefix(u, agentScopePrefix) || !strings.HasSuffix(u, ".scope") || len(u) > 120 {
			t.Fatalf("unit name %q", u)
		}
		if strings.ContainsAny(strings.TrimSuffix(u, ".scope"), "./ ") {
			t.Fatalf("unit name keeps unsafe characters: %q", u)
		}
	}
}

func TestAgentScopeLines(t *testing.T) {
	unit := agentScopeUnit("s1", "1")
	t.Run("new systemd", func(t *testing.T) {
		withAgentScopeSupport(t, true, 255)
		got := agentScopeLines(unit, "/bin/bash")
		for _, want := range []string{"busctl --user call org.freedesktop.systemd1 /org/freedesktop/systemd1 org.freedesktop.systemd1.Manager StartTransientUnit",
			"'ssa(sv)a(sa(sv))' " + unit + " fail 4 PIDs au 1 \"$$\" CollectMode s inactive-or-failed", "OOMPolicy s continue", " 0 >/dev/null 2>&1",
			"/proc/$$/cgroup", "unset __persona_scope_try"} {
			if !strings.Contains(got, want) {
				t.Fatalf("missing %q in %q", want, got)
			}
		}
		if !strings.HasSuffix(got, "\n") || strings.Count(got, "\n") != 1 {
			t.Fatalf("not one line: %q", got)
		}
	})
	t.Run("systemd before scope OOMPolicy", func(t *testing.T) {
		withAgentScopeSupport(t, true, 252)
		got := agentScopeLines(unit, "-zsh")
		if strings.Contains(got, "OOMPolicy") || !strings.Contains(got, " fail 3 PIDs") {
			t.Fatalf("old systemd got %q", got)
		}
	})
	t.Run("not applicable", func(t *testing.T) {
		withAgentScopeSupport(t, true, 255)
		if got := agentScopeLines(unit, "/usr/bin/fish"); got != "" {
			t.Fatalf("fish: %q", got)
		}
		if got := agentScopeLines(unit, windowsPowerShellPane); got != "" {
			t.Fatalf("PowerShell: %q", got)
		}
		if got := agentScopeLines(unit); got != "" {
			t.Fatalf("no shell: %q", got)
		}
		t.Setenv(agentScopeEnv, "off")
		if got := agentScopeLines(unit, "/bin/bash"); got != "" {
			t.Fatalf("turned off: %q", got)
		}
	})
	t.Run("no systemd user manager", func(t *testing.T) {
		withAgentScopeSupport(t, false, 0)
		if got := agentScopeLines(unit, "/bin/bash"); got != "" {
			t.Fatalf("without a manager: %q", got)
		}
	})
}

// The start file moves the very shell that sources it ($$) and still runs the command, whatever busctl answers.
func TestAgentScopeStartFileRunsCommandWhateverBusctlSays(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	withAgentScopeSupport(t, true, 255)
	for _, busctlExit := range []int{0, 1} {
		dir := t.TempDir()
		bin := filepath.Join(dir, "bin")
		if err := os.Mkdir(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		args := filepath.Join(dir, "busctl.args")
		fake := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + shellQuote(args) + "\nexit " + string(rune('0'+busctlExit)) + "\n"
		if err := os.WriteFile(filepath.Join(bin, "busctl"), []byte(fake), 0o700); err != nil {
			t.Fatal(err)
		}
		unit := agentScopeUnit("s1", "x")
		path := filepath.Join(dir, "agent-start-1.sh")
		out := filepath.Join(dir, "ran")
		script := startScript(path, "echo $$ > "+shellQuote(out), agentScopeLines(unit, sh))
		if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(sh, "-c", ". "+shellQuote(path))
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
		began := time.Now()
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("busctl exit %d: %v: %s", busctlExit, err, b)
		}
		ran, err := os.ReadFile(out)
		if err != nil {
			t.Fatalf("busctl exit %d: the command did not run: %v", busctlExit, err)
		}
		pid := strings.TrimSpace(string(ran))
		got, err := os.ReadFile(args)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(got)), "\n")
		want := []string{"--user", "call", "org.freedesktop.systemd1", "/org/freedesktop/systemd1", "org.freedesktop.systemd1.Manager",
			"StartTransientUnit", "ssa(sv)a(sa(sv))", unit, "fail", "4", "PIDs", "au", "1", pid}
		if len(lines) < len(want) || strings.Join(lines[:len(want)], " ") != strings.Join(want, " ") {
			t.Fatalf("busctl args = %q, want prefix %q", lines, want)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("the start file stayed: %v", err)
		}
		if busctlExit != 0 && time.Since(began) > 5*time.Second {
			t.Fatalf("a refused move delayed the start by %v", time.Since(began))
		}
	}
}
