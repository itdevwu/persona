package hub

import (
	"encoding/json"
	"encoding/json/jsontext"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (c *busConn) listEpoch() *byte {
	if c == nil {
		return nil
	}
	return c.fleetListEpoch.Load()
}

func (h *Hub) busFleetSessions(c *busConn, params json.RawMessage) {
	p, rows, err := sessioncache.DecodeFleetList(params)
	m := h.localMachine(string(p.MachineID))
	if m == nil {
		return
	}
	m.fleetListMu.Lock()
	defer m.fleetListMu.Unlock()
	epoch := c.listEpoch()
	if !h.fleetListOwner(c, m, epoch) {
		return
	}
	if err != nil || !h.takeBusFleetSessions(c, m, epoch, p, rows, nil, 0) {
		m.fleetList.Unknown()
		h.reported.told.Untell(toldHost{h}, m.cfg.ID)
	}
}

func (h *Hub) busFleetSessionsPatch(c *busConn, params json.RawMessage) {
	var patch assistantwire.FleetSessionsPatch
	err := json.Unmarshal(params, &patch)
	m := h.localMachine(string(patch.MachineID))
	if m == nil {
		return
	}
	m.fleetListMu.Lock()
	defer m.fleetListMu.Unlock()
	epoch := c.listEpoch()
	if !h.fleetListOwner(c, m, epoch) {
		return
	}
	base := &m.fleetList
	if base.Asked(epoch) {
		return // wait for the whole list already requested
	}
	if err == nil && base.Retold(epoch, patch) {
		h.reported.told.Take(toldHost{h}, m.cfg.ID, c.managerID(), epoch, *patch.TodosTold)()
		return
	}
	if err == nil {
		if full, order, patches := base.Apply(epoch, patch, h.busMaxMessage()-assistantwire.FleetSessionsEnvelopeBytes); full != nil {
			p, rows, err := sessioncache.DecodeFleetList(full)
			if err == nil && rows != nil && h.takeBusFleetSessions(c, m, epoch, p, rows, order, patches) {
				return
			}
		}
	}
	base.Lost(epoch, c != nil && c.peer != nil &&
		c.peer.Notify(assistantwire.EventFleetSessionsResync, assistantwire.FleetSessionsResync{MachineID: patch.MachineID}) == nil)
	h.reported.told.Untell(toldHost{h}, m.cfg.ID)
}

func (h *Hub) fleetListOwner(c *busConn, m *Machine, epoch *byte) bool {
	// An event may have waited for the machine lock after busEvent checked the connection.
	return (epoch == nil || h.busCurrent(c)) && h.ownsMachine(c, m.cfg.ID) == nil
}

// takeBusFleetSessions decodes and takes a whole or rebuilt list. A patch's expected order also validates each
// row's identity before anything is published. A whole list keeps the legacy decoder's acceptance rules.
func (h *Hub) takeBusFleetSessions(c *busConn, m *Machine, epoch *byte, p assistantwire.FleetSessions, rows []jsontext.Value, order []wireids.SessionID, patches int) bool {
	var raws []string
	if rows != nil {
		var err error
		p.Sessions, raws, err = m.lists.Decode(rows)
		if err != nil {
			return false
		}
	}
	if order != nil && !sessioncache.InOrder(p.Sessions, order) {
		return false
	}
	m.fleetList.Take(epoch, p, raws, patches)
	m.archivedOnlyOf(c.managerID())
	taken := h.reported.told.Take(toldHost{h}, m.cfg.ID, c.managerID(), epoch, p.TodosTold)
	h.takeFleetSessionsFrom(m, p, raws)
	taken()
	return true
}
