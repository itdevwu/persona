package meetingbook

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// MeetingTurnToolRefusal is the writer-independent meeting turn policy. The caller supplies the authoritative resident
// turn-running observation; no recording Layer or candidate process health takes part in this decision.
func MeetingTurnToolRefusal(running bool, readErr error, name string, lang i18n.Lang) (proto.ToolResult, bool) {
	if readErr != nil {
		return proto.TextResult("tool unavailable for the moment: "+name, true), true
	}
	if !running || meetingTurnReadTool(name) {
		return proto.ToolResult{}, false
	}
	return proto.TextResult(i18n.T(lang, "assistant-meeting_feed.tool_needs_user", i18n.Args{"tool": name}), true), true
}

func meetingTurnReadTool(name string) bool {
	switch name {
	case "kb_search", "kb_list", "kb_get", "task_list", "task_get", "todo_list", "todo_get",
		"todo_repositories_get", "agents_list", "agent_read", "conversations_list", "conversation_read",
		"machines_list", "list_followups":
		return true
	default:
		return false
	}
}

// CandidateRoomSendError keeps sends fail-closed while the selected candidate is not ready. A ready candidate owns
// the detailed active/ended room decision; an unknown ordinary session is not a recording room and is allowed.
func CandidateRoomSendError(ctx context.Context, rooms Port, ready bool, machine, session string, lang i18n.Lang) error {
	if ready {
		return nil
	}
	_, found, err := rooms.RoomOf(ctx, machine, session)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	return errors.New(i18n.T(lang, "assistant-space_recordings.unavailable"))
}
