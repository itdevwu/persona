package mcpdiscovery

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDiscoverAllowsNonPageRoutineAttestationAndFailsClosedOnAmbiguousStart(t *testing.T) {
	tools := []proto.Tool{
		{Name: "kb_search", Description: "search knowledge", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "kb_get", Description: "read note", InputSchema: json.RawMessage(`{"type":"object"}`)},
	}

	t.Run("non_page_routine_returns_regular_tool_catalog", func(t *testing.T) {
		h := newFakeHost([]string{"c1"}, []assistantwire.ToolVisibilityDecision{open}, tools)
		ctx := sessionauth.WithPageRoutineAttestation(t.Context(), true, "rt_non_page")

		out := New(h).Discover(ctx, "node-a", "sess-fresh-routine", true, false, "")
		if out["error"] != nil {
			t.Fatalf("unexpected discovery error for non-page routine: %+v", out)
		}
		gotTools, ok := out["tools"].([]proto.Tool)
		if !ok || len(gotTools) != len(tools) {
			t.Fatalf("tools = %#v, want %d regular tools", out["tools"], len(tools))
		}
	})

	t.Run("ambiguous_start_for_attested_page_or_unknown_routine_fails_closed", func(t *testing.T) {
		h := newFakeHost([]string{"c1"}, []assistantwire.ToolVisibilityDecision{open}, tools)
		h.toolsErr = sessionauth.PageRoutineUnavailable("ambiguous_start", errors.New("page routine startup identity is unavailable"))
		ctx := sessionauth.WithPageRoutineAttestation(t.Context(), true, "rt_page_or_unknown")

		out := New(h).Discover(ctx, "node-a", "sess-ambiguous", true, false, "")
		same(t, "answer", out, map[string]any{"error": "page routine startup identity is unavailable"})
	})
}
