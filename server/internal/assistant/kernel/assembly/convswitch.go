package assembly

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
)

// ConvSwitchPorts are the root questions the conversation switch book asks. The exported alias names an unexported
// constructor record, keeping the composition API explicit without adding an exported-field record to the domain
// ratchet.
type ConvSwitchPorts = convSwitchPorts

type convSwitchPorts struct {
	AccessibleConversationOnMachine func(ctx context.Context, machine, self, id string) (proto.Session, error)
	AutoFresh                       func() convswitch.RotationPolicy
	ConversationSwitch              func() convswitch.ConversationSwitch
	ConfirmOutbound                 func(ctx context.Context, machine, self, tool, text, summary string, input json.RawMessage) (bool, string, error)
	ConversationSwitchBlocked       func(machine, id string, row proto.Session, fresh bool) (blocked, needsYou bool)
	DirectionMachine                func(ctx context.Context, id string) string
	HistoryWake                     func()
	KnownSpace                      func(ctx context.Context, self string) (string, error)
	LimitFallbackStatus             func(ctx context.Context, item convswitch.ConversationSwitchItem, row proto.Session, fb convswitch.ConversationSwitchFallback) (valid, held bool)
	LimitRestoreNodeOffline         func(ctx context.Context, machine string) bool
	LinkDown                        func(err error) bool
	LogicalChanged                  func()
	MachineID                       func(ctx context.Context) string
	Models                          func() convswitch.SwitchModels
	Refusal                         func(ctx context.Context, code string) error
}

// NewConvSwitch constructs the conversation switch book on the root's narrow ports.
func NewConvSwitch(base platform.Base, routes platform.Routes, p ConvSwitchPorts,
	policies ...convswitch.Policy) *convswitch.Component {
	return convswitch.New(convSwitchHost{Base: base, Routes: routes, convSwitchPorts: p}, policies...)
}

type convSwitchHost struct {
	platform.Base
	platform.Routes
	convSwitchPorts
}

func (h convSwitchHost) AccessibleConversationOnMachine(ctx context.Context, machine, self, id string) (proto.Session, error) {
	return h.convSwitchPorts.AccessibleConversationOnMachine(ctx, machine, self, id)
}
func (h convSwitchHost) AutoFresh() convswitch.RotationPolicy { return h.convSwitchPorts.AutoFresh() }
func (h convSwitchHost) ConversationSwitch() convswitch.ConversationSwitch {
	return h.convSwitchPorts.ConversationSwitch()
}
func (h convSwitchHost) ConfirmOutbound(ctx context.Context, machine, self, tool, text, summary string, input json.RawMessage) (bool, string, error) {
	return h.convSwitchPorts.ConfirmOutbound(ctx, machine, self, tool, text, summary, input)
}
func (h convSwitchHost) ConversationSwitchBlocked(machine, id string, row proto.Session, fresh bool) (bool, bool) {
	return h.convSwitchPorts.ConversationSwitchBlocked(machine, id, row, fresh)
}
func (h convSwitchHost) DirectionMachine(ctx context.Context, id string) string {
	return h.convSwitchPorts.DirectionMachine(ctx, id)
}
func (h convSwitchHost) HistoryWake() { h.convSwitchPorts.HistoryWake() }
func (h convSwitchHost) KnownSpace(ctx context.Context, self string) (string, error) {
	return h.convSwitchPorts.KnownSpace(ctx, self)
}
func (h convSwitchHost) LimitFallbackStatus(ctx context.Context, item convswitch.ConversationSwitchItem,
	row proto.Session, fb convswitch.ConversationSwitchFallback) (valid, held bool) {
	return h.convSwitchPorts.LimitFallbackStatus(ctx, item, row, fb)
}
func (h convSwitchHost) LimitRestoreNodeOffline(ctx context.Context, machine string) bool {
	return h.convSwitchPorts.LimitRestoreNodeOffline(ctx, machine)
}
func (h convSwitchHost) LinkDown(err error) bool { return h.convSwitchPorts.LinkDown(err) }
func (h convSwitchHost) LogicalChanged()         { h.convSwitchPorts.LogicalChanged() }
func (h convSwitchHost) MachineID(ctx context.Context) string {
	return h.convSwitchPorts.MachineID(ctx)
}
func (h convSwitchHost) Models() convswitch.SwitchModels { return h.convSwitchPorts.Models() }
func (h convSwitchHost) Refusal(ctx context.Context, code string) error {
	return h.convSwitchPorts.Refusal(ctx, code)
}

// RegisterConvSwitch registers batch and logical-switch routes and the conversations_switch tool. The logical switch
// callback stays in the root because it binds execution models and starts the same switch operation as the app paths.
func RegisterConvSwitch(reg *seam.Registry, component *convswitch.Component,
	begin func(context.Context, string, string, convswitch.LogicalSwitchRequest) (*convswitch.Receipt, error)) {
	reg.Register(convSwitchModule{component: component, begin: begin})
}

type convSwitchModule struct {
	component *convswitch.Component
	begin     func(context.Context, string, string, convswitch.LogicalSwitchRequest) (*convswitch.Receipt, error)
}

func (m convSwitchModule) Name() seam.ModuleName { return seam.NewModuleName("conversation-switch") }
func (m convSwitchModule) Register(k seam.Kernel) {
	routes := kernelRoutes{k}
	m.component.RoutesOn(routes)
	m.component.LogicalRoutesOn(routes, m.begin)
	k.Tool(seam.NewTool("conversations_switch", func(ctx context.Context, raw json.RawMessage) (string, error) {
		machine, session := platform.ToolCallerFromContext(ctx)
		return m.component.Tool(ctx, machine, session, raw)
	}))
}
