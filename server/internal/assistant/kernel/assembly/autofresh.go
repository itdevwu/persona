package assembly

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autofresh"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// AutoFreshPorts are the switch, settings and direction questions the idle segment rotation asks. The exported alias
// names an unexported constructor record, keeping the composition API explicit without adding an exported-field
// record to the domain ratchet.
type AutoFreshPorts = autoFreshPorts

type autoFreshPorts struct {
	ConversationSwitchBusy    func(machine string, id string, row proto.Session) bool
	Convswitch                func() *convswitch.Component
	HasPendingMainInteraction func(machine string, sid string) bool
	HistoryTimeout            func() time.Duration
	IsGuest                   func(ctx context.Context, machine string, session string) bool
	IsStopping                func() bool
	LogicalHistory            func() *logicalhistory.Component
	MainAutoCompact           *maincompact.Book
	MeetingTurnNow            func(machine string, session string) bool
	Models                    func() *models.Component
	Policy                    func() segmentrotate.Policy
	QueuedFor                 func(id string) int
	Roles                     func(ctx context.Context) autofresh.Roles
	Rotates                   func(ctx context.Context, machine string, sid string) bool
	SegmentsEnabled           func(ctx context.Context) bool
	TargetMachine             func(ctx context.Context, sid string) string
}

// NewAutoFresh constructs the idle rotation on the root's narrow ports.
func NewAutoFresh(base platform.Base, p AutoFreshPorts) *autofresh.Component {
	return autofresh.New(autoFreshHost{Base: base, autoFreshPorts: p})
}

type autoFreshHost struct {
	platform.Base
	autoFreshPorts
}

var _ autofresh.Host = autoFreshHost{}

func (h autoFreshHost) ConversationSwitchBusy(machine string, id string, row proto.Session) bool {
	return h.autoFreshPorts.ConversationSwitchBusy(machine, id, row)
}

func (h autoFreshHost) Convswitch() *convswitch.Component { return h.autoFreshPorts.Convswitch() }

func (h autoFreshHost) ExecutionNow(machine string, row proto.Session, c *db.LogicalConversation) models.ConversationExecution {
	return models.ExecutionNow(machine, row, c)
}

func (h autoFreshHost) HasPendingMainInteraction(machine string, sid string) bool {
	return h.autoFreshPorts.HasPendingMainInteraction(machine, sid)
}

func (h autoFreshHost) HistoryTimeout() time.Duration { return h.autoFreshPorts.HistoryTimeout() }

func (h autoFreshHost) IsGuest(ctx context.Context, machine string, session string) bool {
	return h.autoFreshPorts.IsGuest(ctx, machine, session)
}

func (h autoFreshHost) IsStopping() bool { return h.autoFreshPorts.IsStopping() }

func (h autoFreshHost) IsZeroTurnPreparedSegment(ctx context.Context, c *db.LogicalConversation, seg logwire.Segment) bool {
	return h.autoFreshPorts.LogicalHistory().IsZeroTurnPreparedSegment(ctx, c, seg)
}

func (h autoFreshHost) LogicalHistory() *logicalhistory.Component {
	return h.autoFreshPorts.LogicalHistory()
}

func (h autoFreshHost) MainAutoCompact() *maincompact.Book { return h.autoFreshPorts.MainAutoCompact }

func (h autoFreshHost) MeetingTurnNow(machine string, session string) bool {
	return h.autoFreshPorts.MeetingTurnNow(machine, session)
}

func (h autoFreshHost) Models() *models.Component { return h.autoFreshPorts.Models() }

func (h autoFreshHost) Policy() segmentrotate.Policy { return h.autoFreshPorts.Policy() }

func (h autoFreshHost) QueuedFor(id string) int { return h.autoFreshPorts.QueuedFor(id) }

func (h autoFreshHost) Roles(ctx context.Context) autofresh.Roles {
	return h.autoFreshPorts.Roles(ctx)
}

func (h autoFreshHost) Rotates(ctx context.Context, machine string, sid string) bool {
	return h.autoFreshPorts.Rotates(ctx, machine, sid)
}

func (h autoFreshHost) SegmentsEnabled(ctx context.Context) bool {
	return h.autoFreshPorts.SegmentsEnabled(ctx)
}

func (h autoFreshHost) TargetMachine(ctx context.Context, sid string) string {
	return h.autoFreshPorts.TargetMachine(ctx, sid)
}

// RegisterAutoFresh registers the rotation's minute loop through the kernel.
func RegisterAutoFresh(reg *seam.Registry, component *autofresh.Component) {
	reg.Register(autoFreshModule{component: component})
}

type autoFreshModule struct{ component *autofresh.Component }

func (m autoFreshModule) Name() seam.ModuleName { return seam.NewModuleName("auto-fresh") }

func (m autoFreshModule) Register(k seam.Kernel) {
	k.Loop(seam.NewLoopName("auto-fresh-segment"), m.component.Loop)
}
