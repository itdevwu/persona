package assembly

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/availability"
	"github.com/nwverse/persona/server/internal/assistant/healthtell"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/northstar"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/skillimport"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// AvailabilityPorts are the root questions the availability metrics component asks.
type AvailabilityPorts = availabilityPorts

type availabilityPorts struct {
	AssistantConversation func(machine, session string) bool
	CloseRound            func(machine, session string) (string, time.Time, bool)
	ConversationMachine   func(ctx context.Context, id string) string
	IsBackground          func(ctx context.Context, id string) bool
	IsLeader              func(ctx context.Context, id string) bool
	IsMain                func(ctx context.Context, id string) bool
	Models                func() *models.Component
	OpenRound             func(machine, session string) (string, time.Time, bool)
	OpenTasks             func() int
	QueuedConversations   func(ctx context.Context, now time.Time) []availability.QueuedNow
	RenameRound           func(machine, session, from, to string) bool
	StartRound            func(machine, session, source string, at time.Time)
	TaskAsks              func(ctx context.Context, since time.Time) []availability.TaskAsk
	WorkEvent             func(machine, session, kind string, detail map[string]any)
	WorkEvents            func(ctx context.Context, since time.Time) ([]db.WorkEvent, bool, error)
}

// NewAvailability constructs the availability metrics component on the root's narrow ports.
func NewAvailability(base platform.Base, routes platform.Routes, sessions platform.SessionLookup,
	p AvailabilityPorts) *availability.Component {
	return availability.New(availabilityHost{Base: base, Routes: routes, SessionLookup: sessions, availabilityPorts: p})
}

type availabilityHost struct {
	platform.Base
	platform.Routes
	platform.SessionLookup
	availabilityPorts
}

func (h availabilityHost) AssistantConversation(machine, session string) bool {
	return h.availabilityPorts.AssistantConversation(machine, session)
}
func (h availabilityHost) CloseRound(machine, session string) (string, time.Time, bool) {
	return h.availabilityPorts.CloseRound(machine, session)
}
func (h availabilityHost) ConversationMachine(ctx context.Context, id string) string {
	return h.availabilityPorts.ConversationMachine(ctx, id)
}
func (h availabilityHost) IsBackground(ctx context.Context, id string) bool {
	return h.availabilityPorts.IsBackground(ctx, id)
}
func (h availabilityHost) IsLeader(ctx context.Context, id string) bool {
	return h.availabilityPorts.IsLeader(ctx, id)
}
func (h availabilityHost) IsMain(ctx context.Context, id string) bool {
	return h.availabilityPorts.IsMain(ctx, id)
}
func (h availabilityHost) Models() *models.Component { return h.availabilityPorts.Models() }
func (h availabilityHost) OpenRound(machine, session string) (string, time.Time, bool) {
	return h.availabilityPorts.OpenRound(machine, session)
}
func (h availabilityHost) OpenTasks() int { return h.availabilityPorts.OpenTasks() }
func (h availabilityHost) QueuedConversations(ctx context.Context, now time.Time) []availability.QueuedNow {
	return h.availabilityPorts.QueuedConversations(ctx, now)
}
func (h availabilityHost) RenameRound(machine, session, from, to string) bool {
	return h.availabilityPorts.RenameRound(machine, session, from, to)
}
func (h availabilityHost) StartRound(machine, session, source string, at time.Time) {
	h.availabilityPorts.StartRound(machine, session, source, at)
}
func (h availabilityHost) TaskAsks(ctx context.Context, since time.Time) []availability.TaskAsk {
	return h.availabilityPorts.TaskAsks(ctx, since)
}
func (h availabilityHost) WorkEvent(machine, session, kind string, detail map[string]any) {
	h.availabilityPorts.WorkEvent(machine, session, kind, detail)
}
func (h availabilityHost) WorkEvents(ctx context.Context, since time.Time) ([]db.WorkEvent, bool, error) {
	return h.availabilityPorts.WorkEvents(ctx, since)
}

// HealthTellPorts are the root questions Tell Health asks.
type HealthTellPorts = healthTellPorts

type healthTellPorts struct {
	AnswerOnly        func(r *http.Request) bool
	ClaudeHealthStart func(ctx context.Context, machine string) bool
	HealthDisabled    func() bool
	MachineID         func(ctx context.Context) string
	NoteReportTurn    func(session string)
	SendText          func(ctx context.Context, ref assistantwire.SessionRef, text, clientMsgID string) error
	SendUnknown       func(err error) bool
	StartUserSignedIn func(ctx context.Context, p assistantwire.StartParams) (proto.Session, error)
	TrainingChatOpen  func(ctx context.Context, machine, session string, ongoing bool) bool
	UserSpoke         func(ctx context.Context, ref assistantwire.SessionRef)
}

// NewHealthTell constructs Tell Health on the root's narrow ports.
func NewHealthTell(base platform.Base, routes platform.Routes, p HealthTellPorts) *healthtell.Component {
	return healthtell.New(healthTellHost{Base: base, Routes: routes, healthTellPorts: p})
}

type healthTellHost struct {
	platform.Base
	platform.Routes
	healthTellPorts
}

func (h healthTellHost) AnswerOnly(r *http.Request) bool { return h.healthTellPorts.AnswerOnly(r) }
func (h healthTellHost) ClaudeHealthStart(ctx context.Context, machine string) bool {
	return h.healthTellPorts.ClaudeHealthStart(ctx, machine)
}
func (h healthTellHost) HealthDisabled() bool { return h.healthTellPorts.HealthDisabled() }
func (h healthTellHost) MachineID(ctx context.Context) string {
	return h.healthTellPorts.MachineID(ctx)
}
func (h healthTellHost) NoteReportTurn(session string) { h.healthTellPorts.NoteReportTurn(session) }
func (h healthTellHost) SendText(ctx context.Context, ref assistantwire.SessionRef, text, clientMsgID string) error {
	return h.healthTellPorts.SendText(ctx, ref, text, clientMsgID)
}
func (h healthTellHost) SendUnknown(err error) bool { return h.healthTellPorts.SendUnknown(err) }
func (h healthTellHost) StartUserSignedIn(ctx context.Context, p assistantwire.StartParams) (proto.Session, error) {
	return h.healthTellPorts.StartUserSignedIn(ctx, p)
}
func (h healthTellHost) TrainingChatOpen(ctx context.Context, machine, session string, ongoing bool) bool {
	return h.healthTellPorts.TrainingChatOpen(ctx, machine, session, ongoing)
}
func (h healthTellHost) UserSpoke(ctx context.Context, ref assistantwire.SessionRef) {
	h.healthTellPorts.UserSpoke(ctx, ref)
}

// TellUnconfirmed tags the notice with the Health failure card source, as the root's push ledger expects.
func (h healthTellHost) TellUnconfirmed(ctx context.Context) {
	h.Push(platform.WithCardSource(ctx, platform.CardSourceHealthTellFailed), assistantwire.Notification{
		Title: i18n.T(h.Lang(ctx), "push.health_title"),
		Body:  i18n.T(h.Lang(ctx), "push.health_tell_unconfirmed"),
		Track: identity.SpaceHealth,
	})
}

// NorthStarPorts are the root questions the north-star readout asks.
type NorthStarPorts = northStarPorts

type northStarPorts struct {
	Build           func() string
	HistoryTimeout  func() time.Duration
	SessionTodo     func(ctx context.Context, machine, session string) (string, bool)
	StartEventWrite func(write func())
	WorkEvent       func(machine, session, kind string, detail map[string]any)
	WorkEventNow    func(ctx context.Context, machine, session, kind string, detail map[string]any)
}

// NewNorthStar constructs the north-star component on the root's narrow ports.
func NewNorthStar(base platform.Base, routes platform.Routes, p NorthStarPorts) *northstar.Component {
	return northstar.New(northStarHost{Base: base, Routes: routes, northStarPorts: p})
}

type northStarHost struct {
	platform.Base
	platform.Routes
	northStarPorts
}

func (h northStarHost) Build() string { return h.northStarPorts.Build() }
func (h northStarHost) HistoryTimeout() time.Duration {
	return h.northStarPorts.HistoryTimeout()
}
func (h northStarHost) SessionTodo(ctx context.Context, machine, session string) (string, bool) {
	return h.northStarPorts.SessionTodo(ctx, machine, session)
}
func (h northStarHost) StartEventWrite(write func()) { h.northStarPorts.StartEventWrite(write) }
func (h northStarHost) WorkEvent(machine, session, kind string, detail map[string]any) {
	h.northStarPorts.WorkEvent(machine, session, kind, detail)
}
func (h northStarHost) WorkEventNow(ctx context.Context, machine, session, kind string, detail map[string]any) {
	h.northStarPorts.WorkEventNow(ctx, machine, session, kind, detail)
}

// SkillImportPorts are the root questions skill import asks.
type SkillImportPorts = skillImportPorts

type skillImportPorts struct {
	Ask                     func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error)
	AssistantMachine        func(ctx context.Context) string
	MissingAssistantMachine func(ctx context.Context) error
	AssistantCwd            func(d assistantwire.Device) string
	AssistantRel            func() string
	AssistantID             func() string
	SettingsChange          func() sync.Locker
}

// NewSkillImport constructs skill import on the root's narrow ports.
func NewSkillImport(base platform.Base, p SkillImportPorts) *skillimport.Component {
	return skillimport.New(&skillImportHost{Base: base, skillImportPorts: p})
}

type skillImportHost struct {
	platform.Base
	skillImportPorts
}

func (h *skillImportHost) Ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	return h.skillImportPorts.Ask(ctx, ix)
}
func (h *skillImportHost) AssistantMachine(ctx context.Context) string {
	return h.skillImportPorts.AssistantMachine(ctx)
}
func (h *skillImportHost) MissingAssistantMachine(ctx context.Context) error {
	return h.skillImportPorts.MissingAssistantMachine(ctx)
}
func (h *skillImportHost) AssistantCwd(d assistantwire.Device) string {
	return h.skillImportPorts.AssistantCwd(d)
}
func (h *skillImportHost) AssistantRel() string { return h.skillImportPorts.AssistantRel() }
func (h *skillImportHost) AssistantID() string  { return h.skillImportPorts.AssistantID() }
func (h *skillImportHost) SettingsChange() sync.Locker {
	return h.skillImportPorts.SettingsChange()
}

// RegisterReporting registers the availability, north-star, health and skill-import entries. health is nil when the
// Health module is off, preserving the route's previous absence in that configuration.
func RegisterReporting(reg *seam.Registry, availability *availability.Component, northStar *northstar.Component,
	health *healthtell.Component, skillImport *skillimport.Component) {
	reg.Register(availabilityRoutes{component: availability})
	reg.Register(northStarRoutes{component: northStar})
	if health != nil {
		reg.Register(healthTellRoutes{component: health})
	}
	reg.Register(skillImportModule{component: skillImport})
}

type availabilityRoutes struct{ component *availability.Component }

func (m availabilityRoutes) Name() seam.ModuleName { return seam.NewModuleName("availability") }
func (m availabilityRoutes) Register(k seam.Kernel) {
	m.component.AvailabilityRoutesOn(kernelRoutes{k})
}

type northStarRoutes struct{ component *northstar.Component }

func (m northStarRoutes) Name() seam.ModuleName  { return seam.NewModuleName("north-star") }
func (m northStarRoutes) Register(k seam.Kernel) { m.component.RoutesOn(kernelRoutes{k}) }

type healthTellRoutes struct{ component *healthtell.Component }

func (m healthTellRoutes) Name() seam.ModuleName  { return seam.NewModuleName("health-tell") }
func (m healthTellRoutes) Register(k seam.Kernel) { m.component.RoutesOn(kernelRoutes{k}) }

type skillImportModule struct{ component *skillimport.Component }

func (m skillImportModule) Name() seam.ModuleName { return seam.NewModuleName("skill-import") }
func (m skillImportModule) Register(k seam.Kernel) {
	m.component.RoutesOn(kernelRoutes{k})
	k.Tool(seam.NewTool("skill_import", func(ctx context.Context, raw json.RawMessage) (string, error) {
		machine, session := platform.ToolCallerFromContext(ctx)
		return m.component.Tool(ctx, machine, session, raw)
	}))
}
