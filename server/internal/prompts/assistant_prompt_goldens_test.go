package prompts

import (
	"path/filepath"
	"testing"
)

// These prompts' goldens stay with the assistant's prompt goldens (server/internal/assistant/testdata/prompts); the
// tests that only render them live here, with the prompts they render.

// assistantGolden compares got with the assistant's prompt golden name (UPDATE_GOLDEN=1 writes it).
func assistantGolden(t *testing.T, name, got string) {
	t.Helper()
	assertGoldenFile(t, filepath.Join("..", "assistant", "testdata", "prompts", name+".golden"), got)
}

func TestOutboundPrivacyPrompt(t *testing.T) {
	assistantGolden(t, "info_tag.outbound", RenderInfoTag(InfoTag{Outbound: true}))
}

func TestGoldenRouteAgent(t *testing.T) {
	assistantGolden(t, "route_agent", RenderRouteAgent())
}

func TestGoldenToolLoop(t *testing.T) {
	assistantGolden(t, "agent_tool_loop.system", RenderJSONOnly(RenderAgentToolLoop()))
}

func TestGoldenAgentLimitContinue(t *testing.T) {
	assistantGolden(t, "agent_limit_continue", RenderAgentLimitContinue(""))
}

func TestGoldenSupervisionInstructions(t *testing.T) {
	assistantGolden(t, "supervision_instructions", RenderSupervisionInstructions())
}

func TestGoldenTaskHandoff(t *testing.T) {
	assistantGolden(t, "task_handoff", RenderTaskHandoff(TaskHandoff{MCP: true}))
}

// The sorting prompt (#13502), byte for byte. The sorting call that sends it, with the note as data in the user
// message, is captures' TestCaptureSortCall.
func TestCaptureSortPrompt(t *testing.T) {
	assistantGolden(t, "capture_sort", RenderCaptureSort())
}

func TestGoldenAuthRelayed(t *testing.T) {
	assistantGolden(t, "agent_auth_relayed", RenderAgentAuthRelayed(AgentAuthRelayed{App: "示例 CLI"}))
	assistantGolden(t, "agent_auth_relayed.no_app", RenderAgentAuthRelayed(AgentAuthRelayed{}))
}
