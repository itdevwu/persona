package healthhost

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

type testAuthority struct {
	state string
	epoch int64
	err   error
}

func (a testAuthority) HealthAuthorityState(context.Context) (string, int64, error) {
	return a.state, a.epoch, a.err
}
func (a testAuthority) EnableHealthAuthority(context.Context) error       { return nil }
func (a testAuthority) CheckHealthAuthorityStartup(context.Context) error { return nil }
func (a testAuthority) CloseHealthAdmission()                             {}

type testProviderSource struct {
	status ProviderStatus
	err    error
}

func (s testProviderSource) ModuleProviderStatus(context.Context) (ProviderStatus, error) {
	return s.status, s.err
}

func TestProjectProviderAuthorityMatrix(t *testing.T) {
	claimed := ProviderStatus{Authority: AuthorityClaimed, Epoch: 9, Matched: true, Enabled: true}
	tests := []struct {
		name          string
		status        ProviderStatus
		legacy        bool
		feature       bool
		legacyWrites  bool
		providerWrite bool
	}{
		{name: "legacy module on", status: ProviderStatus{Authority: AuthorityLegacy, Epoch: 2}, legacy: true, feature: true, legacyWrites: true, providerWrite: true},
		{name: "legacy module off", status: ProviderStatus{Authority: AuthorityLegacy, Epoch: 2}, feature: false},
		{name: "legacy ignores a claimed-looking provider", status: ProviderStatus{Authority: AuthorityLegacy, Epoch: 2, Matched: true, Enabled: true, Active: true}, legacy: true, feature: true, legacyWrites: true, providerWrite: true},
		{name: "frozen stops every writer", status: ProviderStatus{Authority: AuthorityFrozen, Epoch: 3}, legacy: true},
		{name: "unknown authority fails closed", status: ProviderStatus{Authority: "", Epoch: 4}, legacy: true},
		{name: "claimed active provider", status: withActive(claimed, true), feature: true, providerWrite: true},
		{name: "claimed restart keeps feature but not writes", status: claimed, feature: true},
		{name: "claimed disabled provider", status: withEnabled(claimed, false)},
		{name: "claimed uninstalled or stale provider", status: withMatched(claimed, false)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ProjectProvider(tc.status, tc.legacy)
			if got.Feature != tc.feature || got.Legacy != tc.legacyWrites || got.Writes != tc.providerWrite {
				t.Fatalf("ProjectProvider() = %+v, want feature=%v legacy=%v writes=%v",
					got, tc.feature, tc.legacyWrites, tc.providerWrite)
			}
			if got.Authority != tc.status.Authority || got.Epoch != tc.status.Epoch {
				t.Fatalf("projection lost authority identity: %+v", got)
			}
		})
	}
}

func TestProjectorFailsClosedAndPreservesLegacyWithoutAuthorityStore(t *testing.T) {
	ctx := t.Context()
	legacy := testAuthority{state: AuthorityLegacy, epoch: 1}
	projector := new(Projector)
	if got := projector.Project(ctx, true, nil, nil, false); !got.Legacy || !got.Feature {
		t.Fatalf("missing store must preserve legacy tests/embedders: %+v", got)
	}
	if got := projector.Project(ctx, true, nil, legacy, true); !got.Legacy {
		t.Fatalf("LEGACY authority did not preserve the module: %+v", got)
	}
	broken := testAuthority{err: errors.New("database unavailable")}
	got := projector.Project(ctx, true, nil, broken, true)
	if got.Feature || got.Legacy || got.Writes {
		t.Fatalf("authority read error admitted Health: %+v", got)
	}
	source := testProviderSource{err: errors.New("market unavailable")}
	got = projector.Project(ctx, true, source, legacy, true)
	if got.Feature || got.Legacy || got.Writes {
		t.Fatalf("provider verification error admitted Health: %+v", got)
	}
}

func TestProjectModuleFeaturesNeverRevivesLegacyHealth(t *testing.T) {
	initial := []string{"module.health", "module.recording"}
	frozen := ProjectProvider(ProviderStatus{Authority: AuthorityFrozen}, true)
	if got := ProjectModuleFeatures(slices.Clone(initial), frozen); !slices.Equal(got, []string{"module.recording"}) {
		t.Fatalf("frozen features = %v", got)
	}
	restarting := ProjectProvider(ProviderStatus{Authority: AuthorityClaimed, Matched: true, Enabled: true}, false)
	got := ProjectModuleFeatures([]string{"module.health"}, restarting)
	if !slices.Equal(got, []string{"module.health"}) {
		t.Fatalf("temporary restart features = %v, want health visibility", got)
	}
	disabled := ProjectProvider(ProviderStatus{Authority: AuthorityClaimed, Matched: true}, false)
	if got := ProjectModuleFeatures([]string{"module.health"}, disabled); len(got) != 0 {
		t.Fatalf("disabled claimed features = %v", got)
	}
}

func TestLegacyRouteAndToolGates(t *testing.T) {
	called := false
	register := GateLegacyRoutes(func(_ string, fn http.HandlerFunc) {
		req := httptest.NewRequest(http.MethodPost, "/health", nil)
		res := httptest.NewRecorder()
		fn(res, req)
		if res.Code != http.StatusServiceUnavailable {
			t.Fatalf("denied route status = %d", res.Code)
		}
	}, func() bool { return false })
	register("/health", func(http.ResponseWriter, *http.Request) { called = true })
	if called {
		t.Fatal("denied legacy route reached the module")
	}
	if !LegacyToolAvailable(Tool, true) || !LegacyToolAvailable("other", false) || LegacyToolAvailable(Tool, false) {
		t.Fatal("legacy tool gate admitted the wrong state")
	}
}

func withActive(s ProviderStatus, active bool) ProviderStatus { s.Active = active; return s }
func withEnabled(s ProviderStatus, enabled bool) ProviderStatus {
	s.Enabled = enabled
	return s
}
func withMatched(s ProviderStatus, matched bool) ProviderStatus {
	s.Matched = matched
	return s
}
