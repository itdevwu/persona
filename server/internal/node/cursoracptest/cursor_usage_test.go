//go:build unix

package cursoracptest_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

const usageProbeCLI = `#!/bin/sh
case "$1" in
  about|--trust) printf '%s\n' "$*" >> "$PERSONA_TEST_CURSOR_USAGE_TRACE" ;;
  *) exit 2 ;;
esac
case "$1" in
  about) printf '%s\n' '{"subscriptionTier":"Pro"}' ;;
  --trust) printf '%s\n' 'Press any key to log in...' ;;
esac
`

func setupCursorUsageFixture(t *testing.T, home, script string) string {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	t.Setenv("PERSONA_TEST_CLAUDE_DEFAULT_DIR", filepath.Join(home, ".claude"))
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("PERSONA_NODE_SESSION_DIR", "")
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(home, ".gemini", "antigravity-cli"))
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", filepath.Join(home, ".antigravity"))
	t.Setenv("PERSONA_CURSOR_USAGE", "")
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	// Keep discovery and quota polling from invoking the operator's shell profiles or agents.
	stub := fakeexe.Write(t, filepath.Join(bin, "unused-tool"), `#!/bin/sh
if [ "$PERSONA_LAUNCHER_SCAN" = 1 ]; then
  printf '\001persona-launchers-begin\001\035\035\035\035\035\035%s\035\035codex\035\035\001persona-launchers-end\001' "$PERSONA_CURSOR_BIN"
fi
`)
	for _, tool := range []string{"bash", "zsh", "claude", "codex", "agy"} {
		if err := os.Symlink(stub, filepath.Join(bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", strings.Join([]string{bin, "/usr/bin", "/bin"}, string(os.PathListSeparator)))
	trace := filepath.Join(home, "usage-trace")
	t.Setenv("PERSONA_TEST_CURSOR_USAGE_TRACE", trace)
	t.Setenv("PERSONA_CURSOR_BIN", fakeexe.Write(t, filepath.Join(bin, "cursor-agent"), script))
	return trace
}

// Scope discovery to fixture directories without blocking Cursor session working directories.
func scopeCursorUsageFixture(t *testing.T, dir string) string {
	t.Helper()
	workDir := filepath.Join(dir, "sessions")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	claudeDir := filepath.Join(dir, "claude")
	t.Setenv("PERSONA_NODE_SESSION_DIR", workDir)
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	t.Setenv("PERSONA_TEST_CLAUDE_DEFAULT_DIR", claudeDir)
	t.Setenv("CODEX_HOME", filepath.Join(dir, "codex"))
	return workDir
}

func startCursorUsageNode(t *testing.T, opts standaloneOpts) *standaloneHarness {
	t.Helper()
	beforeConfigure := opts.beforeConfigure
	opts.beforeConfigure = func(h *standaloneHarness) {
		// Replace launcher discovery from earlier tests before any usage refresh.
		h.mustCall("launchers.list", map[string]any{"refresh": true}, nil)
		if beforeConfigure != nil {
			beforeConfigure(h)
		}
	}
	return startStandaloneCursorNode(t, opts)
}

func writeLocalUsageFixture(t *testing.T, dir, provider, name string, sampledAt time.Time) {
	t.Helper()
	sources := filepath.Join(dir, "usage", "sources")
	if err := os.MkdirAll(sources, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{
		"provider": provider, "name": name, "sampled_at": sampledAt,
		"windows": []map[string]any{{"window_minutes": 300, "used_percent": 15}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sources, "fixture.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertCursorUsageCalls(t *testing.T, trace, want string) {
	t.Helper()
	calls, err := os.ReadFile(trace)
	if want == "" && errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil || string(calls) != want {
		t.Fatalf("Cursor usage calls = %q, %v, want %q", calls, err, want)
	}
}

func TestCursorUsageOptOutKeepsOtherSourcesAndCursorSessions(t *testing.T) {
	home := shortTempDir(t, "ca-usage-")
	dir := filepath.Join(home, "scoped-node")
	probeTrace := setupCursorUsageFixture(t, home, usageProbeCLI)
	workDir := scopeCursorUsageFixture(t, dir)
	cursorHome := filepath.Join(home, ".cursor")
	const historyID = "11111111-1111-4111-8111-111111111111"
	const historyText = "Read this Cursor history"
	files := map[string]string{
		filepath.Join(cursorHome, "chats", "0123abcd", historyID, "store.db"):                                "",
		filepath.Join(cursorHome, "chats", "0123abcd", historyID, "meta.json"):                               `{"cwd":"` + workDir + `","hasConversation":true,"title":"Cursor history"}`,
		filepath.Join(cursorHome, "projects", "history", "agent-transcripts", historyID, historyID+".jsonl"): `{"role":"user","message":{"content":[{"type":"text","text":"` + historyText + `"}]}}` + "\n",
	}
	for path, data := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	store := orchestrator.NewStore(dir)
	now := time.Now().UTC()
	windows := []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 15}}
	cached := map[string]proto.UsageNodeAccount{}
	for source, provider := range map[string]string{
		"cursor-cli:default": "cursor", "codex:fixture": "codex", "claude:fixture": "claude", "runtime:fixture": "agy",
	} {
		cached[source] = proto.UsageNodeAccount{
			UsageAccount: proto.UsageAccount{Provider: provider, Name: provider, SampledAt: now, Windows: windows},
			SourceKey:    source,
		}
	}
	if err := store.Write(cached); err != nil {
		t.Fatal(err)
	}
	writeLocalUsageFixture(t, dir, "cursor", "Scheduled local usage", now)
	acpTrace := filepath.Join(home, "acp-trace.jsonl")
	useFakeCursorACP(t, cursorHome, "normal", "22222222-2222-4222-8222-222222222222", acpTrace)
	h := startCursorUsageNode(t, standaloneOpts{home: home, dir: dir, cursorHistory: true})
	h.mustCall("node.configure", map[string]any{"usage_windows_disabled_providers": []string{" Cursor ", "cursor"}}, nil)

	assertSources := func(accounts []proto.UsageNodeAccount) {
		t.Helper()
		for _, source := range []string{"codex:fixture", "claude:fixture", "runtime:fixture"} {
			if !slices.ContainsFunc(accounts, func(a proto.UsageNodeAccount) bool { return a.SourceKey == source }) {
				t.Errorf("missing %s in %+v", source, accounts)
			}
		}
		if slices.ContainsFunc(accounts, func(a proto.UsageNodeAccount) bool { return strings.HasPrefix(a.SourceKey, "cursor-cli:") }) {
			t.Errorf("opted-out Cursor CLI account still present in %+v", accounts)
		}
	}
	persisted := store.Restore(time.Now())
	if !persisted.Usable {
		t.Fatal("usage cache could not be read after configuring opt-out")
	}
	if _, exists := persisted.Accounts["cursor-cli:default"]; exists {
		t.Fatal("Cursor CLI account was not removed from the persisted cache")
	}

	hasLocal := func(snap proto.UsageSnapshot, name string) bool {
		return slices.ContainsFunc(snap.Accounts, func(a proto.UsageNodeAccount) bool {
			return a.ReadingSource == proto.UsageReadingLocalFile && a.Provider == "cursor" && a.Name == name
		})
	}
	var scheduled proto.UsageSnapshot
	waitUntil(t, 35*time.Second, "scheduled refresh reads the local usage file", func() bool {
		return h.call("usage.windows", struct{}{}, &scheduled) == nil && hasLocal(scheduled, "Scheduled local usage")
	})
	assertSources(scheduled.Accounts)

	writeLocalUsageFixture(t, dir, "cursor", "Manual local usage", time.Now().UTC())
	var manual proto.UsageSnapshot
	h.mustCall("usage.windows.refresh", struct{}{}, &manual)
	assertSources(manual.Accounts)
	if !hasLocal(manual, "Manual local usage") {
		t.Fatalf("manual refresh missed updated local usage: %+v", manual.Accounts)
	}
	assertCursorUsageCalls(t, probeTrace, "")

	if items := h.sessionItems(cursor.ECursorIDPrefix + historyID); !slices.ContainsFunc(items, func(item proto.Item) bool {
		return strings.Contains(item.Text, historyText)
	}) {
		t.Fatalf("Cursor history missing: %+v", items)
	}
	h.mustCall("assistant.send", map[string]any{"launcher": "cursor", "cwd": workDir, "text": "Check the ACP session"}, nil)
	waitTrace(t, acpTrace, "session/prompt", 1)

	h.mustCall("node.configure", map[string]any{"usage_windows_disabled_providers": []string{}}, nil)
	h.mustCall("usage.windows.refresh", struct{}{}, nil)
	assertCursorUsageCalls(t, probeTrace, "about --format json\n--trust\n")
}

func TestCursorUsageWaitsForInitialConfiguration(t *testing.T) {
	home := shortTempDir(t, "ca-usage-ready-")
	trace := setupCursorUsageFixture(t, home, usageProbeCLI)
	// This fixture lists sessions before receiving any directory block rules.
	dir := filepath.Join(home, "scoped-node")
	scopeCursorUsageFixture(t, dir)
	const localName = "Before configuration"
	var checkedBeforeConfigure bool
	h := startCursorUsageNode(t, standaloneOpts{
		home: home, dir: dir, cursorACP: proto.Bool(false),
		beforeConfigure: func(h *standaloneHarness) {
			h.mustCall("engine.use", map[string]any{"hosts": []string{}}, nil)
			h.mustCall("sessions.list", struct{}{}, nil)
			writeLocalUsageFixture(t, h.dir, "codex", localName, time.Now().UTC())
			var snap proto.UsageSnapshot
			h.mustCall("usage.windows.refresh", struct{}{}, &snap)
			assertCursorUsageCalls(t, trace, "")
			if !slices.ContainsFunc(snap.Accounts, func(a proto.UsageNodeAccount) bool { return a.Name == localName }) {
				t.Fatalf("initial refresh did not collect local usage: %+v", snap.Accounts)
			}
			checkedBeforeConfigure = true
		},
	})
	if !checkedBeforeConfigure {
		t.Fatal("initial refresh did not run before node.configure")
	}
	h.mustCall("usage.windows.refresh", struct{}{}, nil)
	assertCursorUsageCalls(t, trace, "about --format json\n--trust\n")
}

func TestCursorUsageConfigurationWithoutValuesReleasesInitialWait(t *testing.T) {
	for _, tc := range []struct {
		name                string
		params              json.RawMessage
		preservesClaudeDirs bool
	}{
		{"legacy full handover", json.RawMessage(`{"machine_id":"server"}`), false},
		{"explicit null provider list", json.RawMessage(`{"usage_windows_disabled_providers":null}`), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := shortTempDir(t, "ca-usage-ready-")
			trace := setupCursorUsageFixture(t, home, usageProbeCLI)
			profile := cursorUsageClaudeProfile(t, home)
			startCursorUsageNode(t, standaloneOpts{
				home: home, cursorACP: proto.Bool(false),
				beforeConfigure: func(h *standaloneHarness) {
					assertCursorUsageClaudeDir(t, h, map[string]any{
						"claude_dirs": []string{profile}, "claude_config_dirs": []string{profile},
					}, profile)
					h.mustCall("node.configure", json.RawMessage(`{"cursor_acp":false}`), nil)
					h.mustCall("usage.windows.refresh", struct{}{}, nil)
					assertCursorUsageCalls(t, trace, "")

					if tc.preservesClaudeDirs {
						assertCursorUsageClaudeDir(t, h, tc.params, profile)
					} else {
						h.mustCall("node.configure", tc.params, nil)
					}
					h.mustCall("usage.windows.refresh", struct{}{}, nil)
					assertCursorUsageCalls(t, trace, "about --format json\n--trust\n")
				},
			})
		})
	}
}

func cursorUsageClaudeProfile(t *testing.T, home string) string {
	t.Helper()
	profile := filepath.Join(home, "work-claude")
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	return profile
}

func assertCursorUsageClaudeDir(t *testing.T, h *standaloneHarness, params any, want string) {
	t.Helper()
	var cfg struct {
		ClaudeDirs []string `json:"claude_dirs"`
	}
	h.mustCall("node.configure", params, &cfg)
	if !slices.Contains(cfg.ClaudeDirs, want) {
		t.Fatalf("node.configure returned Claude dirs %v, want %s", cfg.ClaudeDirs, want)
	}
}

func TestCursorUsageOptOutSurvivesNullAndLegacyConfiguration(t *testing.T) {
	home := shortTempDir(t, "ca-usage-null-")
	trace := setupCursorUsageFixture(t, home, usageProbeCLI)
	profile := cursorUsageClaudeProfile(t, home)
	startCursorUsageNode(t, standaloneOpts{
		home: home, cursorACP: proto.Bool(false),
		beforeConfigure: func(h *standaloneHarness) {
			assertCursorUsageClaudeDir(t, h, map[string]any{
				"claude_dirs": []string{profile}, "claude_config_dirs": []string{profile},
				"usage_windows_disabled_providers": []string{"cursor"},
			}, profile)
			if err := h.call("node.configure", json.RawMessage(`{"usage_windows_disabled_providers":[true]}`), nil); err == nil {
				t.Fatal("node.configure accepted a non-string provider")
			}
			if err := h.call("node.configure", json.RawMessage(`{"usage_windows_disabled_providers":[null]}`), nil); err == nil {
				t.Fatal("node.configure accepted a null provider")
			}
			assertCursorUsageClaudeDir(t, h, json.RawMessage(`{"usage_windows_disabled_providers": null}`), profile)
			h.mustCall("usage.windows.refresh", struct{}{}, nil)
			assertCursorUsageCalls(t, trace, "")

			h.mustCall("node.configure", json.RawMessage(`{"machine_id":"server"}`), nil)
			h.mustCall("usage.windows.refresh", struct{}{}, nil)
			assertCursorUsageCalls(t, trace, "")
		},
	})
}

func TestCursorUsageOptOutCancelsInFlightProbeAndPersistsOtherUsage(t *testing.T) {
	home := shortTempDir(t, "ca-usage-cancel-")
	fifo := filepath.Join(home, "about-block")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(home, "about-pid")
	t.Setenv("PERSONA_TEST_CURSOR_USAGE_FIFO", fifo)
	t.Setenv("PERSONA_TEST_CURSOR_USAGE_PID", pidFile)
	trace := setupCursorUsageFixture(t, home, `#!/bin/sh
printf '%s\n' "$*" >> "$PERSONA_TEST_CURSOR_USAGE_TRACE"
if [ "$1" = about ]; then
  printf '%s\n' "$$" > "$PERSONA_TEST_CURSOR_USAGE_PID"
  read -r input < "$PERSONA_TEST_CURSOR_USAGE_FIFO"
fi
`)
	// The node discards a bare *. *? matches every nonempty directory name.
	h := startCursorUsageNode(t, standaloneOpts{home: home, cursorACP: proto.Bool(false), claudeDirsBlocked: []string{"*?"}})
	const localName = "Usage collected during a canceled Cursor probe"
	writeLocalUsageFixture(t, h.dir, "codex", localName, time.Now().UTC())
	done := make(chan error, 1)
	var snap proto.UsageSnapshot
	go func() { done <- h.call("usage.windows.refresh", struct{}{}, &snap) }()
	var pid int
	waitUntil(t, 5*time.Second, "blocking Cursor about starts", func() bool {
		data, err := os.ReadFile(pidFile)
		if err != nil || !strings.HasSuffix(string(data), "\n") {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
		return err == nil && pid > 1 && unix.Kill(pid, 0) == nil
	})
	h.mustCall("node.configure", map[string]any{"usage_windows_disabled_providers": []string{"cursor"}}, nil)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("refresh returned an error after canceling Cursor: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("refresh still blocked on Cursor after opt-out")
	}
	if err := unix.Kill(pid, 0); !errors.Is(err, unix.ESRCH) {
		t.Fatalf("Cursor about process %d still present after refresh: %v", pid, err)
	}
	assertCursorUsageCalls(t, trace, "about --format json\n")
	if !slices.ContainsFunc(snap.Accounts, func(a proto.UsageNodeAccount) bool { return a.Name == localName }) {
		t.Fatalf("refresh lost the other usage source: %+v", snap.Accounts)
	}
	persisted := orchestrator.NewStore(h.dir).Restore(time.Now())
	if a := persisted.Accounts[orchestrator.LocalFileKey("fixture.json")]; a.Name != localName {
		t.Fatalf("refresh did not persist the other usage source: %+v", persisted.Accounts)
	}
}
