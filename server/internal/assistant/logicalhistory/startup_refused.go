package logicalhistory

import (
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/undeliveredbg"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// StartupRefused reports whether an engine refused an input before it started: that takes both a startup refusal code
// and an explicit non-delivery.
func StartupRefused(err error) bool {
	if callerror.Delivered(err) != "none" {
		return false
	}
	code, _ := supervisequeue.ErrorCode(err)
	switch code {
	case assistantwire.CodeAssistantStartFailed, assistantwire.CodeCodexWriterBusy, proto.CodeClaudeMissing, proto.CodeLauncherMissing:
		return true
	case assistantwire.CodeConversationBusy:
		reason := undeliveredbg.ErrReason(err)
		return reason == "runner_still_running" || reason == "runner_retire_timeout"
	default:
		return false
	}
}
