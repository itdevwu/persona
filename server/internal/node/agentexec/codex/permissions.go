package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// policyReply describes a live thread; the thread's policy is not the user's config. Only native, restorable
// workspace policies can be raised; never infer permission from a rollout.
type policyReply struct {
	ApprovalPolicy json.RawMessage `json:"approvalPolicy"`
	Reviewer       string          `json:"approvalsReviewer"`
	Sandbox        json.RawMessage `json:"sandbox"`
	Profile        json.RawMessage `json:"activePermissionProfile"`
	Permissions    json.RawMessage `json:"permissions"`
}

// Turn holds the exact native pair, including the original workspace exclusions.
// The zero value leaves both settings to the launcher.
type Turn struct {
	approval string
	sandbox  sandboxPolicy
}

func (p Turn) matches(target Turn) bool {
	got, want := p.sandbox, target.sandbox
	if p.approval != target.approval || got.Type != want.Type ||
		!sameFlag(got.NetworkAccess, want.NetworkAccess) ||
		!sameFlag(got.ExcludeSlashTmp, want.ExcludeSlashTmp) ||
		!sameFlag(got.ExcludeTmpdirEnvVar, want.ExcludeTmpdirEnvVar) {
		return false
	}
	if got.WritableRoots == nil || want.WritableRoots == nil {
		return got.WritableRoots == want.WritableRoots
	}
	return slices.Equal(*got.WritableRoots, *want.WritableRoots)
}

func sameFlag(a, b *bool) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func (p Turn) mode() string {
	switch p.sandbox.Type {
	case "workspaceWrite":
		if p.approval == "on-request" || p.approval == "untrusted" {
			return proto.ModeDefault
		}
	case "dangerFullAccess":
		if p.approval == "never" {
			return proto.ModeBypass
		}
	}
	return ""
}

// decodeSandbox accepts only the exact restorable shape. The standard JSON
// struct decoder alone would accept case variants, repeated keys and null
// fields. None of those can prove which policy the server applied.
func decodeSandbox(raw json.RawMessage) (sandboxPolicy, bool) {
	var s sandboxPolicy
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return sandboxPolicy{}, false
	}
	for dec.More() {
		name, err := dec.Token()
		if err != nil {
			return sandboxPolicy{}, false
		}
		switch name {
		case "type":
			if s.Type != "" || dec.Decode(&s.Type) != nil || s.Type == "" {
				return sandboxPolicy{}, false
			}
		case "writableRoots":
			if s.WritableRoots != nil || dec.Decode(&s.WritableRoots) != nil || s.WritableRoots == nil {
				return sandboxPolicy{}, false
			}
			for _, root := range *s.WritableRoots {
				if root == "" {
					return sandboxPolicy{}, false
				}
			}
		case "networkAccess":
			if s.NetworkAccess != nil || dec.Decode(&s.NetworkAccess) != nil || s.NetworkAccess == nil {
				return sandboxPolicy{}, false
			}
		case "excludeTmpdirEnvVar":
			if s.ExcludeTmpdirEnvVar != nil || dec.Decode(&s.ExcludeTmpdirEnvVar) != nil || s.ExcludeTmpdirEnvVar == nil {
				return sandboxPolicy{}, false
			}
		case "excludeSlashTmp":
			if s.ExcludeSlashTmp != nil || dec.Decode(&s.ExcludeSlashTmp) != nil || s.ExcludeSlashTmp == nil {
				return sandboxPolicy{}, false
			}
		default:
			return sandboxPolicy{}, false
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return sandboxPolicy{}, false
	}
	switch s.Type {
	case "workspaceWrite":
		return s, s.WritableRoots != nil && s.NetworkAccess != nil && s.ExcludeTmpdirEnvVar != nil && s.ExcludeSlashTmp != nil
	case "dangerFullAccess":
		return s, s.WritableRoots == nil && s.NetworkAccess == nil && s.ExcludeTmpdirEnvVar == nil && s.ExcludeSlashTmp == nil
	default:
		return sandboxPolicy{}, false
	}
}

func (r policyReply) native(raw json.RawMessage) Turn {
	sandbox, ok := decodeSandbox(raw)
	p := Turn{sandbox: sandbox}
	if !ok || r.Permissions != nil || r.Reviewer != "user" || json.Unmarshal(r.ApprovalPolicy, &p.approval) != nil || p.mode() == "" {
		return Turn{}
	}
	if len(r.Profile) > 0 && string(r.Profile) != "null" {
		var profile struct {
			ID      string
			Extends *string
		}
		if json.Unmarshal(r.Profile, &profile) != nil || profile.Extends != nil || !(profile.ID == ":workspace" && p.mode() == proto.ModeDefault || profile.ID == ":danger-full-access" && p.mode() == proto.ModeBypass) {
			return Turn{}
		}
	}
	return p
}

// ThreadPermissions belongs to one live thread. Copy snapshots and mutate only
// under its connection lock. A zero value confers no control.
type ThreadPermissions struct {
	current, workspace Turn
	picked             string // Assistant mode confirmed on this connection, not an inherited launch default.
	revision           uint64
	changed            chan struct{}
	uncertain          bool
	supported          bool
}

// SettingsEvent is the native thread/settings/updated payload, not a turn reply.
type SettingsEvent struct{ wire settingsWire }

type settingsWire struct {
	policyReply
	SandboxPolicy json.RawMessage `json:"sandboxPolicy"`
	Model         string          `json:"model"`
	Effort        string          `json:"effort"`
	ServiceTier   json.RawMessage `json:"serviceTier"`
}

func (e *SettingsEvent) UnmarshalJSON(raw []byte) error {
	return json.Unmarshal(raw, &e.wire)
}

func (e SettingsEvent) HasPolicy() bool {
	r := e.wire
	return r.ApprovalPolicy != nil || r.SandboxPolicy != nil || r.Sandbox != nil || r.Permissions != nil || r.Profile != nil || r.Reviewer != ""
}

func (e SettingsEvent) ServiceTier() json.RawMessage { return e.wire.ServiceTier }

// ApplySettings rejects duplicate representations and partial confirmations.
// A model-less event cannot attest a combined settings request.
func (p *ThreadPermissions) ApplySettings(e SettingsEvent) {
	r := e.wire
	sandbox := r.SandboxPolicy
	if r.Sandbox != nil || p.changed != nil && r.Model == "" {
		sandbox = nil
	}
	p.observe(r.policyReply, sandbox)
}

// ApplyRemote keeps the previous model when an external update omits it.
func (p *ThreadPermissions) ApplyRemote(e SettingsEvent, model string) (string, string) {
	p.ApplySettings(e)
	return e.ModelOr(model), e.wire.Effort
}

func (e SettingsEvent) ModelOr(model string) string {
	if e.wire.Model != "" {
		return e.wire.Model
	}
	return model
}

func (e SettingsEvent) Effort() string { return e.wire.Effort }

func (p *ThreadPermissions) observe(reply policyReply, sandbox json.RawMessage) {
	p.current = reply.native(sandbox)
	if p.current.mode() == proto.ModeDefault && !p.uncertain && p.changed == nil {
		p.workspace = p.current
	}
	p.revision++
	if p.changed != nil {
		close(p.changed)
		p.changed = nil
	}
}

func (p ThreadPermissions) target(mode string) Turn {
	if mode == proto.ModeDefault && p.workspace.mode() == proto.ModeDefault {
		return p.workspace
	}
	// A thread first seen in full access has no previous workspace policy.
	// Use the restricted workspace (network off), never the launcher's flags.
	spec := SpecFor(CapabilityWorkspace)
	if mode == proto.ModeBypass {
		spec = SpecFor(CapabilityFull)
	}
	sandbox := spec.sandbox("")
	if mode == proto.ModeDefault {
		*sandbox.ExcludeTmpdirEnvVar, *sandbox.ExcludeSlashTmp = true, true
	}
	return Turn{approval: spec.approval, sandbox: sandbox}
}

// A missing response, unsupported server, or managed requirements cannot
// establish that changing both directions is permitted.
func UnmanagedPermissions(ctx context.Context, rpc ModelCall) bool {
	call, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var reply struct {
		Requirements json.RawMessage `json:"requirements"`
	}
	return rpc(call, "configRequirements/read", struct{}{}, &reply) == nil && string(reply.Requirements) == "null"
}

// With just threadId this method changes no field. A successful empty
// response proves method availability only, never a policy change.
func supportsThreadSettings(ctx context.Context, rpc ModelCall, thread string) bool {
	call, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var reply json.RawMessage
	if thread == "" || rpc(call, "thread/settings/update", settingsUpdate{ThreadID: thread}, &reply) != nil {
		return false
	}
	var compact bytes.Buffer
	return json.Compact(&compact, reply) == nil && compact.String() == "{}"
}

// Probe requires evidence of a restorable policy and an unrestricted, capable server.
func (p ThreadPermissions) Probe(ctx context.Context, rpc ModelCall, thread string) bool {
	return p.Mode() != "" && UnmanagedPermissions(ctx, rpc) && supportsThreadSettings(ctx, rpc, thread)
}

func (p ThreadPermissions) Mode() string     { return p.current.mode() }
func (p ThreadPermissions) Uncertain() bool  { return p.uncertain }
func (p ThreadPermissions) Supported() bool  { return p.supported }
func (p ThreadPermissions) Revision() uint64 { return p.revision }
func (p *ThreadPermissions) Enable()         { p.supported = true }
func (p *ThreadPermissions) Disable()        { p.supported = false }

// Invalidate wakes any pending update without confirming it.
func (p *ThreadPermissions) Invalidate() {
	p.observe(policyReply{}, nil)
	p.supported = false
}

// Project never advertises elevation when a previous write was ambiguous.
func (p ThreadPermissions) Project(s *proto.Session, unmanaged bool) {
	s.PermissionMode = p.Mode()
	if p.uncertain {
		s.PermissionMode = ""
		if unmanaged {
			s.Capabilities.PermissionModes = proto.PermissionModeSetOf(proto.ModeDefault)
		}
		return
	}
	if unmanaged {
		s.Capabilities.PermissionModes = proto.PermissionModeSetOf(proto.ModeDefault, proto.ModeBypass)
	}
}

// AllowsTurn prevents fallback to a wider launcher policy after an external edit.
func (p ThreadPermissions) AllowsTurn(mode string) bool {
	return !p.uncertain && (p.picked == "" || p.picked != mode || p.Mode() == mode)
}

// ForTurn preserves a confirmed workspace rather than rebuilding the launch
// defaults, which can grant a wider set of writable roots.
func (p ThreadPermissions) ForTurn(mode, memDir string) Turn {
	if mode == "" {
		return Turn{}
	}
	if mode == p.picked {
		return p.current
	}
	return PolicyFor(mode).Turn(memDir)
}

// ProjectTurn supplies a copy to the legacy turn/start and attestation adapter.
func (p Turn) ProjectTurn() (string, sandboxPolicy) {
	s := p.sandbox
	if s.NetworkAccess != nil {
		s.NetworkAccess = new(*s.NetworkAccess)
	}
	if s.WritableRoots != nil {
		s.WritableRoots = new(slices.Clone(*s.WritableRoots))
		s.ExcludeSlashTmp = new(*s.ExcludeSlashTmp)
		s.ExcludeTmpdirEnvVar = new(*s.ExcludeTmpdirEnvVar)
	}
	return p.approval, s
}

// SamePolicy compares the exact sandbox, including all workspace exclusions.
func (p ThreadPermissions) SamePolicy(other ThreadPermissions) bool {
	return p.current.matches(other.current)
}

// CanChange restricts recovery to the known workspace, never full access.
func (p ThreadPermissions) CanChange(mode string) bool {
	return mode == proto.ModeDefault || mode == proto.ModeBypass && !p.uncertain
}

// PermissionChange tracks a single write. The empty RPC reply is not proof:
// only a newer event with the exact target on the same live thread can confirm it.
type PermissionChange struct {
	prior     ThreadPermissions
	target    Turn
	mode      string
	settings  ModelChange
	assistant bool
	changed   chan struct{}
}

// Begin runs under the connection lock after checking ownership. Assistant
// effort-only writes still need proof that the native policy was preserved.
func (p *ThreadPermissions) Begin(prior ThreadPermissions, mode string, settings ModelChange, model, effort string, assistant bool) (PermissionChange, bool) {
	if !p.supported || p.revision != prior.revision || p.changed != nil || p.Mode() == "" || !(p.CanChange(mode) || assistant && mode == "" && !p.uncertain) {
		return PermissionChange{}, false
	}
	target := p.current
	if mode != "" {
		target = p.target(mode)
	}
	change := PermissionChange{prior: prior, target: target, mode: mode, settings: settings, assistant: assistant}
	same := p.Mode() == mode
	if assistant {
		same = p.current.matches(target)
	}
	if !p.uncertain && same && settings.Matches(model, effort) {
		if assistant && mode != "" {
			p.picked = mode
		}
		return change, true
	}
	change.changed = make(chan struct{})
	p.changed = change.changed
	return change, true
}

func (u PermissionChange) Needed() bool { return u.changed != nil }

func (u PermissionChange) Update(ctx context.Context, call ModelCall, thread string, done <-chan struct{}) error {
	params := u.settings.Params(thread)
	if u.mode != "" {
		params.ApprovalPolicy = u.target.approval
		params.SandboxPolicy = &u.target.sandbox
	}
	if err := call(ctx, "thread/settings/update", params, nil); err != nil {
		return err
	}
	select {
	case <-u.changed:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return errors.New("Codex connection closed before settings confirmation")
	}
}

// Finish keeps a rejected, unchanged policy intact. A lost reply, stale event or
// mismatched policy blocks further turns. For Assistant a combined edit must also
// attest the effective model and effort before the next native queued turn.
func (p *ThreadPermissions) Finish(u PermissionChange, live bool, err error, refused bool, model, effort string) bool {
	p.changed = nil
	confirmed := live && err == nil && p.revision > u.prior.revision && p.current.matches(u.target)
	if u.assistant {
		confirmed = confirmed && u.settings.Matches(model, effort)
	}
	if !refused || !p.SamePolicy(u.prior) {
		p.uncertain = !confirmed
	}
	if confirmed && u.assistant && u.mode != "" {
		p.picked = u.mode
	}
	return confirmed
}
