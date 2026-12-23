package extmgr

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const channelListStartupGrace = 5 * time.Second

// Only the channel list can wait for an active Run. Other app calls may
// themselves be needed to finish startup.
func (h *Manager) waitChannelListStartup(ctx context.Context, p assistantwire.AppCall) bool {
	if p.AppID != assistantwire.AppChannels || p.Method != assistantwire.ChannelsList {
		return false
	}
	if !h.starting.Load() {
		// publishReady may have finished since AppCall checked startedNow.
		return h.startedNow()
	}
	timer := time.NewTimer(channelListStartupGrace)
	defer timer.Stop()
	select {
	case <-h.started:
		return h.startedNow() && ctx.Err() == nil && h.ctx.Err() == nil
	case <-h.stopped:
	case <-h.ctx.Done():
	case <-ctx.Done():
	case <-timer.C:
	}
	return false
}
