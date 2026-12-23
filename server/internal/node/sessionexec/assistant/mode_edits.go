package assistant

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A queued edit belongs to the conversation, not to the process that was
// answering when it arrived. In particular, reconnects keep the same book.
type modeEdit struct {
	mode, effort string
	failed       bool
}

// PendingModes reads an immutable snapshot, including during a control ACK.
func (s *Sessions) PendingModes(id string) (mode, effort string, failed bool) {
	v, _ := s.edits.Load(id)
	e, _ := v.(modeEdit)
	return e.mode, e.effort, e.failed
}

// RememberModes replaces the pending snapshot under the session write reservation.
func (s *Sessions) RememberModes(id, mode, effort string, failed bool) {
	if mode == "" && effort == "" {
		s.edits.Delete(id)
		return
	}
	s.edits.Store(id, modeEdit{mode, effort, failed})
}

// ModeEditor supplies the live runtime and the session audit sink. Calls to
// ApplyConversationEdit are serialized with sends, including control replies.
type ModeEditor interface {
	EditAgent(context.Context, string) string
	ApplyConversationEdit(ctx context.Context, id, mode, effort string) (string, error)
	ReportModeRestart(id, mode, outcome, reason string)
	NotifySessions()
}

// EditConversationModes shares the write reservation with assistantSend, so a
// send cannot observe a half-merged edit or overtake a control acknowledgement.
func (s *Sessions) EditConversationModes(ctx context.Context, editor ModeEditor, id, mode, effort string) (string, error) {
	release, err := s.Execution().Writes().Enter(ctx, id)
	if err != nil {
		return "", err
	}
	defer release()
	agent := editor.EditAgent(ctx, id)
	if agent != "codex" && agent != "claude" {
		return "", nil
	}
	oldMode, oldEffort, failed := s.PendingModes(id)
	if !failed {
		mode, effort = cmp.Or(mode, oldMode), cmp.Or(effort, oldEffort)
	}
	kind, err := editor.ApplyConversationEdit(ctx, id, mode, effort)
	if err != nil {
		return "", err
	}
	if oldMode != "" && !failed && oldMode != mode {
		editor.ReportModeRestart(id, oldMode, proto.ModeRestartDropped, proto.ModeRestartReasonReplaced)
	}
	if kind == "queued" {
		s.RememberModes(id, mode, effort, false)
	} else {
		s.RememberModes(id, "", "", false)
		if oldMode != "" && !failed && oldMode == mode {
			editor.ReportModeRestart(id, mode, proto.ModeRestartDone, "")
		}
	}
	editor.NotifySessions()
	return kind, nil
}

// FlushConversationEdit runs on a settled round or just before resolving the
// next send. A refused edit is not retried on every subsequent message.
func (s *Sessions) FlushConversationEdit(ctx context.Context, editor ModeEditor, id string) error {
	mode, effort, failed := s.PendingModes(id)
	if failed || mode == "" && effort == "" {
		return nil
	}
	kind, err := editor.ApplyConversationEdit(ctx, id, mode, effort)
	if kind == "queued" {
		return nil
	}
	if err != nil {
		s.RememberModes(id, mode, effort, true)
		if mode != "" {
			editor.ReportModeRestart(id, mode, proto.ModeRestartFailed, proto.ModeRestartReasonStartFailed)
		}
	} else {
		s.RememberModes(id, "", "", false)
		if mode != "" {
			editor.ReportModeRestart(id, mode, proto.ModeRestartDone, "")
		}
	}
	editor.NotifySessions()
	return err
}

// SettleConversationEdit tries to drain a pending edit after a round ends.
func (s *Sessions) SettleConversationEdit(editor ModeEditor, id string, retry func()) error {
	mode, effort, failed := s.PendingModes(id)
	if failed || mode == "" && effort == "" {
		return nil
	}
	release, ok := s.Execution().Writes().TryTake(id)
	if !ok {
		retry()
		return nil
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return s.FlushConversationEdit(ctx, editor, id)
}

// EditRuntime binds one process for the duration of an edit. The caller holds
// the settings lock and has checked the request against the session's policy.
type EditRuntime interface {
	EditBlocked(id string) bool
	RetryEdit()
	ApplyCodexPick(ctx context.Context, id, mode, effort string) error
	LiveAgent() string
	EditNeedsRestart(mode, effort string) bool
	ApplyLive(ctx context.Context, mode, effort string) error
	StopIdle(id string) bool
	ModesOf(id string) (string, string)
	PreservePlanThen(id, prevMode, newMode string)
	NoteModes(id, mode, effort string)
	PersistModesWithModelEffort(id, cwd, mode, effort string, explicit bool)
	SetAutoDegraded(id string, degraded bool)
	RecordEffort(effort string)
}

// ApplyAtBoundary serializes with process start and recovery. An edit that
// cannot take effect yet must not change the mode used by a pending approval.
func (s *Sessions) ApplyAtBoundary(ctx context.Context, r EditRuntime, id, mode, effort string, codex bool) (string, error) {
	unlock, ok := s.Life().TryTake(id)
	if ok {
		defer unlock()
	}
	if !ok || r.EditBlocked(id) {
		r.RetryEdit()
		return "queued", nil
	}
	if codex {
		if err := r.ApplyCodexPick(ctx, id, mode, effort); err != nil {
			return "", err
		}
	}
	prev, _ := r.ModesOf(id)
	if r.LiveAgent() == "claude" {
		if !r.EditNeedsRestart(mode, effort) {
			r.PreservePlanThen(id, prev, mode)
			return "now", r.ApplyLive(ctx, mode, effort)
		}
		if !r.StopIdle(id) {
			r.RetryEdit()
			return "queued", nil
		}
	}
	r.PreservePlanThen(id, prev, mode)
	r.NoteModes(id, mode, effort)
	r.PersistModesWithModelEffort(id, "", mode, effort, true)
	if mode != "" {
		r.SetAutoDegraded(id, false)
	}
	if effort != "" && r.LiveAgent() == "codex" {
		r.RecordEffort(effort)
	}
	return "resume", nil
}
