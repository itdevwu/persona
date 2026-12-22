package models

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A group's own model leaves nothing of the orchestrator it replaces, as the start does: a later change of that one is
// no change for the group, so its conversation is not retired for it.
func TestGroupGuestModelDropsTheReplacedOrchestrator(t *testing.T) {
	base := assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-pro-orchestrator", Orchestrator: proto.OrchestratorConfig{Planner: "gemini-planner"}}
	if got := pickedBinding(base, assistantwire.FeishuModelOverride{Model: "gemini-flash"}); !got.Orchestrator.Empty() || got.Model != "gemini-flash" {
		t.Errorf("another model kept %+v", got)
	}
	if got := pickedBinding(base, assistantwire.FeishuModelOverride{Effort: "high"}); got.Orchestrator.Planner != "gemini-planner" {
		t.Errorf("an effort alone dropped the planner: %+v", got)
	}
}
