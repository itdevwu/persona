package codexapptest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/proto"
)

// AssistantSettings drives the actual Assistant process and captures the
// app-server traffic. Setup is repeated for each unproven-policy subtest.
type AssistantSettings struct {
	Sandbox       func(string, string) map[string]any
	ThreadID      string
	Results       map[string]any
	Reject        func(string, string)
	Updates       func()
	Start         func() error
	Register      func(string)
	SelectModel   func(string, string, string, map[string][]string)
	SwitchModel   func(string)
	Readonly      func()
	AwaitApproval func()
	EndApproval   func() (string, int, string)
	SetModes      func(context.Context, string, string, string) error
	Mode          func(string) string
	Code          func(error) string
	Rows          func() []proto.Session
	Deliver       func(string) error
	Sent          func(string) []json.RawMessage
}

func CheckAssistantValidateEffectiveTurn(t *testing.T, setup func(*testing.T) AssistantSettings) {
	h := setup(t)
	h.SelectModel("selected", "low", "prior", map[string][]string{"selected": {"low", "high"}, "prior": {"minimal"}})
	h.Register(proto.ModeDefault)
	if err := h.SetModes(t.Context(), h.ThreadID, proto.ModeBypass, "minimal"); err == nil {
		t.Fatal("accepted another model's effort")
	}
	if got := h.Mode(h.ThreadID); got != proto.ModeDefault {
		t.Fatalf("invalid combination changed permissions: %s", got)
	}
	for i, mode := range []string{proto.ModeBypass, proto.ModeDefault} {
		if err := h.SetModes(t.Context(), h.ThreadID, mode, "high"); err != nil {
			t.Fatal(err)
		}
		if err := h.Deliver("next"); err != nil {
			t.Fatal(err)
		}
		turns := h.Sent("turn/start")
		if len(turns) != i+1 {
			t.Fatalf("turns: %d", len(turns))
		}
		var turn struct {
			ThreadID, ApprovalPolicy, Model, Effort string
			SandboxPolicy                           struct{ Type string }
		}
		if err := json.Unmarshal(turns[i], &turn); err != nil {
			t.Fatal(err)
		}
		approval, kind := codex.TurnPolicy(mode)
		if turn.ThreadID != h.ThreadID || turn.Model != "selected" || turn.Effort != "high" || turn.ApprovalPolicy != approval || turn.SandboxPolicy.Type != kind {
			t.Fatalf("wrong effective turn: %+v", turn)
		}
	}
	h.SwitchModel("prior")
	if err := h.Deliver("invalid"); err == nil || len(h.Sent("turn/start")) != 2 {
		t.Fatal("stale effort applied after model change")
	}
	h.Readonly()
	if err := h.SetModes(t.Context(), h.ThreadID, proto.ModeBypass, ""); err == nil {
		t.Fatal("read-only dispatch was elevated")
	}
}

func CheckAssistantPermissionWhileAwaitingApproval(t *testing.T, setup func(*testing.T) AssistantSettings) {
	h := setup(t)
	workspace := h.Sandbox("auto", t.TempDir())
	workspace["excludeSlashTmp"], workspace["excludeTmpdirEnvVar"] = true, true
	h.Results["thread/start"] = map[string]any{"thread": map[string]any{"id": h.ThreadID}, "model": "example", "approvalPolicy": "on-request", "approvalsReviewer": "user", "sandbox": workspace}
	h.Results["thread/queue/add"] = map[string]any{"queuedSubmission": map[string]any{"id": "queued"}}
	h.Updates()
	if err := h.Start(); err != nil {
		t.Fatal(err)
	}
	h.Register(proto.ModeDefault)
	h.AwaitApproval()
	for _, mode := range []string{proto.ModeBypass, proto.ModeDefault} {
		if err := h.SetModes(t.Context(), h.ThreadID, mode, "high"); err != nil {
			t.Fatal(err)
		}
		rows := h.Rows()
		if len(rows) != 1 || rows[0].Capabilities == nil || !rows[0].Capabilities.PermissionModes.Has(mode) || rows[0].PermissionMode != mode {
			t.Fatalf("missing native assistant mode: %+v", rows)
		}
	}
	if err := h.Deliver("queued follow-up"); err != nil {
		t.Fatal(err)
	}
	queued := h.Sent("thread/queue/add")
	var submission map[string]any
	if len(queued) != 1 || json.Unmarshal(queued[0], &submission) != nil || submission["threadId"] != h.ThreadID || submission["approvalPolicy"] != nil || submission["sandboxPolicy"] != nil {
		t.Fatal("follow-up must use the same thread queue without overriding its settings")
	}
	if len(h.Sent("thread/settings/update")) != 3 || len(h.Sent("turn/start"))+len(h.Sent("turn/steer"))+len(h.Sent("turn/interrupt")) != 0 {
		t.Fatal("changes did not stay on the thread settings channel")
	}
	if turn, asks, mode := h.EndApproval(); turn != "existing" || asks != 1 || mode != proto.ModeDefault {
		t.Error("approval, turn, or restored policy lost")
	}
	if err := h.Deliver("next"); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"thread/settings/update", "turn/start"} {
		calls := h.Sent(method)
		var params struct {
			ApprovalPolicy, Effort string
			SandboxPolicy          json.RawMessage
		}
		if len(calls) == 0 || json.Unmarshal(calls[len(calls)-1], &params) != nil {
			t.Fatal(method)
		}
		want, _ := json.Marshal(workspace)
		if params.ApprovalPolicy != "on-request" || params.Effort != "high" || string(params.SandboxPolicy) != string(want) {
			t.Fatalf("%s did not preserve workspace: %+v", method, params)
		}
	}
}

func CheckAssistantPermissionUnproven(t *testing.T, setup func(*testing.T) AssistantSettings) {
	for _, kind := range []string{"missing", "incomplete", "reviewer", "profile", "managed", "readOnly", "unsupported", "null probe", "nonempty probe", "missing requirements"} {
		t.Run(kind, func(t *testing.T) {
			h := setup(t)
			reply := map[string]any{"thread": map[string]any{"id": h.ThreadID}, "approvalPolicy": "on-request", "approvalsReviewer": "user", "sandbox": h.Sandbox("auto", "")}
			h.Results["configRequirements/read"] = map[string]any{"requirements": nil}
			switch kind {
			case "unsupported":
				h.Reject("thread/settings/update", "unsupported")
			case "null probe":
				h.Results["thread/settings/update"] = nil
			case "nonempty probe":
				h.Results["thread/settings/update"] = map[string]any{"unexpected": nil}
			case "missing requirements":
				h.Results["configRequirements/read"] = map[string]any{}
			case "missing":
				delete(reply, "sandbox")
			case "incomplete":
				reply["sandbox"] = map[string]any{"type": "workspaceWrite"}
			case "reviewer":
				delete(reply, "approvalsReviewer")
			case "profile":
				reply["activePermissionProfile"] = map[string]any{"id": "custom"}
			case "managed":
				h.Results["configRequirements/read"] = map[string]any{"requirements": map[string]any{}}
			case "readOnly":
				reply["sandbox"] = h.Sandbox(proto.ModePlan, "")
			}
			h.Results["thread/start"] = reply
			if err := h.Start(); err != nil {
				t.Fatal(err)
			}
			h.Register("")
			if err := h.SetModes(t.Context(), h.ThreadID, proto.ModeBypass, ""); h.Code(err) != proto.CodeModesUnsupported || h.Mode(h.ThreadID) != "" {
				t.Fatalf("unproven permission: %v", err)
			}
			for _, call := range h.Sent("thread/settings/update") {
				var params map[string]any
				if json.Unmarshal(call, &params) != nil || len(params) != 1 || params["threadId"] != h.ThreadID {
					t.Fatal("modified an unsupported thread")
				}
			}
		})
	}
}
