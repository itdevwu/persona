package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nwverse/persona-extensions/extensions/team-documents/internal/documents"
	"github.com/nwverse/persona-extensions/extensions/team-documents/internal/teamdocs"
	"github.com/nwverse/persona-extensions/extensions/team-documents/internal/testdb"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const entryID = "entry_0123456789abcdef0123456789"

func fixture(content string) documents.Revision {
	at := time.Date(2026, 1, 2, 10, 30, 0, 0, time.UTC)
	return documents.Revision{Project: "alpha", Document: "Guide", Number: 1, Author: "writer", ApprovedBy: "editor",
		ApprovedAt: &at, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(content))), Content: content}
}

func initApp(t *testing.T, base, member string, hub http.HandlerFunc) *app {
	t.Helper()
	s := httptest.NewServer(hub)
	t.Cleanup(s.Close)
	config, err := json.Marshal(map[string]any{
		"projects": []map[string]string{{"_id": entryID, "name": "alpha", "address": base}},
		"machine":  "computer", "cwd": "/work", "launcher": "work", "agent_type": "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config: config, Secrets: map[string]string{entryID: member},
		Hub: wire.HubInfo{URL: s.URL, Token: "hub-only", Scopes: []string{"agents.control"}, Locale: "en"},
	}}
	a := &app{}
	if _, err := a.init(t.Context(), in, nil); err != nil {
		t.Fatal(err)
	}
	return a
}

func request(state, action string) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{Contribution: "documents", Placement: "extension_page", UIVersion: 14,
		ViewerDeviceID: "dev_111111111111", State: state, Action: action}}
}

func checkView(t *testing.T, v *wire.View, member string) {
	t.Helper()
	if v == nil || !v.NoCache {
		t.Fatal("missing or cacheable view")
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckViewJSON(raw); err != nil {
		t.Fatalf("invalid page: %v", err)
	}
	if strings.Contains(string(raw), "hub-only") || member != "" && strings.Contains(string(raw), member) {
		t.Fatal("a credential reached the page")
	}
}

func render(t *testing.T, a *app, state, member string) *wire.View {
	t.Helper()
	v, err := a.render(t.Context(), request(state, ""))
	if err != nil {
		t.Fatal(err)
	}
	checkView(t, v, member)
	return v
}

func act(t *testing.T, a *app, state, action, member string, values map[string]string) *wire.View {
	t.Helper()
	r := request(state, action)
	r.Values = values
	res, err := a.action(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	checkView(t, res.View, member)
	return res.View
}

func push(t *testing.T, v *wire.View, index int) string {
	t.Helper()
	if len(v.Sections) == 0 || len(v.Sections[0].Items) <= index {
		t.Fatal("missing row")
	}
	row := v.Sections[0].Items[index]
	if row.Action == nil || row.Action.Push == nil {
		t.Fatalf("no destination: %s %s", row.Title, row.Text)
	}
	return row.Action.Push.State
}

func firstText(v *wire.View) string { return v.Sections[0].Items[0].Text }

func TestPreviewAndHandoff(t *testing.T) {
	member := base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("m", 32)))
	rev := fixture("Keep this exact version.\n")
	var reads, starts atomic.Int32
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer "+member {
			t.Error("wrong service credential or method")
		}
		switch r.URL.Path {
		case "/v1/projects/alpha/documents", "/v1/projects/alpha/documents/Guide/approvals":
			_ = json.NewEncoder(w).Encode(documents.Page{Items: []documents.Approval{rev.Approval()}})
		case "/v1/projects/alpha/documents/Guide/revisions/1":
			reads.Add(1)
			_ = json.NewEncoder(w).Encode(rev)
		default:
			t.Error("fetched an unselected version")
		}
	}))
	defer service.Close()
	a := initApp(t, service.URL, member, func(w http.ResponseWriter, r *http.Request) {
		starts.Add(1)
		if r.URL.Path != "/api/v1/sessions" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer hub-only" || uuid.Validate(r.Header.Get("X-Persona-Op-Id")) != nil {
			t.Error("unexpected Hub request")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if len(body) != 7 || body["machine_id"] != "computer" || body["cwd"] != "/work" || body["name_hint"] != "alpha / Guide r1" || body["launcher"] != "work" || body["agent_type"] != "codex" || body["work_session"] != true || body["prompt"] != "Check these steps.\n\n"+documentText(rev) || strings.Contains(fmt.Sprint(body), member) {
			t.Error("unexpected Hub payload")
		}
		_, _ = w.Write([]byte(`{"session":{"session_id":"one"}}`))
	})
	home := render(t, a, "", member)
	catalog := render(t, a, push(t, home, 0), member)
	history := render(t, a, push(t, catalog, 0), member)
	if reads.Load() != 0 {
		t.Fatal("listing read content")
	}
	v := render(t, a, push(t, history, 0), member)
	if reads.Load() != 1 || starts.Load() != 0 || firstText(v) == "" || !strings.Contains(v.Sections[0].Items[1].Text, rev.SHA256) || v.Sections[1].Items[0].Text != rev.Content || strings.Contains(v.State, rev.Content) {
		t.Fatal("preview not isolated")
	}
	button := v.Sections[2].Items[2].Action
	if button == nil || button.ID != "start" || !button.Submit || !strings.Contains(button.Confirm, "Guide r1") || !strings.Contains(button.Confirm, "computer") {
		t.Fatal("missing explicit confirmation")
	}
	other := request(v.State, "start")
	other.ViewerDeviceID = "dev_222222222222"
	denied, _ := a.action(t.Context(), other)
	if firstText(denied.View) != english.expired || starts.Load() != 0 {
		t.Fatal("accepted another viewer")
	}
	var wg sync.WaitGroup
	var successes atomic.Int32
	for range 6 {
		wg.Go(func() {
			r := request(v.State, "start")
			r.Values = map[string]string{"instruction": "Check these steps.", "project": "other", "cwd": "/elsewhere"}
			res, err := a.action(t.Context(), r)
			if err != nil {
				t.Error(err)
				return
			}
			if firstText(res.View) == english.started {
				successes.Add(1)
			} else if firstText(res.View) != english.expired {
				t.Error("unknown duplicate outcome")
			}
		})
	}
	wg.Wait()
	if reads.Load() != 2 || starts.Load() != 1 || successes.Load() != 1 {
		t.Fatalf("reads=%d starts=%d successes=%d", reads.Load(), starts.Load(), successes.Load())
	}
}

func TestDirectLookupAndInvalidatedPreviews(t *testing.T) {
	member := base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("d", 32)))
	for _, tc := range []struct{ name, want string }{
		{"revoked", english.denied}, {"changed", english.invalid}, {"missing", english.missing}, {"expired", english.expired}, {"discarded", english.expired}, {"access off", english.expired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/projects/alpha/documents":
					http.NotFound(w, r)
				case "/v1/projects/alpha/documents/Guide/approved":
					_ = json.NewEncoder(w).Encode(fixture("approved"))
				case "/v1/projects/alpha/documents/Guide/revisions/1":
					switch tc.name {
					case "revoked":
						http.Error(w, member, http.StatusForbidden)
					case "changed":
						_ = json.NewEncoder(w).Encode(fixture("other"))
					case "missing":
						http.NotFound(w, r)
					default:
						t.Error("stale request read content")
					}
				default:
					t.Error("unexpected path")
				}
			}))
			defer s.Close()
			a := initApp(t, s.URL, member, func(http.ResponseWriter, *http.Request) { t.Error("sent unverified content") })
			list := render(t, a, ext.EncodeState(navigation{Entry: entryID}), member)
			if firstText(list) != english.noCatalog {
				t.Fatal("lost direct lookup")
			}
			preview := act(t, a, list.State, "latest", member, map[string]string{"document": "Guide"})
			switch tc.name {
			case "expired":
				for k, s := range a.previews {
					s.expires = time.Now().Add(-time.Second)
					a.previews[k] = s
				}
			case "discarded":
				act(t, a, preview.State, "home", member, nil)
			case "access off":
				a.hub.Scopes = nil
			}
			if got := firstText(act(t, a, preview.State, "start", member, nil)); got != tc.want {
				t.Fatalf("status: %q", got)
			}
		})
	}
}

func TestApprovedVersionSurvivesNewHeadAndRevocation(t *testing.T) {
	ctx := t.Context()
	store := &teamdocs.Store{Pool: testdb.Pool(t)}
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	grant := func(name, role string) string {
		token, err := store.Grant(ctx, "alpha", name, role)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	writer, editor, member := grant("writer", "writer"), grant("editor", "approver"), grant("member", "reader")
	publish := func(head int64, text string) {
		_, err := store.Publish(ctx, writer, "alpha", "Guide", head, text)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = store.Approve(ctx, editor, "alpha", "Guide", head+1); err != nil {
			t.Fatal(err)
		}
	}
	publish(0, "first version")
	service := httptest.NewServer(teamdocs.Handler(store))
	defer service.Close()
	var starts atomic.Int32
	a := initApp(t, service.URL, member, func(w http.ResponseWriter, r *http.Request) {
		starts.Add(1)
		var body struct {
			Prompt string `json:"prompt"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || !strings.Contains(body.Prompt, "first version") || strings.Contains(body.Prompt, "newer version") {
			t.Error("version drifted")
		}
		_, _ = w.Write([]byte(`{"session":{"session_id":"s"}}`))
	})
	home := render(t, a, "", member)
	list := render(t, a, push(t, home, 0), member)
	history := render(t, a, push(t, list, 0), member)
	v := render(t, a, push(t, history, 0), member)
	publish(1, "newer version")
	if firstText(act(t, a, v.State, "start", member, nil)) != english.started {
		t.Fatal("pinned handoff failed")
	}
	v = act(t, a, list.State, "latest", member, map[string]string{"document": "Guide"})
	if err := store.Revoke(ctx, "alpha", "member"); err != nil {
		t.Fatal(err)
	}
	if got := firstText(act(t, a, v.State, "start", member, nil)); got != english.denied || starts.Load() != 1 {
		t.Fatalf("revocation status %q, starts=%d", got, starts.Load())
	}
}
