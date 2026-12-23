package views_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTimelineHighlightsDensityShortConversationKeepsAtLeastOne(t *testing.T) {
	// Short conversation (<10 turns): keeps at least 1 decision/conclusion turn, exempting stars and needs_you.
	t.Run("short_conversation_keeps_at_least_one", func(t *testing.T) {
		shortInputs := []proto.UserInputPosition{
			{ID: "s1#0", Seq: 1, Marks: []string{proto.MarkStarred}},
			{ID: "s2#0", Seq: 3, Marks: []string{proto.MarkConclusion}},
			{ID: "s3#0", Seq: 5, Marks: []string{proto.MarkDecision}},
			{ID: "s4#0", Seq: 7, Marks: []string{proto.MarkNeedsYou}},
		}
		views.CapTimelineImportanceDensity(shortInputs, nil)
		if !slices.Equal(shortInputs[0].Marks, []string{proto.MarkStarred}) {
			t.Fatalf("star lost on short chat: %v", shortInputs[0].Marks)
		}
		if len(shortInputs[1].Marks) != 0 {
			t.Fatalf("lower-priority conclusion should be capped on 4-turn chat: %v", shortInputs[1].Marks)
		}
		if !slices.Equal(shortInputs[2].Marks, []string{proto.MarkDecision}) {
			t.Fatalf("short chat must keep at least 1 decision/conclusion turn: %v", shortInputs[2].Marks)
		}
		if !slices.Equal(shortInputs[3].Marks, []string{proto.MarkNeedsYou}) {
			t.Fatalf("needs_you lost on short chat: %v", shortInputs[3].Marks)
		}
	})
}
