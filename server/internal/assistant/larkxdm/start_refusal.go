package larkxdm

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// startRefusal is why a visitor's start was refused, as the visitor is told in their chat: the key of its text. The
// refusal's own message names computers and errors, which are the owner's.
type startRefusal string

const (
	refusedOwnership startRefusal = "assistant-feishu.larkx_dm_start_refused_ownership" // whose conversation it is cannot be read
	refusedSessions  startRefusal = "assistant-feishu.larkx_dm_start_refused_sessions"  // the sessions already there cannot be read
	refusedRecord    startRefusal = "assistant-feishu.larkx_dm_start_refused_record"    // its record cannot be saved
	refusedAnswer    startRefusal = "assistant-feishu.larkx_dm_start_refused_answer"    // its answer named a session it may not have
)

// refusedStart is err, a start refused for why.
type refusedStart struct {
	err error
	why startRefusal
}

func (r refusedStart) Error() string { return r.err.Error() }
func (r refusedStart) Unwrap() error { return r.err }

// refusedFor is refused, with why as its visitor is told.
func refusedFor(why startRefusal, format string, a ...any) error {
	return refusedStart{refused(format, a...), why}
}

// Unrecorded is err as the refusal of a visitor's start whose origin could not be noted.
func Unrecorded(err error) error { return refusedStart{err, refusedRecord} }

// toldVisitor is err, a full session's start's, as the extension manager hands it to the chat's extension: a refusal
// (refusedStart) under CodeGuestStartRefused, its message the reason to show the visitor in the owner's language. Any
// other error stays as it is, and so does one in shadow mode, where nothing is sent to the visitor.
func toldVisitor(ctx context.Context, h Host, turn assistantwire.LarkxDMGuestTurn, err error) error {
	var r refusedStart
	if !turn.FullSession || turn.Mode == "shadow" || !errors.As(err, &r) {
		return err
	}
	h.Logf("larkx dm: a visitor's full session was not started: %v", err)
	return &rpc.Error{Code: assistantwire.CodeGuestStartRefused, Message: i18n.T(h.Lang(ctx), string(r.why))}
}
