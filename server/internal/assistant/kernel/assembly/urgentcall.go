package assembly

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// UrgentCallPorts are the root questions and side effects urgent calls ask for. The exported alias names an
// unexported constructor record, keeping the composition API explicit without adding an exported-field record to the
// domain ratchet.
type UrgentCallPorts = urgentCallPorts

type urgentCallPorts struct {
	ChannelsCopied   func(machine, session, title, body string)
	ChannelsPushed   func(machine, session, title, body string)
	ExitRedacts      func(ctx context.Context, text, sid, space string) bool
	JustMeNow        func(machine, sid string) bool
	MainConversation func(ctx context.Context) (machine, conversation string)
	NorthStarNoted   func()
	PendingIx        func(id string) (proto.Interaction, bool)
	Presence         func(ctx context.Context, now time.Time, itemKey string) assistantwire.UrgentCallPresence
	PushResult       func(ctx context.Context, n assistantwire.Notification) (assistantwire.NotifyResult, error)
	RecordNotify     func(ctx context.Context, machine, session, missed string)
	RedactedNotice   func(ctx context.Context, l i18n.Lang, space string) (string, string)
	ReviewCallLive   func(ctx context.Context, c db.UrgentCall, state string, device wireids.DeviceID, now time.Time)
	Ringer           func() urgentcall.CallRinger
	SelfSpace        func(ctx context.Context, self string) (string, bool)
	ToolsChanged     func()
	TrackRedacts     func(ctx context.Context, space string) bool
	WorkEvent        func(machine, session, kind string, detail map[string]any)
}

// NewUrgentCall constructs urgent calls on the root's narrow ports.
func NewUrgentCall(base platform.Base, routes platform.Routes, p UrgentCallPorts) *urgentcall.Component {
	return urgentcall.New(urgentCallHost{Base: base, Routes: routes, urgentCallPorts: p})
}

type urgentCallHost struct {
	platform.Base
	platform.Routes
	urgentCallPorts
}

func (h urgentCallHost) Presence(ctx context.Context, now time.Time, itemKey string) assistantwire.UrgentCallPresence {
	return h.urgentCallPorts.Presence(ctx, now, itemKey)
}
func (h urgentCallHost) ChannelsCopied(machine, session, title, body string) {
	h.urgentCallPorts.ChannelsCopied(machine, session, title, body)
}
func (h urgentCallHost) ChannelsPushed(machine, session, title, body string) {
	h.urgentCallPorts.ChannelsPushed(machine, session, title, body)
}
func (h urgentCallHost) ExitRedacts(ctx context.Context, text, sid, space string) bool {
	return h.urgentCallPorts.ExitRedacts(ctx, text, sid, space)
}
func (h urgentCallHost) JustMeNow(machine, sid string) bool {
	return h.urgentCallPorts.JustMeNow(machine, sid)
}
func (h urgentCallHost) MainConversation(ctx context.Context) (string, string) {
	return h.urgentCallPorts.MainConversation(ctx)
}
func (h urgentCallHost) NorthStarNoted() { h.urgentCallPorts.NorthStarNoted() }
func (h urgentCallHost) PendingIx(id string) (proto.Interaction, bool) {
	return h.urgentCallPorts.PendingIx(id)
}
func (h urgentCallHost) PushResult(ctx context.Context, n assistantwire.Notification) (assistantwire.NotifyResult, error) {
	return h.urgentCallPorts.PushResult(ctx, n)
}
func (h urgentCallHost) RecordNotify(ctx context.Context, machine, session, missed string) {
	h.urgentCallPorts.RecordNotify(ctx, machine, session, missed)
}
func (h urgentCallHost) RedactedNotice(ctx context.Context, l i18n.Lang, space string) (string, string) {
	return h.urgentCallPorts.RedactedNotice(ctx, l, space)
}
func (h urgentCallHost) ReviewCallLive(ctx context.Context, c db.UrgentCall, state string, device wireids.DeviceID, now time.Time) {
	h.urgentCallPorts.ReviewCallLive(ctx, c, state, device, now)
}
func (h urgentCallHost) Ringer() urgentcall.CallRinger { return h.urgentCallPorts.Ringer() }
func (h urgentCallHost) SelfSpace(ctx context.Context, self string) (string, bool) {
	return h.urgentCallPorts.SelfSpace(ctx, self)
}
func (h urgentCallHost) ToolsChanged() { h.urgentCallPorts.ToolsChanged() }
func (h urgentCallHost) TrackRedacts(ctx context.Context, space string) bool {
	return h.urgentCallPorts.TrackRedacts(ctx, space)
}
func (h urgentCallHost) WorkEvent(machine, session, kind string, detail map[string]any) {
	h.urgentCallPorts.WorkEvent(machine, session, kind, detail)
}

// RegisterUrgentCall registers settings and call routes, the urgent_call tool and the call loop through the kernel.
func RegisterUrgentCall(reg *seam.Registry, component *urgentcall.Component) {
	reg.Register(urgentCallModule{component: component})
}

type urgentCallModule struct{ component *urgentcall.Component }

func (m urgentCallModule) Name() seam.ModuleName { return seam.NewModuleName("urgent-call") }
func (m urgentCallModule) Register(k seam.Kernel) {
	m.component.RoutesOn(kernelRoutes{k})
	k.Tool(seam.NewTool("urgent_call", func(ctx context.Context, raw json.RawMessage) (string, error) {
		machine, session := platform.ToolCallerFromContext(ctx)
		return m.component.Tool(ctx, machine, session, raw)
	}))
	k.Loop(seam.NewLoopName("urgent-call"), m.component.Loop)
}
