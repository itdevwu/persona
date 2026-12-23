package logicalhistory

import (
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// LogicalNotTaken reports whether a physical call was definitively refused before the node took the input.
func LogicalNotTaken(err error) bool {
	if err == nil || supervisequeue.RelayInDoubt(err) {
		return false
	}
	switch callerror.Delivered(callerror.WithStartupDelivery(err)) {
	case "none":
		return true
	case "unknown", "yes":
		return false
	}
	if errors.Is(err, apierr.ErrOffline) || errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten) {
		return true
	}
	// Older peers also signal some pre-dispatch refusals by code alone.
	code, _ := supervisequeue.ErrorCode(err)
	return code == proto.CodeNotFound || code == assistantwire.CodeMachineOffline || code == devicewire.CodeNodeReconnecting ||
		slices.Contains(supervisequeue.RelaySetupCodes, code)
}
