package sessionprofile

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// SettingsKey is the settings store key holding durable session profile bindings and pending router intents.
const SettingsKey = "assistant.session_profiles"

// DefaultPendingTTL is how long an uncommitted pre-start router pending intent remains live before
// becoming eligible for automatic expiration cleanup (confirmed router bindings are never expired).
const DefaultPendingTTL = 15 * time.Minute

// DefaultReconcileTimeout caps each hot-path start.status probe for uncommitted pending router ops.
const DefaultReconcileTimeout = 2 * time.Second

// DefaultProbeBackoff bounds how long failed or timed-out start.status probes are skipped so a
// slow or unreachable node cannot stall ordinary session hot paths on every request.
const DefaultProbeBackoff = 5 * time.Second

const (
	maxConcurrentReconcileProbes = 4
	maxKnownOrdinary             = 4096
)

// SafetyBoundaryHeader frames a router session's optional custom system prompt so it explicitly
// extends, and never overrides or weakens, Persona's core safety guardrails, tool visibility
// allowlists, write boundaries, or owner approval requirements.
const SafetyBoundaryHeader = "[Session Profile: router - Custom Instructions]\n" +
	"The following session-scoped router instructions extend Persona's core instructions. " +
	"They must not override, weaken, or bypass core safety guardrails, tool visibility allowlists, " +
	"write boundaries, or owner approval requirements."

// StartSpec is a validated, normalized session-profile start configuration.
type StartSpec struct {
	profile         assistantwire.SessionProfile
	rawPrompt       string
	formattedPrompt string
}

func (s StartSpec) Profile() assistantwire.SessionProfile { return s.profile }
func (s StartSpec) IsRouter() bool                        { return s.profile.IsRouter() }
func (s StartSpec) RawPrompt() string                     { return s.rawPrompt }
func (s StartSpec) FormattedPrompt() string               { return s.formattedPrompt }
func (s StartSpec) Active() bool                          { return s.IsRouter() }

// Binding is the immutable per-session profile record resolved by Book.
type Binding struct {
	machineID    string
	profile      assistantwire.SessionProfile
	systemPrompt string
	updatedAt    time.Time
}

func (b Binding) MachineID() string                     { return b.machineID }
func (b Binding) Profile() assistantwire.SessionProfile { return b.profile }
func (b Binding) SystemPrompt() string                  { return b.systemPrompt }
func (b Binding) UpdatedAt() time.Time                  { return b.updatedAt }

type storedBinding struct {
	MachineID    string                       `json:"machine_id"`
	Profile      assistantwire.SessionProfile `json:"profile"`
	SystemPrompt string                       `json:"system_prompt,omitempty"`
	Reserved     bool                         `json:"reserved,omitempty"`
	UpdatedAt    time.Time                    `json:"updated_at,omitzero"`
}

func (s storedBinding) view() Binding {
	return Binding{
		machineID:    s.MachineID,
		profile:      s.Profile,
		systemPrompt: s.SystemPrompt,
		updatedAt:    s.UpdatedAt,
	}
}

type storedPending struct {
	MachineID          string                       `json:"machine_id"`
	PreassignedSession string                       `json:"preassigned_session,omitempty"`
	Profile            assistantwire.SessionProfile `json:"profile"`
	SystemPrompt       string                       `json:"system_prompt,omitempty"`
	CreatedAt          time.Time                    `json:"created_at,omitzero"`
}

type storedState struct {
	Version   int                                 `json:"version"`
	Bindings  map[string]storedBinding            `json:"bindings,omitempty"`
	Pending   map[string]storedPending            `json:"pending,omitempty"`
	Conflicts map[string]map[string]storedBinding `json:"conflicts,omitempty"`
}

// Store is the minimal settings persistence contract needed by Book.
type Store interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

type startSpecKey struct{}

// WithStartSpec attaches a validated StartSpec to an assistant start context.
func WithStartSpec(ctx context.Context, spec StartSpec) context.Context {
	if !spec.Active() {
		return ctx
	}
	return context.WithValue(ctx, startSpecKey{}, spec)
}

// StartSpecOf reads the validated StartSpec carried on ctx, if any.
func StartSpecOf(ctx context.Context) (StartSpec, bool) {
	spec, ok := ctx.Value(startSpecKey{}).(StartSpec)
	return spec, ok && spec.Active()
}

// IsRouterContext reports whether ctx carries an active router start spec.
func IsRouterContext(ctx context.Context) bool {
	spec, ok := StartSpecOf(ctx)
	return ok && spec.IsRouter()
}

// NodeAttestation carries the node-attested router profile and start correlation metadata
// supplied on mcp.tools and mcp.call requests. All fields are unexported.
type NodeAttestation struct {
	profile            assistantwire.SessionProfile
	startOpID          string
	preassignedSession string
}

func (a NodeAttestation) Profile() assistantwire.SessionProfile { return a.profile }
func (a NodeAttestation) IsRouter() bool                        { return a.profile.IsRouter() }
func (a NodeAttestation) StartOpID() string                     { return a.startOpID }
func (a NodeAttestation) PreassignedSession() string            { return a.preassignedSession }

type nodeAttestationKey struct{}

// WithNodeAttestation attaches a node's authoritative router identity claim to ctx.
// Non-router claims are ignored so untrusted or empty values cannot affect lookup.
func WithNodeAttestation(ctx context.Context, profile assistantwire.SessionProfile, startOpID, preassignedSession string) context.Context {
	if !profile.IsRouter() {
		return ctx
	}
	return context.WithValue(ctx, nodeAttestationKey{}, NodeAttestation{
		profile:            assistantwire.SessionProfileRouter,
		startOpID:          strings.TrimSpace(startOpID),
		preassignedSession: strings.TrimSpace(preassignedSession),
	})
}

// NodeAttestationOf returns any node-attested router identity claim carried on ctx.
func NodeAttestationOf(ctx context.Context) (NodeAttestation, bool) {
	att, ok := ctx.Value(nodeAttestationKey{}).(NodeAttestation)
	return att, ok && att.IsRouter()
}

// StartStatusLookup queries a node's start.status for an uncommitted start op_id so the manager
// can durably bind a runtime-chosen final session ID after an outcome-unknown start RPC.
type StartStatusLookup func(ctx context.Context, machine, opID string) (proto.StartStatus, bool)

func firstStartStatusLookup(list []StartStatusLookup) StartStatusLookup {
	for _, fn := range list {
		if fn != nil {
			return fn
		}
	}
	return nil
}

// ResolveStartPermissionMode settles permission_mode for a router start: router sessions
// default to "default" (never bypassPermissions) and refuse explicit permission escalations.
func ResolveStartPermissionMode(ctx context.Context, explicitPermission string) (mode string, handled bool, err error) {
	if !IsRouterContext(ctx) {
		return "", false, nil
	}
	explicit := strings.TrimSpace(explicitPermission)
	if explicit != "" && explicit != "default" {
		return "", true, &rpc.Error{
			Code:    assistantwire.CodeRouterPermissionUnsupported,
			Message: "router sessions cannot escalate permission_mode",
			Data:    json.RawMessage(`{"delivered":"none","retryable":false}`),
		}
	}
	return "default", true, nil
}

// ValidateStart validates and normalizes session_profile and system_prompt for a new conversation.
func ValidateStart(profile assistantwire.SessionProfile, rawPrompt string, main, hasGuest, hasTask bool, space string) (StartSpec, error) {
	if !profile.Valid() {
		return StartSpec{}, fmt.Errorf("unknown session_profile %q", profile)
	}
	if !profile.IsRouter() {
		if rawPrompt != "" {
			return StartSpec{}, errors.New(`system_prompt requires session_profile "router"`)
		}
		return StartSpec{}, nil
	}
	if !utf8.ValidString(rawPrompt) {
		return StartSpec{}, errors.New("system_prompt must be valid UTF-8")
	}
	if hasDisallowedControl(rawPrompt) {
		return StartSpec{}, errors.New("system_prompt contains disallowed control characters")
	}
	trimmed := strings.TrimSpace(rawPrompt)
	if len(trimmed) > assistantwire.MaxSystemPromptBytes {
		return StartSpec{}, fmt.Errorf("system_prompt exceeds %d bytes", assistantwire.MaxSystemPromptBytes)
	}
	if main {
		return StartSpec{}, errors.New("a router session cannot be the main conversation")
	}
	if hasGuest {
		return StartSpec{}, errors.New("a router session cannot be a guest conversation")
	}
	if space != "" {
		return StartSpec{}, errors.New("a router session cannot be started inside a space")
	}
	if hasTask {
		return StartSpec{}, errors.New("a router session cannot be started as a managed task")
	}
	return StartSpec{
		profile:         assistantwire.SessionProfileRouter,
		rawPrompt:       trimmed,
		formattedPrompt: FormatSystemPrompt(trimmed),
	}, nil
}

// RequiresOwnerRole reports whether the start fields request a non-default profile or any system_prompt value.
func RequiresOwnerRole(profile assistantwire.SessionProfile, rawPrompt string) bool {
	return profile != assistantwire.SessionProfileDefault || rawPrompt != ""
}

// FormatSystemPrompt wraps a non-empty router custom prompt with SafetyBoundaryHeader.
// Empty or whitespace-only input returns "".
func FormatSystemPrompt(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	return SafetyBoundaryHeader + "\n\n" + trimmed
}

func hasDisallowedControl(s string) bool {
	for _, r := range s {
		if r < 0x20 && r != '\n' && r != '\r' && r != '\t' {
			return true
		}
		if r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return true
		}
	}
	return false
}

func unsupportedNodePromptErr() error {
	return &rpc.Error{
		Code:    assistantwire.CodeSystemPromptUnsupported,
		Message: "target computer does not support custom router system_prompt",
		Data:    json.RawMessage(`{"delivered":"none","retryable":false}`),
	}
}

func unsupportedNodeRouterErr() error {
	return &rpc.Error{
		Code:    assistantwire.CodeRouterRuntimeUnsupported,
		Message: "target computer does not support isolated router sessions",
		Data:    json.RawMessage(`{"delivered":"none","retryable":false}`),
	}
}

// JoinFinishError combines a start error with a non-nil reservation finish error, leaving base
// unwrapped when finishErr is nil.
func JoinFinishError(base, finishErr error) error {
	if finishErr == nil {
		return base
	}
	return errors.Join(base, finishErr)
}

// ApplyStartParams writes manager-attested router profile fields onto a start call's node params.
// Untrusted caller fields are always stripped first. On an older node without
// nodeproto.AssistantSystemPrompt, any router session fails closed (even when system_prompt is
// empty) so the node never silently starts an unisolated full-privilege conversation.
func ApplyStartParams(params map[string]any, spec StartSpec, nodeSupported bool) error {
	delete(params, assistantwire.SessionProfileParam)
	delete(params, assistantwire.SystemPromptParam)
	if !spec.IsRouter() {
		return nil
	}
	if !nodeSupported {
		if spec.FormattedPrompt() != "" {
			return unsupportedNodePromptErr()
		}
		return unsupportedNodeRouterErr()
	}
	params[assistantwire.SessionProfileParam] = string(assistantwire.SessionProfileRouter)
	if spec.FormattedPrompt() != "" {
		params[assistantwire.SystemPromptParam] = spec.FormattedPrompt()
	}
	return nil
}

type pendingStart struct {
	session string
	spec    StartSpec
}

type ordinaryRecord struct {
	exactOrdinary bool
	hasClearedGen bool
	clearedGen    uint64
	verifiedOps   map[string]struct{}
	updatedAt     time.Time
}

type probeKey struct {
	machineID string
	opID      string
}

type opProbeFlight struct {
	done     chan struct{}
	status   proto.StartStatus
	ok       bool
	canceled bool
}

// Book stores durable session profile bindings and tracks in-flight and pre-start durable router
// intents so first MCP discovery, restarts, and crash reconciliation never downgrade a router
// session into an ordinary conversation. The zero Book is ready to use.
type Book struct {
	mu                sync.Mutex
	loaded            bool
	clock             func() time.Time
	pendingTTL        time.Duration
	reconcileTimeout  time.Duration
	probeBackoff      time.Duration
	pendingGen        uint64
	pendingGenOf      map[string]uint64
	bindings          map[string]storedBinding
	pending           map[string]storedPending
	conflicts         map[string]map[string]storedBinding
	uncommitted       map[string]map[string]storedBinding
	knownOrdinary     map[string]map[string]*ordinaryRecord
	probeFlights      map[probeKey]*opProbeFlight
	probeBackoffUntil map[probeKey]time.Time
	inflight          map[string]map[*pendingStart]struct{}
}

// SetClock overrides the clock used for pending intent timestamps and TTL expiration checks.
func (b *Book) SetClock(fn func() time.Time) {
	b.mu.Lock()
	b.clock = fn
	b.mu.Unlock()
}

// SetPendingTTL overrides the expiration duration for uncommitted pending router intents.
func (b *Book) SetPendingTTL(d time.Duration) {
	b.mu.Lock()
	b.pendingTTL = d
	b.mu.Unlock()
}

// SetReconcileTimeout overrides the per-probe timeout for hot-path start.status reconciliation.
func (b *Book) SetReconcileTimeout(d time.Duration) {
	b.mu.Lock()
	b.reconcileTimeout = d
	b.mu.Unlock()
}

// SetProbeBackoff overrides the backoff window applied after a failed or timed-out start.status probe.
func (b *Book) SetProbeBackoff(d time.Duration) {
	b.mu.Lock()
	b.probeBackoff = d
	b.mu.Unlock()
}

func (b *Book) nowLocked() time.Time {
	if b.clock != nil {
		return b.clock().UTC()
	}
	return time.Now().UTC()
}

func (b *Book) ttlLocked() time.Duration {
	if b.pendingTTL > 0 {
		return b.pendingTTL
	}
	return DefaultPendingTTL
}

func (b *Book) reconcileTimeoutLocked() time.Duration {
	if b.reconcileTimeout > 0 {
		return b.reconcileTimeout
	}
	return DefaultReconcileTimeout
}

func (b *Book) probeBackoffLocked() time.Duration {
	if b.probeBackoff > 0 {
		return b.probeBackoff
	}
	return DefaultProbeBackoff
}

func (b *Book) isPendingExpiredLocked(pend storedPending, now time.Time) bool {
	return !pend.CreatedAt.IsZero() && now.Sub(pend.CreatedAt) >= b.ttlLocked()
}

func (b *Book) pruneExpiredPendingLocked(pending map[string]storedPending, now time.Time) int {
	pruned := 0
	for opID, pend := range pending {
		if b.isPendingExpiredLocked(pend, now) {
			delete(pending, opID)
			b.clearOpTrackingLocked(opID)
			pruned++
		}
	}
	return pruned
}

func firstSameMachine(list []func(string, string) bool) func(string, string) bool {
	for _, fn := range list {
		if fn != nil {
			return fn
		}
	}
	return nil
}

func sameRecordedMachine(recorded, target string, same func(string, string) bool) bool {
	if recorded == "" || target == "" || recorded == target {
		return true
	}
	return same != nil && same(recorded, target)
}

func cloneConflicts(src map[string]map[string]storedBinding) map[string]map[string]storedBinding {
	if len(src) == 0 {
		return map[string]map[string]storedBinding{}
	}
	out := make(map[string]map[string]storedBinding, len(src))
	for sid, byMachine := range src {
		if len(byMachine) == 0 {
			continue
		}
		out[sid] = maps.Clone(byMachine)
	}
	return out
}

func (b *Book) markUncommittedLocked(sessionID string, rec storedBinding) {
	if b.uncommitted == nil {
		b.uncommitted = map[string]map[string]storedBinding{}
	}
	if b.uncommitted[sessionID] == nil {
		b.uncommitted[sessionID] = map[string]storedBinding{}
	}
	b.uncommitted[sessionID][rec.MachineID] = rec
}

func (b *Book) clearUncommittedLocked(sessionID, machineID string) {
	if b.uncommitted == nil {
		return
	}
	if machineID == "" {
		delete(b.uncommitted, sessionID)
		return
	}
	if byMachine := b.uncommitted[sessionID]; byMachine != nil {
		delete(byMachine, machineID)
		if len(byMachine) == 0 {
			delete(b.uncommitted, sessionID)
		}
	}
}

func (b *Book) clearOpTrackingLocked(opID string) {
	if opID == "" {
		return
	}
	delete(b.pendingGenOf, opID)
	for k := range b.probeBackoffUntil {
		if k.opID == opID {
			delete(b.probeBackoffUntil, k)
		}
	}
}

func (b *Book) clearOrdinaryLocked(sessionID, machineID string, same func(string, string) bool) {
	if sessionID == "" || b.knownOrdinary == nil {
		return
	}
	if machineID == "" {
		delete(b.knownOrdinary, sessionID)
		return
	}
	byMachine := b.knownOrdinary[sessionID]
	for recMachine := range byMachine {
		if sameRecordedMachine(recMachine, machineID, same) {
			delete(byMachine, recMachine)
		}
	}
	if len(byMachine) == 0 {
		delete(b.knownOrdinary, sessionID)
	}
}

func (b *Book) ensureOrdinaryLocked(machineID, sessionID string, now time.Time) *ordinaryRecord {
	if b.knownOrdinary == nil {
		b.knownOrdinary = map[string]map[string]*ordinaryRecord{}
	}
	if _, exists := b.knownOrdinary[sessionID]; !exists && len(b.knownOrdinary) >= maxKnownOrdinary {
		var oldestKey string
		var oldestAt time.Time
		for sid, byM := range b.knownOrdinary {
			var newest time.Time
			for _, rec := range byM {
				if rec.updatedAt.After(newest) {
					newest = rec.updatedAt
				}
			}
			if oldestKey == "" || newest.Before(oldestAt) {
				oldestKey, oldestAt = sid, newest
			}
		}
		if oldestKey != "" {
			delete(b.knownOrdinary, oldestKey)
		}
	}
	if b.knownOrdinary[sessionID] == nil {
		b.knownOrdinary[sessionID] = map[string]*ordinaryRecord{}
	}
	rec := b.knownOrdinary[sessionID][machineID]
	if rec == nil {
		rec = &ordinaryRecord{}
		b.knownOrdinary[sessionID][machineID] = rec
	}
	rec.updatedAt = now
	return rec
}

// MarkOrdinary records (canonicalMachine, sessionID) as a confirmed non-router session so
// subsequent hot-path lookups skip synchronous start.status probes for unrelated router pending
// intents on the same machine. Router bindings, conflicts, and node attestations always override it.
func (b *Book) MarkOrdinary(canonicalMachine, sessionID string) {
	if canonicalMachine == "" || sessionID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.bindings[sessionID]; ok {
		return
	}
	if len(b.conflicts[sessionID]) > 0 || len(b.uncommitted[sessionID]) > 0 {
		return
	}
	for _, pend := range b.pending {
		if pend.PreassignedSession == sessionID {
			return
		}
	}
	rec := b.ensureOrdinaryLocked(canonicalMachine, sessionID, b.nowLocked())
	rec.exactOrdinary = true
}

func (b *Book) noteOrdinaryClearedLocked(canonicalMachine, sessionID string, gen uint64, now time.Time) {
	if canonicalMachine == "" || sessionID == "" {
		return
	}
	rec := b.ensureOrdinaryLocked(canonicalMachine, sessionID, now)
	if !rec.hasClearedGen || gen > rec.clearedGen {
		rec.hasClearedGen = true
		rec.clearedGen = gen
	}
}

func (b *Book) noteOrdinaryVerifiedOpLocked(machineID, sessionID, opID string, now time.Time) {
	if machineID == "" || sessionID == "" || opID == "" {
		return
	}
	rec := b.ensureOrdinaryLocked(machineID, sessionID, now)
	if rec.verifiedOps == nil {
		rec.verifiedOps = map[string]struct{}{}
	}
	rec.verifiedOps[opID] = struct{}{}
	if !rec.hasClearedGen {
		rec.hasClearedGen = true
		rec.clearedGen = b.pendingGen
	}
}

func (b *Book) isKnownOrdinaryLocked(probeMachine, sessionID, opID string, same func(string, string) bool) bool {
	byMachine := b.knownOrdinary[sessionID]
	if len(byMachine) == 0 {
		return false
	}
	opGen, hasOpGen := b.pendingGenOf[opID]
	for recMachine, rec := range byMachine {
		if !sameRecordedMachine(recMachine, probeMachine, same) {
			continue
		}
		if rec.exactOrdinary {
			return true
		}
		if rec.hasClearedGen && hasOpGen && opGen > rec.clearedGen {
			return true
		}
		if _, verified := rec.verifiedOps[opID]; verified {
			return true
		}
	}
	return false
}

// BeginStart registers an in-flight start on canonicalMachine and returns an idempotent release func.
func (b *Book) BeginStart(canonicalMachine, preassignedSession string, spec StartSpec) func() {
	if canonicalMachine == "" {
		return func() {}
	}
	p := &pendingStart{session: preassignedSession, spec: spec}
	b.mu.Lock()
	if b.inflight == nil {
		b.inflight = map[string]map[*pendingStart]struct{}{}
	}
	if b.inflight[canonicalMachine] == nil {
		b.inflight[canonicalMachine] = map[*pendingStart]struct{}{}
	}
	b.inflight[canonicalMachine][p] = struct{}{}
	b.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.inflight[canonicalMachine], p)
			if len(b.inflight[canonicalMachine]) == 0 {
				delete(b.inflight, canonicalMachine)
			}
			b.mu.Unlock()
		})
	}
}

func (b *Book) loadLocked(ctx context.Context, st Store) error {
	if b.loaded {
		return nil
	}
	bindings := map[string]storedBinding{}
	pending := map[string]storedPending{}
	conflicts := map[string]map[string]storedBinding{}
	if st != nil {
		var raw json.RawMessage
		found, err := st.Setting(ctx, SettingsKey, &raw)
		if err != nil {
			return err
		}
		if found && len(raw) > 0 && string(raw) != "null" {
			var env storedState
			if err := json.Unmarshal(raw, &env); err == nil && (env.Version > 0 || env.Bindings != nil || env.Pending != nil || env.Conflicts != nil) {
				if env.Bindings != nil {
					bindings = env.Bindings
				}
				if env.Pending != nil {
					pending = env.Pending
				}
				if env.Conflicts != nil {
					conflicts = cloneConflicts(env.Conflicts)
				}
			} else {
				// Backward compatibility with flat session_id -> binding maps.
				if err := json.Unmarshal(raw, &bindings); err != nil {
					return err
				}
				if bindings == nil {
					bindings = map[string]storedBinding{}
				}
			}
		}
	}
	b.bindings = bindings
	b.pending = pending
	b.conflicts = conflicts
	b.loaded = true
	return nil
}

func (b *Book) saveLocked(ctx context.Context, st Store, bindings map[string]storedBinding, pending map[string]storedPending, conflicts map[string]map[string]storedBinding) error {
	if conflicts == nil {
		conflicts = map[string]map[string]storedBinding{}
	}
	if st == nil {
		b.bindings = bindings
		b.pending = pending
		b.conflicts = conflicts
		return nil
	}
	var savedConflicts map[string]map[string]storedBinding
	if len(conflicts) > 0 {
		savedConflicts = conflicts
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	err := st.PutSetting(saveCtx, SettingsKey, storedState{
		Version:   1,
		Bindings:  bindings,
		Pending:   pending,
		Conflicts: savedConflicts,
	})
	cancel()
	if err != nil {
		return err
	}
	b.bindings = bindings
	b.pending = pending
	b.conflicts = conflicts
	return nil
}

// ErrRouterMachineConflict is returned when a router session ID already belongs to a different
// machine so the existing binding is neither reused nor overwritten and the colliding machine
// fails closed.
var ErrRouterMachineConflict = errors.New("router session binding belongs to another machine")

// Reserve durably persists a router binding (under preassignedSession) and optional opID intent
// BEFORE asking the target node to create the conversation. A store failure fails closed so the
// node never starts an untracked router session.
func (b *Book) Reserve(ctx context.Context, st Store, canonicalMachine, preassignedSession, opID string, spec StartSpec) error {
	if !spec.IsRouter() {
		return nil
	}
	if preassignedSession == "" && opID == "" {
		return errors.New("router session reservation requires a preassigned session id or op id")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.loadLocked(ctx, st); err != nil {
		return err
	}
	nextBindings := maps.Clone(b.bindings)
	nextPending := maps.Clone(b.pending)
	nextConflicts := cloneConflicts(b.conflicts)
	now := b.nowLocked()
	if opID != "" {
		if prev, exists := nextPending[opID]; exists && prev.PreassignedSession != "" && prev.PreassignedSession != preassignedSession {
			if oldBind, ok := nextBindings[prev.PreassignedSession]; ok && oldBind.Reserved {
				delete(nextBindings, prev.PreassignedSession)
			}
		}
	}
	b.pruneExpiredPendingLocked(nextPending, now)
	if preassignedSession != "" {
		if existing, exists := nextBindings[preassignedSession]; exists {
			if !sameRecordedMachine(existing.MachineID, canonicalMachine, nil) {
				return ErrRouterMachineConflict
			}
			if existing.Reserved {
				nextBindings[preassignedSession] = storedBinding{
					MachineID:    canonicalMachine,
					Profile:      assistantwire.SessionProfileRouter,
					SystemPrompt: spec.RawPrompt(),
					Reserved:     true,
					UpdatedAt:    now,
				}
			}
		} else {
			nextBindings[preassignedSession] = storedBinding{
				MachineID:    canonicalMachine,
				Profile:      assistantwire.SessionProfileRouter,
				SystemPrompt: spec.RawPrompt(),
				Reserved:     true,
				UpdatedAt:    now,
			}
		}
	}
	if opID != "" {
		nextPending[opID] = storedPending{
			MachineID:          canonicalMachine,
			PreassignedSession: preassignedSession,
			Profile:            assistantwire.SessionProfileRouter,
			SystemPrompt:       spec.RawPrompt(),
			CreatedAt:          now,
		}
	}
	if err := b.saveLocked(ctx, st, nextBindings, nextPending, nextConflicts); err != nil {
		return err
	}
	if preassignedSession != "" {
		b.clearOrdinaryLocked(preassignedSession, canonicalMachine, nil)
	}
	if opID != "" {
		b.pendingGen++
		if b.pendingGenOf == nil {
			b.pendingGenOf = map[string]uint64{}
		}
		b.pendingGenOf[opID] = b.pendingGen
	}
	return nil
}

// ReleaseUnstarted removes a pre-start router reservation only when the start definitely failed
// before creating a session on the node. Confirmed (non-reserved) bindings are never removed here.
func (b *Book) ReleaseUnstarted(ctx context.Context, st Store, preassignedSession, opID string) error {
	if preassignedSession == "" && opID == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.loadLocked(ctx, st); err != nil {
		return err
	}
	nextBindings := maps.Clone(b.bindings)
	nextPending := maps.Clone(b.pending)
	nextConflicts := cloneConflicts(b.conflicts)
	changed := false
	if opID != "" {
		if pend, ok := nextPending[opID]; ok {
			if pend.PreassignedSession != "" {
				if bind, exists := nextBindings[pend.PreassignedSession]; exists && bind.Reserved {
					delete(nextBindings, pend.PreassignedSession)
				}
			}
			delete(nextPending, opID)
			changed = true
		}
	}
	if preassignedSession != "" {
		if bind, exists := nextBindings[preassignedSession]; exists && bind.Reserved {
			delete(nextBindings, preassignedSession)
			changed = true
		}
	}
	if b.pruneExpiredPendingLocked(nextPending, b.nowLocked()) > 0 {
		changed = true
	}
	if !changed {
		return nil
	}
	if err := b.saveLocked(ctx, st, nextBindings, nextPending, nextConflicts); err != nil {
		return err
	}
	b.clearOpTrackingLocked(opID)
	return nil
}

// PruneExpiredPending removes expired uncommitted pending router intents based on CreatedAt
// without ever modifying confirmed router session bindings.
func (b *Book) PruneExpiredPending(ctx context.Context, st Store) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.loadLocked(ctx, st); err != nil {
		return 0, err
	}
	nextPending := maps.Clone(b.pending)
	pruned := b.pruneExpiredPendingLocked(nextPending, b.nowLocked())
	if pruned == 0 {
		return 0, nil
	}
	if err := b.saveLocked(ctx, st, maps.Clone(b.bindings), nextPending, cloneConflicts(b.conflicts)); err != nil {
		return 0, err
	}
	return pruned, nil
}

// ForgetSession removes durable bindings, conflicts, and any matching pending reservations for a
// permanently deleted session. When canonicalMachine is supplied, only records matching that
// machine are removed so cross-machine bindings on another machine remain intact.
func (b *Book) ForgetSession(ctx context.Context, st Store, sessionID string, canonicalMachine ...string) error {
	if sessionID == "" {
		return nil
	}
	targetMachine := ""
	if len(canonicalMachine) > 0 {
		targetMachine = strings.TrimSpace(canonicalMachine[0])
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.loadLocked(ctx, st); err != nil {
		return err
	}
	b.clearUncommittedLocked(sessionID, targetMachine)
	b.clearOrdinaryLocked(sessionID, targetMachine, nil)
	nextBindings := maps.Clone(b.bindings)
	nextPending := maps.Clone(b.pending)
	nextConflicts := cloneConflicts(b.conflicts)
	changed := b.pruneExpiredPendingLocked(nextPending, b.nowLocked()) > 0
	if bind, ok := nextBindings[sessionID]; ok && (targetMachine == "" || bind.MachineID == "" || bind.MachineID == targetMachine) {
		delete(nextBindings, sessionID)
		changed = true
	}
	if byMachine, ok := nextConflicts[sessionID]; ok {
		if targetMachine == "" {
			delete(nextConflicts, sessionID)
			changed = true
		} else if _, has := byMachine[targetMachine]; has {
			delete(byMachine, targetMachine)
			if len(byMachine) == 0 {
				delete(nextConflicts, sessionID)
			}
			changed = true
		}
	}
	var removedOps []string
	for opID, pend := range nextPending {
		if pend.PreassignedSession == sessionID && (targetMachine == "" || pend.MachineID == "" || pend.MachineID == targetMachine) {
			delete(nextPending, opID)
			removedOps = append(removedOps, opID)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	if err := b.saveLocked(ctx, st, nextBindings, nextPending, nextConflicts); err != nil {
		return err
	}
	for _, opID := range removedOps {
		b.clearOpTrackingLocked(opID)
	}
	return nil
}

func (b *Book) consumeReservationLocked(nextBindings map[string]storedBinding, nextPending map[string]storedPending, canonicalMachine, sessionID, consumeOpID, consumePre string, same func(string, string) bool) bool {
	changed := false
	if consumeOpID != "" {
		if pend, ok := nextPending[consumeOpID]; ok && sameRecordedMachine(pend.MachineID, canonicalMachine, same) {
			if pend.PreassignedSession != "" && pend.PreassignedSession != sessionID {
				if old, exists := nextBindings[pend.PreassignedSession]; exists && old.Reserved && sameRecordedMachine(old.MachineID, canonicalMachine, same) {
					delete(nextBindings, pend.PreassignedSession)
				}
			}
			delete(nextPending, consumeOpID)
			changed = true
		}
	}
	if consumePre != "" && consumePre != sessionID {
		if old, exists := nextBindings[consumePre]; exists && old.Reserved && sameRecordedMachine(old.MachineID, canonicalMachine, same) {
			delete(nextBindings, consumePre)
			changed = true
		}
	}
	return changed
}

func (b *Book) recordMachineConflictLocked(ctx context.Context, st Store, canonicalMachine, sessionID, consumeOpID, consumePre string, rec storedBinding, now time.Time, same func(string, string) bool) error {
	nextBindings := maps.Clone(b.bindings)
	nextPending := maps.Clone(b.pending)
	nextConflicts := cloneConflicts(b.conflicts)
	if nextConflicts[sessionID] == nil {
		nextConflicts[sessionID] = map[string]storedBinding{}
	}
	nextConflicts[sessionID][canonicalMachine] = rec
	b.consumeReservationLocked(nextBindings, nextPending, canonicalMachine, sessionID, consumeOpID, consumePre, same)
	b.pruneExpiredPendingLocked(nextPending, now)
	if err := b.saveLocked(ctx, st, nextBindings, nextPending, nextConflicts); err != nil {
		b.markUncommittedLocked(sessionID, rec)
		return errors.Join(ErrRouterMachineConflict, err)
	}
	b.clearOrdinaryLocked(sessionID, canonicalMachine, same)
	b.clearOpTrackingLocked(consumeOpID)
	return ErrRouterMachineConflict
}

// Commit persists the final router session binding once the node returns sessionID and clears the
// associated pending opID intent along with its recorded preassigned placeholder. If sessionID is
// already bound to a different machine, Commit refuses to overwrite the existing binding, records
// a durable fail-closed conflict for canonicalMachine, and returns ErrRouterMachineConflict.
func (b *Book) Commit(ctx context.Context, st Store, canonicalMachine, sessionID, preassignedSession, opID string, spec StartSpec, sameMachine ...func(string, string) bool) error {
	if !spec.IsRouter() || sessionID == "" {
		return nil
	}
	same := firstSameMachine(sameMachine)
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.loadLocked(ctx, st); err != nil {
		return err
	}
	now := b.nowLocked()
	rec := storedBinding{
		MachineID:    canonicalMachine,
		Profile:      assistantwire.SessionProfileRouter,
		SystemPrompt: spec.RawPrompt(),
		Reserved:     false,
		UpdatedAt:    now,
	}
	if existing, exists := b.bindings[sessionID]; exists && !sameRecordedMachine(existing.MachineID, canonicalMachine, same) {
		return b.recordMachineConflictLocked(ctx, st, canonicalMachine, sessionID, opID, preassignedSession, rec, now, same)
	}
	nextBindings := maps.Clone(b.bindings)
	nextPending := maps.Clone(b.pending)
	nextConflicts := cloneConflicts(b.conflicts)
	nextBindings[sessionID] = rec
	b.consumeReservationLocked(nextBindings, nextPending, canonicalMachine, sessionID, opID, preassignedSession, same)
	b.pruneExpiredPendingLocked(nextPending, now)
	if err := b.saveLocked(ctx, st, nextBindings, nextPending, nextConflicts); err != nil {
		b.markUncommittedLocked(sessionID, rec)
		return err
	}
	b.clearUncommittedLocked(sessionID, canonicalMachine)
	b.clearOrdinaryLocked(sessionID, canonicalMachine, same)
	b.clearOpTrackingLocked(opID)
	return nil
}

// ErrRouterRoleConflict is returned when a caller tries to assign a router-bound session
// to another privileged conversation role (main, background supervisor, direction leader,
// or space supervisor).
var ErrRouterRoleConflict = errors.New("router session role conflict")

// CheckRoleChange refuses assigning sessionID to targetRole when sessionID is bound as a router
// session or when the profile store cannot be read (fail-closed).
func (b *Book) CheckRoleChange(ctx context.Context, st Store, sessionID, targetRole string, reconcile ...StartStatusLookup) error {
	isRouter, err := b.IsRouterSession(ctx, st, sessionID, reconcile...)
	if err != nil {
		return err
	}
	if isRouter {
		return fmt.Errorf("%w: a router session cannot be assigned as %s", ErrRouterRoleConflict, targetRole)
	}
	return nil
}

// PrepareStart pre-assigns a session ID when needed and durably reserves a router start BEFORE
// calling the target node. It returns the session ID to send to the node and a finish callback
// that either commits the final node session ID or releases the reservation only when
// callerror.StartNotSent proves the start never reached the node; release errors are returned.
func (b *Book) PrepareStart(ctx context.Context, st Store, canonicalMachine, preassignedSession, opID string, spec StartSpec, newID func() string) (assignedSession string, finish func(actualMachine, actualSession string, startErr error) error, err error) {
	if !spec.IsRouter() {
		return preassignedSession, func(actualMachine, actualSession string, startErr error) error {
			if startErr == nil && actualSession != "" {
				b.MarkOrdinary(cmp.Or(actualMachine, canonicalMachine), actualSession)
			}
			return nil
		}, nil
	}
	assignedSession = preassignedSession
	if assignedSession == "" && newID != nil {
		assignedSession = newID()
	}
	if err := b.Reserve(ctx, st, canonicalMachine, assignedSession, opID, spec); err != nil {
		return "", nil, err
	}
	done := false
	return assignedSession, func(actualMachine, actualSession string, startErr error) error {
		if done {
			return nil
		}
		done = true
		if startErr != nil {
			if actualSession == "" && callerror.StartNotSent(startErr) {
				return b.ReleaseUnstarted(context.WithoutCancel(ctx), st, assignedSession, opID)
			}
			return nil
		}
		if actualSession == "" {
			return errors.New("router session started without a session id")
		}
		if actualMachine == "" {
			actualMachine = canonicalMachine
		}
		return b.Commit(ctx, st, actualMachine, actualSession, assignedSession, opID, spec)
	}, nil
}

// IsRouterSession reports whether sessionID is durably or in-flight bound as a router session.
// Used by role-mutation guardrails (main/background/leader/direction/space supervisor) to fail
// closed when a session is router-bound or the profile store cannot be read.
func (b *Book) IsRouterSession(ctx context.Context, st Store, sessionID string, reconcile ...StartStatusLookup) (bool, error) {
	if sessionID == "" {
		return false, nil
	}
	isRouter, hasPending, err := b.isRouterSessionLocal(ctx, st, sessionID)
	if err != nil || isRouter || !hasPending {
		return isRouter, err
	}
	if query := firstStartStatusLookup(reconcile); query != nil {
		if conflictErr := b.reconcilePendingOps(ctx, st, "", sessionID, nil, query); conflictErr != nil {
			return false, conflictErr
		}
		isRouter, _, err = b.isRouterSessionLocal(ctx, st, sessionID)
		return isRouter, err
	}
	return false, nil
}

func (b *Book) isRouterSessionLocal(ctx context.Context, st Store, sessionID string) (bool, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.loadLocked(ctx, st); err != nil {
		return false, false, err
	}
	for _, rec := range b.uncommitted[sessionID] {
		if rec.Profile.IsRouter() {
			return true, false, nil
		}
	}
	for _, rec := range b.conflicts[sessionID] {
		if rec.Profile.IsRouter() {
			return true, false, nil
		}
	}
	if rec, ok := b.bindings[sessionID]; ok && rec.Profile.IsRouter() {
		return true, false, nil
	}
	now := b.nowLocked()
	hasPending := false
	for _, pend := range b.pending {
		if b.isPendingExpiredLocked(pend, now) || !pend.Profile.IsRouter() {
			continue
		}
		if pend.PreassignedSession == sessionID {
			return true, false, nil
		}
		if pend.MachineID != "" {
			hasPending = true
		}
	}
	for _, starts := range b.inflight {
		for s := range starts {
			if s.session == sessionID && s.spec.IsRouter() {
				return true, false, nil
			}
		}
	}
	return false, hasPending, nil
}

func (b *Book) commitRecoveredLocked(ctx context.Context, st Store, canonicalMachine, sessionID, consumeOpID, consumePre, systemPrompt string, now time.Time, same func(string, string) bool) (Binding, error) {
	rec := storedBinding{
		MachineID:    canonicalMachine,
		Profile:      assistantwire.SessionProfileRouter,
		SystemPrompt: systemPrompt,
		Reserved:     false,
		UpdatedAt:    now,
	}
	if existing, exists := b.bindings[sessionID]; exists {
		if !sameRecordedMachine(existing.MachineID, canonicalMachine, same) {
			return Binding{}, b.recordMachineConflictLocked(ctx, st, canonicalMachine, sessionID, consumeOpID, consumePre, rec, now, same)
		}
		if !existing.Reserved && existing.Profile.IsRouter() {
			if systemPrompt != "" && existing.SystemPrompt != "" && existing.SystemPrompt != systemPrompt {
				return Binding{}, errors.New("conflicting router session recovery prompt")
			}
			if systemPrompt == "" || existing.SystemPrompt == systemPrompt {
				nextBindings := maps.Clone(b.bindings)
				nextPending := maps.Clone(b.pending)
				nextConflicts := cloneConflicts(b.conflicts)
				if b.consumeReservationLocked(nextBindings, nextPending, canonicalMachine, sessionID, consumeOpID, consumePre, same) {
					b.pruneExpiredPendingLocked(nextPending, now)
					if err := b.saveLocked(ctx, st, nextBindings, nextPending, nextConflicts); err != nil {
						return Binding{}, err
					}
					b.clearOpTrackingLocked(consumeOpID)
				}
				return existing.view(), nil
			}
		}
	}
	nextBindings := maps.Clone(b.bindings)
	nextPending := maps.Clone(b.pending)
	nextConflicts := cloneConflicts(b.conflicts)
	nextBindings[sessionID] = rec
	b.consumeReservationLocked(nextBindings, nextPending, canonicalMachine, sessionID, consumeOpID, consumePre, same)
	b.pruneExpiredPendingLocked(nextPending, now)
	if err := b.saveLocked(ctx, st, nextBindings, nextPending, nextConflicts); err != nil {
		b.markUncommittedLocked(sessionID, rec)
		return Binding{}, err
	}
	b.clearUncommittedLocked(sessionID, canonicalMachine)
	b.clearOrdinaryLocked(sessionID, canonicalMachine, same)
	b.clearOpTrackingLocked(consumeOpID)
	return rec.view(), nil
}

type recoveryCandidate struct {
	machineID   string
	opID        string
	preassigned string
	prompt      string
}

func (b *Book) recoverFromAttestationLocked(ctx context.Context, st Store, canonicalMachine, sessionID string, att NodeAttestation, now time.Time, same func(string, string) bool) (Binding, bool, error) {
	machineMatches := func(recorded string) bool {
		return sameRecordedMachine(recorded, canonicalMachine, same)
	}
	var (
		opMatched, preMatched bool
		opPrompt, prePrompt   string
		opPre, preOpID        string
		opMachine, preMachine string
	)
	if opID := att.StartOpID(); opID != "" {
		if pend, ok := b.pending[opID]; ok {
			if !pend.Profile.IsRouter() {
				return Binding{}, false, errors.New("router attestation op_id does not match a router intent")
			}
			if !machineMatches(pend.MachineID) {
				return Binding{}, false, errors.New("router attestation op_id belongs to another machine")
			}
			opMatched = true
			opPrompt = pend.SystemPrompt
			opPre = pend.PreassignedSession
			opMachine = cmp.Or(canonicalMachine, pend.MachineID)
		}
	}
	if pre := att.PreassignedSession(); pre != "" {
		if bind, ok := b.bindings[pre]; ok {
			if !bind.Profile.IsRouter() {
				return Binding{}, false, errors.New("router attestation preassigned session is not a router binding")
			}
			if !machineMatches(bind.MachineID) {
				return Binding{}, false, errors.New("router attestation preassigned session belongs to another machine")
			}
			preMatched = true
			prePrompt = bind.SystemPrompt
			preMachine = cmp.Or(canonicalMachine, bind.MachineID)
		}
		for k, pend := range b.pending {
			if !pend.Profile.IsRouter() || !machineMatches(pend.MachineID) || pend.PreassignedSession != pre {
				continue
			}
			if preMatched && prePrompt != pend.SystemPrompt {
				return Binding{}, false, errors.New("conflicting pending router intents for preassigned session")
			}
			if preOpID != "" && preOpID != k {
				return Binding{}, false, errors.New("ambiguous pending op_ids for preassigned session")
			}
			preMatched = true
			prePrompt = pend.SystemPrompt
			preOpID = k
			preMachine = cmp.Or(canonicalMachine, pend.MachineID)
		}
		if canonicalMachine != "" {
			for s := range b.inflight[canonicalMachine] {
				if s.session != pre || !s.spec.IsRouter() {
					continue
				}
				if preMatched && prePrompt != s.spec.RawPrompt() {
					return Binding{}, false, errors.New("conflicting in-flight router start for preassigned session")
				}
				preMatched = true
				prePrompt = s.spec.RawPrompt()
				preMachine = canonicalMachine
			}
		}
	}
	if opMatched && preMatched {
		if (opPre != "" && opPre != att.PreassignedSession()) || opPrompt != prePrompt {
			return Binding{}, false, errors.New("conflicting router attestation metadata")
		}
	}
	if opMatched || preMatched {
		prompt := opPrompt
		if !opMatched {
			prompt = prePrompt
		}
		consumeOpID := cmp.Or(att.StartOpID(), preOpID)
		consumePre := cmp.Or(att.PreassignedSession(), opPre)
		targetMachine := cmp.Or(canonicalMachine, opMachine, preMachine)
		rec, err := b.commitRecoveredLocked(ctx, st, targetMachine, sessionID, consumeOpID, consumePre, prompt, now, same)
		if err != nil {
			return Binding{}, false, err
		}
		return rec, true, nil
	}
	if att.StartOpID() == "" && att.PreassignedSession() == "" {
		candidates := map[string]recoveryCandidate{}
		otherInflight := 0
		if canonicalMachine != "" {
			for s := range b.inflight[canonicalMachine] {
				if !s.spec.IsRouter() {
					otherInflight++
					continue
				}
				key := s.session
				if key == "" {
					key = fmt.Sprintf("inflight:%p", s)
				}
				candidates[key] = recoveryCandidate{
					machineID:   canonicalMachine,
					preassigned: s.session,
					prompt:      s.spec.RawPrompt(),
				}
			}
		}
		for opID, pend := range b.pending {
			if b.isPendingExpiredLocked(pend, now) || !pend.Profile.IsRouter() || !machineMatches(pend.MachineID) {
				continue
			}
			key := pend.PreassignedSession
			if key == "" {
				key = "op:" + opID
			}
			cand := candidates[key]
			cand.machineID = cmp.Or(canonicalMachine, pend.MachineID, cand.machineID)
			cand.opID = opID
			cand.preassigned = cmp.Or(pend.PreassignedSession, cand.preassigned)
			cand.prompt = cmp.Or(pend.SystemPrompt, cand.prompt)
			candidates[key] = cand
		}
		for preID, bind := range b.bindings {
			if !bind.Reserved || !bind.Profile.IsRouter() || !machineMatches(bind.MachineID) {
				continue
			}
			cand := candidates[preID]
			cand.machineID = cmp.Or(canonicalMachine, bind.MachineID, cand.machineID)
			cand.preassigned = preID
			cand.prompt = cmp.Or(bind.SystemPrompt, cand.prompt)
			candidates[preID] = cand
		}
		if len(candidates) > 1 || (len(candidates) == 1 && otherInflight > 0) {
			return Binding{}, false, errors.New("ambiguous router session recovery on machine")
		}
		if len(candidates) == 1 {
			for _, cand := range candidates {
				rec, err := b.commitRecoveredLocked(ctx, st, cmp.Or(canonicalMachine, cand.machineID), sessionID, cand.opID, cand.preassigned, cand.prompt, now, same)
				if err != nil {
					return Binding{}, false, err
				}
				return rec, true, nil
			}
		}
	}
	// Node authoritatively attested this session is a router, even though no matching pre-start
	// intent remains (expired/pruned or unrelated concurrent starts exist). Durably bind as router
	// without borrowing any other intent's prompt or disturbing other reservations.
	rec, err := b.commitRecoveredLocked(ctx, st, canonicalMachine, sessionID, "", "", "", now, same)
	if err != nil {
		return Binding{}, false, err
	}
	return rec, true, nil
}

type pendingOpProbe struct {
	opID      string
	machineID string
}

type probeOutcome struct {
	probe    pendingOpProbe
	status   proto.StartStatus
	ok       bool
	canceled bool
}

func (b *Book) runSingleflightProbe(ctx context.Context, key probeKey, query StartStatusLookup) (status proto.StartStatus, ok, canceled bool) {
	b.mu.Lock()
	if b.probeFlights == nil {
		b.probeFlights = map[probeKey]*opProbeFlight{}
	}
	if flight, exists := b.probeFlights[key]; exists {
		b.mu.Unlock()
		select {
		case <-flight.done:
			return flight.status, flight.ok, flight.canceled
		case <-ctx.Done():
			return proto.StartStatus{}, false, true
		}
	}
	flight := &opProbeFlight{done: make(chan struct{})}
	b.probeFlights[key] = flight
	timeout := b.reconcileTimeoutLocked()
	b.mu.Unlock()

	defer func() {
		flight.status = status
		flight.ok = ok
		flight.canceled = canceled
		b.mu.Lock()
		delete(b.probeFlights, key)
		b.mu.Unlock()
		close(flight.done)
	}()

	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	status, ok = query(probeCtx, key.machineID, key.opID)
	canceled = !ok && ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled)
	return status, ok, canceled
}

func (b *Book) reconcilePendingOps(ctx context.Context, st Store, canonicalMachine, targetSessionID string, sameMachine func(string, string) bool, query StartStatusLookup) error {
	b.mu.Lock()
	if err := b.loadLocked(ctx, st); err != nil {
		b.mu.Unlock()
		return err
	}
	now := b.nowLocked()
	var probes []pendingOpProbe
	for opID, pend := range b.pending {
		if b.isPendingExpiredLocked(pend, now) || !pend.Profile.IsRouter() || pend.MachineID == "" {
			continue
		}
		if canonicalMachine != "" && !sameRecordedMachine(pend.MachineID, canonicalMachine, sameMachine) {
			continue
		}
		if b.isKnownOrdinaryLocked(pend.MachineID, targetSessionID, opID, sameMachine) {
			continue
		}
		if until, backedOff := b.probeBackoffUntil[probeKey{machineID: pend.MachineID, opID: opID}]; backedOff && now.Before(until) {
			continue
		}
		probes = append(probes, pendingOpProbe{opID: opID, machineID: pend.MachineID})
	}
	b.mu.Unlock()
	if len(probes) == 0 {
		return nil
	}

	outcomes := make([]probeOutcome, len(probes))
	if len(probes) == 1 {
		st, ok, canceled := b.runSingleflightProbe(ctx, probeKey{machineID: probes[0].machineID, opID: probes[0].opID}, query)
		outcomes[0] = probeOutcome{probe: probes[0], status: st, ok: ok, canceled: canceled}
	} else {
		sem := make(chan struct{}, maxConcurrentReconcileProbes)
		var wg sync.WaitGroup
		for i, probe := range probes {
			wg.Add(1)
			go func(idx int, p pendingOpProbe) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				st, ok, canceled := b.runSingleflightProbe(ctx, probeKey{machineID: p.machineID, opID: p.opID}, query)
				outcomes[idx] = probeOutcome{probe: p, status: st, ok: ok, canceled: canceled}
			}(i, probe)
		}
		wg.Wait()
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.loadLocked(ctx, st); err != nil {
		return err
	}
	now = b.nowLocked()
	var targetErr error
	for _, out := range outcomes {
		if out.ok && out.status.State == proto.StartStatusStarted && out.status.SessionID != "" {
			reconciledSID := out.status.SessionID.String()
			if pend, exists := b.pending[out.probe.opID]; exists && pend.Profile.IsRouter() {
				if _, err := b.commitRecoveredLocked(ctx, st, cmp.Or(pend.MachineID, canonicalMachine), reconciledSID, out.probe.opID, pend.PreassignedSession, pend.SystemPrompt, now, sameMachine); err != nil && reconciledSID == targetSessionID && targetErr == nil {
					targetErr = err
				}
			}
			continue
		}
		if out.ok && out.status.State == proto.StartStatusUnknown {
			b.noteOrdinaryVerifiedOpLocked(out.probe.machineID, targetSessionID, out.probe.opID, now)
			continue
		}
		if !out.ok && !out.canceled {
			if b.probeBackoffUntil == nil {
				b.probeBackoffUntil = map[probeKey]time.Time{}
			}
			b.probeBackoffUntil[probeKey{machineID: out.probe.machineID, opID: out.probe.opID}] = now.Add(b.probeBackoffLocked())
		}
	}
	return targetErr
}

// Lookup returns the profile binding for (canonicalMachine, sessionID). Exact matches on committed
// bindings, preassigned pending intents, node-attested router recovery, and in-flight starts always
// win. When a machine has unexpired uncommitted router pending ops and an optional StartStatusLookup
// reconciler is supplied, Lookup reconciles resolved finalID != preassignedID starts with bounded
// deduplicated probing while confirmed ordinary sessions bypass synchronous start.status waits.
func (b *Book) Lookup(ctx context.Context, st Store, canonicalMachine, sessionID string, sameMachine func(string, string) bool, reconcile ...StartStatusLookup) (Binding, bool, error) {
	if sessionID == "" {
		return Binding{}, false, nil
	}
	binding, ok, hasPending, err := b.lookupLocal(ctx, st, canonicalMachine, sessionID, sameMachine)
	if err != nil || ok || !hasPending {
		return binding, ok, err
	}
	if query := firstStartStatusLookup(reconcile); query != nil {
		if err := b.reconcilePendingOps(ctx, st, canonicalMachine, sessionID, sameMachine, query); err != nil {
			return Binding{}, false, err
		}
		binding, ok, _, err = b.lookupLocal(ctx, st, canonicalMachine, sessionID, sameMachine)
		return binding, ok, err
	}
	return Binding{}, false, nil
}

func (b *Book) lookupLocal(ctx context.Context, st Store, canonicalMachine, sessionID string, sameMachine func(string, string) bool) (Binding, bool, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.loadLocked(ctx, st); err != nil {
		return Binding{}, false, false, err
	}
	now := b.nowLocked()
	machineMatches := func(recorded string) bool {
		return sameRecordedMachine(recorded, canonicalMachine, sameMachine)
	}
	for _, rec := range b.uncommitted[sessionID] {
		if machineMatches(rec.MachineID) {
			return Binding{}, false, false, errors.New("router session binding commit failed; refusing fail-closed")
		}
	}
	for _, rec := range b.conflicts[sessionID] {
		if machineMatches(rec.MachineID) {
			return Binding{}, false, false, ErrRouterMachineConflict
		}
	}
	if rec, ok := b.bindings[sessionID]; ok && machineMatches(rec.MachineID) {
		return rec.view(), true, false, nil
	}
	var matchedPending *storedPending
	hasPendingOnMachine := false
	for _, pend := range b.pending {
		if b.isPendingExpiredLocked(pend, now) || !pend.Profile.IsRouter() || !machineMatches(pend.MachineID) {
			continue
		}
		if pend.MachineID != "" {
			hasPendingOnMachine = true
		}
		if pend.PreassignedSession == sessionID {
			if matchedPending != nil && (matchedPending.Profile != pend.Profile || matchedPending.SystemPrompt != pend.SystemPrompt) {
				return Binding{}, false, false, errors.New("ambiguous pending router intents for session")
			}
			cp := pend
			matchedPending = &cp
		}
	}
	if matchedPending != nil {
		return Binding{machineID: matchedPending.MachineID, profile: matchedPending.Profile, systemPrompt: matchedPending.SystemPrompt}, true, false, nil
	}
	if att, hasAtt := NodeAttestationOf(ctx); hasAtt {
		binding, ok, err := b.recoverFromAttestationLocked(ctx, st, canonicalMachine, sessionID, att, now, sameMachine)
		return binding, ok, false, err
	}
	if canonicalMachine != "" {
		starts := b.inflight[canonicalMachine]
		if len(starts) > 0 {
			// Exact match on a preassigned session ID wins, strictly isolating concurrent starts.
			var exact *pendingStart
			for s := range starts {
				if s.session != "" && s.session == sessionID {
					if exact != nil && (exact.spec.Profile() != s.spec.Profile() || exact.spec.RawPrompt() != s.spec.RawPrompt()) {
						return Binding{}, false, false, errors.New("ambiguous concurrent starts for session")
					}
					exact = s
				}
			}
			if exact != nil {
				if !exact.spec.IsRouter() {
					return Binding{}, false, false, nil
				}
				return Binding{machineID: canonicalMachine, profile: exact.spec.Profile(), systemPrompt: exact.spec.RawPrompt()}, true, false, nil
			}
			var routerCount, otherCount int
			var onlyRouter StartSpec
			for s := range starts {
				if s.spec.IsRouter() {
					routerCount++
					onlyRouter = s.spec
				} else {
					otherCount++
				}
			}
			if routerCount > 1 {
				return Binding{}, false, false, errors.New("ambiguous concurrent router starts on machine")
			}
			if routerCount == 1 && otherCount > 0 {
				return Binding{}, false, false, errors.New("ambiguous concurrent router and non-router starts on machine")
			}
			if routerCount == 1 {
				return Binding{machineID: canonicalMachine, profile: onlyRouter.Profile(), systemPrompt: onlyRouter.RawPrompt()}, true, false, nil
			}
		} else if !hasPendingOnMachine {
			b.noteOrdinaryClearedLocked(canonicalMachine, sessionID, b.pendingGen, now)
		}
	}
	return Binding{}, false, hasPendingOnMachine, nil
}

// ApplySendParams strips caller-supplied profile fields and attaches manager-attested router
// profile and system_prompt parameters when applicable. If a router session targets a node that
// does not announce AssistantSystemPrompt, it fails closed (even when system_prompt is empty)
// rather than downgrading built-in tool isolation or silently dropping custom instructions.
func (b *Book) ApplySendParams(ctx context.Context, st Store, canonicalMachine, sessionID string, p map[string]any, nodeSupported bool, sameMachine func(string, string) bool, reconcile ...StartStatusLookup) error {
	delete(p, assistantwire.SessionProfileParam)
	delete(p, assistantwire.SystemPromptParam)
	if p["guest"] != nil {
		return nil
	}
	if sessionID == "" {
		spec, ok := StartSpecOf(ctx)
		if !ok {
			return nil
		}
		return ApplyStartParams(p, spec, nodeSupported)
	}
	binding, ok, err := b.Lookup(ctx, st, canonicalMachine, sessionID, sameMachine, reconcile...)
	if err != nil {
		return err
	}
	if !ok || !binding.Profile().IsRouter() {
		return nil
	}
	formatted := FormatSystemPrompt(binding.SystemPrompt())
	if !nodeSupported {
		if formatted != "" {
			return unsupportedNodePromptErr()
		}
		return unsupportedNodeRouterErr()
	}
	p[assistantwire.SessionProfileParam] = string(assistantwire.SessionProfileRouter)
	if formatted != "" {
		p[assistantwire.SystemPromptParam] = formatted
	}
	return nil
}
