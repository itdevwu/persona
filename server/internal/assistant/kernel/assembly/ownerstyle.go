package assembly

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

// OwnerStylePorts are the inbox and settings questions owner style asks. The exported alias names an unexported
// constructor record, keeping the composition API explicit without adding an exported-field record to the domain
// ratchet.
type OwnerStylePorts = ownerStylePorts

type ownerStylePorts struct {
	ConversationVisibilityExcluded func(ctx context.Context, target ownerstyle.Target, chats []*kb.Chat, targetIDs map[string]bool, visCfg *assistantwire.InboxVisibilityConfig) bool
	InboxConfigFresh               func(ctx context.Context) (assistantwire.InboxConfig, error)
	Knowledge                      func() *knowledge.Component
	Models                         func() *models.Component
	RepositoryConfig               func() string
	VisibilityProviderAllowed      func(cfg *assistantwire.InboxVisibilityConfig, source string) bool
	ToneResolver                   func(context.Context, assistantwire.TonePlace) assistantwire.ToneResolution
}

// NewOwnerStyle constructs the owner's style and tone adaptation on the root's narrow ports.
func NewOwnerStyle(base platform.Base, routes platform.Routes, p OwnerStylePorts) *ownerstyle.Component {
	return ownerstyle.New(ownerStyleHost{Base: base, Routes: routes, ownerStylePorts: p}).SetTone(p.ToneResolver)
}

type ownerStyleHost struct {
	platform.Base
	platform.Routes
	ownerStylePorts
}

func (h ownerStyleHost) ConversationVisibilityExcluded(ctx context.Context, target ownerstyle.Target, chats []*kb.Chat, targetIDs map[string]bool, visCfg *assistantwire.InboxVisibilityConfig) bool {
	return h.ownerStylePorts.ConversationVisibilityExcluded(ctx, target, chats, targetIDs, visCfg)
}

func (h ownerStyleHost) InboxConfigFresh(ctx context.Context) (assistantwire.InboxConfig, error) {
	return h.ownerStylePorts.InboxConfigFresh(ctx)
}

func (h ownerStyleHost) Knowledge() *knowledge.Component { return h.ownerStylePorts.Knowledge() }
func (h ownerStyleHost) Models() *models.Component       { return h.ownerStylePorts.Models() }
func (h ownerStyleHost) RepositoryConfig() string        { return h.ownerStylePorts.RepositoryConfig() }

func (h ownerStyleHost) VisibilityProviderAllowed(cfg *assistantwire.InboxVisibilityConfig, source string) bool {
	return h.ownerStylePorts.VisibilityProviderAllowed(cfg, source)
}

// RegisterOwnerStyle registers the outbound tone route through the kernel.
func RegisterOwnerStyle(reg *seam.Registry, component *ownerstyle.Component) {
	reg.Register(ownerStyleModule{component: component})
}

type ownerStyleModule struct{ component *ownerstyle.Component }

func (m ownerStyleModule) Name() seam.ModuleName { return seam.NewModuleName("owner-style") }
func (m ownerStyleModule) Register(k seam.Kernel) {
	m.component.RoutesOn(kernelRoutes{k})
}
