package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larksyncwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	feishuDocsConnectorID      = "feishudocs"
	feishuDocsSpacesMax        = 20
	feishuDocsRootTokensMax    = 20
	feishuDocsSingleDocsMax    = 50
	feishuDocsTurnMaxCalls     = 6
	feishuDocsTurnCacheMax     = 512
	feishuDocsSanitizedAuthErr = "Feishu document access is temporarily unavailable. Please ask the group owner to check Feishu authorization."
	feishuDocsTurnLimitErr     = "Document read limit reached for this turn (maximum 6 calls per turn)."
	feishuDocsAuthExpiredTag   = "feishu_docs_auth_expired"
	feishuDocsHTTPTimeout      = 15 * time.Second
	feishuDocsMaxResponseBytes = 2 << 20
	feishuDocsSpacesMaxPages   = 5
)

var feishuDocsAllowedObjTypes = []string{"docx", "sheet", "bitable"}

// feishuDocsRequiredScopes are the owner read scopes needed across Wiki, Docx, Sheets, and Bitable reads.
// Legacy coarse-grained equivalents from larksyncwire are accepted everywhere.
var feishuDocsRequiredScopes = []string{
	"wiki:space:retrieve",
	"wiki:node:read",
	"wiki:node:retrieve",
	"docx:document:readonly",
	"docs:document.content:read",
	"sheets:spreadsheet:read",
	"base:table:read",
	"base:record:retrieve",
}

var feishuDocsScopeEquivalents = map[string][]string{
	"wiki:space:retrieve":     {"wiki:wiki:readonly"},
	"wiki:node:read":          {"wiki:wiki:readonly"},
	"wiki:node:retrieve":      {"wiki:wiki:readonly"},
	"sheets:spreadsheet:read": {"sheets:spreadsheet:readonly", "drive:drive:readonly"},
	"base:table:read":         {"bitable:app:readonly"},
	"base:record:retrieve":    {"bitable:app:readonly"},
}

func cloneGroupMembers(list []botGroupMember) []botGroupMember {
	if list == nil {
		return nil
	}
	out := make([]botGroupMember, len(list))
	for i, m := range list {
		out[i] = botGroupMember{
			ID:              m.ID,
			Name:            m.Name,
			FeishuDocsScope: cloneFeishuDocsScope(m.FeishuDocsScope),
		}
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
				SpaceID:        sp.SpaceID,
				Name:           sp.Name,
				RootNodeTokens: slices.Clone(sp.RootNodeTokens),
			}
		}
	}
	if len(s.Docs) > 0 {
		out.Docs = slices.Clone(s.Docs)
	}
	return out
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
	if len(in.WikiSpaces) > 0 {
		out.WikiSpaces = make([]assistantwire.FeishuGroupWikiSpace, 0, len(in.WikiSpaces))
		for _, sp := range in.WikiSpaces {
			spaceID := strings.TrimSpace(sp.SpaceID)
			if !validFeishuDocsToken(spaceID) || seenSpaces[spaceID] || len(sp.RootNodeTokens) > feishuDocsRootTokensMax {
				return nil, groupAccessInvalid("feishu_docs_scope")
			}
			seenSpaces[spaceID] = true
			var roots []string
			if len(sp.RootNodeTokens) > 0 {
				roots = make([]string, 0, len(sp.RootNodeTokens))
				seenRoots := map[string]bool{}
				for _, raw := range sp.RootNodeTokens {
					tok := strings.TrimSpace(raw)
					if !validFeishuDocsToken(tok) || seenRoots[tok] {
						return nil, groupAccessInvalid("feishu_docs_scope")
					}
					seenRoots[tok] = true
					roots = append(roots, tok)
				}
			}
			out.WikiSpaces = append(out.WikiSpaces, assistantwire.FeishuGroupWikiSpace{
				SpaceID:        spaceID,
				Name:           handoffLabel(sp.Name),
				RootNodeTokens: roots,
			})
		}
	}
	seenDocs := map[string]bool{}
	if len(in.Docs) > 0 {
		out.Docs = make([]assistantwire.FeishuGroupSingleDoc, 0, len(in.Docs))
		for _, d := range in.Docs {
			tok := strings.TrimSpace(d.Token)
			objType := strings.ToLower(strings.TrimSpace(d.ObjType))
			if !validFeishuDocsToken(tok) || !slices.Contains(feishuDocsAllowedObjTypes, objType) || seenDocs[tok] {
				return nil, groupAccessInvalid("feishu_docs_scope")
			}
			seenDocs[tok] = true
			out.Docs = append(out.Docs, assistantwire.FeishuGroupSingleDoc{
				Token:   tok,
				ObjType: objType,
				Title:   handoffLabel(d.Title),
			})
		}
	}
	return out, nil
}

func (h *Manager) isReadOnlyDocsConnector(c connector.Connector) bool {
	if c == nil || c.ID() != feishuDocsConnectorID {
		return false
	}
	if a, ok := c.(connector.Actions); ok && len(a.Actions()) > 0 {
		return false
	}
	return true
}

// guestToolsForChat returns the effective read-only connector tools for a group guest turn in chatID.
// Docs-connector tools are never granted via global GuestTools alone; they are exposed only when chatID has an active
// per-group feishu_docs_scope and the read-only docs connector is enabled.
func (h *Manager) guestToolsForChat(g *botGroupAccess, chatID string) []string {
	if g == nil {
		return nil
	}
	out := make([]string, 0, len(g.GuestTools)+3)
	seen := map[string]bool{}
	for _, name := range g.GuestTools {
		if h.connectors != nil && h.isReadOnlyDocsConnector(h.connectors.Owner(name)) {
			continue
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
	if !h.isReadOnlyDocsConnector(c) || !h.connectors.Enabled(c.ID()) {
		return out
	}
	for _, name := range connector.ToolNames(c) {
		if h.connectors.ReadOnly(name) && !seen[name] {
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
	if b.set.Owner == nil || g == nil || g.Mode.Effective() == assistantwire.FeishuGroupOwnerOnly {
		return nil, "", false
	}
	if groupListed(g.BlockedChats, chatID) {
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
			evict := b.docsTurnOrder[0]
			b.docsTurnOrder = b.docsTurnOrder[1:]
			delete(b.docsTurnCalls, evict)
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

func (h *Manager) callScopedFeishuDocs(ctx context.Context, by asker, name string, args json.RawMessage) proto.ToolResult {
	if h.connectors == nil || !h.connectors.ReadOnly(name) {
		return proto.TextResult("not_found", true)
	}
	cc, ok := connector.CallContextOf(ctx)
	if !ok || !strings.HasPrefix(cc.CallerScope, "group:") {
		return proto.TextResult("not_found", true)
	}
	rawScope := strings.TrimPrefix(cc.CallerScope, "group:")
	chatID, conv, _ := strings.Cut(rawScope, "/")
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
	token, apiBase, missing, tokOK, tokErr := h.ownerFeishuDocsToken(ctx, needed, "")
	if tokErr != nil || !tokOK || token == "" {
		h.logf("bots: feishu docs token unavailable for chat %s (missing=%v has_err=%v)", chatID, missing, tokErr != nil)
		return proto.TextResult(feishuDocsSanitizedAuthErr, true)
	}

	res := h.invokeScopedDocsConnector(ctx, name, args, turnKey, policyJSON, token, apiBase)
	if res.IsError && isFeishuDocsAuthExpiredResult(res) {
		refreshed, refreshBase, _, refreshOK, refreshErr := h.ownerFeishuDocsToken(ctx, needed, token)
		if refreshErr != nil || !refreshOK || refreshed == "" {
			h.logf("bots: feishu docs token refresh failed for chat %s (has_err=%v)", chatID, refreshErr != nil)
			return proto.TextResult(feishuDocsSanitizedAuthErr, true)
		}
		res = h.invokeScopedDocsConnector(ctx, name, args, turnKey, policyJSON, refreshed, refreshBase)
		if res.IsError && isFeishuDocsAuthExpiredResult(res) {
			return proto.TextResult(feishuDocsSanitizedAuthErr, true)
		}
	}
	return h.sanitizeGuestToolResult(res)
}

func (h *Manager) invokeScopedDocsConnector(ctx context.Context, name string, args json.RawMessage, turnKey string, policyJSON json.RawMessage, token, apiBase string) proto.ToolResult {
	scopedCtx := connector.WithScopedReadGrant(ctx, turnKey, policyJSON, token, apiBase)
	_, immediate := h.connectors.PrepareCall(scopedCtx, name, slices.Clone(args))
	if immediate == nil {
		// Read-only connectors always return an immediate result; never fall through to an approval card.
		return proto.TextResult("not_found", true)
	}
	return *immediate
}

func isFeishuDocsAuthExpiredResult(res proto.ToolResult) bool {
	for _, c := range res.Content {
		if strings.Contains(c.Text, feishuDocsAuthExpiredTag) {
			return true
		}
	}
	return false
}

// ---- Owner Feishu user_access_token reuse (larksync) ----

type feishuSyncBindingMeta struct {
	Key           string   `json:"key"`
	BotID         string   `json:"bot_id"`
	AccountID     string   `json:"account_id,omitempty"`
	GrantedScopes []string `json:"granted_scopes,omitempty"`
	Health        string   `json:"health,omitempty"`
	AuthorizedAt  string   `json:"authorized_at,omitempty"`
}

type feishuSyncAccountMeta struct {
	AccountID string `json:"account_id"`
	OpenID    string `json:"open_id,omitempty"`
}

func (h *Manager) ownerSyncGrantedScopes(ctx context.Context, ownerOpenID string) (granted []string, hasBinding bool, needsReauth bool) {
	if h == nil || h.store == nil || strings.TrimSpace(ownerOpenID) == "" {
		return nil, false, false
	}
	var accounts []feishuSyncAccountMeta
	_, _ = h.store.Setting(ctx, larksyncwire.SettingAccounts, &accounts)
	var bindings []feishuSyncBindingMeta
	_, _ = h.store.Setting(ctx, larksyncwire.SettingBindings, &bindings)
	accountByID := map[string]string{}
	for _, a := range accounts {
		accountByID[a.AccountID] = a.OpenID
	}
	for _, b := range bindings {
		if b.BotID != larksyncwire.PrimaryBot || strings.Contains(b.Key, "~") {
			continue
		}
		if accountByID[b.AccountID] != ownerOpenID {
			continue
		}
		if b.AuthorizedAt == "" && len(b.GrantedScopes) == 0 {
			continue
		}
		return slices.Clone(b.GrantedScopes), true, b.Health == larksyncwire.HealthNeedsReauth
	}
	return nil, false, false
}

func feishuDocsScopeSatisfied(required string, granted []string) bool {
	if slices.Contains(granted, required) {
		return true
	}
	for _, eq := range feishuDocsScopeEquivalents[required] {
		if slices.Contains(granted, eq) {
			return true
		}
	}
	return false
}

func feishuDocsMissingScopes(required, granted []string) []string {
	var missing []string
	for _, req := range required {
		if !feishuDocsScopeSatisfied(req, granted) {
			missing = append(missing, req)
		}
	}
	return missing
}

func requiredScopesForDocsScope(scope *assistantwire.FeishuGroupDocsScope) []string {
	if scope == nil {
		return nil
	}
	var req []string
	add := func(sc ...string) {
		for _, s := range sc {
			if !slices.Contains(req, s) {
				req = append(req, s)
			}
		}
	}
	if len(scope.WikiSpaces) > 0 {
		add("wiki:node:read", "wiki:node:retrieve", "docx:document:readonly")
	}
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
	if len(req) == 0 {
		add("wiki:node:read")
	}
	return req
}

func normalizeFeishuAPIBase(domain string) string {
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

// ownerFeishuDocsToken resolves the owner's existing Feishu user_access_token via larksync's OwnerToken
// (which handles silent refresh under its single lock and supports both app_secret and lark_token_providers).
func (h *Manager) ownerFeishuDocsToken(ctx context.Context, required []string, refused string) (token, apiBase string, missing []string, ok bool, err error) {
	if h == nil || h.isMember() {
		return "", "", required, false, nil
	}
	grants, hasGrants := h.larkSync().(ownerGrants)
	if !hasGrants || grants == nil {
		return "", "", required, false, nil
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
		return "", "", required, false, nil
	}
	apiBase = normalizeFeishuAPIBase(domain)

	granted, hasBinding, needsReauth := h.ownerSyncGrantedScopes(ctx, ownerOpenID)
	if hasBinding && needsReauth {
		return "", apiBase, nil, false, nil
	}
	if hasBinding && len(granted) > 0 {
		missing = feishuDocsMissingScopes(required, granted)
		if len(missing) > 0 {
			return "", apiBase, missing, false, nil
		}
	}

	// Pick a concrete scope name present in the owner's grant (fine-grained or legacy coarse) to ask larksync.OwnerToken.
	candidates := candidateGrantScopes(required, granted)
	for _, sc := range candidates {
		tok, tokOK, tokErr := grants.OwnerToken(ctx, ownerOpenID, sc, refused)
		if tokErr != nil {
			return "", apiBase, nil, false, tokErr
		}
		if tokOK && tok != "" {
			return tok, apiBase, nil, true, nil
		}
	}
	if len(missing) == 0 && !hasBinding {
		missing = slices.Clone(required)
	}
	return "", apiBase, missing, false, nil
}

func candidateGrantScopes(required, granted []string) []string {
	var out []string
	add := func(s string) {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	if len(required) == 0 {
		required = []string{"wiki:space:retrieve", "wiki:node:read", "docx:document:readonly"}
	}
	for _, req := range required {
		if len(granted) == 0 || slices.Contains(granted, req) {
			add(req)
		}
		for _, eq := range feishuDocsScopeEquivalents[req] {
			if len(granted) == 0 || slices.Contains(granted, eq) {
				add(eq)
			}
		}
	}
	if len(out) == 0 {
		for _, req := range required {
			add(req)
			for _, eq := range feishuDocsScopeEquivalents[req] {
				add(eq)
			}
		}
	}
	return out
}

// ---- Owner-only settings validation endpoints ----

func (h *Manager) docsHTTP() *http.Client {
	if h != nil && h.bots.docsHTTPClient != nil {
		return h.bots.docsHTTPClient
	}
	return &http.Client{
		Timeout: feishuDocsHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type feishuAPIError struct {
	HTTPStatus int
	Code       int
	Msg        string
}

func (e *feishuAPIError) Error() string {
	return fmt.Sprintf("feishu api error (http=%d code=%d): %s", e.HTTPStatus, e.Code, e.Msg)
}

func (e *feishuAPIError) isTokenExpired() bool {
	if e.HTTPStatus == http.StatusUnauthorized {
		return true
	}
	switch e.Code {
	case 99991663, 99991664, 99991668, 99991677, 99991661:
		return true
	}
	return false
}

func (e *feishuAPIError) isScopeError() bool {
	return e.Code == 99991672 || e.Code == 99991679
}

func (h *Manager) feishuDocsGET(ctx context.Context, apiBase, token, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(apiBase, "/")+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := h.docsHTTP().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, feishuDocsMaxResponseBytes))
	if err != nil {
		return err
	}
	var env struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		if resp.StatusCode >= 400 {
			return &feishuAPIError{HTTPStatus: resp.StatusCode, Msg: http.StatusText(resp.StatusCode)}
		}
		return err
	}
	if resp.StatusCode >= 400 || env.Code != 0 {
		return &feishuAPIError{HTTPStatus: resp.StatusCode, Code: env.Code, Msg: strings.TrimSpace(env.Msg)}
	}
	if out != nil && len(env.Data) > 0 {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return err
		}
	}
	return nil
}

func (h *Manager) feishuDocsOwnerGET(ctx context.Context, required []string, path string, out any) (missing []string, authReady bool, err error) {
	token, apiBase, missing, ok, tokErr := h.ownerFeishuDocsToken(ctx, required, "")
	if tokErr != nil {
		return missing, false, tokErr
	}
	if !ok || token == "" {
		return missing, false, nil
	}
	err = h.feishuDocsGET(ctx, apiBase, token, path, out)
	var apiErr *feishuAPIError
	if errors.As(err, &apiErr) && apiErr.isTokenExpired() {
		refreshed, refreshBase, _, refreshOK, refreshErr := h.ownerFeishuDocsToken(ctx, required, token)
		if refreshErr != nil {
			return nil, false, refreshErr
		}
		if !refreshOK || refreshed == "" {
			return nil, false, nil
		}
		err = h.feishuDocsGET(ctx, refreshBase, refreshed, path, out)
	}
	return nil, true, err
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
	required := []string{"wiki:space:retrieve"}
	spaces := []assistantwire.FeishuDocsSpaceItem{}
	pageToken := ""
	for page := 0; page < feishuDocsSpacesMaxPages; page++ {
		path := "/open-apis/wiki/v2/spaces?page_size=50"
		if pageToken != "" {
			path += "&page_token=" + url.QueryEscape(pageToken)
		}
		var data struct {
			Items []struct {
				SpaceID     string `json:"space_id"`
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"items"`
			HasMore   bool   `json:"has_more"`
			PageToken string `json:"page_token"`
		}
		missing, authReady, err := h.feishuDocsOwnerGET(r.Context(), required, path, &data)
		if !authReady {
			reason := "owner Feishu authorization is not connected or has expired"
			if len(missing) > 0 {
				reason = "missing required Feishu read scope: " + strings.Join(missing, ", ")
			}
			writeJSON(w, assistantwire.FeishuDocsSpacesResponse{
				Spaces:        []assistantwire.FeishuDocsSpaceItem{},
				MissingScopes: missing,
				AuthReady:     false,
				Reason:        reason,
			})
			return
		}
		if err != nil {
			var apiErr *feishuAPIError
			if errors.As(err, &apiErr) && apiErr.isScopeError() {
				writeJSON(w, assistantwire.FeishuDocsSpacesResponse{
					Spaces:        []assistantwire.FeishuDocsSpaceItem{},
					MissingScopes: required,
					AuthReady:     false,
					Reason:        "missing required Feishu read scope: " + strings.Join(required, ", "),
				})
				return
			}
			writeErr(w, http.StatusBadGateway, errors.New("could not list Feishu Wiki spaces"))
			return
		}
		for _, it := range data.Items {
			id := strings.TrimSpace(it.SpaceID)
			if id == "" {
				continue
			}
			spaces = append(spaces, assistantwire.FeishuDocsSpaceItem{
				SpaceID:     id,
				Name:        strings.TrimSpace(it.Name),
				Description: strings.TrimSpace(it.Description),
			})
		}
		if !data.HasMore || strings.TrimSpace(data.PageToken) == "" {
			break
		}
		pageToken = strings.TrimSpace(data.PageToken)
	}
	writeJSON(w, assistantwire.FeishuDocsSpacesResponse{
		Spaces:    spaces,
		AuthReady: true,
	})
}

func parseFeishuDocsTarget(req assistantwire.FeishuDocsCheckRequest) (kind, token string, ok bool) {
	rawURL := strings.TrimSpace(req.URL)
	if rawURL != "" {
		u, err := url.Parse(rawURL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return "", "", false
		}
		host := strings.ToLower(u.Hostname())
		allowedHost := host == "feishu.cn" || strings.HasSuffix(host, ".feishu.cn") ||
			host == "larksuite.com" || strings.HasSuffix(host, ".larksuite.com") ||
			host == "larkoffice.com" || strings.HasSuffix(host, ".larkoffice.com")
		if !allowedHost {
			return "", "", false
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) < 2 {
			return "", "", false
		}
		seg, tok := strings.ToLower(parts[0]), parts[1]
		if !validFeishuDocsToken(tok) {
			return "", "", false
		}
		switch seg {
		case "wiki":
			return "wiki", tok, true
		case "docx":
			return "docx", tok, true
		case "sheets":
			return "sheet", tok, true
		case "base":
			return "bitable", tok, true
		default:
			return "", "", false
		}
	}
	tok := strings.TrimSpace(req.Token)
	k := strings.ToLower(strings.TrimSpace(req.ObjType))
	if !validFeishuDocsToken(tok) {
		return "", "", false
	}
	switch k {
	case "wiki", "docx", "sheet", "bitable":
		return k, tok, true
	case "sheets":
		return "sheet", tok, true
	case "base":
		return "bitable", tok, true
	default:
		return "", "", false
	}
}

func requiredScopesForKind(kind string) []string {
	switch kind {
	case "wiki":
		return []string{"wiki:node:read"}
	case "docx":
		return []string{"docx:document:readonly"}
	case "sheet":
		return []string{"sheets:spreadsheet:read"}
	case "bitable":
		return []string{"base:table:read", "base:record:retrieve"}
	default:
		return feishuDocsRequiredScopes
	}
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
	kind, token, valid := parseFeishuDocsTarget(in)
	if !valid {
		writeJSON(w, assistantwire.FeishuDocsCheckResponse{
			OK:     false,
			Reason: "unsupported or invalid Feishu document link or token",
		})
		return
	}
	required := requiredScopesForKind(kind)
	var out assistantwire.FeishuDocsCheckResponse
	out.Kind = kind
	out.Token = token

	var missing []string
	var authReady bool
	var err error
	switch kind {
	case "wiki":
		var data struct {
			Node struct {
				SpaceID  string `json:"space_id"`
				ObjType  string `json:"obj_type"`
				ObjToken string `json:"obj_token"`
				Title    string `json:"title"`
			} `json:"node"`
		}
		missing, authReady, err = h.feishuDocsOwnerGET(r.Context(), required, "/open-apis/wiki/v2/spaces/get_node?token="+url.QueryEscape(token), &data)
		out.SpaceID = strings.TrimSpace(data.Node.SpaceID)
		out.ObjType = strings.ToLower(strings.TrimSpace(data.Node.ObjType))
		out.ObjToken = strings.TrimSpace(data.Node.ObjToken)
		out.Title = strings.TrimSpace(data.Node.Title)
	case "docx":
		var data struct {
			Document struct {
				Title string `json:"title"`
			} `json:"document"`
		}
		missing, authReady, err = h.feishuDocsOwnerGET(r.Context(), required, "/open-apis/docx/v1/documents/"+url.PathEscape(token), &data)
		out.ObjType = "docx"
		out.ObjToken = token
		out.Title = strings.TrimSpace(data.Document.Title)
	case "sheet":
		var data struct {
			Spreadsheet struct {
				Title string `json:"title"`
			} `json:"spreadsheet"`
		}
		missing, authReady, err = h.feishuDocsOwnerGET(r.Context(), required, "/open-apis/sheets/v3/spreadsheets/"+url.PathEscape(token), &data)
		out.ObjType = "sheet"
		out.ObjToken = token
		out.Title = strings.TrimSpace(data.Spreadsheet.Title)
	case "bitable":
		var data struct {
			App struct {
				Name string `json:"name"`
			} `json:"app"`
		}
		missing, authReady, err = h.feishuDocsOwnerGET(r.Context(), required, "/open-apis/bitable/v1/apps/"+url.PathEscape(token), &data)
		out.ObjType = "bitable"
		out.ObjToken = token
		out.Title = strings.TrimSpace(data.App.Name)
	}
	if !authReady {
		out.OK = false
		out.MissingScopes = missing
		if len(missing) > 0 {
			out.Reason = "missing required Feishu read scope: " + strings.Join(missing, ", ")
		} else {
			out.Reason = "owner Feishu authorization is not connected or has expired"
		}
		writeJSON(w, out)
		return
	}
	if err != nil {
		out.OK = false
		var apiErr *feishuAPIError
		if errors.As(err, &apiErr) && apiErr.isScopeError() {
			out.MissingScopes = required
			out.Reason = "missing required Feishu read scope: " + strings.Join(required, ", ")
		} else {
			out.Reason = "document is not readable with the owner's Feishu authorization"
		}
		writeJSON(w, out)
		return
	}
	out.OK = true
	writeJSON(w, out)
}

var _ = unicode.IsSpace
