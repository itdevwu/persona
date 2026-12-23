package cardreport

import (
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// AskEvidenceLink returns raw when it is a valid http(s) URL and not merely the to-do's own /todos/<id> page.
func AskEvidenceLink(raw, web, todoID string) string {
	u := textfmt.ValidWebURL(raw)
	if u == "" || IsSelfTodoLink(u, web, todoID) {
		return ""
	}
	return u
}

// IsSelfTodoLink reports whether u points solely to todoID's own /todos/<id> page.
func IsSelfTodoLink(u, web, todoID string) bool {
	if todoID == "" {
		return false
	}
	if self := deeplink.Web(web, deeplink.Todo(todoID)); self != "" && strings.TrimRight(u, "/") == strings.TrimRight(self, "/") {
		return true
	}
	parsed, err := url.Parse(u)
	if err != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	selfPath := deeplink.Todo(todoID)
	return strings.TrimRight(parsed.EscapedPath(), "/") == selfPath || strings.TrimRight(parsed.Path, "/") == "/todos/"+todoID
}

// AskEvidenceLinks keeps only valid http(s) links that do not point solely to todoID's own /todos/<id> page.
func AskEvidenceLinks(links []Link, web, todoID string) []Link {
	if len(links) == 0 {
		return nil
	}
	out := make([]Link, 0, len(links))
	seen := make(map[string]bool, len(links))
	for _, lk := range links {
		u := AskEvidenceLink(lk.URL, web, todoID)
		if u == "" || seen[u] {
			continue
		}
		seen[u] = true
		lk.URL = u
		out = append(out, lk)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// isSelfSessionLink reports whether u points to the ask's own agent session page.
func isSelfSessionLink(u, web, machineID, sessionID string) bool {
	if sessionID == "" {
		return false
	}
	parsed, err := url.Parse(u)
	if err != nil {
		return false
	}
	path := strings.TrimRight(parsed.EscapedPath(), "/")
	parsed.RawQuery, parsed.Fragment, parsed.ForceQuery = "", "", false
	target := strings.TrimRight(parsed.String(), "/")
	self := deeplink.Web(web, deeplink.Session(machineID, sessionID))
	return (self != "" && target == strings.TrimRight(self, "/")) ||
		(web == "" && path == deeplink.Session(machineID, sessionID))
}

// DecisionPushLinks returns validated external http(s) links for a decision push notification,
// excluding self /todos/<id> and self agent-session links.
func DecisionPushLinks(legacy string, links []Link, web, todoID, machineID, sessionID string) []Link {
	var candidates []Link
	if len(links) > 0 {
		candidates = NormalizeWithLegacy(legacy, links)
	} else if strings.TrimSpace(legacy) != "" {
		candidates = []Link{{URL: legacy}}
	}
	out := make([]Link, 0, len(candidates))
	seen := make(map[string]bool, len(candidates))
	for _, lk := range candidates {
		u := AskEvidenceLink(lk.URL, web, todoID)
		if u == "" || seen[u] || isSelfSessionLink(u, web, machineID, sessionID) {
			continue
		}
		seen[u] = true
		lk.URL = u
		out = append(out, lk)
	}
	return out
}

// FormatDecisionPushLink formats one validated link line for a decision push notification body.
func FormatDecisionPushLink(l i18n.Lang, lk Link) string {
	label := strings.TrimSpace(lk.Label)
	if label != "" {
		if parsed, err := url.Parse(lk.URL); err != nil || !strings.EqualFold(label, parsed.Hostname()) {
			return i18n.T(l, "assistant-reports.decision_push_link_labeled", i18n.Args{"label": label, "url": lk.URL})
		}
	}
	return i18n.T(l, "assistant-reports.decision_push_link", i18n.Args{"url": lk.URL})
}
