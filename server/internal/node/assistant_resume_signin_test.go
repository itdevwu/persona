//go:build !node_shard || node_assistant

package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// signInCLI is resumeCLI that also answers `claude auth status`: signed in only in the user's own setup (no
// CLAUDE_CONFIG_DIR, ~/.claude), as plain claude signed in with a subscription is, and in the directory named in
// $CLI_FAKE_DIR/auth-dir, unless $CLI_FAKE_DIR/auth-everywhere says it is signed in everywhere (a gateway's token in its
// environment) or $CLI_FAKE_DIR/auth-unknown that it can't tell. Every status run appends a line to
// $CLI_FAKE_DIR/auth-runs.
const signInCLI = `case " $* " in
  *" auth status "*)
    echo "${CLAUDE_CONFIG_DIR-unset}" >> "$CLI_FAKE_DIR/auth-runs"
    if [ -e "$CLI_FAKE_DIR/auth-unknown" ]; then echo 'not json'; exit 1; fi
    if [ -e "$CLI_FAKE_DIR/auth-everywhere" ] || [ "${CLAUDE_CONFIG_DIR+set}" != set ] ||
      { [ -e "$CLI_FAKE_DIR/auth-dir" ] && [ "$CLAUDE_CONFIG_DIR" = "$(cat "$CLI_FAKE_DIR/auth-dir")" ]; }; then
      echo '{"loggedIn": true, "authMethod": "claude.ai"}'; exit 0
    fi
    echo '{"loggedIn": false, "authMethod": "none"}'; exit 1 ;;
esac
` + resumeCLI

// signInTest is resumeTest with signInCLI as the machine's claude, and a conversation id whose only transcript (and
// subagent file) is in Persona's private profile of a shell launcher, "gateway", which it last ran on.
func signInTest(t *testing.T) (f *cliFixture, real, id, cwd, private string) {
	t.Helper()
	f, real = resumeTest(t)
	if err := os.WriteFile(filepath.Join(real, "bin", "claude"), []byte("#!/bin/sh\n"+signInCLI), 0o700); err != nil {
		t.Fatal(err)
	}
	n := f.n
	n.claudeV.set("2.1.308")
	id = "a5500000-0000-4000-8000-000000011694"
	cwd = filepath.Join(n.dir, "assistant")
	private = filepath.Join(n.dir, "profiles", "gateway")
	writeProfileTranscript(t, private, cwd, id)
	writeFile(t, filepath.Join(private, "projects", "-assistant", id, "subagents", "agent-a.jsonl"), "{}\n")
	putSessionState(t, n, id, map[string]any{"launcher": "gateway", "cwd": cwd, "config_dir": private})
	return f, real, id, cwd, private
}

// Switched to plain claude, a conversation of a shell launcher's private profile, which plain claude is signed out of,
// resumes in the user's own setup where it is signed in: its transcript and subagents copied there, the original kept.
func TestAssistantSwitchResumesWhereTheLauncherIsSignedIn(t *testing.T) {
	f, real, id, cwd, private := signInTest(t)
	n := f.n
	params := map[string]any{"launcher": "claude", "cwd": cwd, "text": "hello", "session_id": id, "model_fingerprint": "signin-test"}
	if _, err := nodeCall(t, n, "assistant.send", params); err != nil {
		t.Fatalf("resume failed: %v (child saw %q)", err, f.file("cli-profile"))
	}
	if got := f.file("cli-profile"); got != "unset\n" {
		t.Fatalf("child CLAUDE_CONFIG_DIR = %q, want unset (the signed-in ~/.claude)", got)
	}
	moved := filepath.Join(real, ".claude", "projects", "-assistant")
	for _, p := range []string{filepath.Join(moved, id+".jsonl"), filepath.Join(moved, id, "subagents", "agent-a.jsonl"),
		filepath.Join(private, "projects", "-assistant", id+".jsonl")} {
		if !fileExists(p) {
			t.Fatalf("%s missing", p)
		}
	}
	if st, _ := n.state.get(id); st.ConfigDir != "default" || st.Launcher != "claude" {
		t.Fatalf("recorded %q on %q, want default on claude", st.ConfigDir, st.Launcher)
	}
}

// Persona's own profile of plain claude is where its new conversations start by default. Signed out there (the
// default: nobody signed in to it), the conversation goes to the user's own setup; signed in there, it goes there.
func TestAssistantSignedInResumeTriesPersonasOwnProfileFirst(t *testing.T) {
	for _, signedIn := range []bool{false, true} {
		name := "own-profile-signed-out"
		if signedIn {
			name = "own-profile-signed-in"
		}
		t.Run(name, func(t *testing.T) {
			f, real, id, _, _ := signInTest(t)
			own := filepath.Join(f.n.dir, "profiles", "claude")
			if err := os.MkdirAll(own, 0o700); err != nil {
				t.Fatal(err)
			}
			want, at := "default", filepath.Join(real, ".claude")
			if signedIn {
				writeFile(t, filepath.Join(os.Getenv("CLI_FAKE_DIR"), "auth-dir"), own)
				want, at = own, own
			}
			got, err := f.n.assistantProfileSelection(context.Background(), id, "claude", "", true)
			if err != nil || got != want {
				t.Fatalf("got %q %v, want %q", got, err, want)
			}
			if !fileExists(filepath.Join(at, "projects", "-assistant", id+".jsonl")) {
				t.Fatalf("not copied to %s", at)
			}
			if !signedIn && fileExists(filepath.Join(own, "projects", "-assistant", id+".jsonl")) {
				t.Fatal("copied to the signed-out profile")
			}
		})
	}
}

// What keeps the resume where it is: the launcher signed in there, a state Claude Code can't tell, no profile it is
// signed in to, its own private profile. Answers are kept: asked again, nothing runs again.
func TestAssistantSignedInResumeBoundaries(t *testing.T) {
	selection := func(t *testing.T, n *Node, id, launcher string) string {
		t.Helper()
		got, err := n.assistantProfileSelection(context.Background(), id, launcher, "", true)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, c := range []struct{ name, marker string }{{"signed-in-there", "auth-everywhere"}, {"unknown", "auth-unknown"}} {
		t.Run(c.name, func(t *testing.T) {
			f, real, id, _, private := signInTest(t)
			writeFile(t, filepath.Join(os.Getenv("CLI_FAKE_DIR"), c.marker), "")
			if got := selection(t, f.n, id, "claude"); got != private {
				t.Fatalf("got %q, want %q", got, private)
			}
			if fileExists(filepath.Join(real, ".claude", "projects", "-assistant", id+".jsonl")) {
				t.Fatal("copied")
			}
			runs := f.file("auth-runs")
			selection(t, f.n, id, "claude")
			if f.file("auth-runs") != runs {
				t.Fatalf("asked again: %q", f.file("auth-runs"))
			}
		})
	}
	t.Run("signed-in-nowhere", func(t *testing.T) {
		f, real, id, _, private := signInTest(t)
		f.n.claudeStartDir.Store(ptr(filepath.Join(real, "elsewhere"))) // plain claude's own setup is signed out too
		if got := selection(t, f.n, id, "claude"); got != private {
			t.Fatalf("got %q, want %q", got, private)
		}
		if runs := strings.Count(f.file("auth-runs"), "\n"); runs != 2 {
			t.Fatalf("%d status runs, want the profile's and the user's setup's", runs)
		}
	})
	t.Run("own-profile", func(t *testing.T) {
		f, _, id, _, private := signInTest(t)
		writeFile(t, filepath.Join(os.Getenv("HOME"), ".zshrc"), "function gateway { command claude \"$@\"; }\n")
		if got := selection(t, f.n, id, "gateway"); got != private {
			t.Fatalf("got %q, want %q", got, private)
		}
		if f.file("auth-runs") != "" {
			t.Fatal("asked for the launcher's own profile")
		}
	})
}

// resetShellLaunchersCache clears the shared launcherCache and path scan cache for the duration of a test so
// shellLaunchers reads the test's isolated HOME/.zshrc and PATH, then restores the previous state on cleanup.
func resetShellLaunchersCache(t *testing.T) {
	t.Helper()
	launcherCache.Lock()
	oldAt, oldFailed, oldList, oldSettings, oldScripts := launcherCache.at, launcherCache.failed, launcherCache.list, launcherCache.settings, launcherCache.scripts
	oldRC, oldRCAt, oldRCChecked := launcherCache.rc, launcherCache.rcAt, launcherCache.rcChecked
	oldGen, oldInv := launcherCache.generation, launcherCache.invalidated
	launcherCache.at = time.Time{}
	launcherCache.failed = false
	launcherCache.list = nil
	launcherCache.settings = nil
	launcherCache.scripts = nil
	launcherCache.rc = ""
	launcherCache.rcAt = time.Time{}
	launcherCache.rcChecked = time.Time{}
	launcherCache.invalidated++
	launcherCache.Unlock()

	lastPathScan.Lock()
	oldPathScan := lastPathScan.got
	lastPathScan.got = nil
	lastPathScan.Unlock()

	t.Cleanup(func() {
		launcherCache.Lock()
		launcherCache.at, launcherCache.failed, launcherCache.list, launcherCache.settings, launcherCache.scripts = oldAt, oldFailed, oldList, oldSettings, oldScripts
		launcherCache.rc, launcherCache.rcAt, launcherCache.rcChecked = oldRC, oldRCAt, oldRCChecked
		launcherCache.generation, launcherCache.invalidated = oldGen, oldInv
		launcherCache.Unlock()

		lastPathScan.Lock()
		lastPathScan.got = oldPathScan
		lastPathScan.Unlock()
	})
}

// externalSignInTest sets up signInCLI with a conversation whose newest transcript (and subagent file) lives in an
// external directory (outside <data dir>/profiles), such as ~/.claude-gpt used by a PATH wrapper script.
func externalSignInTest(t *testing.T, extName, recordedLauncher string) (f *cliFixture, real, id, cwd, extDir string) {
	t.Helper()
	resetShellLaunchersCache(t)
	f, real = resumeTest(t)
	if err := os.WriteFile(filepath.Join(real, "bin", "claude"), []byte("#!/bin/sh\n"+signInCLI), 0o700); err != nil {
		t.Fatal(err)
	}
	n := f.n
	n.claudeV.set("2.1.308")
	id = "a5500000-0000-4000-8000-000000022694"
	cwd = filepath.Join(n.dir, "assistant")
	extDir = filepath.Join(real, extName)
	writeProfileTranscript(t, extDir, cwd, id)
	writeFile(t, filepath.Join(extDir, "projects", "-assistant", id, "subagents", "agent-a.jsonl"), "{}\n")
	putSessionState(t, n, id, map[string]any{"launcher": recordedLauncher, "cwd": cwd, "config_dir": extDir})
	return f, real, id, cwd, extDir
}

func writeExternalClaudeWrapper(t *testing.T, real, name, extName string) {
	t.Helper()
	script := "#!/bin/sh\nexport CLAUDE_CONFIG_DIR=\"$HOME/" + extName + "\"\nexec claude \"$@\"\n"
	writeFile(t, filepath.Join(real, "bin", name), script)
	if err := os.Chmod(filepath.Join(real, "bin", name), 0o700); err != nil {
		t.Fatal(err)
	}
}

// Switching from an external non-managed shell launcher (e.g. a PATH wrapper script claude-gpt using ~/.claude-gpt, or
// a ~/.zshrc function) to plain claude migrates the conversation where claude is signed in, keeping the original copy.
func TestAssistantSwitchFromExternalShellLauncherConfigDir(t *testing.T) {
	t.Run("path-wrapper-first-switch", func(t *testing.T) {
		f, real, id, cwd, extDir := externalSignInTest(t, ".claude-gpt", "claude-gpt")
		writeExternalClaudeWrapper(t, real, "claude-gpt", ".claude-gpt")
		params := map[string]any{"launcher": "claude", "cwd": cwd, "text": "hello", "session_id": id, "model_fingerprint": "ext-signin-test"}
		if _, err := nodeCall(t, f.n, "assistant.send", params); err != nil {
			t.Fatalf("resume failed: %v (child saw %q)", err, f.file("cli-profile"))
		}
		if got := f.file("cli-profile"); got != "unset\n" {
			t.Fatalf("child CLAUDE_CONFIG_DIR = %q, want unset (signed-in ~/.claude)", got)
		}
		moved := filepath.Join(real, ".claude", "projects", "-assistant")
		for _, p := range []string{
			filepath.Join(moved, id+".jsonl"),
			filepath.Join(moved, id, "subagents", "agent-a.jsonl"),
			filepath.Join(extDir, "projects", "-assistant", id+".jsonl"),
			filepath.Join(extDir, "projects", "-assistant", id, "subagents", "agent-a.jsonl"),
		} {
			if !fileExists(p) {
				t.Fatalf("%s missing", p)
			}
		}
		if st, _ := f.n.state.get(id); st.ConfigDir != "default" || st.Launcher != "claude" {
			t.Fatalf("recorded %q on %q, want default on claude", st.ConfigDir, st.Launcher)
		}
	})

	t.Run("path-wrapper-after-prior-failed-switch", func(t *testing.T) {
		// After one failed switch attempt, persistAssistantSendMetadata has already set st.Launcher = "claude" while
		// leaving st.ConfigDir pointing at ~/.claude-gpt.
		f, real, id, cwd, extDir := externalSignInTest(t, ".claude-gpt", "claude")
		writeExternalClaudeWrapper(t, real, "claude-gpt", ".claude-gpt")
		params := map[string]any{"launcher": "claude", "cwd": cwd, "text": "hello", "session_id": id, "model_fingerprint": "ext-signin-retry"}
		if _, err := nodeCall(t, f.n, "assistant.send", params); err != nil {
			t.Fatalf("resume failed after prior failed switch: %v (child saw %q)", err, f.file("cli-profile"))
		}
		if got := f.file("cli-profile"); got != "unset\n" {
			t.Fatalf("child CLAUDE_CONFIG_DIR = %q, want unset", got)
		}
		if !fileExists(filepath.Join(real, ".claude", "projects", "-assistant", id+".jsonl")) {
			t.Fatal("transcript not copied to ~/.claude")
		}
		if !fileExists(filepath.Join(extDir, "projects", "-assistant", id+".jsonl")) {
			t.Fatal("original transcript was removed")
		}
		if st, _ := f.n.state.get(id); st.ConfigDir != "default" || st.Launcher != "claude" {
			t.Fatalf("recorded %q on %q, want default on claude", st.ConfigDir, st.Launcher)
		}
	})

	for _, signedIn := range []bool{false, true} {
		name := "path-wrapper-own-profile-signed-out"
		if signedIn {
			name = "path-wrapper-own-profile-signed-in"
		}
		t.Run(name, func(t *testing.T) {
			f, real, id, _, extDir := externalSignInTest(t, ".claude-gpt", "claude-gpt")
			writeExternalClaudeWrapper(t, real, "claude-gpt", ".claude-gpt")
			own := filepath.Join(f.n.dir, "profiles", "claude")
			if err := os.MkdirAll(own, 0o700); err != nil {
				t.Fatal(err)
			}
			want, at := "default", filepath.Join(real, ".claude")
			if signedIn {
				writeFile(t, filepath.Join(os.Getenv("CLI_FAKE_DIR"), "auth-dir"), own)
				want, at = own, own
			}
			got, err := f.n.assistantProfileSelection(context.Background(), id, "claude", "", true)
			if err != nil || got != want {
				t.Fatalf("got %q %v, want %q", got, err, want)
			}
			if !fileExists(filepath.Join(at, "projects", "-assistant", id+".jsonl")) {
				t.Fatalf("not copied to %s", at)
			}
			if !fileExists(filepath.Join(extDir, "projects", "-assistant", id+".jsonl")) {
				t.Fatal("original transcript missing")
			}
			if !signedIn && fileExists(filepath.Join(own, "projects", "-assistant", id+".jsonl")) {
				t.Fatal("copied to signed-out Persona private profile")
			}
		})
	}

	t.Run("zshrc-function-wrapper", func(t *testing.T) {
		t.Setenv("SHELL", "/bin/zsh")
		f, real, id, _, extDir := externalSignInTest(t, ".claude-work-fn", "cc_work")
		writeFile(t, filepath.Join(os.Getenv("HOME"), ".zshrc"),
			`function cc_work { CLAUDE_CONFIG_DIR=`+shellQuote(extDir)+` command claude "$@"; }`+"\n")
		got, err := f.n.assistantProfileSelection(context.Background(), id, "claude", "", true)
		if err != nil || got != "default" {
			t.Fatalf("got %q %v, want default", got, err)
		}
		if !fileExists(filepath.Join(real, ".claude", "projects", "-assistant", id+".jsonl")) {
			t.Fatal("transcript not copied to ~/.claude")
		}
		if !fileExists(filepath.Join(extDir, "projects", "-assistant", id+".jsonl")) {
			t.Fatal("original transcript missing")
		}
	})

	t.Run("helper-listed-zshrc-function-after-failed-switch", func(t *testing.T) {
		t.Setenv("SHELL", "/bin/zsh")
		f, real, id, _, extDir := externalSignInTest(t, ".claude-helper-fn", "claude")
		writeFile(t, filepath.Join(os.Getenv("HOME"), ".zshrc"),
			"_claude_launchers() { echo cc_fn; }\n"+
				`function cc_fn { CLAUDE_CONFIG_DIR=`+shellQuote(extDir)+` command claude "$@"; }`+"\n")
		got, err := f.n.assistantProfileSelection(context.Background(), id, "claude", "", true)
		if err != nil || got != "default" {
			t.Fatalf("got %q %v, want default", got, err)
		}
		if !fileExists(filepath.Join(real, ".claude", "projects", "-assistant", id+".jsonl")) {
			t.Fatal("transcript not copied to ~/.claude")
		}
		if !fileExists(filepath.Join(extDir, "projects", "-assistant", id+".jsonl")) {
			t.Fatal("original transcript missing")
		}
	})

	t.Run("idle-live-process-restarts-and-migrates", func(t *testing.T) {
		f, real, id, cwd, extDir := externalSignInTest(t, ".claude-gpt", "claude-gpt")
		writeExternalClaudeWrapper(t, real, "claude-gpt", ".claude-gpt")
		if _, err := nodeCall(t, f.n, "assistant.send", map[string]any{
			"launcher": "claude-gpt", "cwd": cwd, "text": "first", "session_id": id, "model_fingerprint": "ext-live-1",
		}); err != nil {
			t.Fatalf("initial claude-gpt send failed: %v", err)
		}
		f.idle(t, id)
		oldProc := f.proc(id)
		if oldProc == nil {
			t.Fatal("expected running claude-gpt process")
		}
		if _, err := nodeCall(t, f.n, "assistant.send", map[string]any{
			"launcher": "claude", "cwd": cwd, "text": "continue", "session_id": id, "model_fingerprint": "ext-live-2",
		}); err != nil {
			t.Fatalf("switch to claude failed: %v", err)
		}
		newProc := f.proc(id)
		if newProc == nil || newProc == oldProc {
			t.Fatal("expected idle claude-gpt process to restart on claude")
		}
		if got := f.file("cli-profile"); got != "unset\n" {
			t.Fatalf("child CLAUDE_CONFIG_DIR = %q, want unset", got)
		}
		if !fileExists(filepath.Join(real, ".claude", "projects", "-assistant", id+".jsonl")) {
			t.Fatal("transcript not copied to ~/.claude")
		}
		if !fileExists(filepath.Join(extDir, "projects", "-assistant", id+".jsonl")) {
			t.Fatal("original transcript missing")
		}
		if st, _ := f.n.state.get(id); st.ConfigDir != "default" || st.Launcher != "claude" {
			t.Fatalf("recorded %q on %q, want default on claude", st.ConfigDir, st.Launcher)
		}
	})
}

// Security and compatibility boundaries for external CLAUDE_CONFIG_DIR handling in signedInResume.
func TestAssistantExternalConfigDirSignedInResumeBoundaries(t *testing.T) {
	// Fake claude where ONLY $CLI_FAKE_DIR/auth-dir is signed in; unset (~/.claude) is explicitly signed out.
	onlyAuthDirCLI := `case " $* " in
  *" auth status "*)
    echo "${CLAUDE_CONFIG_DIR-unset}" >> "$CLI_FAKE_DIR/auth-runs"
    if [ -e "$CLI_FAKE_DIR/auth-dir" ] && [ "${CLAUDE_CONFIG_DIR+set}" = set ] && [ "$CLAUDE_CONFIG_DIR" = "$(cat "$CLI_FAKE_DIR/auth-dir")" ]; then
      echo '{"loggedIn": true, "authMethod": "claude.ai"}'; exit 0
    fi
    echo '{"loggedIn": false, "authMethod": "none"}'; exit 1 ;;
esac
` + resumeCLI

	for _, tc := range []struct {
		name     string
		explicit bool
	}{
		{"default", false},
		{"explicit-home-claude", true},
	} {
		t.Run("expired-default-never-moves-to-persona-private-"+tc.name, func(t *testing.T) {
			resetShellLaunchersCache(t)
			f, real := resumeTest(t)
			if err := os.WriteFile(filepath.Join(real, "bin", "claude"), []byte("#!/bin/sh\n"+onlyAuthDirCLI), 0o700); err != nil {
				t.Fatal(err)
			}
			n := f.n
			n.claudeV.set("2.1.308")
			id := "a5500000-0000-4000-8000-000000030001"
			cwd := filepath.Join(n.dir, "assistant")
			homeClaude := filepath.Join(real, ".claude")
			writeProfileTranscript(t, homeClaude, cwd, id)
			own := filepath.Join(n.dir, "profiles", "claude")
			if err := os.MkdirAll(own, 0o700); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(os.Getenv("CLI_FAKE_DIR"), "auth-dir"), own)
			recorded := "default"
			if tc.explicit {
				recorded = homeClaude
			}
			putSessionState(t, n, id, map[string]any{"launcher": "claude", "cwd": cwd, "config_dir": recorded})
			got, err := n.assistantProfileSelection(context.Background(), id, "claude", "", true)
			if err != nil {
				t.Fatal(err)
			}
			if !sameAssistantProfile(got, recorded) {
				t.Fatalf("got %q, want %q", got, recorded)
			}
			if fileExists(filepath.Join(own, "projects", "-assistant", id+".jsonl")) {
				t.Fatal("expired user default ~/.claude must not be copied to ~/.persona/profiles/claude")
			}
			if f.file("auth-runs") != "" {
				t.Fatalf("unexpected auth status probes for user default: %q", f.file("auth-runs"))
			}
		})
	}

	t.Run("expired-claude-start-dir-never-moves-to-persona-private", func(t *testing.T) {
		resetShellLaunchersCache(t)
		f, real := resumeTest(t)
		if err := os.WriteFile(filepath.Join(real, "bin", "claude"), []byte("#!/bin/sh\n"+onlyAuthDirCLI), 0o700); err != nil {
			t.Fatal(err)
		}
		n := f.n
		n.claudeV.set("2.1.308")
		id := "a5500000-0000-4000-8000-000000030002"
		cwd := filepath.Join(n.dir, "assistant")
		startDir := filepath.Join(real, ".claude-start")
		writeProfileTranscript(t, startDir, cwd, id)
		n.claudeStartDir.Store(&startDir)
		own := filepath.Join(n.dir, "profiles", "claude")
		if err := os.MkdirAll(own, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(os.Getenv("CLI_FAKE_DIR"), "auth-dir"), own)
		putSessionState(t, n, id, map[string]any{"launcher": "claude", "cwd": cwd, "config_dir": startDir})
		got, err := n.assistantProfileSelection(context.Background(), id, "claude", "", true)
		if err != nil || !sameScopePath(got, startDir) {
			t.Fatalf("got %q %v, want %q", got, err, startDir)
		}
		if fileExists(filepath.Join(own, "projects", "-assistant", id+".jsonl")) {
			t.Fatal("expired claude_start_dir must not be copied to ~/.persona/profiles/claude")
		}
	})

	t.Run("expired-shell-exported-config-dir-never-moves-to-persona-private", func(t *testing.T) {
		t.Setenv("SHELL", "/bin/zsh")
		resetShellLaunchersCache(t)
		f, real := resumeTest(t)
		if err := os.WriteFile(filepath.Join(real, "bin", "claude"), []byte("#!/bin/sh\n"+onlyAuthDirCLI), 0o700); err != nil {
			t.Fatal(err)
		}
		n := f.n
		n.claudeV.set("2.1.308")
		id := "a5500000-0000-4000-8000-000000030003"
		cwd := filepath.Join(n.dir, "assistant")
		shellDir := filepath.Join(real, ".claude-shell")
		writeProfileTranscript(t, shellDir, cwd, id)
		writeFile(t, filepath.Join(os.Getenv("HOME"), ".zshrc"), "export CLAUDE_CONFIG_DIR="+shellQuote(shellDir)+"\n")
		own := filepath.Join(n.dir, "profiles", "claude")
		if err := os.MkdirAll(own, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(os.Getenv("CLI_FAKE_DIR"), "auth-dir"), own)
		putSessionState(t, n, id, map[string]any{"launcher": "claude", "cwd": cwd, "config_dir": shellDir})
		got, err := n.assistantProfileSelection(context.Background(), id, "claude", "", true)
		if err != nil || !sameScopePath(got, shellDir) {
			t.Fatalf("got %q %v, want %q", got, err, shellDir)
		}
		if fileExists(filepath.Join(own, "projects", "-assistant", id+".jsonl")) {
			t.Fatal("expired shell-exported CLAUDE_CONFIG_DIR must not be copied to ~/.persona/profiles/claude")
		}
	})

	t.Run("explicit-non-launcher-config-dir-never-moves", func(t *testing.T) {
		f, real, id, _, otherDir := externalSignInTest(t, ".claude-custom-unowned", "claude")
		got, err := f.n.assistantProfileSelection(context.Background(), id, "claude", "", true)
		if err != nil || !sameScopePath(got, otherDir) {
			t.Fatalf("got %q %v, want %q", got, err, otherDir)
		}
		if fileExists(filepath.Join(real, ".claude", "projects", "-assistant", id+".jsonl")) {
			t.Fatal("unowned config_dir must not be copied")
		}
		if f.file("auth-runs") != "" {
			t.Fatalf("unexpected auth status probes for unowned dir: %q", f.file("auth-runs"))
		}
	})

	t.Run("managed-private-profile-still-refused", func(t *testing.T) {
		f, real, id, _, private := signInTest(t)
		f.n.setManaged([]proto.ManagedLauncher{{Name: "gateway", Kind: "api", API: "messages", Model: "gateway-model"}})
		_, err := f.n.assistantProfileSelection(context.Background(), id, "claude", "", true)
		var message *rpc.Error
		if !errors.As(err, &message) || message.Code != "assistant_launcher_profile_switch" {
			t.Fatalf("got %v, want assistant_launcher_profile_switch", err)
		}
		if fileExists(filepath.Join(real, ".claude", "projects", "-assistant", id+".jsonl")) {
			t.Fatal("managed private profile was copied")
		}
		if !fileExists(filepath.Join(private, "projects", "-assistant", id+".jsonl")) {
			t.Fatal("managed private profile transcript missing")
		}
	})

	for _, recorded := range []string{"gw-custom", "claude"} {
		t.Run("managed-custom-config-dir-never-moves-"+recorded, func(t *testing.T) {
			f, real, id, _, extDir := externalSignInTest(t, ".claude-managed-custom", recorded)
			writeExternalClaudeWrapper(t, real, "gw-custom", ".claude-managed-custom")
			f.n.setManaged([]proto.ManagedLauncher{{
				Name:    "gw-custom",
				Kind:    "api",
				API:     "messages",
				BaseURL: "https://gw.example.com",
				APIKey:  "sk-test",
				Env:     "CLAUDE_CONFIG_DIR=" + extDir,
			}})
			got, err := f.n.assistantProfileSelection(context.Background(), id, "claude", "", true)
			if err != nil || !sameScopePath(got, extDir) {
				t.Fatalf("got %q %v, want %q", got, err, extDir)
			}
			if fileExists(filepath.Join(real, ".claude", "projects", "-assistant", id+".jsonl")) {
				t.Fatal("managed custom CLAUDE_CONFIG_DIR was copied")
			}
		})
	}

	t.Run("scoped-node-never-moves", func(t *testing.T) {
		f, real, id, _, extDir := externalSignInTest(t, ".claude-gpt", "claude-gpt")
		writeExternalClaudeWrapper(t, real, "claude-gpt", ".claude-gpt")
		scopedDir := filepath.Join(real, "scoped-claude")
		if err := os.MkdirAll(scopedDir, 0o700); err != nil {
			t.Fatal(err)
		}
		f.n.sessionScope = &nodeSessionScope{claude: scopedDir}
		got, err := f.n.assistantProfileSelection(context.Background(), id, "claude", "", true)
		if err != nil || !sameScopePath(got, scopedDir) {
			t.Fatalf("got %q %v, want %q", got, err, scopedDir)
		}
		if fileExists(filepath.Join(real, ".claude", "projects", "-assistant", id+".jsonl")) {
			t.Fatal("scoped node copied transcript")
		}
		if !fileExists(filepath.Join(extDir, "projects", "-assistant", id+".jsonl")) {
			t.Fatal("original transcript missing")
		}
	})

	t.Run("target-wrapper-own-profile-still-conflicts", func(t *testing.T) {
		t.Setenv("SHELL", "/bin/zsh")
		f, real, id, _, extDir := externalSignInTest(t, ".claude-gpt", "claude-gpt")
		writeExternalClaudeWrapper(t, real, "claude-gpt", ".claude-gpt")
		otherWrapperDir := filepath.Join(real, ".claude-other-wrapper")
		writeFile(t, filepath.Join(os.Getenv("HOME"), ".zshrc"),
			`function cc_other { CLAUDE_CONFIG_DIR=`+shellQuote(otherWrapperDir)+` command claude "$@"; }`+"\n")
		_, err := f.n.assistantProfileSelection(context.Background(), id, "cc_other", "", true)
		if err == nil || !strings.Contains(err.Error(), "conflicts with the launcher's own profile") {
			t.Fatalf("got %v, want wrapper conflict", err)
		}
		if fileExists(filepath.Join(otherWrapperDir, "projects", "-assistant", id+".jsonl")) {
			t.Fatal("copied into conflicting wrapper profile")
		}
		if fileExists(filepath.Join(real, ".claude", "projects", "-assistant", id+".jsonl")) {
			t.Fatal("copied into ~/.claude despite target wrapper own profile")
		}
		if !fileExists(filepath.Join(extDir, "projects", "-assistant", id+".jsonl")) {
			t.Fatal("original transcript missing")
		}
	})

	for _, reason := range []string{"busy", "release-compaction", "running-subagent"} {
		t.Run("held-live-process-never-copies-"+reason, func(t *testing.T) {
			f, real, id, cwd, extDir := externalSignInTest(t, ".claude-gpt", "claude-gpt")
			writeExternalClaudeWrapper(t, real, "claude-gpt", ".claude-gpt")
			p := &assistantProc{
				id:       id,
				agent:    "claude",
				launcher: "claude-gpt",
				cwd:      cwd,
				exited:   make(chan struct{}),
				model:    modelExecution{ConfigDir: extDir},
			}
			switch reason {
			case "busy":
				p.busy = true
			case "release-compaction":
				p.releaseCompaction = true
			case "running-subagent":
				writeFile(t, filepath.Join(extDir, "projects", "-assistant", id, "subagents", "agent-live.meta.json"),
					`{"finished":false,"toolUseId":"toolu_live"}`)
			}
			f.n.mu.Lock()
			f.n.processes.Register(id, "", p)
			f.n.mu.Unlock()
			t.Cleanup(func() {
				f.n.mu.Lock()
				f.n.processes.Forget(id, "", p)
				f.n.mu.Unlock()
			})
			got, err := f.n.assistantProfileSelection(context.Background(), id, "claude", "", true)
			if err != nil || !sameScopePath(got, extDir) {
				t.Fatalf("got %q %v, want %q", got, err, extDir)
			}
			if fileExists(filepath.Join(real, ".claude", "projects", "-assistant", id+".jsonl")) {
				t.Fatalf("copied transcript while process was held (%s)", reason)
			}
		})
	}

	for _, c := range []struct{ name, marker string }{
		{"already-signed-in-there", "auth-everywhere"},
		{"unknown", "auth-unknown"},
		{"signed-in-nowhere", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, real, id, _, extDir := externalSignInTest(t, ".claude-gpt", "claude-gpt")
			writeExternalClaudeWrapper(t, real, "claude-gpt", ".claude-gpt")
			if c.marker != "" {
				writeFile(t, filepath.Join(os.Getenv("CLI_FAKE_DIR"), c.marker), "")
			} else {
				f.n.claudeStartDir.Store(ptr(filepath.Join(real, "elsewhere")))
			}
			got, err := f.n.assistantProfileSelection(context.Background(), id, "claude", "", true)
			if err != nil || !sameScopePath(got, extDir) {
				t.Fatalf("got %q %v, want %q", got, err, extDir)
			}
			if fileExists(filepath.Join(real, ".claude", "projects", "-assistant", id+".jsonl")) {
				t.Fatal("copied transcript unexpectedly")
			}
		})
	}
}
