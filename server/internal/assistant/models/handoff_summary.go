package models

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// HandoffSummary asks Information processing's model, without thinking, for a summary of input, a conversation as JSON,
// in language. It keeps the default output budget for providers that cannot turn thinking off.
func (c *Component) HandoffSummary(ctx context.Context, language, input string) (assistantwire.ModelCompleteResult, error) {
	call, err := CheckModelCall(assistantwire.ModelCompleteParams{System: prompts.RenderSegmentSummary(language),
		Messages: []assistantwire.ModelMessage{{Role: "user", Content: input}}})
	if err != nil {
		return assistantwire.ModelCompleteResult{}, err
	}
	return c.RunModelCall(ctx, "kb", "conversation handoff", "conversation handoff", call.WithoutThinking())
}
