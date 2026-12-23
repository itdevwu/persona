package assembly

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/notifygate"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// NotifyGatePorts are the conversation, origin, schedule and track questions the notification decision gate asks. The
// exported alias names an unexported constructor record, keeping the composition API explicit without adding an
// exported-field record to the domain ratchet.
type NotifyGatePorts = notifyGatePorts

type notifyGatePorts struct {
	AttentionNow                 func(ctx context.Context) assistantwire.Attention
	ConversationSpace            func(ctx context.Context, id string) (space string, known bool)
	InboxOrigin                  func(ctx context.Context, machine, id string) (inbox, known bool)
	IsMain                       func(ctx context.Context, id string) bool
	MainAndSupervisor            func(ctx context.Context) (main, supervisor string)
	OwnerSubscribedExternalWatch func(ctx context.Context, machine, session string, now time.Time) bool
	Quotes                       func() *notifygate.Quotes
	Schedule                     func() *schedule.Component
	TaskOrigin                   func(machine, session string) string
	Tracks                       func(ctx context.Context) []notifygate.Track
}

// NewNotifyGate constructs the decision-rights gate on the root's narrow ports. quiet is the Service's low-distraction
// override, and the two card sources and run lead stay the root's existing push policy values.
func NewNotifyGate(base platform.Base, p NotifyGatePorts, quiet *notifygate.Quiet, scheduledCard, ownerAskedCard string, runLead time.Duration) *notifygate.Component {
	return notifygate.New(notifyGateHost{Base: base, notifyGatePorts: p}, quiet, scheduledCard, ownerAskedCard, runLead)
}

type notifyGateHost struct {
	platform.Base
	notifyGatePorts
}

var _ notifygate.Host = notifyGateHost{}

func (h notifyGateHost) AttentionNow(ctx context.Context) assistantwire.Attention {
	return h.notifyGatePorts.AttentionNow(ctx)
}

func (h notifyGateHost) ConversationSpace(ctx context.Context, id string) (space string, known bool) {
	return h.notifyGatePorts.ConversationSpace(ctx, id)
}

func (h notifyGateHost) InboxOrigin(ctx context.Context, machine, id string) (inbox, known bool) {
	return h.notifyGatePorts.InboxOrigin(ctx, machine, id)
}

func (h notifyGateHost) IsMain(ctx context.Context, id string) bool {
	return h.notifyGatePorts.IsMain(ctx, id)
}

func (h notifyGateHost) MainAndSupervisor(ctx context.Context) (main, supervisor string) {
	return h.notifyGatePorts.MainAndSupervisor(ctx)
}

func (h notifyGateHost) OwnerSubscribedExternalWatch(ctx context.Context, machine, session string, now time.Time) bool {
	return h.notifyGatePorts.OwnerSubscribedExternalWatch(ctx, machine, session, now)
}

func (h notifyGateHost) Quotes() *notifygate.Quotes { return h.notifyGatePorts.Quotes() }

func (h notifyGateHost) Schedule() *schedule.Component { return h.notifyGatePorts.Schedule() }

func (h notifyGateHost) TaskOrigin(machine, session string) string {
	return h.notifyGatePorts.TaskOrigin(machine, session)
}

func (h notifyGateHost) Tracks(ctx context.Context) []notifygate.Track {
	return h.notifyGatePorts.Tracks(ctx)
}
