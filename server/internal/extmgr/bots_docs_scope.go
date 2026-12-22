package extmgr

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	feishuDocsExtensionID        = "feishu-docs-readonly"
	feishuDocsConnectorID        = "feishudocs"
	feishuDocsOwnerSpacesTool    = "feishudocs_owner_spaces"
	feishuDocsOwnerCheckTool     = "feishudocs_owner_check"
	feishuDocsOwnerScope         = "owner:settings"
	feishuDocsSpacesMax          = 20
	feishuDocsRootTokensMax      = 20
	feishuDocsSingleDocsMax      = 50
	feishuDocsTurnMaxCalls       = 6
	feishuDocsTurnCacheMax       = 512
	feishuDocsSanitizedAuthErr   = "Feishu document access is temporarily unavailable. Please ask the group owner to check Feishu authorization."
	feishuDocsTurnLimitErr       = "Document read limit reached for this turn (maximum 6 calls per turn)."
	feishuDocsAuthExpiredTag     = "feishu_docs_auth_expired"
	feishuDocsScopeMissingPrefix = "feishu_docs_scope_missing:"
)

var (
	feishuDocsAllowedObjTypes = []string{"docx", "sheet", "bitable"}
	feishuDocsScopeAlt        = map[string][]string{
		"wiki:space:retrieve":     {"wiki:wiki:readonly"},
		"wiki:node:read":          {"wiki:wiki:readonly"},
		"wiki:node:retrieve":      {"wiki:wiki:readonly"},
		"sheets:spreadsheet:read": {"sheets:spreadsheet:readonly", "drive:drive:readonly"},
		"base:table:read":         {"bitable:app:readonly"},
		"base:record:retrieve":    {"bitable:app:readonly"},
	}
)

// ownerTokenSource is the narrow, vendor-neutral interface implemented by the owner OAuth grant holder
// injected at wiring time (h.larkSync()).
type ownerTokenSource interface {
	OwnerToken(ctx context.Context, ownerOpenID, scope, refused string) (token string, ok bool, err error)
}

// claimsFeishuDocs reports whether m claims the reserved official extension id or connector id.
func claimsFeishuDocs(m *extension.Manifest) bool {
	return m != nil && (m.ID == feishuDocsExtensionID || slices.Contains(m.Items("connectors"), feishuDocsConnectorID))
}

// feishuDocsHandoff verifies that m matches the strict read-only contract of the official Feishu docs extension.
func feishuDocsHandoff(m *extension.Manifest) bool {
	if m == nil || m.ID != feishuDocsExtensionID || !m.Runtime.SpeaksRPC() || m.Runtime.HTTP || m.Runtime.IsDeno() || m.Node != nil || len(m.Contributes) != 1 {
		return false
	}
	items := m.Connectors()
	if len(items) != 1 || items[0].ID != feishuDocsConnectorID || items[0].SendsAsUser {
		return false
	}
	caps := slices.Clone(items[0].Capabilities)
	slices.Sort(caps)
	unlisted := slices.Clone(items[0].Unlisted)
	slices.Sort(unlisted)
	if !slices.Equal(caps, []string{"status", "tools"}) || !slices.Equal(unlisted, []string{feishuDocsOwnerCheckTool, feishuDocsOwnerSpacesTool}) {
		return false
	}
	allowed := extension.Permissions{Network: []string{"open.feishu.cn", "open.larksuite.com"}}
	return allowed.Covers(m.Permissions) && len(m.Secrets) == 0 && len(m.HostIntegrations) == 0 && len(m.Tools) == 0 && m.Auth == nil
}

// trustedFeishuDocsExtension verifies that p is the enabled, local, officially signed feishu-docs-readonly package.
func (h *Manager) trustedFeishuDocsExtension(ctx context.Context, p *extension.Extension) bool {
	if h == nil || p == nil || p.Record.ID != feishuDocsExtensionID || !p.Record.Enabled || p.Problem != "" || p.Record.Remote != nil {
		return false
	}
	if !feishuDocsHandoff(p.Manifest) || !p.Record.Granted.Covers(p.Full.Permissions) {
		return false
	}
	return officialPackage(p.Record, h.signedMarketSpec(ctx))
}

// trustedFeishuDocsConnector verifies trust directly on the exact connector instance about to be called,
// binding its hub-verified ExtensionIdentity to the live officially signed extension record so no impostor,
// unsigned binary, remote attachment, or swapped instance can ever receive the owner's user_access_token.
func (h *Manager) trustedFeishuDocsConnector(ctx context.Context, c connector.Connector) bool {
	if h == nil || c == nil || c.ID() != feishuDocsConnectorID {
		return false
	}
	if a, ok := c.(connector.Actions); ok && len(a.Actions()) > 0 {
		return false
	}
	ic, ok := c.(interface {
		ExtensionIdentity() (connector.ExtensionIdentity, bool)
	})
	if !ok {
		return false
	}
	ident, hasIdent := ic.ExtensionIdentity()
	if !hasIdent || ident.Extension != feishuDocsExtensionID || ident.Source != extension.SourceInstalled || ident.Remote || !officialSigningKey(ident.MarketKey) {
		return false
	}
	if h.extensions == nil || h.extensions.reg == nil {
		return false
	}
	p := h.extensions.reg.SnapshotExact(feishuDocsExtensionID)
	if !h.trustedFeishuDocsExtension(ctx, p) {
		return false
	}
	return ident.Version == p.Record.Version && ident.UpdatedAt.Equal(p.Record.UpdatedAt) && ident.MarketKey == p.Record.MarketKey
}

func cloneGroupMembers(list []botGroupMember) []botGroupMember {
	if list == nil {
		return nil
	}
	out := make([]botGroupMember, len(list))
	for i, m := range list {
		out[i] = botGroupMember{ID: m.ID, Name: m.Name, FeishuDocsScope: cloneFeishuDocsScope(m.FeishuDocsScope)}
	}
	return out
}

func cloneFeishuDocsScope(s *assistantwire.FeishuGroupDocsScope) *assistantwire.FeishuGroupDocsScope {
	if s == nil {
		return nil
	}
	out := &assistantwire.FeishuGroupDocsScope{Enabled: s.Enabled}
	if len(s.WikiSpaces) > 0 {
		out.WikiSpaces = make([]assistantwire.FeishuGroupWikiSpace, len(s.WikiSpaces))
		for i, sp := range s.WikiSpaces {
			out.WikiSpaces[i] = assistantwire.FeishuGroupWikiSpace{
				SpaceID: sp.SpaceID, Name: sp.Name, RootNodeTokens: slices.Clone(sp.RootNodeTokens),
			}
		}
	}
	if len(s.Docs) > 0 {
		out.Docs = slices.Clone(s.Docs)
	}
	return out
}

// preserveFeishuDocsScopes keeps a chat's stored FeishuDocsScope when a client saves group access without the
// field (FeishuDocsScope == nil); an explicit empty value ({"enabled": false} with no spaces/docs) clears it.
func preserveFeishuDocsScopes(next, before []botGroupMember) {
	prev := map[string]*assistantwire.FeishuGroupDocsScope{}
	for _, m := range before {
		if m.FeishuDocsScope != nil {
			prev[m.ID] = m.FeishuDocsScope
		}
	}
	for i := range next {
		s := next[i].FeishuDocsScope
		if s == nil {
			if kept, ok := prev[next[i].ID]; ok {
				next[i].FeishuDocsScope = cloneFeishuDocsScope(kept)
			}
			continue
		}
		if !s.Enabled && len(s.WikiSpaces) == 0 && len(s.Docs) == 0 {
			next[i].FeishuDocsScope = nil
		}
	}
}

func groupMembersEqual(a, b []botGroupMember) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Name != b[i].Name || !feishuDocsScopeEqual(a[i].FeishuDocsScope, b[i].FeishuDocsScope) {
			return false
		}
	}
	return true
}

func feishuDocsScopeEqual(a, b *assistantwire.FeishuGroupDocsScope) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if a.Enabled != b.Enabled || len(a.WikiSpaces) != len(b.WikiSpaces) || len(a.Docs) != len(b.Docs) {
		return false
	}
	for i := range a.WikiSpaces {
		if a.WikiSpaces[i].SpaceID != b.WikiSpaces[i].SpaceID ||
			a.WikiSpaces[i].Name != b.WikiSpaces[i].Name ||
			!slices.Equal(a.WikiSpaces[i].RootNodeTokens, b.WikiSpaces[i].RootNodeTokens) {
			return false
		}
	}
	return slices.Equal(a.Docs, b.Docs)
}

func isFeishuDocsScopeActive(s *assistantwire.FeishuGroupDocsScope) bool {
	return s != nil && s.Enabled && (len(s.WikiSpaces) > 0 || len(s.Docs) > 0)
}

func validFeishuDocsToken(tok string) bool {
	if tok == "" || len(tok) > 100 || strings.Contains(tok, "..") {
		return false
	}
	for _, r := range tok {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func checkFeishuDocsScope(in *assistantwire.FeishuGroupDocsScope) (*assistantwire.FeishuGroupDocsScope, error) {
	if in == nil {
		return nil, nil
	}
	if len(in.WikiSpaces) > feishuDocsSpacesMax || len(in.Docs) > feishuDocsSingleDocsMax {
		return nil, groupAccessInvalid("feishu_docs_scope")
	}
	out := &assistantwire.FeishuGroupDocsScope{Enabled: in.Enabled}
	seenSpaces := map[string]bool{}
	for _, sp := range in.WikiSpaces {
		spaceID := strings.TrimSpace(string(sp.SpaceID))
		if !validFeishuDocsToken(spaceID) || seenSpaces[spaceID] || len(sp.RootNodeTokens) > feishuDocsRootTokensMax {
			return nil, groupAccessInvalid("feishu_docs_scope")
		}
		seenSpaces[spaceID] = true
		var roots []string
		seenRoots := map[string]bool{}
		for _, raw := range sp.RootNodeTokens {
			tok := strings.TrimSpace(raw)
			if !validFeishuDocsToken(tok) || seenRoots[tok] {
				return nil, groupAccessInvalid("feishu_docs_scope")
			}
			seenRoots[tok] = true
			roots = append(roots, tok)
		}
		out.WikiSpaces = append(out.WikiSpaces, assistantwire.FeishuGroupWikiSpace{
			SpaceID: assistantwire.FeishuWikiSpaceID(spaceID), Name: handoffLabel(sp.Name), RootNodeTokens: roots,
		})
	}
	seenDocs := map[string]bool{}
	for _, d := range in.Docs {
		tok := strings.TrimSpace(d.Token)
		objType := strings.ToLower(strings.TrimSpace(d.ObjType))
		if !validFeishuDocsToken(tok) || !slices.Contains(feishuDocsAllowedObjTypes, objType) || seenDocs[tok] {
			return nil, groupAccessInvalid("feishu_docs_scope")
		}
		seenDocs[tok] = true
		out.Docs = append(out.Docs, assistantwire.FeishuGroupSingleDoc{
			Token: tok, ObjType: objType, Title: handoffLabel(d.Title),
		})
	}
	return out, nil
}

// guestToolsForChat returns the effective read-only connector tools for a group guest turn in chatID.
// Listed docs-connector tools are added only when chatID has an active per-group feishu_docs_scope and the
// registered feishudocs connector passes official signed-package verification.
func (h *Manager) guestToolsForChat(g *botGroupAccess, chatID string) []string {
	if g == nil {
		return nil
	}
	out := make([]string, 0, len(g.GuestTools)+3)
	seen := map[string]bool{}
	for _, name := range g.GuestTools {
		if h.connectors != nil {
			if owner := h.connectors.Owner(name); owner != nil && owner.ID() == feishuDocsConnectorID {
				continue
			}
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	if chatID == "" || h.connectors == nil {
		return out
	}
	var scope *assistantwire.FeishuGroupDocsScope
	for _, m := range g.AllowedChats {
		if m.ID == chatID {
			scope = m.FeishuDocsScope
			break
		}
	}
	if !isFeishuDocsScopeActive(scope) {
		return out
	}
	c := h.connectors.Get(feishuDocsConnectorID)
	if !h.trustedFeishuDocsConnector(context.Background(), c) || !h.connectors.Enabled(c.ID()) {
		return out
	}
	for _, name := range connector.ToolNames(c) {
		if c.Manifest().Listed(name) && h.connectors.ReadOnly(name) && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

func (h *Manager) liveGroupDocsScope(ctx context.Context, chatID, conv string) (*assistantwire.FeishuGroupDocsScope, string, bool) {
	if chatID == "" {
		return nil, "", false
	}
	b := &h.bots
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := h.loadBotsLocked(ctx); err != nil {
		return nil, "", false
	}
	g := b.set.GroupAccess
	if b.set.Owner == nil || g == nil || g.Mode.Effective() == assistantwire.FeishuGroupOwnerOnly || groupListed(g.BlockedChats, chatID) {
		return nil, "", false
	}
	var scope *assistantwire.FeishuGroupDocsScope
	for _, m := range g.AllowedChats {
		if m.ID == chatID {
			scope = cloneFeishuDocsScope(m.FeishuDocsScope)
			break
		}
	}
	if !isFeishuDocsScopeActive(scope) {
		return nil, "", false
	}
	turnID := ""
	for i := len(b.set.GuestSources) - 1; i >= 0; i-- {
		src := b.set.GuestSources[i]
		if src.ChatID == chatID && (conv == "" || src.Conv == conv) && src.Ended == "" {
			turnID = src.ID
			break
		}
	}
	return scope, turnID, true
}

func (h *Manager) consumeDocsTurnCall(turnKey string) bool {
	if turnKey == "" {
		return false
	}
	b := &h.bots
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.docsTurnCalls == nil {
		b.docsTurnCalls = map[string]int{}
	}
	n := b.docsTurnCalls[turnKey]
	if n >= feishuDocsTurnMaxCalls {
		return false
	}
	if n == 0 {
		b.docsTurnOrder = append(b.docsTurnOrder, turnKey)
		if len(b.docsTurnOrder) > feishuDocsTurnCacheMax {
			delete(b.docsTurnCalls, b.docsTurnOrder[0])
			b.docsTurnOrder = b.docsTurnOrder[1:]
		}
	}
	b.docsTurnCalls[turnKey] = n + 1
	return true
}

func (h *Manager) sanitizeGuestToolResult(res proto.ToolResult) proto.ToolResult {
	hosts := h.hubHosts()
	for i := range res.Content {
		if res.Content[i].Type == "" || res.Content[i].Type == "text" {
			res.Content[i].Text = botcard.GuestSafeText(res.Content[i].Text, hosts)
		}
	}
	return res
}

// callScopedFeishuDocs validates trust on the exact connector instance, resolves live per-group scope and owner
// token, enforces the per-turn call budget, invokes the verified connector directly (never re-looking up by name),
// and scrubs the output with GuestSafeText.
func (h *Manager) callScopedFeishuDocs(ctx context.Context, by asker, c connector.Connector, name string, args json.RawMessage) proto.ToolResult {
	if h.connectors == nil || !h.trustedFeishuDocsConnector(ctx, c) || !h.connectors.Enabled(c.ID()) || !c.Manifest().Listed(name) || !h.connectors.ReadOnly(name) {
		return proto.TextResult("not_found", true)
	}
	cc, ok := connector.CallContextOf(ctx)
	if !ok || !strings.HasPrefix(cc.CallerScope, "group:") {
		return proto.TextResult("not_found", true)
	}
	chatID, conv, _ := strings.Cut(strings.TrimPrefix(cc.CallerScope, "group:"), "/")
	scope, turnID, active := h.liveGroupDocsScope(ctx, chatID, conv)
	if !active {
		return proto.TextResult("not_found", true)
	}
	turnKey := turnID
	if turnKey == "" {
		turnKey = by.session + "|" + cc.CallerScope
	}
	if !h.consumeDocsTurnCall(turnKey) {
		return proto.TextResult(feishuDocsTurnLimitErr, true)
	}
	policyJSON, err := json.Marshal(scope)
	if err != nil {
		return proto.TextResult("not_found", true)
	}
	needed := requiredScopesForDocsScope(scope)
	token, apiBase, missing, tokOK, tokErr := h.ownerDocsToken(ctx, needed, "")
	if tokErr != nil || !tokOK || token == "" {
		h.logf("bots: docs token unavailable for chat %s (missing=%v has_err=%v)", chatID, missing, tokErr != nil)
		return proto.TextResult(feishuDocsSanitizedAuthErr, true)
	}
	res := invokeVerifiedDocsConnector(ctx, c, name, args, turnKey, policyJSON, token, apiBase)
	if res.IsError && isFeishuDocsAuthExpiredResult(res) {
		refreshed, refreshBase, _, refreshOK, refreshErr := h.ownerDocsToken(ctx, needed, token)
		if refreshErr != nil || !refreshOK || refreshed == "" {
			h.logf("bots: docs token refresh failed for chat %s (has_err=%v)", chatID, refreshErr != nil)
			return proto.TextResult(feishuDocsSanitizedAuthErr, true)
		}
		res = invokeVerifiedDocsConnector(ctx, c, name, args, turnKey, policyJSON, refreshed, refreshBase)
		if res.IsError && isFeishuDocsAuthExpiredResult(res) {
			return proto.TextResult(feishuDocsSanitizedAuthErr, true)
		}
	}
	if kind, ok := feishuDocsScopeMissingKind(res); ok {
		h.logf("bots: docs read missing owner Feishu scope for %s in chat %s", kind, chatID)
		return proto.TextResult("not_found", true)
	}
	return h.sanitizeGuestToolResult(res)
}

func invokeVerifiedDocsConnector(ctx context.Context, c connector.Connector, name string, args json.RawMessage, turnKey string, policyJSON json.RawMessage, token, apiBase string) proto.ToolResult {
	rt, ok := connector.As[connector.ReadTools](c)
	if !ok {
		return proto.TextResult("not_found", true)
	}
	scopedCtx := connector.WithScopedReadGrant(ctx, turnKey, policyJSON, token, apiBase)
	text, err := rt.Call(scopedCtx, name, slices.Clone(args))
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	return proto.TextResult(text, false)
}

func isFeishuDocsAuthExpiredResult(res proto.ToolResult) bool {
	for _, c := range res.Content {
		if strings.Contains(c.Text, feishuDocsAuthExpiredTag) {
			return true
		}
	}
	return false
}

func feishuDocsScopeMissingKind(res proto.ToolResult) (string, bool) {
	if !res.IsError {
		return "", false
	}
	for _, c := range res.Content {
		if _, after, ok := strings.Cut(c.Text, feishuDocsScopeMissingPrefix); ok {
			kind := strings.Fields(after)
			if len(kind) > 0 {
				return kind[0], true
			}
			return "doc", true
		}
	}
	return "", false
}

func requiredScopesForDocsScope(scope *assistantwire.FeishuGroupDocsScope) []string {
	var req []string
	add := func(sc ...string) {
		for _, s := range sc {
			if !slices.Contains(req, s) {
				req = append(req, s)
			}
		}
	}
	if scope != nil && len(scope.WikiSpaces) > 0 {
		add("wiki:node:read", "wiki:node:retrieve", "docx:document:readonly")
	}
	if scope != nil {
		for _, d := range scope.Docs {
			switch d.ObjType {
			case "docx":
				add("docx:document:readonly")
			case "sheet":
				add("sheets:spreadsheet:read")
			case "bitable":
				add("base:table:read", "base:record:retrieve")
			}
		}
	}
	if len(req) == 0 {
		add("wiki:node:read")
	}
	return req
}

func normalizeDocsAPIBase(domain string) string {
	d := strings.TrimRight(strings.TrimSpace(domain), "/")
	switch strings.ToLower(d) {
	case "", "feishu":
		return "https://open.feishu.cn"
	case "lark":
		return "https://open.larksuite.com"
	default:
		if strings.HasPrefix(d, "https://") || strings.HasPrefix(d, "http://") {
			return d
		}
		return "https://" + d
	}
}

// ownerDocsToken resolves the owner's user access token through the injected vendor-neutral ownerTokenSource
// interface and reports any missing required read scopes (accepting legacy coarse equivalents).
func (h *Manager) ownerDocsToken(ctx context.Context, required []string, refused string) (token, apiBase string, missing []string, ok bool, err error) {
	if h == nil || h.isMember() {
		return "", "", slices.Clone(required), false, nil
	}
	src, hasSrc := h.larkSync().(ownerTokenSource)
	if !hasSrc || src == nil {
		return "", "", slices.Clone(required), false, nil
	}
	b := &h.bots
	b.mu.Lock()
	_ = h.loadBotsLocked(ctx)
	var ownerOpenID, domain string
	if b.set.Owner != nil {
		ownerOpenID = b.set.Owner.OpenID
	}
	_, _, domain, _, _ = h.botCredentialsLocked()
	b.mu.Unlock()
	if ownerOpenID == "" {
		return "", "", slices.Clone(required), false, nil
	}
	apiBase = normalizeDocsAPIBase(domain)
	if len(required) == 0 {
		required = []string{"wiki:node:read"}
	}
	for _, req := range required {
		candidates := append([]string{req}, feishuDocsScopeAlt[req]...)
		satisfied := false
		for _, sc := range candidates {
			ref := refused
			if token != "" {
				ref = ""
			}
			tok, tokOK, tokErr := src.OwnerToken(ctx, ownerOpenID, sc, ref)
			if tokErr != nil {
				return "", apiBase, nil, false, tokErr
			}
			if tokOK && tok != "" {
				if token == "" {
					token = tok
				}
				satisfied = true
				break
			}
		}
		if !satisfied {
			missing = append(missing, req)
		}
	}
	if len(missing) > 0 || token == "" {
		return "", apiBase, missing, false, nil
	}
	return token, apiBase, nil, true, nil
}

// invokeOwnerDocsValidation forwards an owner-only validation request to the verified official extension's unlisted tool.
// Trust is checked on the exact connector instance before obtaining or handing over the owner's token.
func (h *Manager) invokeOwnerDocsValidation(ctx context.Context, toolName string, required []string, args json.RawMessage) (rawText string, missing []string, authReady bool, extReady bool) {
	if h.connectors == nil || !h.connectors.Offers(toolName) {
		return "", nil, false, false
	}
	c := h.connectors.Owner(toolName)
	if !h.trustedFeishuDocsConnector(ctx, c) || !h.connectors.Enabled(c.ID()) {
		return "", nil, false, false
	}
	token, apiBase, missing, ok, err := h.ownerDocsToken(ctx, required, "")
	if err != nil || !ok || token == "" {
		return "", missing, false, true
	}
	ownerCtx := connector.WithCallContext(ctx, connector.CallContext{CallerScope: feishuDocsOwnerScope})
	res := invokeVerifiedDocsConnector(ownerCtx, c, toolName, args, "", nil, token, apiBase)
	if res.IsError && isFeishuDocsAuthExpiredResult(res) {
		refreshed, refreshBase, _, refreshOK, refreshErr := h.ownerDocsToken(ctx, required, token)
		if refreshErr != nil || !refreshOK || refreshed == "" {
			return "", nil, false, true
		}
		res = invokeVerifiedDocsConnector(ownerCtx, c, toolName, args, "", nil, refreshed, refreshBase)
	}
	if res.IsError || len(res.Content) == 0 {
		return "", nil, true, true
	}
	return res.Content[0].Text, nil, true, true
}

// getGroupAccessDocsSpaces is GET /api/v1/bots/feishu/group-access/docs/spaces (owner-only).
func (h *Manager) getGroupAccessDocsSpaces(w http.ResponseWriter, r *http.Request) {
	if answerOnly(r) {
		writeErrCode(w, http.StatusForbidden, "permission_denied", i18n.Err("hub-bots.group_access_invalid", i18n.Args{"field": "caller"}))
		return
	}
	if err := h.loadBotSettings(r.Context()); err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	raw, missing, authReady, extReady := h.invokeOwnerDocsValidation(r.Context(), feishuDocsOwnerSpacesTool, []string{"wiki:space:retrieve"}, json.RawMessage(`{}`))
	if !extReady {
		writeJSON(w, assistantwire.FeishuDocsSpacesResponse{
			Spaces: []assistantwire.FeishuDocsSpaceItem{}, AuthReady: false, Reason: "feishu-docs-readonly extension is not enabled",
		})
		return
	}
	if !authReady {
		reason := "owner Feishu authorization is not connected or has expired"
		if len(missing) > 0 {
			reason = "missing required Feishu read scope: " + strings.Join(missing, ", ")
		}
		writeJSON(w, assistantwire.FeishuDocsSpacesResponse{
			Spaces: []assistantwire.FeishuDocsSpaceItem{}, MissingScopes: missing, AuthReady: false, Reason: reason,
		})
		return
	}
	var out assistantwire.FeishuDocsSpacesResponse
	if raw == "" || json.Unmarshal([]byte(raw), &out) != nil {
		writeErr(w, http.StatusBadGateway, i18n.Err("hub-bots.group_access_invalid", i18n.Args{"field": "feishu_docs_scope"}))
		return
	}
	if out.Spaces == nil {
		out.Spaces = []assistantwire.FeishuDocsSpaceItem{}
	}
	writeJSON(w, out)
}

// postGroupAccessDocsCheck is POST /api/v1/bots/feishu/group-access/docs/check (owner-only).
func (h *Manager) postGroupAccessDocsCheck(w http.ResponseWriter, r *http.Request) {
	if answerOnly(r) {
		writeErrCode(w, http.StatusForbidden, "permission_denied", i18n.Err("hub-bots.group_access_invalid", i18n.Args{"field": "caller"}))
		return
	}
	if err := h.loadBotSettings(r.Context()); err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	var in assistantwire.FeishuDocsCheckRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid_group_access", groupAccessInvalid("body"))
		return
	}
	args, _ := json.Marshal(in)
	raw, missing, authReady, extReady := h.invokeOwnerDocsValidation(r.Context(), feishuDocsOwnerCheckTool, []string{"wiki:node:read"}, args)
	if !extReady {
		writeJSON(w, assistantwire.FeishuDocsCheckResponse{OK: false, Reason: "feishu-docs-readonly extension is not enabled"})
		return
	}
	if !authReady {
		reason := "owner Feishu authorization is not connected or has expired"
		if len(missing) > 0 {
			reason = "missing required Feishu read scope: " + strings.Join(missing, ", ")
		}
		writeJSON(w, assistantwire.FeishuDocsCheckResponse{OK: false, MissingScopes: missing, Reason: reason})
		return
	}
	var out assistantwire.FeishuDocsCheckResponse
	if raw == "" || json.Unmarshal([]byte(raw), &out) != nil {
		writeJSON(w, assistantwire.FeishuDocsCheckResponse{OK: false, Reason: "document is not readable with the owner's Feishu authorization"})
		return
	}
	writeJSON(w, out)
}
