package larkxdm

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Why a visitor's start was refused, as the visitor is told in their chat: the keys of its texts. The refusal's own
// message names computers and errors, which are the owner's.
const (
	refusedOwnership = "assistant-feishu.larkx_dm_start_refused_ownership" // whose conversation it is cannot be read
	refusedSessions  = "assistant-feishu.larkx_dm_start_refused_sessions"  // the sessions already there cannot be read
	refusedRecord    = "assistant-feishu.larkx_dm_start_refused_record"    // its record cannot be saved
	refusedAnswer    = "assistant-feishu.larkx_dm_start_refused_answer"    // its answer named a session it may not have
	refusedOutdated  = "assistant-feishu.larkx_dm_start_refused_outdated"  // its computer's Persona needs an update
)

// refusedStart is err, a start refused for why (one of the keys above).
type refusedStart struct {
	err error
	why string
}

func (r refusedStart) Error() string { return r.err.Error() }
func (r refusedStart) Unwrap() error { return r.err }

// refusedFor is refused, with why as its visitor is told.
func refusedFor(why, format string, a ...any) error {
	return refusedStart{refused(format, a...), why}
}

// Unrecorded is err as the refusal of a visitor's start whose origin could not be noted.
func Unrecorded(err error) error { return refusedStart{err, refusedRecord} }

// whyRefused is the reason err, a visitor's start's or message's, is refused for, as its visitor is told ("" none): a
// refusedStart's own, or that of a refusal known by its code (ErrOwnershipUnavailable, a computer's too old Persona).
func whyRefused(err error) string {
	var r refusedStart
	var re *rpc.Error
	switch {
	case errors.As(err, &r):
		return r.why
	case !errors.As(err, &re):
	case re.Code == ErrOwnershipUnavailable.Code:
		return refusedOwnership
	case re.Code == proto.CodeNodeOutdated:
		return refusedOutdated
	}
	return ""
}

// toldVisitor is err, a full session's start's or message's, as the extension manager hands it to the chat's extension:
// a refusal (whyRefused) under CodeGuestStartRefused, its message the reason to show the visitor in the owner's
// language. Any other error stays as it is, and so does one in shadow mode, where nothing is sent to the visitor.
func toldVisitor(ctx context.Context, h Host, turn assistantwire.LarkxDMGuestTurn, err error) error {
	why := whyRefused(err)
	if !turn.FullSession || turn.Mode == "shadow" || why == "" {
		return err
	}
	h.Logf("larkx dm: a visitor's full session was refused: %v", err)
	return &rpc.Error{Code: assistantwire.CodeGuestStartRefused, Message: i18n.T(h.Lang(ctx), why)}
}
