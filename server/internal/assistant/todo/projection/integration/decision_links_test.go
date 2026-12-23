package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

// TestProjectionExposesValidatedDecisionLinksOnAskAndView verifies that GET /api/v1/todos exposes
// validated http(s) links on both ask.link/links and view.asks[].link/links while filtering unsafe
// schemes and self to-do links.
func TestProjectionExposesValidatedDecisionLinksOnAskAndView(t *testing.T) {
	const authURL = "https://example.com/oauth/bind"
	st := &projectionStore{MemStore: &platformtest.MemStore{}}
	now := time.Now().UTC().Truncate(time.Second)
	enabled := true
	if err := st.PutSetting(t.Context(), "assistant", assistant.Settings{CollaborationRoles: &enabled}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), "assistant.acceptance", map[string]any{
		"todo_release": map[string]any{
			"conclusion":      true,
			"outcome":         "decide",
			"outside_id":      "out_oauth",
			"outside_source":  "connector",
			"headline":        "Authorize connector and continue?",
			"reason":          "Authorize connector and continue?",
			"recommend":       "Authorized, continue",
			"why_owner":       "only_owner_knows",
			"cost_of_waiting": "Connector setup stays paused.",
			"asked_at":        now.Format(time.RFC3339Nano),
			"link":            authURL,
			"links": []map[string]any{
				{"label": "Authorize account", "url": authURL, "kind": "preview"},
				{"label": "Unsafe", "url": "javascript:alert(1)"},
				{"label": "Self", "url": "https://hub.example.com/todos/todo_release"},
			},
			"options": []map[string]any{
				{"label": "Authorized, continue", "leads_to": "Resume after browser sign-in"},
				{"label": "Cancel", "leads_to": "Stop without authorizing"},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{Hub: &projectionHub{}, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	if _, err := svc.CommitInboxTask(t.Context(), db.TodoRow{
		ID: "todo_release", Title: "Authorize connector", Origin: "main", CreatedAt: now, UpdatedAt: now,
	}, func(context.Context, db.TodoRow) error { return nil }); err != nil {
		t.Fatal(err)
	}
	res := request(t.Context(), svc, http.MethodGet, todos)
	if res.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", todos, res.Code, res.Body.String())
	}
	var payload struct {
		Todos []struct {
			ID  string `json:"id"`
			Ask *struct {
				Link  string `json:"link"`
				Links []struct {
					Label string `json:"label"`
					URL   string `json:"url"`
					Kind  string `json:"kind"`
				} `json:"links"`
			} `json:"ask"`
			View *struct {
				Asks []struct {
					Kind  string `json:"kind"`
					Link  string `json:"link"`
					Links []struct {
						Label string `json:"label"`
						URL   string `json:"url"`
						Kind  string `json:"kind"`
					} `json:"links"`
				} `json:"asks"`
			} `json:"view"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.Todos) != 1 {
		t.Fatalf("todos = %d, want 1", len(payload.Todos))
	}
	row := payload.Todos[0]
	if row.Ask == nil || row.Ask.Link != authURL {
		t.Fatalf("ask.link = %+v, want %q", row.Ask, authURL)
	}
	if len(row.Ask.Links) != 1 || row.Ask.Links[0].URL != authURL || row.Ask.Links[0].Label != "Authorize account" {
		t.Fatalf("ask.links = %+v, want single Authorize account link", row.Ask.Links)
	}
	if row.View == nil || len(row.View.Asks) == 0 {
		t.Fatalf("view.asks missing: %+v", row.View)
	}
	own := row.View.Asks[0]
	if own.Link != authURL {
		t.Fatalf("view.asks[0].link = %q, want %q", own.Link, authURL)
	}
	if len(own.Links) != 1 || own.Links[0].URL != authURL || own.Links[0].Label != "Authorize account" {
		t.Fatalf("view.asks[0].links = %+v, want single Authorize account link", own.Links)
	}
}
