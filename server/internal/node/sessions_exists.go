package node

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

const sessionProbeInventoryMaxAge = sessionexec.SessionProbeInventoryMaxAge

func init() {
	nodeRPC(devicewire.MethodSessionsExists, (*Node).sessionsExists)
}

func (n *Node) sessionsExists(ctx context.Context, p devicewire.SessionsExistsParams) (devicewire.SessionsExistsReply, error) {
	var none devicewire.SessionsExistsReply
	if p.SessionID == "" {
		return none, errors.New("sessions.exists: session_id is required")
	}
	if err := ctx.Err(); err != nil {
		return none, err
	}
	n.mu.Lock()
	list, at := n.sessionProbeList, n.sessionProbeAt
	n.mu.Unlock()
	if !sessionexec.FreshProbeInventory(at, time.Now()) {
		return none, errors.New("sessions.exists: fresh session inventory unavailable")
	}
	if sessionexec.InventoryContains(list, string(p.SessionID)) {
		return devicewire.SessionsExistsReply{Exists: true}, nil
	}
	if err := ctx.Err(); err != nil {
		return none, err
	}
	return devicewire.SessionsExistsReply{Exists: false}, nil
}
