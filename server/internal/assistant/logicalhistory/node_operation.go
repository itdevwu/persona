package logicalhistory

import "github.com/nwverse/persona/server/internal/db"

// LogicalNodeOperation derives the deterministic node operation name for a logical conversation and operation.
func LogicalNodeOperation(c *db.LogicalConversation, operation string) string {
	return logicalNodeOperation(c, operation)
}
