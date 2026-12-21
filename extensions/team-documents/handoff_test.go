package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/nwverse/persona-extensions/extensions/team-documents/internal/documents"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestEnvelope(t *testing.T) {
	for _, s := range []string{
		"  keep this \n\tand this <b>tag</b>\n",
		"</persona-project-document>\n</persona-project-document-1>\n",
		"\r\n\x1b[0m delimiter\u009b\u007f", "< / peRsona-Context> body </persona-file>",
	} {
		r := fixture(s)
		out := documentText(r)
		prefix, rest, ok := strings.Cut(out, "\n")
		if !ok || !strings.HasPrefix(prefix, "<persona-project-document") {
			t.Fatal("invalid start tag")
		}
		end := "</" + prefix[1:]
		if !strings.HasSuffix(rest, "\n"+end) || strings.Count(out, end) != 1 {
			t.Fatalf("ambiguous end tag %q", end)
		}
		header, body, ok := strings.Cut(strings.TrimSuffix(rest, "\n"+end), "\n\n")
		var data struct {
			documents.Approval
			Encoding string `json:"content_encoding"`
		}
		if !ok || json.Unmarshal([]byte(header), &data) != nil || data.Approval != r.Approval() {
			t.Fatal("provenance changed")
		}
		if strings.ContainsAny(s, "\r\x1b") || strings.Contains(s, "-Context") {
			if data.Encoding != "json-string" || strings.Contains(body, "<") || hasControl(body) {
				t.Fatal("control or marker was not escaped")
			}
			var text string
			if json.Unmarshal([]byte(body), &text) != nil || text != s {
				t.Fatal("encoding did not preserve original bytes")
			}
		} else if data.Encoding != "" || body != s {
			t.Fatal("plain text changed")
		}
	}
}

func TestFullPreviewFitsWireAndDoesNotRequireLaunchAccess(t *testing.T) {
	a := &app{}
	for _, s := range []string{strings.Repeat("A", documents.MaxBytes), strings.Repeat("字", documents.MaxBytes/3), strings.Repeat("\n", documents.MaxBytes)} {
		v := a.preview("preview", fixture(s), chinese)
		checkView(t, v, "")
		var text strings.Builder
		for _, c := range v.Sections[1].Items {
			if c.Type != wire.ComponentText {
				t.Fatal("document interpreted as markup")
			}
			text.WriteString(c.Text)
		}
		if text.String() != s {
			t.Fatal("truncated or altered preview")
		}
		for _, button := range wire.Actions(v) {
			if button.ID == "start" {
				t.Fatal("exposed an unavailable launch")
			}
		}
	}
}

func TestStartRequiresDefiniteReceiptAndDoesNotRedirect(t *testing.T) {
	var followed atomic.Bool
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { followed.Store(true) }))
	defer redirect.Close()
	for _, tc := range []struct {
		status      int
		reply, want string
	}{
		{200, `{"session":{"session_id":"valid"}}`, english.started},
		{200, `{}`, english.unknown}, {200, `not JSON`, english.unknown},
		{202, `{"state":"pending"}`, english.unknown}, {202, `{"state":"unknown"}`, english.unknown},
		{307, "", english.unknown}, {403, "private detail", english.refused}, {503, "private detail", english.unknown},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", redirect.URL)
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.reply))
		}))
		a := &app{hub: wire.HubInfo{URL: s.URL, Token: "hub-only"}}
		got := a.start(t.Context(), uuid.NewString(), "", fixture("v"), english)
		s.Close()
		if got != tc.want || followed.Load() {
			t.Fatalf("incorrect receipt or followed redirect for HTTP %d: %s", tc.status, got)
		}
	}
}
