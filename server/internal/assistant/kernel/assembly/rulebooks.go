package assembly

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/rulebooks"
	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// RulebooksPorts are the settings, direction, supervision, node and ledger questions the managed rulebooks ask. The
// exported alias names an unexported constructor record, keeping the composition API explicit without adding an
// exported-field record to the domain ratchet.
type RulebooksPorts = rulebooksPorts

type rulebooksPorts struct {
	NodeCall          func(ctx context.Context, machine string, method string, params any, out any) error
	Running           func() bool
	StoreInstalled    func() bool
	SavedRulebooks    func(ctx context.Context) []assistantwire.RulebookConfig
	SavedFactbooks    func(ctx context.Context) []assistantwire.FactbookConfig
	SaveRulebooks     func(ctx context.Context, books []assistantwire.RulebookConfig) error
	SaveFactbooks     func(ctx context.Context, books []assistantwire.FactbookConfig) error
	SettingsChanged   func(ctx context.Context)
	OwnMachine        func(ctx context.Context) string
	MainConversation  func(ctx context.Context) string
	OwnerReader       func(ctx context.Context, machine string, session string) bool
	IsLeader          func(ctx context.Context, id string) bool
	DirectionProject  func(ctx context.Context, id string) (project string, open bool)
	EntriesReadAccess func(id string) (bool, bool)
	EntriesChanged    func(ev assistantwire.AssistantEntriesChanged) error
}

// NewRulebooks constructs the managed rulebooks component on the root's narrow ports.
func NewRulebooks(base platform.Base, p RulebooksPorts) *rulebooks.Component {
	return rulebooks.New(rulebooksHost{Base: base, rulebooksPorts: p})
}

type rulebooksHost struct {
	platform.Base
	rulebooksPorts
}

var _ rulebooks.Host = rulebooksHost{}

func (h rulebooksHost) NodeCall(ctx context.Context, machine string, method string, params any, out any) error {
	return h.rulebooksPorts.NodeCall(ctx, machine, method, params, out)
}

func (h rulebooksHost) Running() bool { return h.rulebooksPorts.Running() }

func (h rulebooksHost) StoreInstalled() bool { return h.rulebooksPorts.StoreInstalled() }

func (h rulebooksHost) SavedRulebooks(ctx context.Context) []assistantwire.RulebookConfig {
	return h.rulebooksPorts.SavedRulebooks(ctx)
}

func (h rulebooksHost) SavedFactbooks(ctx context.Context) []assistantwire.FactbookConfig {
	return h.rulebooksPorts.SavedFactbooks(ctx)
}

func (h rulebooksHost) SaveRulebooks(ctx context.Context, books []assistantwire.RulebookConfig) error {
	return h.rulebooksPorts.SaveRulebooks(ctx, books)
}

func (h rulebooksHost) SaveFactbooks(ctx context.Context, books []assistantwire.FactbookConfig) error {
	return h.rulebooksPorts.SaveFactbooks(ctx, books)
}

func (h rulebooksHost) SettingsChanged(ctx context.Context) { h.rulebooksPorts.SettingsChanged(ctx) }

func (h rulebooksHost) OwnMachine(ctx context.Context) string {
	return h.rulebooksPorts.OwnMachine(ctx)
}

func (h rulebooksHost) MainConversation(ctx context.Context) string {
	return h.rulebooksPorts.MainConversation(ctx)
}

func (h rulebooksHost) OwnerReader(ctx context.Context, machine string, session string) bool {
	return h.rulebooksPorts.OwnerReader(ctx, machine, session)
}

func (h rulebooksHost) IsLeader(ctx context.Context, id string) bool {
	return h.rulebooksPorts.IsLeader(ctx, id)
}

func (h rulebooksHost) DirectionProject(ctx context.Context, id string) (project string, open bool) {
	return h.rulebooksPorts.DirectionProject(ctx, id)
}

func (h rulebooksHost) EntriesReadAccess(id string) (bool, bool) {
	return h.rulebooksPorts.EntriesReadAccess(id)
}

func (h rulebooksHost) EntriesChanged(ev assistantwire.AssistantEntriesChanged) error {
	return h.rulebooksPorts.EntriesChanged(ev)
}

// RegisterRulebooks registers the rulebook_read tool and the rulebook-view loop through the kernel.
func RegisterRulebooks(reg *seam.Registry, component *rulebooks.Component) {
	reg.Register(rulebooks.NewModule(component))
}

// TonecardsPorts are the store, owner voice and proposal questions the tone cards ask, including the chat questions
// supplied through tonecards.Chats.
type TonecardsPorts = tonecardsPorts

type tonecardsPorts struct {
	Store           func() tonecards.Sets
	Now             func() time.Time
	Owner           func(ctx context.Context) string
	AssistantName   func(ctx context.Context) string
	Lang            func(ctx context.Context) assistantwire.ToneLang
	AskOwner        func(ctx context.Context, ask tonecards.Ask) (assistantwire.ToneApprovalID, error)
	Proposal        func(ctx context.Context, id assistantwire.ToneApprovalID) (assistantwire.ToneProposalStatus, error)
	Changed         func(ctx context.Context, rev assistantwire.ToneRevision)
	InternalSources func(ctx context.Context) []string
	OwnerDays       func(ctx context.Context, sources []string, chat string, shape assistantwire.ToneChatShape) *int
}

// NewTonecards constructs the tone cards component on the root's narrow ports; the same adapter answers its Chats
// port.
func NewTonecards(p TonecardsPorts) *tonecards.Component {
	h := tonecardsHost{tonecardsPorts: p}
	return tonecards.New(h).SetChats(h)
}

type tonecardsHost struct{ tonecardsPorts }

var (
	_ tonecards.Host  = tonecardsHost{}
	_ tonecards.Chats = tonecardsHost{}
)

func (h tonecardsHost) Store() tonecards.Sets { return h.tonecardsPorts.Store() }
func (h tonecardsHost) Now() time.Time        { return h.tonecardsPorts.Now() }

func (h tonecardsHost) Owner(ctx context.Context) string { return h.tonecardsPorts.Owner(ctx) }

func (h tonecardsHost) AssistantName(ctx context.Context) string {
	return h.tonecardsPorts.AssistantName(ctx)
}

func (h tonecardsHost) Lang(ctx context.Context) assistantwire.ToneLang {
	return h.tonecardsPorts.Lang(ctx)
}

func (h tonecardsHost) AskOwner(ctx context.Context, ask tonecards.Ask) (assistantwire.ToneApprovalID, error) {
	return h.tonecardsPorts.AskOwner(ctx, ask)
}

func (h tonecardsHost) Proposal(ctx context.Context, id assistantwire.ToneApprovalID) (assistantwire.ToneProposalStatus, error) {
	return h.tonecardsPorts.Proposal(ctx, id)
}

func (h tonecardsHost) Changed(ctx context.Context, rev assistantwire.ToneRevision) {
	h.tonecardsPorts.Changed(ctx, rev)
}

func (h tonecardsHost) InternalSources(ctx context.Context) []string {
	return h.tonecardsPorts.InternalSources(ctx)
}

func (h tonecardsHost) OwnerDays(ctx context.Context, sources []string, chat string, shape assistantwire.ToneChatShape) *int {
	return h.tonecardsPorts.OwnerDays(ctx, sources, chat, shape)
}
