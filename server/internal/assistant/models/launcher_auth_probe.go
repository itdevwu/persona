package models

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	nativeAuthSignedOutTTL = 60 * time.Second
	nativeAuthSignedInTTL  = 5 * time.Minute
	nativeAuthUnknownTTL   = 5 * time.Minute

	nativeAuthStateLoggedIn = "logged_in"
)

var (
	nativeAuthWait       = 1500 * time.Millisecond
	nativeAuthRPCTimeout = 5 * time.Second
	nativeAuthWaitHook   func()
)

type nativeAuthKey struct {
	machine   string
	launcher  string
	purpose   string
	configDir string
}

type nativeAuthEntry struct {
	state string // "" (unknown/fail-open) | nativeAuthStateLoggedIn | assistantwire.LauncherAuthNotLoggedIn
	at    time.Time
}

type nativeAuthBook struct {
	mu       sync.Mutex
	entries  map[nativeAuthKey]nativeAuthEntry
	inFlight map[nativeAuthKey]chan struct{}
}

func (b *nativeAuthBook) getFresh(key nativeAuthKey, now time.Time) (nativeAuthEntry, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.entries[key]
	if !ok {
		return nativeAuthEntry{}, false
	}
	ttl := nativeAuthUnknownTTL
	switch e.state {
	case assistantwire.LauncherAuthNotLoggedIn:
		ttl = nativeAuthSignedOutTTL
	case nativeAuthStateLoggedIn:
		ttl = nativeAuthSignedInTTL
	}
	if now.Sub(e.at) >= ttl {
		return nativeAuthEntry{}, false
	}
	return e, true
}

func (b *nativeAuthBook) put(key nativeAuthKey, state string, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entries == nil {
		b.entries = map[nativeAuthKey]nativeAuthEntry{}
	}
	b.entries[key] = nativeAuthEntry{state: state, at: now}
}

// nativeAuthKeyFor maps a picker purpose to the exact Claude profile key used when starting that purpose:
//   - "assistant" / PurposeMain (interactive assistant, Space, and Health chats): assistant binding's config_dir
//     (empty means Persona's private profile; matches WithNewConversationProfile).
//   - "task" / PurposeSupervise (scheduled tasks and background supervisor): "legacy" (matches startConversation /
//     startSignedIn -> meetingProfile).
//   - PurposeAgent ("inbox.agent"): empty config_dir in assistant context (matches start.go:600 skipping implicit
//     WithNewConversationProfile so inbox.agent never inherits assistant.config_dir).
//   - "" / "agent.new" (terminal / New Agent): default machine login (purpose="", config_dir="").
func (c *Component) nativeAuthKeyFor(ctx context.Context, machine, launcher, purpose string) nativeAuthKey {
	id := cmp.Or(c.host.Canonical(machine), strings.TrimSpace(machine))
	switch purpose {
	case "assistant", PurposeMain:
		configDir := ""
		if b, err := c.ResolveModel(ctx, "assistant"); err == nil {
			configDir = strings.TrimSpace(b.ConfigDir)
		}
		return nativeAuthKey{machine: id, launcher: launcher, purpose: "assistant", configDir: configDir}
	case "task", PurposeSupervise:
		return nativeAuthKey{machine: id, launcher: launcher, purpose: "assistant", configDir: AssistantConfigDirLegacy}
	case PurposeAgent:
		return nativeAuthKey{machine: id, launcher: launcher, purpose: "assistant", configDir: ""}
	default:
		return nativeAuthKey{machine: id, launcher: launcher}
	}
}

func (c *Component) isNativeClaudeCandidate(ctx context.Context, machine string, l assistantwire.ConfiguredLauncher) bool {
	if l.Name != "claude" || strings.TrimSpace(l.BaseURL) != "" {
		return false
	}
	if proto.CanonicalLauncherSource(l.Source) == "persona" || proto.IsExternalLauncher(l.Name) {
		return false
	}
	target := c.ResolveHealthTarget(ctx, machine, l.Name)
	return target.channelKind == proto.ChannelNative
}

// probeNativeLauncherAuth returns assistantwire.LauncherAuthNotLoggedIn, nativeAuthStateLoggedIn, or "" (unknown /
// fail-open) for a native Claude launcher under purpose. When refresh is true, cached auth entries and machine-level
// signed-out shortcuts are bypassed so a fresh sign-in is reflected immediately.
func (c *Component) probeNativeLauncherAuth(ctx context.Context, d assistantwire.Device, l assistantwire.ConfiguredLauncher, purpose string, refresh bool) string {
	if !c.isNativeClaudeCandidate(ctx, d.ID, l) {
		return ""
	}
	now := time.Now()
	key := c.nativeAuthKeyFor(ctx, d.ID, l.Name, purpose)
	if !refresh {
		// Machine-level LauncherHealth records come from default-login checks (launchers.check / terminal starts),
		// so they may short-circuit only the default-login purpose, never isolated assistant profiles.
		if key.purpose == "" {
			if r, ok := c.LauncherHealth(ctx, d.ID, l.Name); ok && r.SignedOut(now) {
				return assistantwire.LauncherAuthNotLoggedIn
			}
		}
		if e, ok := c.nativeAuth.getFresh(key, now); ok {
			return e.state
		}
	}
	if !d.Online || !d.Reachable || d.ExternalInventory {
		return ""
	}

	b := &c.nativeAuth
	b.mu.Lock()
	ch := b.inFlight[key]
	if ch == nil {
		ch = make(chan struct{})
		if b.inFlight == nil {
			b.inFlight = map[nativeAuthKey]chan struct{}{}
		}
		b.inFlight[key] = ch
		go c.runNativeClaudeAuthProbe(d.ID, key, ch)
	}
	b.mu.Unlock()

	if nativeAuthWaitHook != nil {
		nativeAuthWaitHook()
	}
	timer := time.NewTimer(nativeAuthWait)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
		return ""
	case <-ctx.Done():
		return ""
	}
	if e, ok := b.getFresh(key, time.Now()); ok {
		return e.state
	}
	return ""
}

// NativeLauncherAuthStatus returns assistantwire.LauncherAuthNotLoggedIn when native claude on machine d is explicitly
// reported as signed out for purpose, or "" when signed in, not applicable, or unknown (fail-open for older nodes).
func (c *Component) NativeLauncherAuthStatus(ctx context.Context, d assistantwire.Device, l assistantwire.ConfiguredLauncher, purpose string) string {
	if c.probeNativeLauncherAuth(ctx, d, l, purpose, false) == assistantwire.LauncherAuthNotLoggedIn {
		return assistantwire.LauncherAuthNotLoggedIn
	}
	return ""
}

func (c *Component) runNativeClaudeAuthProbe(machine string, key nativeAuthKey, done chan struct{}) {
	defer func() {
		c.nativeAuth.mu.Lock()
		delete(c.nativeAuth.inFlight, key)
		c.nativeAuth.mu.Unlock()
		close(done)
	}()
	rpcCtx, cancel := context.WithTimeout(context.Background(), nativeAuthRPCTimeout)
	defer cancel()
	params := map[string]any{"name": key.launcher}
	if key.purpose != "" {
		params["purpose"] = key.purpose
	}
	if key.configDir != "" {
		params["config_dir"] = key.configDir
	}
	var st proto.ClaudeAuthStatus
	err := c.host.Call(rpcCtx, machine, assistantwire.DeviceClaudeAuthStatus, params, &st)
	now := time.Now()
	if err != nil {
		c.nativeAuth.put(key, "", now)
		return
	}
	switch st.State {
	case proto.ClaudeNotLoggedIn:
		// Keep probe results inside the profile-keyed nativeAuth cache instead of writing machine-level
		// LauncherHealth (which carries HealthSignedOutTrust = 1h across all purposes).
		c.nativeAuth.put(key, assistantwire.LauncherAuthNotLoggedIn, now)
	case proto.ClaudeLoggedIn:
		c.nativeAuth.put(key, nativeAuthStateLoggedIn, now)
		if key.purpose == "" {
			if r, ok := c.LauncherHealth(rpcCtx, machine, key.launcher); ok && r.State == HealthNotLoggedIn {
				c.RecordHealth(rpcCtx, machine, key.launcher, HealthResult{
					Ok: true, Agent: "claude", Source: HealthSourceCheck,
				})
			}
		}
	default:
		c.nativeAuth.put(key, "", now)
	}
}

// NoteAssistantSignInRefusal records a structured signed-out refusal from an assistant or space conversation start
// against the exact profile (params["config_dir"]) that was refused, without polluting other profiles or managed
// gateway channels.
func (c *Component) NoteAssistantSignInRefusal(ctx context.Context, machine, launcher string, params map[string]any, err error) {
	if err == nil || strings.TrimSpace(machine) == "" {
		return
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		return
	}
	launcher = cmp.Or(strings.TrimSpace(launcher), "claude")
	if proto.IsExternalLauncher(launcher) {
		return
	}
	target := c.ResolveHealthTarget(ctx, machine, launcher)
	if target.channelKind != proto.ChannelNative {
		return
	}
	switch re.Code {
	case proto.TurnErrorNotLoggedIn, proto.CodeClaudeNotLoggedIn:
		if launcher == "claude" {
			id := cmp.Or(c.host.Canonical(machine), strings.TrimSpace(machine))
			configDir, _ := params["config_dir"].(string)
			key := nativeAuthKey{
				machine:   id,
				launcher:  launcher,
				purpose:   "assistant",
				configDir: strings.TrimSpace(configDir),
			}
			c.nativeAuth.put(key, assistantwire.LauncherAuthNotLoggedIn, time.Now())
		}
	case proto.CodeCodexNotLoggedIn, proto.CodeAgyNotLoggedIn:
		c.RecordHealth(ctx, machine, launcher, HealthResult{
			Ok: false, NotLoggedIn: true, Agent: target.runtime, Err: re.Message, Source: HealthSourceStart,
		})
	}
}

// RefreshNativeAuthForPicker checks native launchers in list for machine d under purpose and returns the observed auth
// state ("not_logged_in" or "logged_in") per native Claude launcher name.
func (c *Component) RefreshNativeAuthForPicker(ctx context.Context, d assistantwire.Device, purpose string, list []assistantwire.ConfiguredLauncher, refresh bool) map[string]string {
	var states map[string]string
	for _, l := range list {
		if st := c.probeNativeLauncherAuth(ctx, d, l, purpose, refresh); st != "" {
			if states == nil {
				states = map[string]string{}
			}
			states[l.Name] = st
		}
	}
	return states
}

// WithHealthForPurpose combines WithHealth with purpose-scoped native sign-in status probing so unauthenticated native
// launchers are separated into left (with structured auth_status: "not_logged_in") while a confirmed signed-in profile
// is never falsely disabled by a machine-level default-login signed-out record.
func (c *Component) WithHealthForPurpose(ctx context.Context, d assistantwire.Device, purpose string, list []assistantwire.ConfiguredLauncher, keep string, refresh bool) (shown []LauncherWithHealth, left []UnhealthyLauncher) {
	authStates := c.RefreshNativeAuthForPicker(ctx, d, purpose, list, refresh)
	shown, left = c.WithHealth(ctx, d.ID, list, keep)
	now := time.Now().UTC()

	// If a profile-scoped probe explicitly confirmed a native launcher is signed in, do not let a machine-level
	// default-login HealthNotLoggedIn record eject or taint it in this purpose's picker.
	if len(authStates) > 0 {
		restored := map[string]assistantwire.ConfiguredLauncher{}
		keptLeft := left[:0]
		for _, item := range left {
			if authStates[item.Name] == nativeAuthStateLoggedIn && item.Record.State == HealthNotLoggedIn {
				restored[item.Name] = item.ConfiguredLauncher
				continue
			}
			keptLeft = append(keptLeft, item)
		}
		left = keptLeft
		if len(restored) > 0 {
			byName := make(map[string]LauncherWithHealth, len(shown)+len(restored))
			for _, item := range shown {
				byName[item.Name] = item
			}
			for name, cl := range restored {
				byName[name] = LauncherWithHealth{ConfiguredLauncher: cl}
			}
			rebuilt := make([]LauncherWithHealth, 0, len(byName))
			for _, l := range list {
				if item, ok := byName[l.Name]; ok {
					rebuilt = append(rebuilt, item)
					delete(byName, l.Name)
				}
			}
			shown = rebuilt
		}
	}

	filtered := shown[:0]
	for _, item := range shown {
		switch authStates[item.Name] {
		case assistantwire.LauncherAuthNotLoggedIn:
			left = append(left, UnhealthyLauncher{
				ConfiguredLauncher: item.ConfiguredLauncher,
				Record: LauncherHealth{
					Machine:     d.ID,
					Launcher:    item.Name,
					Channel:     proto.NativeChannel(item.Name),
					ChannelKind: proto.ChannelNative,
					Agent:       cmp.Or(item.AgentType, item.Agent, "claude"),
					State:       HealthNotLoggedIn,
					Kind:        ErrKindNotLoggedIn,
					CheckedAt:   now,
					SignedOutAt: now,
				},
			})
			continue
		case nativeAuthStateLoggedIn:
			if item.Health != nil && item.Health.State == HealthNotLoggedIn {
				item.Health = nil
				item.AuthStatus = ""
			}
		default:
			if item.Health != nil && item.Health.State == HealthNotLoggedIn {
				item.AuthStatus = assistantwire.LauncherAuthNotLoggedIn
			}
		}
		filtered = append(filtered, item)
	}
	return filtered, left
}

// MachineHealthSummary partitions a machine's recorded launcher health into active faults (failing_launchers) and
// explicitly signed-out native launchers (not_logged_in_launchers).
func (c *Component) MachineHealthSummary(ctx context.Context, machine string) (failed []LauncherHealth, failingNames []string, notLoggedInNames []string, loaded bool) {
	recs := c.HealthRecords(ctx, "", machine)
	if !c.HealthLoaded() {
		return nil, nil, nil, false
	}
	now := time.Now()
	failed = make([]LauncherHealth, 0)
	failingNames = make([]string, 0)
	for _, r := range recs {
		name := strings.TrimSpace(r.Launcher)
		if r.Failing() {
			failed = append(failed, r)
			if name != "" && !slices.Contains(failingNames, name) {
				failingNames = append(failingNames, name)
			}
			continue
		}
		if r.State == HealthNotLoggedIn && r.SignedOut(now) && name != "" && !slices.Contains(notLoggedInNames, name) {
			notLoggedInNames = append(notLoggedInNames, name)
		}
	}
	slices.Sort(failingNames)
	slices.Sort(notLoggedInNames)
	return failed, failingNames, notLoggedInNames, true
}
