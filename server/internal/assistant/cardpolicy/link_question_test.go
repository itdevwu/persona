package cardpolicy

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// LinkQuestion is the auth card's leading question after the move out of the assistant root package.
func TestLinkQuestion(t *testing.T) {
	l := i18n.Lang("en")
	url := "https://auth.example.com/oauth/authorize"
	w := &proto.WorkState{Link: &proto.WorkLink{URL: url}}
	if got := LinkQuestion(w, time.UTC, l); !strings.Contains(got, url) {
		t.Fatalf("LinkQuestion without expiry = %q, want url", got)
	}
	w.Link.ExpiresAt = time.Date(2026, 1, 2, 15, 4, 0, 0, time.UTC)
	if got := LinkQuestion(w, time.UTC, l); !strings.Contains(got, url) || !strings.Contains(got, "15:04") {
		t.Fatalf("LinkQuestion with expiry = %q, want url and 15:04", got)
	}
}
