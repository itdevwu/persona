package models

import "context"

// ContextWindow is the context window, in tokens, of the model e runs, as its channel lists it; 0 when that is unknown.
func (c *Component) ContextWindow(ctx context.Context, e ConversationExecution) int {
	d := c.ExecDecl(ctx)
	spec, ok := d.switchSpec(e)
	if !ok {
		return 0
	}
	m, _, _ := FindModel(d.channelOn(spec.Channel, e.Machine), spec.Model)
	return m.ContextWindow
}
