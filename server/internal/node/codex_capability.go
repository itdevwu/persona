package node

import (
	"context"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/proto"
)

var codexCapReadOnly = codex.CapabilityReadOnly

const codexReadOnlyNetworkProfile = codex.ReadOnlyNetworkProfile

// Terminal launchers share the same native policy table as app-server turns.
type codexCapabilitySpec codex.PolicySpec

func codexCapabilitySpecFor(level codex.Capability) codexCapabilitySpec {
	return codexCapabilitySpec(codex.SpecFor(level))
}

func (s codexCapabilitySpec) cliReadOnlyArgs() []string {
	return codex.PolicySpec(s).CLIReadOnlyArgs()
}

// codexModeIsReadOnly reports whether mode maps to the Codex readonly capability.
func codexModeIsReadOnly(mode string) bool {
	return codex.ModeIsReadOnly(mode)
}

const codexReadOnlyNetworkConfigAllBits = codex.ReadOnlyNetworkConfigAllBits

// codexReadOnlyNetworkConfigBit identifies one of the exact `-c` overrides
// emitted by cliReadOnlyArgs for networked read-only starts.
func codexReadOnlyNetworkConfigBit(raw string) uint8 {
	return codex.ReadOnlyNetworkConfigBit(raw)
}

// codexHasReadOnlyNetworkArgs recognizes the complete CLI profile while allowing
// independent model/effort overrides. Permission selectors or conflicting
// permission overrides cannot be mistaken for that profile.
func codexHasReadOnlyNetworkArgs(argv []string) bool {
	return codex.HasReadOnlyNetworkArgs(argv, codexValueFlags)
}

func (c *codexRemote) checkPermissionSupport(ctx context.Context, t remoteThread) {
	if t.parent != "" || !t.permissions.Probe(ctx, c.wire.call, t.id) {
		return
	}
	c.mu.Lock()
	if cur, ok := c.threads[t.id]; ok && c.ready && cur.joined && !c.settingsUnsupported && cur.permissions.Revision() == t.permissions.Revision() {
		cur.permissions.Enable()
		c.threads[t.id] = cur
		c.unmanaged = true
	}
	c.mu.Unlock()
}

func (c *codexRemote) refreshPermissionSupport(ctx context.Context) bool {
	ok := codex.UnmanagedPermissions(ctx, c.wire.call)
	c.mu.Lock()
	ok = ok && !c.settingsUnsupported
	changed := c.unmanaged != ok
	c.unmanaged = ok
	c.mu.Unlock()
	if changed {
		c.n.notifyCodex()
	}
	return ok
}

func (n *Node) codexPermissionEligible(id string, t remoteThread) bool {
	if !t.permissions.Supported() || !t.joined || t.provisional || t.parent != "" || t.archived || t.plan != nil || strings.Contains(id, subagentSep) || t.permissions.Mode() == "" {
		return false
	}
	if n.state != nil {
		st, _ := n.state.get(id)
		if st.DispatchReadonly || st.Guest != nil || st.IsSubagent || st.IsMain || st.Origin == originInbox || codexModeIsReadOnly(st.AppMode) {
			return false
		}
	}
	return true
}

func (n *Node) codexPermissionRow(s *proto.Session, t remoteThread, unmanaged bool) {
	if s.Capabilities == nil || !s.Capabilities.Send || s.IsSubagent || !n.codexPermissionEligible(s.SessionID, t) {
		return
	}
	t.permissions.Project(s, unmanaged)
}

func codexPermissionUnavailable(ctx context.Context) error {
	return refusal(proto.CodeModesUnsupported, i18n.T(i18n.From(ctx), "rpc-errors.session_modes_unavailable"), map[string]any{"delivered": "none"})
}

func codexSettingsUnknown(ctx context.Context) error {
	return refusal(proto.CodeModesCodexUnconfirmed, i18n.T(i18n.From(ctx), "rpc-errors.modes_partial_failed"), map[string]any{"delivered": deliveredUnknown})
}

// thread/settings/update is for subsequent turns, never turn/settings/update
// or an answer to a pending request. Its empty result precedes application;
// only a fresh matching thread/settings/updated confirms the policy.
func (n *Node) changeCodexPermission(ctx context.Context, id string, c *codexRemote, t remoteThread, mode string, settings codex.ModelChange) error {
	if !t.permissions.CanChange(mode) || !n.codexPermissionEligible(id, t) || n.isAssistantSession(id) {
		return codexPermissionUnavailable(ctx)
	}
	if guest, _, _, _, _ := n.guestSessionInfo(id, ""); guest || !c.refreshPermissionSupport(ctx) {
		return codexPermissionUnavailable(ctx)
	}
	owner, live, ok := n.codexEffortThreadCtx(ctx, id)
	if !ok || owner != c || live.id != t.id || !n.codexPermissionEligible(id, live) || live.permissions.Revision() != t.permissions.Revision() {
		return codexPermissionUnavailable(ctx)
	}
	c.mu.Lock()
	cur, exists := c.threads[t.id]
	if !exists || !c.ready || !cur.joined || cur.plan != nil {
		c.mu.Unlock()
		return codexPermissionUnavailable(ctx)
	}
	change, ok := cur.permissions.Begin(t.permissions, mode, settings, cur.model, cur.effort, false)
	if !ok || !change.Needed() {
		c.mu.Unlock()
		if !ok {
			return codexPermissionUnavailable(ctx)
		}
		return nil
	}
	cur.revision++
	c.threads[t.id] = cur
	c.mu.Unlock()
	err := change.Update(ctx, c.wire.call, t.id, c.done)
	c.mu.Lock()
	cur, exists = c.threads[t.id]
	var rejected *codexError
	refused := errors.As(err, &rejected)
	if refused && rejected.Code == -32601 {
		c.settingsUnsupported = true
		c.unmanaged = false
	}
	confirmed := cur.permissions.Finish(change, exists && c.ready && cur.joined, err, refused, cur.model, cur.effort)
	if exists {
		cur.revision++
		c.threads[t.id] = cur
	}
	c.mu.Unlock()
	defer n.notifyCodex()
	if refused && !cur.permissions.Uncertain() {
		return refusal("codex_refused", rejected.Error(), nil)
	}
	if !confirmed {
		return codexSettingsUnknown(ctx)
	}
	if mode == proto.ModeDefault && n.state != nil {
		n.state.update(id, func(st *sessionState) bool {
			if st.AppMode != proto.ModeBypass {
				return false
			}
			st.AppMode = proto.ModeDefault
			return true
		})
	}
	if !settings.Matches(cur.model, cur.effort) {
		return codexSettingsUnknown(ctx)
	}
	return nil
}
