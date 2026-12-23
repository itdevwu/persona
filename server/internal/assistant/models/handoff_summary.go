package models

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// handoffSummaryMaxTokens bounds a handoff summary's answer, the model's thinking included.
const handoffSummaryMaxTokens = 2048

// HandoffSummary asks Information processing's model for a summary of input, a conversation as JSON, in language.
func (c *Component) HandoffSummary(ctx context.Context, language, input string) (assistantwire.ModelCompleteResult, error) {
	call, err := CheckModelCall(assistantwire.ModelCompleteParams{System: prompts.RenderSegmentSummary(language),
		Messages: []assistantwire.ModelMessage{{Role: "user", Content: input}}, MaxTokens: handoffSummaryMaxTokens})
	if err != nil {
		return assistantwire.ModelCompleteResult{}, err
	}
	return c.RunModelCall(ctx, "kb", "conversation handoff", "conversation handoff", call)
}
