package nodekit

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// OK converts err into the standard node {"ok": true} map reply.
func OK(err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

// CodexUnavailableSessionInfo builds the session.info map for a Codex app-server session without a local transcript.
func CodexUnavailableSessionInfo(id, thread, model, effort string, stopCause proto.StopCause) map[string]any {
	return map[string]any{
		"session_id": id, "source_kind": "codex_app_server", "source_thread_id": thread,
		"transcript_path": "", "cwd": "", "model": model, "launcher": "", "git_branch": "",
		"version": "", "permission_mode": "", "effort": effort, "context_tokens": 0,
		"output_tokens": 0, "compactions": 0, "turns": 0, "history_unavailable": true,
		"stop_cause": stopCause,
	}
}

// SessionInfoMap builds the standard session.info map reply from resolved transcript and session metadata.
func SessionInfoMap(
	id, path, cwd, model, launcher, gitBranch, version, mode, effort string,
	contextTokens, outputTokens, compactions, turns int,
	startedAt, lastActivity time.Time,
	stopCause proto.StopCause,
	taskID, workspaceID, workspaceLabel string,
) map[string]any {
	return map[string]any{
		"session_id": id, "transcript_path": path, "cwd": cwd, "model": model, "launcher": launcher,
		"git_branch": gitBranch, "version": version, "permission_mode": mode, "effort": effort,
		"context_tokens": contextTokens, "output_tokens": outputTokens, "compactions": compactions,
		"turns": turns, "started_at": startedAt, "last_activity": lastActivity,
		"stop_cause": stopCause,
		"task_id":    taskID, "task_workspace_id": workspaceID, "workspace_label": workspaceLabel,
	}
}

// ClaudeProbe runs the local Claude version command with a bounded 10s timeout.
func ClaudeProbe(ctx context.Context, run func(context.Context) ([]byte, error), parse func([]byte, error, bool) (string, bool)) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := run(ctx)
	return parse(out, err, ctx.Err() != nil)
}

// ManagedUser returns the launcher name a node RPC method runs or probes that may need managed provider secrets.
func ManagedUser(method, launcher, name string) string {
	switch method {
	case "session.start", devicewire.MethodStartWorkSession, "assistant.send", "assistant.warm", "session.send", proto.MethodSessionSendUnseen:
		return launcher
	case "session.start.options", "launchers.check", "claude.auth_status", "launchers.models", "launchers.http", "launchers.probe", "launchers.model.check":
		return name
	}
	return ""
}

// NonNilItems guarantees a non-nil JSON slice for wire replies.
func NonNilItems(items []proto.Item) []proto.Item {
	if items == nil {
		return []proto.Item{}
	}
	return items
}

// InteractiveShell selects the local launcher shell across platforms.
func InteractiveShell(windowsFn func() (string, error), loginFn func() string) (string, error) {
	if runtime.GOOS == "windows" {
		return windowsFn()
	}
	if sh := loginFn(); sh != "" {
		return sh, nil
	}
	return "", errors.New("no supported login shell is available")
}

// LoginShellCmd builds an exec.Cmd running script in the platform login shell.
func LoginShellCmd(ctx context.Context, script string, windowsFn func() (string, error), psScript func(string) string, loginFn func() string, flagFn func(string) string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		shell, err := windowsFn()
		cmd := exec.CommandContext(ctx, shell, "-NoLogo", "-NonInteractive", "-Command", psScript(script))
		if err != nil {
			cmd.Err = err
		}
		return cmd
	}
	shell := loginFn()
	cmd := exec.CommandContext(ctx, shell, flagFn(shell), script)
	cmd.Stdin = nil
	return cmd
}

// ComparableMode is a permission mode for comparing: no mode is the default one.
func ComparableMode(m string) string {
	if m == "" {
		return "default"
	}
	return m
}

// ParseSystemdVersion reads the version from `systemctl --version` ("systemd 255 (255.4-1ubuntu8)"); 0 when unknown.
func ParseSystemdVersion(out string) int {
	line, _, _ := strings.Cut(out, "\n")
	f := strings.Fields(line)
	if len(f) < 2 || f[0] != "systemd" {
		return 0
	}
	v, err := strconv.Atoi(f[1])
	if err != nil {
		return 0
	}
	return v
}

// PasswdShell is the base name of the login shell of uid in an /etc/passwd file; "" when it has no entry.
func PasswdShell(passwd string, uid int) string {
	id := strconv.Itoa(uid)
	for _, line := range strings.Split(passwd, "\n") {
		f := strings.Split(strings.TrimSpace(line), ":")
		if len(f) == 7 && f[2] == id && f[6] != "" {
			return filepath.Base(f[6])
		}
	}
	return ""
}

// PendingWatchDelay keeps 500 ms polling during the first minute of a new session,
// then steps up for long-lived unmaterialized dbHistory watches so idle threads
// do not spin at 2 Hz indefinitely.
func PendingWatchDelay(attempt int) time.Duration {
	switch {
	case attempt < 120:
		return 500 * time.Millisecond
	case attempt < 150:
		return 2 * time.Second
	case attempt < 180:
		return 5 * time.Second
	default:
		return 15 * time.Second
	}
}

// uploadStamp is the time an upload adds to a file's name (reserveName).
var uploadStamp = lazyre.New(`-\d{8}-\d{6}(?:-\d+)?$`)

// HealthReportTitle is the name the user knows a report by: the file's, without the upload's time.
func HealthReportTitle(name string) string {
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	if t := uploadStamp.ReplaceAllString(stem, ""); t != "" {
		return t
	}
	return stem
}
