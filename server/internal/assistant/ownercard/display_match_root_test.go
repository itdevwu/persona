package ownercard_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistant/settings"
)

func TestOwnerChangeMatchesChecksExactDigest(t *testing.T) {
	item := ownercard.ActionItem{
		Display:       "clipped summary",
		DisplayDigest: settings.ProposalDigest("assistant.notes", "set", "before-v1", "after-v1"),
	}
	var revision *int64
	if !ownercard.DisplayMatches(item, "clipped summary", item.DisplayDigest, revision) {
		t.Fatal("expected matching display and digest to pass")
	}
	if ownercard.DisplayMatches(item, "clipped summary", settings.ProposalDigest("assistant.notes", "set", "before-v2", "after-v1"), revision) {
		t.Fatal("expected mismatched digest to fail even when clipped display matches")
	}
}
