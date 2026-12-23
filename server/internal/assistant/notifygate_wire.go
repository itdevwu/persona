package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/notifygate"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The decision-rights gate's side of the root package (internal/assistant/notifygate): the gate and its Host, and the
// root's names for what tools.go and fleet_tools.go call. The book of used owner quotes (notifygate.Quotes) is on the
// notifications book (notificationBook, notifylog_wire.go).

// notifyGate is the Service's decision-rights gate for notify_user and phone_notify (internal/assistant/notifygate),
// with the low-distraction switch's override and a track's push_cap. It holds no state, so each use makes it on the
// Service, a Service a test builds as a literal too; the switch's override is the Service's pushQuiet.
func (s *Service) notifyGate() *notifygate.Component {
	return notifygate.New(notifyGateHost{s, s}, &s.pushQuiet, cardNotifyScheduled, cardNotifyOwnerAsked, reportLead)
}

// notifyGateHost is the gate's Host: the Service it forwards to, held in a field (platform_host.go says why).
type notifyGateHost struct {
	platform.Base
	s *Service
}

var _ notifygate.Host = notifyGateHost{}

func (h notifyGateHost) AttentionNow(ctx context.Context) assistantwire.Attention {
	return h.s.attentionNow(ctx)
}

func (h notifyGateHost) ConversationSpace(ctx context.Context, id string) (space string, known bool) {
	return h.s.conversationSpace(ctx, id)
}

func (h notifyGateHost) InboxOrigin(ctx context.Context, machine, id string) (inbox, known bool) {
	return h.s.inboxOrigin(ctx, machine, id)
}

func (h notifyGateHost) IsMain(ctx context.Context, id string) bool { return h.s.isMain(ctx, id) }

func (h notifyGateHost) MainAndSupervisor(ctx context.Context) (main, supervisor string) {
	cfg := h.s.settings(ctx)
	return cfg.Main, cfg.BackgroundSupervisor
}

func (h notifyGateHost) OwnerSubscribedExternalWatch(ctx context.Context, machine, session string, now time.Time) bool {
	return h.s.ownerSubscribedExternalWatch(ctx, machine, session, now)
}

func (h notifyGateHost) Quotes() *notifygate.Quotes { return &h.s.notifs.quotes }

func (h notifyGateHost) Schedule() *schedule.Component { return h.s.schedule() }

// TaskOrigin reads the conversations' origins: session's, when it is OriginTask and its machine matches.
func (h notifyGateHost) TaskOrigin(machine, session string) string {
	origins, ok := h.s.conversationOrigins()
	if !ok {
		return ""
	}
	if o, found := origins[session]; found && o.origin == OriginTask && (machine == "" || o.machine == "" || o.machine == machine) {
		return o.ref
	}
	return ""
}

// Tracks are the registry's tracks as the gate reads them (trackRow, tracks_api.go).
func (h notifyGateHost) Tracks(ctx context.Context) []notifygate.Track {
	list := h.s.tracks(ctx)
	out := make([]notifygate.Track, len(list))
	for i := range list {
		out[i] = &trackRow{list[i]}
	}
	return out
}

// notifyGateDecision is the gate's verdict, under the name tools.go and fleet_tools.go read it.
type notifyGateDecision = notifygate.Decision

// classifyNotifyAlert is the gate's class for a notify_user call (notifygate.Component.Classify), as tools.go calls it:
// the caller settles the owner quote it holds (Decision.Quote).
func (s *Service) classifyNotifyAlert(ctx context.Context, machine, session, rawLevel, ownerQuote, defaultSource string, now time.Time) notifyGateDecision {
	return s.notifyGate().Reserving().Classify(ctx, machine, session, rawLevel, ownerQuote, defaultSource, now)
}

// evaluatePhoneNotifyGate is the gate's verdict on a phone_notify call (notifygate.Component.EvaluatePhoneNotify), as
// fleet_tools.go calls it.
func (s *Service) evaluatePhoneNotifyGate(ctx context.Context, machine, session, space, rawLevel, ownerQuote string, now time.Time) (allow bool, heldReason string, decision notifyGateDecision) {
	return s.notifyGate().Reserving().EvaluatePhoneNotify(ctx, machine, session, space, rawLevel, ownerQuote, now)
}

// phoneNotifyHeldText is a held phone_notify's answer (notifygate.HeldText), as fleet_tools.go calls it.
var phoneNotifyHeldText = notifygate.HeldText

// augmentPhoneNotifyTools adds the gate's arguments to phone_notify's schema (notifygate.AugmentPhoneNotifyTools), as
// fleet_tools.go calls it.
var augmentPhoneNotifyTools = notifygate.AugmentPhoneNotifyTools
