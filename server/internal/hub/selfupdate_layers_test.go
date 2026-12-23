//go:build !hub_shard || hub_update

package hub

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// hubLayerOf is the hub item of a view, as the wire carries it.
func hubLayerOf(t *testing.T, v updateView) map[string]any {
	t.Helper()
	if v.Layers == nil {
		t.Fatal("the view has no layers")
	}
	b, err := json.Marshal(v.Layers)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	for _, it := range doc.Items {
		if it["layer"] == "hub" {
			return it
		}
	}
	t.Fatalf("no hub item in %s", b)
	return nil
}

func TestHubLayersWireViewIsRedacted(t *testing.T) {
	u, _, _ := updaterWithStoredSettings(t)
	u.state = "waiting_idle"
	u.busy = []busyItem{{MachineID: "m1", Machine: "laptop", SessionID: "sess-7", Title: "PRIVATE-TITLE"}}
	v := u.viewIn(i18n.En)
	hub := hubLayerOf(t, v)
	if hub["state"] != "waiting" {
		t.Fatalf("hub state = %v, want waiting", hub["state"])
	}
	if b, _ := json.Marshal(updateprogram.PublicUpdateView(v, i18n.En)); strings.Contains(string(b), "PRIVATE-TITLE") || strings.Contains(string(b), "sess-7") {
		t.Fatalf("the broadcast leaks a title or ref: %s", b)
	}
}

// A node-level refusal stays an "other" blocker without refs; real sessions keep
// their own codes and conversation ids. The status busy list still shows all rows.
func TestHubLayersKeepNodeAndConversationBlockersDistinct(t *testing.T) {
	u, _, _ := updaterWithStoredSettings(t)
	u.state = "waiting_idle"
	u.busy = []busyItem{
		{MachineID: "offline", Machine: "offline", Title: "offline", Code: busyOther},
		{MachineID: "box", Machine: "box", SessionID: "sess-7", Title: "working", Code: busyConversationTurn},
		{MachineID: "box", Machine: "box", SessionID: "sess-8", Title: "needed", Code: busyConversationNeedsYou},
	}
	u.mu.Lock()
	hub := u.layersLocked(time.Now(), nil, nil).Items[0]
	u.mu.Unlock()
	want := []struct {
		code string
		refs int
	}{
		{busyConversationTurn, 1},
		{busyConversationNeedsYou, 1},
		{busyOther, 0},
	}
	if len(hub.Blockers) != len(want) {
		t.Fatalf("hub blockers = %+v", hub.Blockers)
	}
	for i, w := range want {
		b := hub.Blockers[i]
		if b.Code != w.code || b.Count != 1 || len(b.Refs) != w.refs {
			t.Fatalf("block %d = %+v, want %s with %d refs", i, b, w.code, w.refs)
		}
		for _, ref := range b.Refs {
			if ref.ID == "" {
				t.Fatalf("block %s has an empty conversation id: %+v", b.Code, ref)
			}
		}
	}
	if busy := u.viewIn(i18n.En).Busy; len(busy) != 3 || busy[0].Code != busyOther || busy[0].SessionID != "" {
		t.Fatalf("status busy rows = %+v", busy)
	}
}

func TestHubLayersDetailIsAuthorizedOnlyAndCarriesTitles(t *testing.T) {
	u, _, _ := updaterWithStoredSettings(t)
	u.state = "waiting_idle"
	u.busy = []busyItem{{MachineID: "m1", Machine: "laptop", SessionID: "sess-7", Title: "PRIVATE-TITLE"}}
	mux := updateTestMux(u)
	handler := logRequests(u.h, mux)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/hub/update/layers/hub", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "PRIVATE-TITLE") {
		t.Fatalf("detail = %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/hub/update/layers/nobody", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown item = %d, want 404", rec.Code)
	}
}

func TestHubLayersRevisionMovesOnlyOnChange(t *testing.T) {
	u, _, _ := updaterWithStoredSettings(t)
	u.state = "idle"
	u.viewIn(i18n.En)
	rev := u.lastLayers.Revision
	u.viewIn(i18n.En)
	if u.lastLayers.Revision != rev {
		t.Fatalf("revision moved without a change: %d -> %d", rev, u.lastLayers.Revision)
	}
	u.state = "failed"
	u.viewIn(i18n.En)
	if u.lastLayers.Revision != rev+1 {
		t.Fatalf("revision after a change = %d, want %d", u.lastLayers.Revision, rev+1)
	}
	if u.lastLayers.Epoch == "" {
		t.Fatal("no epoch")
	}
}

func TestHistoryRecordCarriesLayerSummary(t *testing.T) {
	u, _, _ := updaterWithStoredSettings(t)
	u.state = "updated"
	if err := u.record(context.Background(), updateRecord{ToBuild: 202612100001, Result: "updated"}); err != nil {
		t.Fatal(err)
	}
	u.mu.Lock()
	got := u.settings.History[len(u.settings.History)-1]
	u.mu.Unlock()
	if len(got.Layers) == 0 || got.Layers[0].Layer != "hub" || got.Layers[0].State != "switched" {
		t.Fatalf("history layers = %+v", got.Layers)
	}
}
