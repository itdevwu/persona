//go:build darwin

package node

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// macOS can hide the environment of platform binaries such as /bin/sh from
// both ps and kern.procargs2. Use our own executable for the synthetic processes.
func TestArgvFixture(t *testing.T) {
	if os.Args[0] == "/no/such/dir/claude" || os.Args[0] == "/no/such/dir/codex" {
		_, _ = os.Stdin.Read(make([]byte, 1))
	}
}

func startNamed(t *testing.T, argv0 string, extra []string, env []string) int {
	t.Helper()
	cmd := &exec.Cmd{Path: os.Args[0], Args: append([]string{argv0, "-test.run=^TestArgvFixture$"}, extra...), Env: env}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid
}

// On this Mac: the in-process walk finds a claude and a codex the test starts, with their arguments; their environments
// are read only for them, without the kernel's own strings; the scans give exactly what the ps -E scans give for them
// (an option follows --mcp-config, as in Persona's command: from a ps line the value runs up to the next option, so a
// last one would take the environment with it, psMCPConfigs); an exited process's environment is "not there".
func TestDarwinProcessWalkMatchesPs(t *testing.T) {
	claude := startNamed(t, "/no/such/dir/claude", []string{"fixture", "--mcp-config", "/tmp/energy-probe-mcp.json", "--resume"},
		[]string{"CLAUDE_CONFIG_DIR=/tmp/energy-probe/claude", "ANTHROPIC_BASE_URL=http://127.0.0.1:9", "ANTHROPIC_MODEL=probe"})
	codex := startNamed(t, "/no/such/dir/codex", []string{"app-server", "--listen", "unix:///tmp/energy-probe.sock"},
		[]string{"CODEX_HOME=/tmp/energy-probe/codex", herdrPaneEnv + "=w9:p9"})

	procs, complete := readProcArgvChecked("", uint32(os.Getuid()))
	if procs == nil {
		t.Fatal("the process table could not be listed")
	}
	if got := strings.Join(procs[claude], " "); got != "/no/such/dir/claude -test.run=^TestArgvFixture$ fixture --mcp-config /tmp/energy-probe-mcp.json --resume" {
		t.Fatalf("claude's arguments = %q", got)
	}
	if _, ok := procs[os.Getpid()]; !ok {
		t.Fatal("the walk left out this process")
	}
	t.Logf("walk: %d processes, complete=%v", len(procs), complete)

	env, err := readProcEnviron(claude)
	if err != nil || env != "CLAUDE_CONFIG_DIR=/tmp/energy-probe/claude\x00ANTHROPIC_BASE_URL=http://127.0.0.1:9\x00ANTHROPIC_MODEL=probe\x00" {
		t.Fatalf("claude's environment = %q, %v", env, err)
	}

	scanned, _ := scanClaudeProcessesCheckedMode(true)
	fromPS, _ := scanClaudeProcessesPS()
	want := procEnv{ConfigDir: "/tmp/energy-probe/claude", BaseURL: "http://127.0.0.1:9", Model: "probe", Cmd: true,
		MCPConfig: "/tmp/energy-probe-mcp.json"}
	if scanned[claude] != want || fromPS[claude] != want {
		t.Fatalf("claude: walk %+v, ps %+v, want %+v", scanned[claude], fromPS[claude], want)
	}
	if _, listed := scanned[codex]; listed {
		t.Fatal("the Claude scan listed the codex")
	}

	find := func(ps []codexProcess) (codexProcess, bool) {
		for _, p := range ps {
			if p.pid == codex {
				return p, true
			}
		}
		return codexProcess{}, false
	}
	walked, _ := scanCodexProcessesChecked()
	viaPS, _ := scanCodexProcessesPS()
	w, ok1 := find(walked)
	p, ok2 := find(viaPS)
	if !ok1 || !ok2 || w != p || w.home != "/tmp/energy-probe/codex" || w.pane != "w9:p9" ||
		w.endpoint != "unix:///tmp/energy-probe.sock" {
		t.Fatalf("codex: walk %+v (%v), ps %+v (%v)", w, ok1, p, ok2)
	}

	done := exec.Command("/usr/bin/true")
	if err := done.Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := readProcEnviron(done.Process.Pid); !os.IsNotExist(err) {
		t.Fatalf("an exited process's environment: %v", err)
	}
}
