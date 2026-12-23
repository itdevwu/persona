//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAsideInheritsSourceVisibility(t *testing.T) {
	s, _ := asideService(t)
	policy := &assistantwire.ToolVisibilityPolicies{Sessions: []assistantwire.SessionToolVisibility{{
		AgentRef: assistantwire.SessionToolVisibility{}.AgentRef,
	}}}
	policy.Sessions[0].Machine = "server"
	policy.Sessions[0].Session = "main1"
	policy.Sessions[0].Denylist = []string{"agent_start", "kb_update"}
	s.toolVisibility.current.Store(policy)
	for _, id := range []string{"main1", "side1"} {
		tools := s.sessionMCPToolsSince(t.Context(), "server", id, true, false, "")
		for _, tool := range tools["tools"].([]proto.Tool) {
			if slices.Contains(policy.Sessions[0].Denylist, tool.Name) {
				t.Fatalf("%s discovered denied tool %s", id, tool.Name)
			}
		}
		res := s.mcpCall(t.Context(), "server", id, "kb_update", json.RawMessage(`{"path":"test","text":"no"}`), true)
		if !res.IsError {
			t.Fatalf("%s bypassed the source's tool restriction", id)
		}
	}
}
