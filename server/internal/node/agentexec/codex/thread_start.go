package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
)

type threadDescriptor interface{ CodexThreadID() string }

// ThreadReply is the common settings envelope on thread/start and thread/resume.
// The thread detail differs between consumers; the permission evidence does not.
type ThreadReply[T threadDescriptor] struct{ wire threadWire[T] }

type threadWire[T threadDescriptor] struct {
	policyReply
	Thread      T               `json:"thread"`
	Model       string          `json:"model"`
	Effort      string          `json:"reasoningEffort"`
	ServiceTier json.RawMessage `json:"serviceTier"`
}

func (r *ThreadReply[T]) UnmarshalJSON(raw []byte) error {
	return json.Unmarshal(raw, &r.wire)
}

// OpenAssistantReply only needs the native thread identity and rollout path.
func OpenAssistantReply() *ThreadReply[threadIdentity] { return &ThreadReply[threadIdentity]{} }

type threadIdentity struct {
	ID   string `json:"id"`
	Path string `json:"path"`
}

func (t threadIdentity) CodexThreadID() string { return t.ID }

func (r ThreadReply[T]) Thread() T                       { return r.wire.Thread }
func (r ThreadReply[T]) Model() string                   { return r.wire.Model }
func (r ThreadReply[T]) Effort() string                  { return r.wire.Effort }
func (r ThreadReply[T]) ServiceTier() json.RawMessage    { return r.wire.ServiceTier }
func (r ThreadReply[T]) ApprovalPolicy() json.RawMessage { return r.wire.ApprovalPolicy }
func (r ThreadReply[T]) Sandbox() json.RawMessage        { return r.wire.Sandbox }

// Observe records the start/resume representation, never a rollout default.
func (r ThreadReply[T]) Observe(p *ThreadPermissions) {
	p.observe(r.wire.policyReply, r.wire.Sandbox)
}

func (r ThreadReply[T]) SandboxType() string {
	var sandbox struct{ Type string }
	_ = json.Unmarshal(r.wire.Sandbox, &sandbox)
	return sandbox.Type
}

func (r ThreadReply[T]) CheckBoundary(workspaceRequested bool) error {
	var approval string
	if err := json.Unmarshal(r.wire.ApprovalPolicy, &approval); err != nil || approval != "on-request" {
		return errors.New("Codex did not attest the main conversation's approval policy")
	}
	if workspaceRequested && r.SandboxType() != "workspaceWrite" {
		return errors.New("Codex did not attest the main conversation's workspace sandbox")
	}
	return nil
}

// PrepareSettings verifies a new thread before a terminal can attach to it.
// Unlike a running thread, a paginated bootstrap may require a settings event
// even when the caller did not request an effort override.
func (r ThreadReply[T]) PrepareSettings(ctx context.Context, call ModelCall, want string, materialize bool) (string, error) {
	thread := r.wire.Thread.CodexThreadID()
	effort := r.wire.Effort
	if want != "" {
		var re interface{ RPCCode() int }
		err := call(ctx, "thread/settings/update", settingsUpdate{ThreadID: thread, Effort: want}, nil)
		switch {
		case errors.As(err, &re) && re.RPCCode() == -32601:
			// Older servers can confirm the start configuration in the creation reply,
			// unless paginated bootstrap still requires a settings event before resume.
			if materialize {
				return "", errors.New("app-server lacks thread/settings/update needed to materialize the prepared thread")
			}
		case err == nil || (errors.As(err, &re) && re.RPCCode() == -32602):
			// An acknowledgement has no settings. Read the live thread before opening
			// the pane, including after a rejection that may have partially applied.
			var read struct {
				Thread struct {
					ID     string
					Effort string `json:"reasoningEffort"`
				}
			}
			if err := call(ctx, "thread/read", threadRead{ThreadID: thread}, &read); err != nil || read.Thread.ID != thread {
				return "", errors.New("could not read back the prepared thread after settings update")
			}
			effort = read.Thread.Effort
		default:
			return "", errors.New("thread/settings/update failed: " + err.Error())
		}
		if effort != want {
			return "", fmt.Errorf("thread/settings/update left effort %q, want %q", effort, want)
		}
	} else if materialize {
		// When starting without an explicit effort on a paginated thread whose
		// materialization hit -32601 (list_turns), TUI bootstrap thread/resume also
		// fails with -32601 until a non-empty thread/settings/update writes a
		// thread_settings_applied event. Re-apply the thread's active model (or
		// effort) without overriding configured defaults.
		update := settingsUpdate{ThreadID: thread}
		switch {
		case r.wire.Model != "":
			update.Model = r.wire.Model
		case r.wire.Effort != "":
			update.Effort = r.wire.Effort
		default:
			return "", errors.New("prepared paginated thread has no model or effort to materialize settings")
		}
		if err := call(ctx, "thread/settings/update", update, nil); err != nil {
			return "", errors.New("materializing prepared thread settings failed: " + err.Error())
		}
	}
	return effort, nil
}

type collaborationMode struct {
	Mode     string `json:"mode"`
	Settings struct {
		Model  string `json:"model"`
		Effort string `json:"reasoning_effort,omitempty"`
	} `json:"settings"`
}

// ContinuePlan switches collaboration mode on the current thread. Do not carry
// a stale effort to a model that no longer advertises it or widen approvals
// when leaving a read-only plan.
func ContinuePlan(model, effort string, levels []string, after string, leavingPlan bool) (collaborationMode, Turn) {
	if len(levels) == 0 || effort != "" && !slices.Contains(levels, effort) {
		effort = ""
	}
	collaboration := collaborationMode{Mode: "default"}
	collaboration.Settings.Model = model
	collaboration.Settings.Effort = effort
	var turn Turn
	if leavingPlan || after != proto.ModeDefault {
		turn = PolicyFor(after).Turn("")
		if leavingPlan && (after == proto.ModeDefault || after == "acceptEdits") {
			turn.approval = "on-request"
		}
	}
	return collaboration, turn
}
