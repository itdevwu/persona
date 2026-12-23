package cardreport

import (
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAskEvidenceLinkAndLinksFilterUnsafeAndSelfLinks(t *testing.T) {
	const web = "https://hub.example.com"
	const todoID = "todo_oauth"
	const authURL = "https://example.com/oauth/bind"

	if got := AskEvidenceLink(authURL, web, todoID); got != authURL {
		t.Fatalf("AskEvidenceLink(%q) = %q, want %q", authURL, got, authURL)
	}
	for _, bad := range []string{
		"",
		"javascript:alert(1)",
		"file:///etc/passwd",
		"data:text/html,hi",
		web + "/todos/" + todoID,
		web + "/todos/" + todoID + "/",
		"https://other.example.com/todos/" + todoID,
	} {
		if got := AskEvidenceLink(bad, web, todoID); got != "" {
			t.Errorf("AskEvidenceLink(%q) = %q, want empty", bad, got)
		}
	}

	filtered := AskEvidenceLinks([]Link{
		{Label: "Authorize", URL: authURL, Kind: proto.TodoCardLinkKindPreview},
		{Label: "Duplicate", URL: authURL},
		{Label: "Unsafe", URL: "javascript:alert(1)"},
		{Label: "Self", URL: web + "/todos/" + todoID},
	}, web, todoID)
	if len(filtered) != 1 || filtered[0].URL != authURL || filtered[0].Label != "Authorize" {
		t.Fatalf("AskEvidenceLinks = %+v, want single Authorize entry", filtered)
	}
}

func TestDecisionPushLinksAndFormatting(t *testing.T) {
	const web = "https://hub.example.com"
	const todoID = "todo_oauth"
	const authURL = "https://example.com/oauth/bind"

	// Single legacy external link is surfaced.
	got := DecisionPushLinks(authURL, nil, web, todoID, "box", "s1")
	if len(got) != 1 || got[0].URL != authURL {
		t.Fatalf("single link = %+v, want %q", got, authURL)
	}

	// Structured links with custom label preserve label and deduplicate legacy URL.
	labeled := DecisionPushLinks(authURL, []Link{
		{Label: "Authorize account", URL: authURL, Kind: proto.TodoCardLinkKindPreview},
		{Label: "Unsafe", URL: "javascript:alert(1)"},
	}, web, todoID, "box", "s1")
	if len(labeled) != 1 || labeled[0].Label != "Authorize account" || labeled[0].URL != authURL {
		t.Fatalf("labeled links = %+v", labeled)
	}

	// Self to-do links, self agent session fallback links, and unsafe schemes are excluded.
	for _, excluded := range []string{
		web + "/todos/" + todoID,
		web + "/s/box/s1",
		"javascript:alert(1)",
		"file:///etc/passwd",
		"data:text/plain,hello",
	} {
		if out := DecisionPushLinks(excluded, []Link{{Label: "Bad", URL: excluded}}, web, todoID, "box", "s1"); len(out) != 0 {
			t.Errorf("DecisionPushLinks(%q) = %+v, want empty", excluded, out)
		}
	}

	// Formatting uses localized default label when unlabeled or host-only, and custom label when provided.
	if line := FormatDecisionPushLink(i18n.En, Link{URL: authURL}); line != "Link: "+authURL {
		t.Errorf("en unlabeled = %q", line)
	}
	if line := FormatDecisionPushLink(i18n.En, Link{Label: "example.com", URL: authURL}); line != "Link: "+authURL {
		t.Errorf("en host-only label = %q", line)
	}
	if line := FormatDecisionPushLink(i18n.En, Link{Label: "Authorize account", URL: authURL}); line != "Authorize account: "+authURL {
		t.Errorf("en custom label = %q", line)
	}
	if line := FormatDecisionPushLink(i18n.ZhHans, Link{URL: authURL}); line != "链接："+authURL {
		t.Errorf("zh-Hans unlabeled = %q", line)
	}
	if line := FormatDecisionPushLink(i18n.Ja, Link{URL: authURL}); line != "リンク："+authURL {
		t.Errorf("ja unlabeled = %q", line)
	}
}
