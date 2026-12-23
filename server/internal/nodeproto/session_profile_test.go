package nodeproto_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

func TestAssistantSystemPromptCapabilityAnnounced(t *testing.T) {
	if !slices.Contains(nodeproto.Announced, nodeproto.AssistantSystemPrompt) {
		t.Fatalf("Announced lacks %q", nodeproto.AssistantSystemPrompt)
	}
}
