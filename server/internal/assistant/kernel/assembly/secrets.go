package assembly

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/secrets"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// SecretsPorts are the session, device and card questions the secret cards ask. The exported alias names an
// unexported constructor record, keeping the composition API explicit without adding an exported-field record to
// the domain ratchet.
type SecretsPorts = secretsPorts

type secretsPorts struct {
	AskSecretForm    func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error)
	HandoffApprover  func(id string) (string, bool)
	OwnerCardMaxWait func() time.Duration
	HandoffCardWait  func() time.Duration
	RunCardWait      func() time.Duration
	KnowsMachine     func(machine string) bool
	MachineByName    func(ctx context.Context, id string) (assistantwire.Device, bool)
	MachineIDs       func(ctx context.Context) string
	MachineName      func(id string) string
	VerifySession    func(ctx context.Context, machine, sid string, assumePresent bool) (proto.Session, bool, bool, error)
	AssistantCaller  func(ctx context.Context, machine, session string) bool
	IsGuestSession   func(ctx context.Context, machine, session string) (bool, error)
	Refs             func() models.LauncherSecrets
}

// NewSecrets constructs the password and 1Password cards on the root's narrow ports, keeping their approved writes in
// approvals.
func NewSecrets(base platform.Base, approvals *secrets.Approvals, p SecretsPorts) *secrets.Component {
	return secrets.New(secretsHost{Base: base, secretsPorts: p}, approvals)
}

type secretsHost struct {
	platform.Base
	secretsPorts
}

var _ secrets.Host = secretsHost{}

func (h secretsHost) AskSecretForm(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	return h.secretsPorts.AskSecretForm(ctx, ix)
}

func (h secretsHost) HandoffApprover(id string) (string, bool) {
	return h.secretsPorts.HandoffApprover(id)
}

func (h secretsHost) OwnerCardMaxWait() time.Duration { return h.secretsPorts.OwnerCardMaxWait() }
func (h secretsHost) HandoffCardWait() time.Duration  { return h.secretsPorts.HandoffCardWait() }
func (h secretsHost) RunCardWait() time.Duration      { return h.secretsPorts.RunCardWait() }

func (h secretsHost) KnowsMachine(machine string) bool { return h.secretsPorts.KnowsMachine(machine) }

func (h secretsHost) MachineByName(ctx context.Context, id string) (assistantwire.Device, bool) {
	return h.secretsPorts.MachineByName(ctx, id)
}

func (h secretsHost) MachineIDs(ctx context.Context) string { return h.secretsPorts.MachineIDs(ctx) }
func (h secretsHost) MachineName(id string) string          { return h.secretsPorts.MachineName(id) }

func (h secretsHost) VerifySession(ctx context.Context, machine, sid string, assumePresent bool) (proto.Session, bool, bool, error) {
	return h.secretsPorts.VerifySession(ctx, machine, sid, assumePresent)
}

func (h secretsHost) AssistantCaller(ctx context.Context, machine, session string) bool {
	return h.secretsPorts.AssistantCaller(ctx, machine, session)
}

func (h secretsHost) IsGuestSession(ctx context.Context, machine, session string) (bool, error) {
	return h.secretsPorts.IsGuestSession(ctx, machine, session)
}

func (h secretsHost) Refs() models.LauncherSecrets { return h.secretsPorts.Refs() }
