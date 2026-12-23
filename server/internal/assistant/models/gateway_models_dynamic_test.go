package models

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPassthroughManagedLauncherKeepsPolicyAndDiscoveredCatalog(t *testing.T) {
	s, h := newGatewaySyncTest(t, nil)
	ctx := t.Context()
	l := StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "example-gateway",
			Kind:    "launcher",
			API:     "messages",
			Auth:    "bearer",
			BaseURL: "https://gateway.example.com",
			Model:   "org/default-model",
		},
		GatewayCatalog: &gatewayModelCatalog{
			SyncedAt: time.Now().UTC(),
			Models: []proto.ProviderModel{
				{ID: "org/default-model"},
				{ID: "vendor/chat-model-20261128-loadtest"},
				{ID: "provider/model-v2-20261128-preview"},
			},
		},
	}
	putGatewayTestLauncher(t, s, l)
	h.agentModels = []proto.AgentModel{
		{ID: "default", Default: true, Resolved: "org/default-model"},
		{ID: "vendor/chat-model-20261128-loadtest"},
	}

	got, err := s.AskLauncherModels(ctx, "server", l.Name, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.ModelPolicy != proto.ModelPolicyPassthrough {
		t.Fatalf("ModelPolicy = %q, want %q", got.ModelPolicy, proto.ModelPolicyPassthrough)
	}
	ids := make([]string, 0, len(got.Models))
	for _, m := range got.Models {
		ids = append(ids, m.ID)
	}
	for _, want := range []string{"vendor/chat-model-20261128-loadtest", "provider/model-v2-20261128-preview"} {
		if !slices.Contains(ids, want) {
			t.Fatalf("AskLauncherModels missing %q: %v", want, ids)
		}
	}
	if err := s.PickedModelRefusal(ctx, "server", l.Name, "org/next-pro"); err != nil {
		t.Fatalf("passthrough launcher refused explicit new model: %v", err)
	}
}

func TestDispatchAdmitsActiveTierAndPurposeBoundGatewayModel(t *testing.T) {
	c, h := newRoleLaunchComponent(t)
	ctx := t.Context()
	l := StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "example-gateway",
			Kind:    "launcher",
			API:     "messages",
			Auth:    "bearer",
			BaseURL: "https://gateway.example.com",
			Model:   "org/stable-model",
			Models:  []proto.ProviderModel{{ID: "org/stable-model"}},
		},
		Share:     "all",
		KeySealed: "sealed",
		Created:   time.Now().UTC(),
		Updated:   time.Now().UTC(),
		GatewayCatalog: &gatewayModelCatalog{
			SyncedAt: time.Now().UTC(),
			Models: []proto.ProviderModel{
				{ID: "org/stable-model"},
				{ID: "vendor/chat-model-20261128-loadtest"},
				{ID: "org/next-pro"},
				{ID: "org/unchecked-other"},
			},
		},
	}
	if err := h.MemStore().PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{l}); err != nil {
		t.Fatal(err)
	}
	if err := h.MemStore().PutSetting(ctx, ModelProfilesKey, ModelProfiles{
		Profiles: []ModelProfile{{
			ID: "economy",
			Tiers: map[string]ModelTier{
				"core": {Launcher: "example-gateway", Model: "vendor/chat-model-20261128-loadtest"},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveModelRecord(ctx, "agent.new", 0, assistantwire.ModelBinding{
		Provider: "launcher.example-gateway", Model: "org/next-pro",
	}); err != nil {
		t.Fatal(err)
	}

	got, _, err := c.ResolveLaunch(ctx, LaunchResolveReq{
		Draft:   assistantwire.LaunchDraftInput{Machine: "box", Preset: "core"},
		DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true,
	})
	if err != nil || got.Channel != "example-gateway" || got.EffectiveModel() != "vendor/chat-model-20261128-loadtest" {
		t.Fatalf("tier-bound gateway model launch = channel %q model %q (raw=%+v), err=%v", got.Channel, got.EffectiveModel(), got, err)
	}

	gotPurpose, _, err := c.ResolveLaunch(ctx, LaunchResolveReq{
		Draft:              assistantwire.LaunchDraftInput{Machine: "box"},
		DraftFn:            launchadapt.DraftFromTaskPlan,
		TaskDispatch:       true,
		KeepLegacyDefaults: true,
	})
	if err != nil || gotPurpose.Channel != "example-gateway" || gotPurpose.EffectiveModel() != "org/next-pro" {
		t.Fatalf("purpose-bound gateway model launch = channel %q model %q, err=%v", gotPurpose.Channel, gotPurpose.EffectiveModel(), err)
	}

	// Unchecked and unbound catalog-only models remain refused when a static selection is saved.
	if _, _, err := c.ResolveLaunch(ctx, LaunchResolveReq{
		Draft:   assistantwire.LaunchDraftInput{Machine: "box", Launcher: "example-gateway", Model: "org/unchecked-other"},
		DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true,
	}); err == nil || !strings.Contains(err.Error(), "org/unchecked-other is not available here") {
		t.Fatalf("unchecked catalog model err = %v, want not available refusal", err)
	}
}

func TestExpiredGatewayCatalogRefreshesBeforeRefusingNewModel(t *testing.T) {
	s, h := newGatewaySyncTest(t, nil)
	ctx := t.Context()
	var failGateway atomic.Bool
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failGateway.Load() {
			http.Error(w, "unavailable", http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"org/old-model"},{"id":"provider/model-v2-20261128-preview"}]}`)
	}))
	defer gw.Close()

	key, err := s.SealKey("example-key")
	if err != nil {
		t.Fatal(err)
	}
	l := StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "example-gateway",
			Kind:    "launcher",
			API:     "messages",
			Auth:    "bearer",
			BaseURL: gw.URL,
			Model:   "org/old-model",
		},
		KeySealed: key,
		Created:   time.Now().UTC().Add(-10 * time.Minute),
		Updated:   time.Now().UTC().Add(-10 * time.Minute),
		GatewayCatalog: &gatewayModelCatalog{
			SyncedAt: time.Now().UTC().Add(-5 * time.Minute),
			Models:   []proto.ProviderModel{{ID: "org/old-model"}},
		},
	}
	putGatewayTestLauncher(t, s, l)
	h.agentModels = []proto.AgentModel{{ID: "org/old-model", Default: true}}

	if model, unlisted := s.UnlistedGatewayCandidate(ctx, "server", l.Name, "provider/model-v2-20261128-preview"); unlisted {
		t.Fatalf("expired catalog refused newly released model %q instead of refreshing", model)
	}

	// A model still absent after refresh remains unlisted.
	if _, unlisted := s.UnlistedGatewayCandidate(ctx, "server", l.Name, "org/absent-model"); !unlisted {
		t.Fatal("absent model should remain unlisted after refresh")
	}

	// When the gateway is unreachable during an expired check, keep the last-good catalog safely.
	stored := s.StoredLaunchers(ctx)[0]
	stored.GatewayCatalog.SyncedAt = time.Now().UTC().Add(-5 * time.Minute)
	putGatewayTestLauncher(t, s, stored)
	failGateway.Store(true)
	if _, unlisted := s.UnlistedGatewayCandidate(ctx, "server", l.Name, "org/absent-model"); !unlisted {
		t.Fatal("unreachable gateway should fall back to last-good catalog")
	}
}

func TestSaveManagedLauncherInvalidatesStaleCatalogOnNewSlotModel(t *testing.T) {
	s, _ := newGatewaySyncTest(t, nil)
	ctx := t.Context()
	l := StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "example-gateway",
			Kind:    "launcher",
			API:     "messages",
			Auth:    "bearer",
			BaseURL: "https://gateway.example.com",
			Model:   "org/old-model",
		},
		GatewayCatalog: &gatewayModelCatalog{
			SyncedAt: time.Now().UTC(),
			Models:   []proto.ProviderModel{{ID: "org/old-model"}},
		},
	}
	putGatewayTestLauncher(t, s, l)

	r := gatewayTestRequest(s, http.MethodPut, gatewayTestPath, `{"base_url":"https://gateway.example.com","kind":"launcher","api":"messages","auth":"bearer","model":"provider/model-v2-20261128-preview"}`)
	if r.Code != http.StatusOK {
		t.Fatalf("save = %d %s", r.Code, r.Body)
	}
	stored := s.StoredLaunchers(ctx)[0]
	if stored.GatewayCatalog != nil {
		t.Fatalf("expected stale GatewayCatalog cleared when saving newly unlisted default model, got %+v", stored.GatewayCatalog)
	}
	if _, unlisted := UnlistedGatewayModel(stored, ""); unlisted {
		t.Fatal("newly saved default model should not be reported unlisted")
	}
}

func TestResolveLauncherModelAdmitsSyncedGatewayCatalogModel(t *testing.T) {
	s, h := newGatewaySyncTest(t, nil)
	ctx := context.Background()
	l := StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "example-gateway",
			Kind:    "launcher",
			API:     "messages",
			Auth:    "bearer",
			BaseURL: "https://gateway.example.com",
			Model:   "org/old-model",
			Models:  []proto.ProviderModel{{ID: "org/old-model"}},
		},
		GatewayCatalog: &gatewayModelCatalog{
			SyncedAt: time.Now().UTC(),
			Models: []proto.ProviderModel{
				{ID: "org/old-model"},
				{ID: "vendor/chat-model-20261128-loadtest"},
			},
		},
	}
	putGatewayTestLauncher(t, s, l)
	h.agentModels = []proto.AgentModel{{ID: "org/old-model", Default: true}}

	// Warm the LauncherModelSet cache before checking the new gateway catalog model.
	if set := s.LauncherModelSet(ctx, "server", l.Name); set == nil || !set["org/old-model"] {
		t.Fatalf("unexpected warm LauncherModelSet: %v", set)
	}

	got, ok := s.ResolveLauncherModel(ctx, "server", l.Name, "vendor/chat-model-20261128-loadtest")
	if !ok || got != "vendor/chat-model-20261128-loadtest" {
		t.Fatalf("ResolveLauncherModel(synced catalog model) = (%q, %v), want admitted", got, ok)
	}
	got1M, ok1M := s.ResolveLauncherModel(ctx, "server", l.Name, "vendor/chat-model-20261128-loadtest[1m]")
	if !ok1M || got1M != "vendor/chat-model-20261128-loadtest[1m]" {
		t.Fatalf("ResolveLauncherModel(synced catalog 1m model) = (%q, %v), want admitted", got1M, ok1M)
	}
	if _, absent := s.ResolveLauncherModel(ctx, "server", l.Name, "org/not-in-gateway"); absent {
		t.Fatal("ResolveLauncherModel should still reject models absent from both launcher list and gateway catalog")
	}
}

func TestManagedGatewaySyncFiltersNonChatIDsEndToEnd(t *testing.T) {
	s, h := newGatewaySyncTest(t, nil)
	ctx := t.Context()
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// ID-only entries without capability metadata: manager sync must filter non-chat IDs too.
		fmt.Fprint(w, `{"data":[`+
			`{"id":"org/default-model"},`+
			`{"id":"vendor/chat-model-20261128-loadtest"},`+
			`{"id":"whisper-1"},`+
			`{"id":"text-embedding-3-large"},`+
			`{"id":"openai/tts-1"},`+
			`{"id":"embedding/v1"}`+
			`]}`)
	}))
	defer gw.Close()

	key, err := s.SealKey("example-key")
	if err != nil {
		t.Fatal(err)
	}
	l := StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "example-gateway",
			Kind:    "launcher",
			API:     "messages",
			Auth:    "bearer",
			BaseURL: gw.URL,
			Model:   "org/default-model",
		},
		KeySealed: key,
		Created:   time.Now().UTC().Add(-time.Minute),
		Updated:   time.Now().UTC().Add(-time.Minute),
	}
	putGatewayTestLauncher(t, s, l)
	h.agentModels = []proto.AgentModel{{ID: "default", Default: true, Resolved: "org/default-model"}}

	synced, state := s.gatewayModelSnapshot(ctx, l, true, true)
	if state != gatewayReady || synced.GatewayCatalog == nil {
		t.Fatalf("sync state=%q catalog=%+v, want ready catalog", state, synced.GatewayCatalog)
	}
	savedIDs := make([]string, 0, len(synced.GatewayCatalog.Models))
	for _, m := range synced.GatewayCatalog.Models {
		savedIDs = append(savedIDs, m.ID)
	}
	wantChat := []string{"org/default-model", "vendor/chat-model-20261128-loadtest"}
	if !slices.Equal(savedIDs, wantChat) {
		t.Fatalf("saved GatewayCatalog IDs = %v, want %v", savedIDs, wantChat)
	}

	menu, err := s.AskLauncherModels(ctx, "server", l.Name, false)
	if err != nil {
		t.Fatal(err)
	}
	menuIDs := make([]string, 0, len(menu.Models))
	for _, m := range menu.Models {
		menuIDs = append(menuIDs, m.ID)
	}
	if !slices.Contains(menuIDs, "vendor/chat-model-20261128-loadtest") {
		t.Fatalf("menu missing chat model: %v", menuIDs)
	}
	for _, nonChat := range []string{"whisper-1", "text-embedding-3-large", "openai/tts-1", "embedding/v1"} {
		if slices.Contains(menuIDs, nonChat) {
			t.Fatalf("passthrough menu leaked non-chat model %q: %v", nonChat, menuIDs)
		}
	}

	// Pre-existing stored catalogs containing non-chat IDs are also filtered on exposure and resolution.
	l.GatewayCatalog = &gatewayModelCatalog{
		SyncedAt: time.Now().UTC(),
		Models: []proto.ProviderModel{
			{ID: "org/default-model"},
			{ID: "vendor/chat-model-20261128-loadtest"},
			{ID: "whisper-1"},
			{ID: "text-embedding-3-large"},
		},
	}
	putGatewayTestLauncher(t, s, l)
	view := s.gatewayLauncherView(l, gatewayReady, func() map[string][]string { return map[string][]string{} })
	catalogIDs := make([]string, 0, len(view.CatalogModels))
	for _, m := range view.CatalogModels {
		catalogIDs = append(catalogIDs, m.ID)
	}
	if !slices.Equal(catalogIDs, wantChat) {
		t.Fatalf("LauncherView.CatalogModels = %v, want %v", catalogIDs, wantChat)
	}
	menuAfter, err := s.AskLauncherModels(ctx, "server", l.Name, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range menuAfter.Models {
		if m.ID == "whisper-1" || m.ID == "text-embedding-3-large" {
			t.Fatalf("stored catalog leaked non-chat model %q into AskLauncherModels", m.ID)
		}
	}
	if _, ok := s.ResolveLauncherModel(ctx, "server", l.Name, "whisper-1"); ok {
		t.Fatal("ResolveLauncherModel should not admit non-chat IDs from stored GatewayCatalog")
	}
}

func TestUnlistedGatewayModelFiltersNonChatCatalogEntries(t *testing.T) {
	legacyCatalog := &gatewayModelCatalog{
		SyncedAt: time.Now().UTC(),
		Models: []proto.ProviderModel{
			{ID: "org/chat-model"},
			{ID: "org/backup-chat-model"},
			{ID: "text-embedding-3-large"},
			{ID: "whisper-1"},
			{ID: "embedding/v1"},
		},
	}
	l := StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name:      "example-gateway",
			Kind:      "launcher",
			API:       "messages",
			Auth:      "bearer",
			BaseURL:   "https://gateway.example.com",
			Model:     "org/chat-model",
			OpusModel: "org/chat-model",
		},
		GatewayCatalog: legacyCatalog,
	}

	// Non-chat IDs left over in a persisted catalog are treated as unlisted.
	for _, nonChat := range []string{"text-embedding-3-large", "whisper-1", "embedding/v1", "whisper-1[1m]"} {
		checked, unlisted := UnlistedGatewayModel(l, nonChat)
		if !unlisted || checked != nonChat {
			t.Errorf("UnlistedGatewayModel(%q) = (%q, %v), want (%q, true)", nonChat, checked, unlisted, nonChat)
		}
	}

	// Empty model checks the launcher default, and tier aliases resolve before the chat-model filter.
	nonChatDefault := l
	nonChatDefault.Model = "whisper-1"
	nonChatDefault.OpusModel = "text-embedding-3-large"
	if checked, unlisted := UnlistedGatewayModel(nonChatDefault, ""); !unlisted || checked != "whisper-1" {
		t.Errorf("UnlistedGatewayModel(default non-chat) = (%q, %v), want (%q, true)", checked, unlisted, "whisper-1")
	}
	if checked, unlisted := UnlistedGatewayModel(nonChatDefault, "opus"); !unlisted || checked != "opus" {
		t.Errorf("UnlistedGatewayModel(alias->non-chat) = (%q, %v), want (%q, true)", checked, unlisted, "opus")
	}

	// Valid chat models, tier aliases to chat models, and [1m] window suffix matching remain intact.
	for _, valid := range []string{"", "org/chat-model", "org/chat-model[1m]", "opus"} {
		if checked, unlisted := UnlistedGatewayModel(l, valid); unlisted {
			t.Errorf("UnlistedGatewayModel(%q) = (%q, true), want listed", valid, checked)
		}
	}
	no1M := l
	no1M.DisableOneMillionSuffix = true
	if checked, unlisted := UnlistedGatewayModel(no1M, "org/chat-model[1m]"); !unlisted || checked != "org/chat-model[1m]" {
		t.Errorf("UnlistedGatewayModel([1m] disabled) = (%q, %v), want unlisted", checked, unlisted)
	}

	// Missing or empty catalogs stay unknown (not unlisted).
	for _, tc := range []struct {
		name string
		cat  *gatewayModelCatalog
	}{
		{name: "nil catalog", cat: nil},
		{name: "empty catalog", cat: &gatewayModelCatalog{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unknown := l
			unknown.GatewayCatalog = tc.cat
			if checked, unlisted := UnlistedGatewayModel(unknown, "text-embedding-3-large"); unlisted || checked != "text-embedding-3-large" {
				t.Errorf("UnlistedGatewayModel(%s) = (%q, %v), want (%q, false)", tc.name, checked, unlisted, "text-embedding-3-large")
			}
		})
	}

	// Downstream callers relying on UnlistedGatewayModel also reject persisted non-chat entries.
	stored := []StoredLauncher{
		{
			KeySealed: "first-key",
			ManagedLauncher: proto.ManagedLauncher{
				Name:    "first-gw",
				Kind:    "api",
				BaseURL: "https://first.example.com",
				Model:   "text-embedding-3-large",
			},
			GatewayCatalog: legacyCatalog,
		},
		{
			KeySealed: "second-key",
			ManagedLauncher: proto.ManagedLauncher{
				Name:    "second-gw",
				Kind:    "api",
				BaseURL: "https://second.example.com",
				Model:   "org/chat-model",
			},
			GatewayCatalog: legacyCatalog,
		},
	}
	if got := FallbackAPIProviderFrom(stored, nil); got != "second-gw" {
		t.Errorf("FallbackAPIProviderFrom = %q, want second-gw", got)
	}
	if checked, unlisted := unlistedFallbackTarget(stored, proto.FallbackTarget{Provider: "launcher.first-gw", Model: "whisper-1"}, ""); !unlisted || checked != "whisper-1" {
		t.Errorf("unlistedFallbackTarget(non-chat) = (%q, %v), want (%q, true)", checked, unlisted, "whisper-1")
	}

	s, h := newGatewaySyncTest(t, nil)
	ctx := t.Context()
	putGatewayTestLauncher(t, s, l)
	h.agentModels = []proto.AgentModel{{ID: "org/chat-model", Default: true}}
	if checked, unlisted := s.UnlistedGatewayCandidate(ctx, "server", l.Name, "text-embedding-3-large"); !unlisted || checked != "text-embedding-3-large" {
		t.Errorf("UnlistedGatewayCandidate(non-chat) = (%q, %v), want (%q, true)", checked, unlisted, "text-embedding-3-large")
	}
	if checked, unlisted := s.UnlistedGatewayCandidate(ctx, "server", l.Name, "org/chat-model"); unlisted || checked != "org/chat-model" {
		t.Errorf("UnlistedGatewayCandidate(chat) = (%q, %v), want (%q, false)", checked, unlisted, "org/chat-model")
	}

	withStatic := l
	withStatic.Models = []proto.ProviderModel{{ID: "org/chat-model"}}
	own := launcherOwnModels(withStatic, []string{"org/backup-chat-model", "text-embedding-3-large", "whisper-1"})
	ownIDs := make([]string, 0, len(own))
	for _, m := range own {
		ownIDs = append(ownIDs, m.ID)
	}
	if !slices.Contains(ownIDs, "org/backup-chat-model") {
		t.Errorf("launcherOwnModels dropped active chat model: %v", ownIDs)
	}
	for _, nonChat := range []string{"text-embedding-3-large", "whisper-1"} {
		if slices.Contains(ownIDs, nonChat) {
			t.Errorf("launcherOwnModels admitted non-chat catalog ID %q: %v", nonChat, ownIDs)
		}
	}
}
