package reconcile_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func conversationContentEvent(kind string) bool {
	return reconcile.ConversationContentEvent(kind)
}

func TestConversationTopicsInvalidationIsConversationContent(t *testing.T) {
	if !conversationContentEvent(string(assistantwire.ConversationTopicsChanged)) {
		t.Fatal("a deleted conversation could replay its review invalidation")
	}
}
