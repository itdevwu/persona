package logicalhistory

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
)

// SwitchTail asks for a proven physical end of source, lc's active segment, for the switch that freezes it. A reserved
// empty session can lack a transcript.
func (c *Component) SwitchTail(ctx context.Context, lc *db.LogicalConversation, source logwire.Segment) (int, error) {
	var tail durablehistory.Page
	err := c.PhysicalCall(ctx, source.MachineID, assistantwire.DeviceSessionItems, map[string]any{"session_id": source.SessionID, "limit": 1, "lazy_images": true}, &tail)
	switch {
	case err == nil && tail.ToSeq != nil && !tail.MoreAfter:
		return *tail.ToSeq, nil
	case c.IsZeroTurnEmptyTail(ctx, lc, source, tail, err):
		return 0, nil
	case err != nil:
		return 0, err
	}
	return 0, c.host.Refusal(ctx, "missing_generation")
}

// IsZeroTurnEmptyTail reports whether source, prepared by a switch and without a turn yet, answered a read of its end
// with an empty page or with no transcript.
func (c *Component) IsZeroTurnEmptyTail(ctx context.Context, lc *db.LogicalConversation, source logwire.Segment, tail durablehistory.Page, err error) bool {
	emptyPage := err == nil && (tail.ToSeq == nil || *tail.ToSeq == 0) && len(tail.Items) == 0
	missingTranscript := err != nil && IsMissingTranscriptErr(err)
	return (emptyPage || missingTranscript) && c.IsZeroTurnPreparedSegment(ctx, lc, source)
}
