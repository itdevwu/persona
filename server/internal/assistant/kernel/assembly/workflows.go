package assembly

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/inboxtranslate"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memorydream"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/workouts"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// WorkoutsPorts are the root questions workout uploads ask. The exported alias names an unexported constructor
// record, keeping the composition API explicit without adding an exported-field record to the domain ratchet.
type WorkoutsPorts = workoutsPorts

type workoutsPorts struct {
	HealthWorkoutReceived func(ctx context.Context, w assistantwire.StrengthWorkout) error
	HealthWorkoutReport   func(ctx context.Context, id, language string) (assistantwire.StrengthReportPrompt, bool, error)
	LockedSchedule        func(ctx context.Context) (*schedule.Schedule, error)
	SaveLocked            func(sc *schedule.Schedule, tasks []schedule.Task) error
}

// NewWorkouts constructs workout uploads on the root's narrow ports.
func NewWorkouts(base platform.Base, routes platform.Routes, p WorkoutsPorts) *workouts.Component {
	return workouts.New(workoutsHost{Base: base, Routes: routes, workoutsPorts: p})
}

type workoutsHost struct {
	platform.Base
	platform.Routes
	workoutsPorts
}

func (h workoutsHost) HealthWorkoutReceived(ctx context.Context, w assistantwire.StrengthWorkout) error {
	return h.workoutsPorts.HealthWorkoutReceived(ctx, w)
}
func (h workoutsHost) HealthWorkoutReport(ctx context.Context, id, language string) (assistantwire.StrengthReportPrompt, bool, error) {
	return h.workoutsPorts.HealthWorkoutReport(ctx, id, language)
}
func (h workoutsHost) LockedSchedule(ctx context.Context) (*schedule.Schedule, error) {
	return h.workoutsPorts.LockedSchedule(ctx)
}
func (h workoutsHost) SaveLocked(sc *schedule.Schedule, tasks []schedule.Task) error {
	return h.workoutsPorts.SaveLocked(sc, tasks)
}

// InboxTranslatePorts are the inbox and model questions translation asks.
type InboxTranslatePorts = inboxTranslatePorts

type inboxTranslatePorts struct {
	MailBody              func(ctx context.Context, ref assistantwire.InboxMailRef) (assistantwire.InboxMailMessage, error)
	MailGeneration        func(folder string) uint32
	ModelJSON             func(ctx context.Context, purpose, system, input string, maxTokens int, out any) error
	Models                func() *models.Component
	StoredMailTranslation func(ctx context.Context, ref assistantwire.InboxMailRef, target, fingerprint string) (inboxtranslate.MailTranslation, bool)
}

// NewInboxTranslate constructs inbox translation on the root's narrow ports.
func NewInboxTranslate(base platform.Base, routes platform.Routes, p InboxTranslatePorts) *inboxtranslate.Component {
	return inboxtranslate.New(inboxTranslateHost{Base: base, Routes: routes, inboxTranslatePorts: p})
}

type inboxTranslateHost struct {
	platform.Base
	platform.Routes
	inboxTranslatePorts
}

func (h inboxTranslateHost) MailBody(ctx context.Context, ref assistantwire.InboxMailRef) (assistantwire.InboxMailMessage, error) {
	return h.inboxTranslatePorts.MailBody(ctx, ref)
}
func (h inboxTranslateHost) MailGeneration(folder string) uint32 {
	return h.inboxTranslatePorts.MailGeneration(folder)
}
func (h inboxTranslateHost) ModelJSON(ctx context.Context, purpose, system, input string, maxTokens int, out any) error {
	return h.inboxTranslatePorts.ModelJSON(ctx, purpose, system, input, maxTokens, out)
}
func (h inboxTranslateHost) Models() *models.Component { return h.inboxTranslatePorts.Models() }
func (h inboxTranslateHost) StoredMailTranslation(ctx context.Context, ref assistantwire.InboxMailRef, target, fingerprint string) (inboxtranslate.MailTranslation, bool) {
	return h.inboxTranslatePorts.StoredMailTranslation(ctx, ref, target, fingerprint)
}

// MemoryDreamPorts are the root books and questions memory dreaming asks.
type MemoryDreamPorts = memoryDreamPorts

type memoryDreamPorts struct {
	Binding                 func(ctx context.Context) memorydream.Binding
	ConversationAvailable   func(ctx context.Context, machine, id string) error
	ConversationIDAvailable func(ctx context.Context, id string) error
	ConversationRowSpace    func(ctx context.Context, row proto.Session) (string, bool)
	HasBotInboxItem         func(ctx context.Context, target ownerstyle.Target, chats []*kb.Chat, targetIDs map[string]bool) bool
	HistorySession          func(ctx context.Context, machine, sid string) (proto.Session, bool)
	HoldDeletes             func() func()
	InboxConfigFresh        func(ctx context.Context) (assistantwire.InboxConfig, error)
	IsAssistantRow          func(c proto.Session) bool
	JustMeNow               func(machine, session string) bool
	KBWriteAllowed          func(ctx context.Context, text, session string) bool
	Knowledge               func() *knowledge.Component
	LogicalIndex            func() (map[[2]string]*db.LogicalConversation, error)
	Models                  func() *models.Component
	OriginBlocked           func(ctx context.Context, machine, session string, vis *assistantwire.InboxVisibilityConfig, devices []assistantwire.Device) bool
	OwnerStyle              func() *ownerstyle.Component
	PhysicalLogicalIndex    func(index map[[2]string]*db.LogicalConversation, machine, session string) (*db.LogicalConversation, error)
	QueryInboxConfig        func(ctx context.Context) (assistantwire.InboxConfig, error)
	ReadNotedSpaces         func(ctx context.Context, ids []string) (map[string]string, error)
	ShadowedAssistant       func(ctx context.Context, machine, id string) bool
}

// NewMemoryDream constructs memory dreaming on the root's narrow ports.
func NewMemoryDream(base platform.Base, routes platform.Routes, p MemoryDreamPorts) *memorydream.Component {
	return memorydream.New(memoryDreamHost{Base: base, Routes: routes, memoryDreamPorts: p})
}

type memoryDreamHost struct {
	platform.Base
	platform.Routes
	memoryDreamPorts
}

func (h memoryDreamHost) Binding(ctx context.Context) memorydream.Binding {
	return h.memoryDreamPorts.Binding(ctx)
}
func (h memoryDreamHost) ConversationAvailable(ctx context.Context, machine, id string) error {
	return h.memoryDreamPorts.ConversationAvailable(ctx, machine, id)
}
func (h memoryDreamHost) ConversationIDAvailable(ctx context.Context, id string) error {
	return h.memoryDreamPorts.ConversationIDAvailable(ctx, id)
}
func (h memoryDreamHost) ConversationRowSpace(ctx context.Context, row proto.Session) (string, bool) {
	return h.memoryDreamPorts.ConversationRowSpace(ctx, row)
}
func (h memoryDreamHost) HasBotInboxItem(ctx context.Context, target ownerstyle.Target, chats []*kb.Chat, targetIDs map[string]bool) bool {
	return h.memoryDreamPorts.HasBotInboxItem(ctx, target, chats, targetIDs)
}
func (h memoryDreamHost) HistorySession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	return h.memoryDreamPorts.HistorySession(ctx, machine, sid)
}
func (h memoryDreamHost) HoldDeletes() func() { return h.memoryDreamPorts.HoldDeletes() }
func (h memoryDreamHost) InboxConfigFresh(ctx context.Context) (assistantwire.InboxConfig, error) {
	return h.memoryDreamPorts.InboxConfigFresh(ctx)
}
func (h memoryDreamHost) IsAssistantRow(c proto.Session) bool {
	return h.memoryDreamPorts.IsAssistantRow(c)
}
func (h memoryDreamHost) JustMeNow(machine, session string) bool {
	return h.memoryDreamPorts.JustMeNow(machine, session)
}
func (h memoryDreamHost) KBWriteAllowed(ctx context.Context, text, session string) bool {
	return h.memoryDreamPorts.KBWriteAllowed(ctx, text, session)
}
func (h memoryDreamHost) Knowledge() *knowledge.Component { return h.memoryDreamPorts.Knowledge() }
func (h memoryDreamHost) LogicalIndex() (map[[2]string]*db.LogicalConversation, error) {
	return h.memoryDreamPorts.LogicalIndex()
}
func (h memoryDreamHost) Models() *models.Component { return h.memoryDreamPorts.Models() }
func (h memoryDreamHost) OriginBlocked(ctx context.Context, machine, session string, vis *assistantwire.InboxVisibilityConfig, devices []assistantwire.Device) bool {
	return h.memoryDreamPorts.OriginBlocked(ctx, machine, session, vis, devices)
}
func (h memoryDreamHost) OwnerStyle() *ownerstyle.Component { return h.memoryDreamPorts.OwnerStyle() }
func (h memoryDreamHost) PhysicalLogicalIndex(index map[[2]string]*db.LogicalConversation, machine, session string) (*db.LogicalConversation, error) {
	return h.memoryDreamPorts.PhysicalLogicalIndex(index, machine, session)
}
func (h memoryDreamHost) QueryInboxConfig(ctx context.Context) (assistantwire.InboxConfig, error) {
	return h.memoryDreamPorts.QueryInboxConfig(ctx)
}
func (h memoryDreamHost) ReadNotedSpaces(ctx context.Context, ids []string) (map[string]string, error) {
	return h.memoryDreamPorts.ReadNotedSpaces(ctx, ids)
}
func (h memoryDreamHost) ShadowedAssistant(ctx context.Context, machine, id string) bool {
	return h.memoryDreamPorts.ShadowedAssistant(ctx, machine, id)
}

// RegisterWorkouts registers workout upload routes. It is called only while the Health module is enabled, matching
// the previous conditional route registration.
func RegisterWorkouts(reg *seam.Registry, component *workouts.Component) {
	reg.Register(workoutRoutes{component: component})
}

type workoutRoutes struct{ component *workouts.Component }

func (m workoutRoutes) Name() seam.ModuleName { return seam.NewModuleName("workouts") }
func (m workoutRoutes) Register(k seam.Kernel) {
	m.component.RoutesOn(kernelRoutes{k})
}

// RegisterInboxTranslationRoutes adds translation's routes to the existing inbox module's Kernel, preserving their
// module ownership in the Inbox route list.
func RegisterInboxTranslationRoutes(k seam.Kernel, component *inboxtranslate.Component) {
	component.RoutesOn(kernelRoutes{k})
}

// RegisterMemoryDreaming registers memory dreaming's routes and background loop through the kernel.
func RegisterMemoryDreaming(reg *seam.Registry, dreaming *memorydream.Component) {
	reg.Register(memoryDreamRoutes{component: dreaming})
}

type memoryDreamRoutes struct{ component *memorydream.Component }

func (m memoryDreamRoutes) Name() seam.ModuleName { return seam.NewModuleName("memory-dream") }
func (m memoryDreamRoutes) Register(k seam.Kernel) {
	m.component.RoutesOn(kernelRoutes{k})
	k.Loop(seam.NewLoopName("memory-dream"), m.component.Background().Loop)
}
