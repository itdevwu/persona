package assembly

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/convattention"
	"github.com/nwverse/persona/server/internal/assistant/platform"
)

// ConvAttentionPorts are the root questions conversation attention asks. The exported alias names an unexported
// constructor record, keeping the composition API explicit without adding an exported-field record to the domain
// ratchet.
type ConvAttentionPorts = convAttentionPorts

type convAttentionPorts struct {
	NodeLayer         func() bool
	PublishSessions   func(machine string)
	SettingsMainRoute func(ctx context.Context) (session, machine string)
}

// NewConvAttention constructs the main conversation's unread-cache component on the root's narrow ports.
func NewConvAttention(base platform.Base, sessions platform.SessionLookup, p ConvAttentionPorts) *convattention.Component {
	return convattention.New(convAttentionHost{Base: base, SessionLookup: sessions, convAttentionPorts: p})
}

type convAttentionHost struct {
	platform.Base
	platform.SessionLookup
	convAttentionPorts
}

func (h convAttentionHost) NodeLayer() bool { return h.convAttentionPorts.NodeLayer() }
func (h convAttentionHost) PublishSessions(machine string) {
	h.convAttentionPorts.PublishSessions(machine)
}
func (h convAttentionHost) SettingsMainRoute(ctx context.Context) (session, machine string) {
	return h.convAttentionPorts.SettingsMainRoute(ctx)
}
