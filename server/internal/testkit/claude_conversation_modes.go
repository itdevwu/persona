package testkit

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ClaudeStart starts a conversation with the CLI fixture's normal execution options.
type ClaudeStart struct {
	Send func(cwd, text, mode, effort string) (string, error)
	Idle func(string)
	File func(string) string
}

type ClaudeExecution struct {
	Model, Effort, Fingerprint, ProcFingerprint string
	UseEffort                                   bool
}

type ClaudeState struct {
	Model, AppMode, AppEffort string
	AppModeExplicit           bool
}

// ClaudeConversation keeps the process captured at start distinct from the one
// currently registered for the conversation, even across a restart.
type ClaudeConversation struct {
	ID, Cwd, Dir      string
	File              func(string) string
	Idle              func()
	SameProcess       func() bool
	Starts            func() int
	ProcessModel      func() (string, string)
	Alive             func() bool
	Busy              func(bool)
	PendingApproval   func(bool)
	PendingFailed     func() bool
	Wait              func(*testing.T, string, func() bool)
	Row               func() ClaudeModeRow
	State             func() ClaudeState
	ControlTranscript func()
	ControlFile       func(string, string)
	CheckState        func(string, string)
	Queue             func(mode, effort string)
	Apply             func(mode, effort string) (string, error)
	Send              func(context.Context, string, string, string, string, ...ClaudeExecution) error
}

type LiveClaude func(*testing.T) ClaudeConversation

func CheckConversationModesRespectPendingApproval(t *testing.T, c ClaudeConversation) {
	c.PendingApproval(true)
	before := c.File("stdin.jsonl")
	c.Queue("bypassPermissions", "")
	c.Queue("", "high")
	c.Queue("plan", "")
	row := c.Row()
	target, failed := row.PendingPermission, row.PermissionFailed
	if target != "plan" || failed || row.PendingEffort == nil || *row.PendingEffort != "high" || row.PermissionMode != "default" || row.Effort != "medium" || c.File("stdin.jsonl") != before {
		t.Fatalf("changed an active approval: %s %v %v %s %s", target, failed, row.PendingEffort, row.PermissionMode, row.Effort)
	}
	c.CheckState("default", "medium")
	c.PendingApproval(false)
	if err := c.Send(t.Context(), "", "two", "", ""); err != nil {
		t.Fatal(err)
	}
	c.Idle()
	c.CheckState("plan", "high")
	got := strings.TrimPrefix(c.File("stdin.jsonl"), before)
	if !c.SameProcess() || !strings.Contains(got, `"mode":"plan"`) || !strings.Contains(got, `"effortLevel":"high"`) || strings.Contains(got, "bypassPermissions") {
		t.Fatalf("controls: %s", got)
	}
}

func CheckConversationEffortProcessEnvironment(t *testing.T, assistantEffortEnv, authStatus string, home func(func(string) string) ClaudeStart) {
	t.Setenv(assistantEffortEnv, "low")
	f := home(func(script string) string {
		return strings.Replace(script, authStatus, authStatus+`printf '%s' "${CLAUDE_CODE_EFFORT_LEVEL-unset}" > "$CLI_FAKE_DIR/effort-env"
`, 1)
	})
	id, err := f.Send(t.TempDir(), "first", "default", "high")
	if err != nil {
		t.Fatal(err)
	}
	f.Idle(id)
	if f.File("effort-env") != "unset" || os.Getenv(assistantEffortEnv) != "low" || !strings.Contains(f.File("stdin.jsonl"), `"effortLevel":"high"`) {
		t.Fatalf("child effort env=%q controls=%s", f.File("effort-env"), f.File("stdin.jsonl"))
	}
	cwd := t.TempDir()
	if err := os.Mkdir(filepath.Join(cwd, ".claude"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, ".claude", "settings.json"), []byte(`{"env":{"CLAUDE_CODE_EFFORT_LEVEL":"medium"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Send(cwd, "invalid", "default", "high"); err == nil {
		t.Fatal("ignored fixed project effort")
	}
}

func CheckConversationModeResumeAndRestore(t *testing.T, start LiveClaude) {
	c := start(t)
	c.ControlTranscript()
	c.Busy(true)
	c.Queue("bypassPermissions", "")
	if !c.Alive() {
		t.Fatal("stopped an active process")
	}
	c.Busy(false)
	if err := c.Send(t.Context(), c.Cwd, "next", "", ""); err != nil {
		t.Fatal(err)
	}
	c.Idle()
	argv := c.File("cli-argv")
	if !strings.Contains(argv, "--resume "+c.ID) || !strings.Contains(argv, "--permission-mode bypassPermissions") || c.SameProcess() {
		t.Fatalf("missing resume flags: %s", argv)
	}
	applied, err := c.Apply("default", "")
	if err != nil || applied != "now" || !strings.Contains(c.File("stdin.jsonl"), `"mode":"default"`) {
		t.Fatalf("restore: %s %v", applied, err)
	}
	st := c.State()
	if !st.AppModeExplicit || st.AppMode != "default" {
		t.Fatalf("restore lost explicit source: %s", st.AppMode)
	}
}

func CheckConversationModeRefusedAtSettle(t *testing.T, start LiveClaude) {
	c := start(t)
	c.ControlFile("control-mode-error.json", `"Permission mode is disabled by policy"`)
	c.Busy(true)
	c.Queue("plan", "")
	c.Busy(false)
	c.Wait(t, "deferred refusal", c.PendingFailed)
	row := c.Row()
	mode, failed := row.PendingPermission, row.PermissionFailed
	if mode != "plan" || !failed || row.PermissionMode != "default" {
		t.Fatalf("refused edit: %q %t actual=%q", mode, failed, row.PermissionMode)
	}
}

func CheckConversationFollowUpDoesNotChangeActiveExecution(t *testing.T, start LiveClaude) {
	c := start(t)
	c.PendingApproval(true)
	next := ClaudeExecution{Model: "m2", Effort: "high", UseEffort: true, Fingerprint: "fp-m2", ProcFingerprint: "proc"}
	if err := c.Send(t.Context(), c.Cwd, "queued", "bypassPermissions", "high", next); err != nil {
		t.Fatal(err)
	}
	c.Idle()
	stdin := c.File("stdin.jsonl")
	st := c.State()
	if !c.SameProcess() || strings.Contains(stdin, `"subtype":"set_model"`) || strings.Contains(stdin, `"effortLevel":"high"`) || st.AppMode == "bypassPermissions" || st.AppEffort == "high" || st.Model != "m1" {
		t.Fatalf("active state changed: %s %s %s %s", st.Model, st.AppMode, st.AppEffort, stdin)
	}
	c.PendingApproval(false)
	if err := c.Send(t.Context(), c.Cwd, "next", "", "high", next); err != nil {
		t.Fatal(err)
	}
	c.Idle()
	stdin = c.File("stdin.jsonl")
	if !c.SameProcess() || !strings.Contains(stdin, `"model":"m2"`) || !strings.Contains(stdin, `"effortLevel":"high"`) {
		t.Fatalf("next turn: %s", stdin)
	}
}

// L0 (docs/assistant/execution-spec.md, "Switch levels"): another model on the same process key goes into the running
// Claude Code by set_model, and its effort by apply_flag_settings, with no new process.
func CheckLiveSwitchModelAndEffortInTheRunningProcess(t *testing.T, start LiveClaude) {
	c := start(t)
	cwd := c.Cwd
	if err := c.Send(context.Background(), cwd, "again", "", "", ClaudeExecution{Model: "m2", Effort: "high", UseEffort: true, Fingerprint: "fp-m2", ProcFingerprint: "proc"}); err != nil {
		t.Fatal(err)
	}
	c.Idle()
	if !c.SameProcess() || c.Starts() != 1 {
		t.Fatalf("the model switch restarted the process (%d starts)", c.Starts())
	}
	stdin := c.File("stdin.jsonl")
	if !strings.Contains(stdin, `"subtype":"set_model"`) || !strings.Contains(stdin, `"model":"m2"`) || !strings.Contains(stdin, `"effortLevel":"high"`) {
		t.Fatalf("no live switch requests: %s", stdin)
	}
	model, effort := c.ProcessModel()
	if model != "m2" || effort != "high" {
		t.Fatalf("process records %s/%s", model, effort)
	}
	// The next message on the same choice goes in as it is: nothing is left to switch.
	before := strings.Count(c.File("stdin.jsonl"), "set_model")
	if err := c.Send(context.Background(), cwd, "third", "", "", ClaudeExecution{Model: "m2", Effort: "high", UseEffort: true, Fingerprint: "fp-m2", ProcFingerprint: "proc"}); err != nil {
		t.Fatal(err)
	}
	c.Idle()
	if !c.SameProcess() || strings.Count(c.File("stdin.jsonl"), "set_model") != before {
		t.Fatal("a send on the switched model switched or restarted again")
	}
}

// What is not the turn key restarts as before, and so does a set_model Claude Code refuses (check_rejected).
func CheckLiveSwitchFallsBackToARestart(t *testing.T, start LiveClaude) {
	t.Run("another process key", func(t *testing.T) {
		c := start(t)
		if err := c.Send(context.Background(), c.Cwd, "again", "", "", ClaudeExecution{Model: "m2", Fingerprint: "fp-m2", ProcFingerprint: "other"}); err != nil {
			t.Fatal(err)
		}
		c.Idle()
		if c.SameProcess() || strings.Contains(c.File("stdin.jsonl"), `"subtype":"set_model"`) {
			t.Fatal("a changed process key went in live")
		}
	})
	t.Run("refused set_model", func(t *testing.T) {
		c := start(t)
		if err := os.WriteFile(filepath.Join(c.Dir, "control-model-error.json"), []byte(`"model not changed"`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := c.Send(context.Background(), c.Cwd, "again", "", "", ClaudeExecution{Model: "m2", Fingerprint: "fp-m2", ProcFingerprint: "proc"}); err != nil {
			t.Fatal(err)
		}
		c.Idle()
		if c.SameProcess() || c.Starts() != 2 {
			t.Fatalf("a refused live switch kept the old process (%d starts)", c.Starts())
		}
	})
}
