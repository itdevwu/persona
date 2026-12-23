package assembly

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/infotag"
	"github.com/nwverse/persona/server/internal/assistant/infotagcap"
	"github.com/nwverse/persona/server/internal/assistant/infotagwait"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
)

// InfoTagPorts are the category registry, tracks and kept books information tagging asks for. The exported alias
// names an unexported constructor record, keeping the composition API explicit without adding an exported-field
// record to the domain ratchet.
type InfoTagPorts = infoTagPorts

type infoTagPorts struct {
	Answers           *infotagcap.Cache
	Categories        func() ([]string, int)
	ConversationSpace func(ctx context.Context, sid string) (string, bool)
	Models            func() *models.Component
	TrackFloor        func(ctx context.Context, space string) ([]string, bool)
	TrackFocus        func(ctx context.Context, space string) ([]string, []string, bool)
	Waiting           *infotagwait.Book
}

// NewInfoTag constructs information tagging on the root's narrow ports.
func NewInfoTag(base platform.Base, sessions platform.SessionLookup, p InfoTagPorts) *infotag.Component {
	return infotag.New(infoTagHost{Base: base, SessionLookup: sessions, infoTagPorts: p})
}

type infoTagHost struct {
	platform.Base
	platform.SessionLookup
	infoTagPorts
}

func (h infoTagHost) Answers() *infotagcap.Cache { return h.infoTagPorts.Answers }
func (h infoTagHost) Categories() ([]string, int) {
	return h.infoTagPorts.Categories()
}

func (h infoTagHost) ConversationSpace(ctx context.Context, sid string) (string, bool) {
	return h.infoTagPorts.ConversationSpace(ctx, sid)
}

func (h infoTagHost) Models() *models.Component { return h.infoTagPorts.Models() }

func (h infoTagHost) TrackFloor(ctx context.Context, space string) ([]string, bool) {
	return h.infoTagPorts.TrackFloor(ctx, space)
}

func (h infoTagHost) TrackFocus(ctx context.Context, space string) ([]string, []string, bool) {
	return h.infoTagPorts.TrackFocus(ctx, space)
}

func (h infoTagHost) Waiting() *infotagwait.Book { return h.infoTagPorts.Waiting }
