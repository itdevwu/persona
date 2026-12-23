package logicalhistory

import (
	"cmp"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// HandoffExecution is the launcher and model a logical conversation's previous segment ran, for the next segment's
// handoff.
func HandoffExecution(row proto.Session, c *db.LogicalConversation, items []proto.Item) (string, string) {
	prev := models.ExecutionNow(c.MachineID, row, c)
	return strings.TrimSpace(prev.Launcher), cmp.Or(strings.TrimSpace(prev.Model), strings.TrimSpace(row.Model), segmentrotate.LastAssistantModel(items))
}
