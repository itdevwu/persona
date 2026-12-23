package assembly

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/larkagentmodel"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// LarkAgentModelPorts are the origin, logical-switch and model questions an existing Lark /agent conversation asks.
// The exported alias names an unexported constructor record, keeping the composition API explicit without adding an
// exported-field record to the domain ratchet.
type LarkAgentModelPorts = larkAgentModelPorts

type larkAgentModelPorts struct {
	ConversationSwitchResolver func(defaultMachine string) convswitch.Resolver
	Convswitch                 func() *convswitch.Component
	HistoryWake                func()
	LarkAgentConversation      func(ctx context.Context, machine, sid string) bool
	LarkxChannelOrigin         func(ctx context.Context, machine, sid string) bool
	LogicalChanged             func()
	LogicalEngine              func(ctx context.Context, machine, launcher string) (string, bool, error)
	LogicalSendModel           func(ctx context.Context, machine, session string, p map[string]any) (bool, error)
	Models                     func() *models.Component
	SegmentsEnabled            func(ctx context.Context) bool
	SessionEngineAgent         func(row proto.Session) string
}

// NewLarkAgentModel constructs the Lark /agent model follower on the root's narrow ports.
func NewLarkAgentModel(base platform.Base, p LarkAgentModelPorts) *larkagentmodel.Component {
	return larkagentmodel.New(larkAgentModelHost{Base: base, larkAgentModelPorts: p})
}

type larkAgentModelHost struct {
	platform.Base
	larkAgentModelPorts
}

func (h larkAgentModelHost) ConversationExecutionNow(machine string, row proto.Session, c *db.LogicalConversation) models.ConversationExecution {
	return models.ExecutionNow(machine, row, c)
}

func (h larkAgentModelHost) ConversationSwitchResolver(defaultMachine string) convswitch.Resolver {
	return h.larkAgentModelPorts.ConversationSwitchResolver(defaultMachine)
}

func (h larkAgentModelHost) Convswitch() *convswitch.Component {
	return h.larkAgentModelPorts.Convswitch()
}
func (h larkAgentModelHost) HistoryWake() { h.larkAgentModelPorts.HistoryWake() }

func (h larkAgentModelHost) LarkAgentConversation(ctx context.Context, machine, sid string) bool {
	return h.larkAgentModelPorts.LarkAgentConversation(ctx, machine, sid)
}

func (h larkAgentModelHost) LarkxChannelOrigin(ctx context.Context, machine, sid string) bool {
	return h.larkAgentModelPorts.LarkxChannelOrigin(ctx, machine, sid)
}

func (h larkAgentModelHost) LogicalChanged() { h.larkAgentModelPorts.LogicalChanged() }

func (h larkAgentModelHost) LogicalEngine(ctx context.Context, machine, launcher string) (string, bool, error) {
	return h.larkAgentModelPorts.LogicalEngine(ctx, machine, launcher)
}

func (h larkAgentModelHost) LogicalSendModel(ctx context.Context, machine, session string, p map[string]any) (bool, error) {
	return h.larkAgentModelPorts.LogicalSendModel(ctx, machine, session, p)
}

func (h larkAgentModelHost) Models() *models.Component { return h.larkAgentModelPorts.Models() }

func (h larkAgentModelHost) SegmentsEnabled(ctx context.Context) bool {
	return h.larkAgentModelPorts.SegmentsEnabled(ctx)
}

func (h larkAgentModelHost) SessionEngineAgent(row proto.Session) string {
	return h.larkAgentModelPorts.SessionEngineAgent(row)
}
