package models

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestWithHealthForPurposeProbesNativeClaudeAuthAndKeepsGateway(t *testing.T) {
	s, f := launcherHealthHubL2(t)
	ctx := context.Background()
	f.mu.Lock()
	f.launcherList = []proto.Launcher{
		{Name: "claude", Agent: "claude"},
		{Name: "gw_claude", Agent: "claude", BaseURL: "https://gateway.example.com", Source: "persona", DisplayName: "Gateway Claude"},
	}
	f.mu.Unlock()
	var probes atomic.Int32
	f.answerNode(assistantwire.DeviceClaudeAuthStatus, func(machine string, raw json.RawMessage) (any, error) {
		probes.Add(1)
		var params map[string]any
		_ = json.Unmarshal(raw, &params)
		if params["name"] != "claude" {
			t.Errorf("unexpected auth status probe for non-native launcher: %v", params)
		}
		if params["purpose"] != "assistant" {
			t.Errorf("expected assistant purpose on assistant picker probe, got %v", params)
		}
		return proto.ClaudeAuthStatus{State: proto.ClaudeNotLoggedIn}, nil
	})

	dev := assistantwire.Device{ID: "l4", Name: "l4", Online: true, Reachable: true}
	list := []assistantwire.ConfiguredLauncher{
		{Launcher: proto.Launcher{Name: "claude", Agent: "claude"}, AgentType: "claude"},
		{Launcher: proto.Launcher{Name: "gw_claude", Agent: "claude", BaseURL: "https://gateway.example.com", Source: "persona", DisplayName: "Gateway Claude"}, AgentType: "claude"},
	}

	shown, left := s.WithHealthForPurpose(ctx, dev, "assistant", list, "", false)
	if len(shown) != 1 || shown[0].Name != "gw_claude" {
		t.Fatalf("shown = %+v, want only gw_claude", shown)
	}
	if len(left) != 1 || left[0].Name != "claude" || left[0].Record.State != HealthNotLoggedIn {
		t.Fatalf("left = %+v, want native claude not_logged_in", left)
	}
	unavail := UnhealthyUnavailable(i18n.En, "l4", left)
	if len(unavail) != 1 || unavail[0].AuthStatus != assistantwire.LauncherAuthNotLoggedIn {
		t.Fatalf("unavailable = %+v, want auth_status=not_logged_in", unavail)
	}
	if unavail[0].Reason != "Not signed in on l4" {
		t.Fatalf("reason = %q, want clean localized message without raw suffix", unavail[0].Reason)
	}

	// Second call within TTL must hit the cache rather than probing again.
	shown2, left2 := s.WithHealthForPurpose(ctx, dev, "assistant", list, "", false)
	if len(shown2) != 1 || len(left2) != 1 || probes.Load() != 1 {
		t.Fatalf("expected cached result with 1 probe, got shown=%d left=%d probes=%d", len(shown2), len(left2), probes.Load())
	}
}

func TestPurposeProfileMappingMatchesRealStarts(t *testing.T) {
	ctx := context.Background()
	dev := assistantwire.Device{ID: "l4", Name: "l4", Online: true, Reachable: true}
	list := []assistantwire.ConfiguredLauncher{
		{Launcher: proto.Launcher{Name: "claude", Agent: "claude"}, AgentType: "claude"},
	}

	checkCase := func(name, assistantConfigDir, purpose, wantPurpose, wantConfigDir string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			s, f := launcherHealthHubL2(t)
			if assistantConfigDir != "" {
				setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.claude", ConfigDir: assistantConfigDir})
			}
			var gotPurpose, gotConfigDir string
			f.answerNode(assistantwire.DeviceClaudeAuthStatus, func(_ string, raw json.RawMessage) (any, error) {
				var params map[string]any
				_ = json.Unmarshal(raw, &params)
				gotPurpose, _ = params["purpose"].(string)
				gotConfigDir, _ = params["config_dir"].(string)
				return proto.ClaudeAuthStatus{State: proto.ClaudeLoggedIn}, nil
			})
			shown, left := s.WithHealthForPurpose(ctx, dev, purpose, list, "", false)
			if len(shown) != 1 || len(left) != 0 {
				t.Fatalf("shown=%+v left=%+v, want claude shown", shown, left)
			}
			if gotPurpose != wantPurpose || gotConfigDir != wantConfigDir {
				t.Fatalf("probed purpose=%q config_dir=%q, want purpose=%q config_dir=%q", gotPurpose, gotConfigDir, wantPurpose, wantConfigDir)
			}
		})
	}

	// Interactive assistant/space chats follow the assistant binding's config_dir (empty = Persona private profile).
	checkCase("assistant_default_private", "", "assistant", "assistant", "")
	checkCase("assistant_explicit_legacy", AssistantConfigDirLegacy, "assistant", "assistant", AssistantConfigDirLegacy)
	// Task and background supervision start via startSignedIn -> meetingProfile ("legacy").
	checkCase("task_uses_legacy_even_when_assistant_private", "", "task", "assistant", AssistantConfigDirLegacy)
	checkCase("supervise_uses_legacy_even_when_assistant_private", "", PurposeSupervise, "assistant", AssistantConfigDirLegacy)
	// inbox.agent skips WithNewConversationProfile and never inherits assistant's config_dir.
	checkCase("inbox_agent_never_inherits_assistant_legacy", AssistantConfigDirLegacy, PurposeAgent, "assistant", "")
	// Terminal / New Agent uses the machine's default login (no assistant profile).
	checkCase("agent_new_uses_default_login", AssistantConfigDirLegacy, "agent.new", "", "")
	checkCase("empty_purpose_uses_default_login", AssistantConfigDirLegacy, "", "", "")
}

func TestDefaultLoginSignedOutDoesNotDisableSignedInAssistantProfile(t *testing.T) {
	s, f := launcherHealthHubL2(t)
	ctx := context.Background()
	f.mu.Lock()
	f.launcherList = []proto.Launcher{
		{Name: "claude", Agent: "claude"},
		{Name: "gw_claude", Agent: "claude", BaseURL: "https://gateway.example.com", Source: "persona", DisplayName: "Gateway Claude"},
	}
	f.mu.Unlock()
	setModel(t, s, "agent.new", assistantwire.ModelBinding{Provider: "launcher.claude"})

	// Default terminal login is signed out, while Persona's private assistant profile is signed in.
	f.answerNode(assistantwire.DeviceClaudeAuthStatus, func(_ string, raw json.RawMessage) (any, error) {
		var params map[string]any
		_ = json.Unmarshal(raw, &params)
		if params["purpose"] == "assistant" {
			return proto.ClaudeAuthStatus{State: proto.ClaudeLoggedIn, AuthMethod: "claude.ai"}, nil
		}
		return proto.ClaudeAuthStatus{State: proto.ClaudeNotLoggedIn}, nil
	})

	dev := assistantwire.Device{ID: "l4", Name: "l4", Online: true, Reachable: true}
	list := []assistantwire.ConfiguredLauncher{
		{Launcher: proto.Launcher{Name: "claude", Agent: "claude"}, AgentType: "claude"},
		{Launcher: proto.Launcher{Name: "gw_claude", Agent: "claude", BaseURL: "https://gateway.example.com", Source: "persona", DisplayName: "Gateway Claude"}, AgentType: "claude"},
	}

	// 1. Opening New Agent sees native claude signed out and resolves a signed-in stand-in.
	shownTerm, leftTerm := s.WithHealthForPurpose(ctx, dev, "agent.new", list, "claude", false)
	if len(shownTerm) != 1 || shownTerm[0].Name != "gw_claude" || len(leftTerm) != 1 || leftTerm[0].Name != "claude" {
		t.Fatalf("agent.new should exclude signed-out default claude: shown=%+v left=%+v", shownTerm, leftTerm)
	}
	def := s.SignedInDefaultHere(ctx, dev, map[string]any{"provider": "claude"}, shownTerm)
	if def["provider"] != "gw_claude" {
		t.Fatalf("SignedInDefaultHere = %+v, want gw_claude stand-in", def)
	}

	// 2. Immediately afterwards, Assistant and Space pickers must still keep native claude selectable.
	shownAssist, leftAssist := s.WithHealthForPurpose(ctx, dev, "assistant", list, "", false)
	if len(shownAssist) != 2 || len(leftAssist) != 0 {
		t.Fatalf("assistant picker was contaminated by agent.new: shown=%+v left=%+v", shownAssist, leftAssist)
	}
	track := s.BuildTrackLaunchers(ctx, dev, list, "claude", "", "", i18n.En, true)
	if len(track.Launchers) != 2 || len(track.Unavailable) != 0 || track.Default.Launcher != "claude" {
		t.Fatalf("BuildTrackLaunchers was contaminated by agent.new: %+v", track)
	}

	// 3. Even if a machine-level LauncherHealth HealthNotLoggedIn record exists from a default-login check,
	//    a confirmed logged_in assistant profile must restore native claude into shown.
	s.RecordHealth(ctx, "l4", "claude", HealthResult{Ok: false, NotLoggedIn: true, Agent: "claude", Err: "not logged in", Source: HealthSourceCheck})
	shownAssist2, leftAssist2 := s.WithHealthForPurpose(ctx, dev, "assistant", list, "", false)
	if len(shownAssist2) != 2 || shownAssist2[0].Name != "claude" || shownAssist2[0].AuthStatus != "" || len(leftAssist2) != 0 {
		t.Fatalf("confirmed assistant profile must override machine-level HealthNotLoggedIn: shown=%+v left=%+v", shownAssist2, leftAssist2)
	}
}

func TestNativeClaudeAuthFailOpenForOldNodeAndUnknown(t *testing.T) {
	ctx := context.Background()
	dev := assistantwire.Device{ID: "l4", Name: "l4", Online: true, Reachable: true}
	list := []assistantwire.ConfiguredLauncher{
		{Launcher: proto.Launcher{Name: "claude", Agent: "claude"}, AgentType: "claude"},
	}

	// Default serviceHost returns "unknown method claude.auth_status" (older node).
	sOld, _ := launcherHealthHubL2(t)
	shown, left := sOld.WithHealthForPurpose(ctx, dev, "assistant", list, "", false)
	if len(shown) != 1 || shown[0].Name != "claude" || len(left) != 0 {
		t.Fatalf("older node must fail open: shown=%+v left=%+v", shown, left)
	}

	// Explicit unknown state also fails open.
	sUnknown, fUnknown := launcherHealthHubL2(t)
	fUnknown.answerNode(assistantwire.DeviceClaudeAuthStatus, func(string, json.RawMessage) (any, error) {
		return proto.ClaudeAuthStatus{State: proto.ClaudeAuthUnknown, Reason: "timeout"}, nil
	})
	shown, left = sUnknown.WithHealthForPurpose(ctx, dev, "assistant", list, "", false)
	if len(shown) != 1 || shown[0].Name != "claude" || len(left) != 0 {
		t.Fatalf("unknown auth state must fail open: shown=%+v left=%+v", shown, left)
	}
}

func TestNativeClaudeAuthRefreshBypassesCacheAndRecovers(t *testing.T) {
	s, f := launcherHealthHubL2(t)
	f.mu.Lock()
	f.launcherList = []proto.Launcher{
		{Name: "claude", Agent: "claude"},
		{Name: "gw_claude", Agent: "claude", BaseURL: "https://gateway.example.com", Source: "persona", DisplayName: "Gateway Claude"},
	}
	f.mu.Unlock()

	var signedIn atomic.Bool
	var probes atomic.Int32
	f.answerNode(assistantwire.DeviceClaudeAuthStatus, func(string, json.RawMessage) (any, error) {
		probes.Add(1)
		if signedIn.Load() {
			return proto.ClaudeAuthStatus{State: proto.ClaudeLoggedIn, AuthMethod: "claude.ai"}, nil
		}
		return proto.ClaudeAuthStatus{State: proto.ClaudeNotLoggedIn}, nil
	})

	// First request sees claude unavailable with auth_status=not_logged_in.
	if got := unavailableAt(t, s, "/api/v1/machines/l4/launchers?purpose=assistant", "en"); got["claude"].AuthStatus != assistantwire.LauncherAuthNotLoggedIn {
		t.Fatalf("initial unavailable = %+v, want claude not_logged_in", got)
	}
	if probes.Load() != 1 {
		t.Fatalf("probes = %d, want 1", probes.Load())
	}

	// User signs in; ordinary cached request still uses cache, while refresh=1 bypasses cache immediately.
	signedIn.Store(true)
	if got := unavailableAt(t, s, "/api/v1/machines/l4/launchers?purpose=assistant", "en"); got["claude"].AuthStatus != assistantwire.LauncherAuthNotLoggedIn {
		t.Fatalf("cached request before refresh should still read cache, got %+v", got)
	}
	if got := unavailableAt(t, s, "/api/v1/machines/l4/launchers?purpose=assistant&refresh=1", "en"); len(got) != 0 {
		t.Fatalf("refresh=1 should immediately recover after sign-in, got unavailable=%+v", got)
	}
	if probes.Load() != 2 {
		t.Fatalf("probes after refresh=1 = %d, want 2", probes.Load())
	}
}

func TestNativeClaudeAuthSingleFlightConcurrencyAndTimeoutFailOpen(t *testing.T) {
	ctx := context.Background()
	dev := assistantwire.Device{ID: "l4", Name: "l4", Online: true, Reachable: true}
	list := []assistantwire.ConfiguredLauncher{
		{Launcher: proto.Launcher{Name: "claude", Agent: "claude"}, AgentType: "claude"},
	}

	// 1. Concurrent callers for the same profile share one single-flight probe.
	s, f := launcherHealthHubL2(t)
	const workers = 8
	var probes atomic.Int32
	started := make(chan struct{}, 1)
	waiting := make(chan struct{}, workers)
	release := make(chan struct{})
	origHook := nativeAuthWaitHook
	nativeAuthWaitHook = func() { waiting <- struct{}{} }
	t.Cleanup(func() { nativeAuthWaitHook = origHook })
	f.answerNode(assistantwire.DeviceClaudeAuthStatus, func(string, json.RawMessage) (any, error) {
		probes.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		// serviceHost.deviceCall holds f.mu while invoking nodeAnswer; release it while waiting so concurrent
		// callers can reach Canonical/ResolveModel without deadlocking on the test host mutex.
		f.mu.Unlock()
		<-release
		f.mu.Lock()
		return proto.ClaudeAuthStatus{State: proto.ClaudeNotLoggedIn}, nil
	})

	var wg sync.WaitGroup
	leftCounts := make([]int, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, left := s.WithHealthForPurpose(ctx, dev, "assistant", list, "", false)
			leftCounts[idx] = len(left)
		}(i)
	}
	<-started
	for range workers {
		<-waiting
	}
	if probes.Load() != 1 {
		t.Fatalf("single-flight probes while all workers waiting = %d, want 1", probes.Load())
	}
	close(release)
	wg.Wait()
	if probes.Load() != 1 {
		t.Fatalf("single-flight probes = %d, want 1", probes.Load())
	}
	for i, n := range leftCounts {
		if n != 1 {
			t.Fatalf("worker %d left count = %d, want 1", i, n)
		}
	}
	nativeAuthWaitHook = origHook

	// 2. A slow probe exceeding nativeAuthWait fails open without blocking the picker.
	origWait := nativeAuthWait
	nativeAuthWait = 25 * time.Millisecond
	t.Cleanup(func() { nativeAuthWait = origWait })

	sSlow, fSlow := launcherHealthHubL2(t)
	slowRelease := make(chan struct{})
	t.Cleanup(func() { close(slowRelease) })
	fSlow.answerNode(assistantwire.DeviceClaudeAuthStatus, func(string, json.RawMessage) (any, error) {
		fSlow.mu.Unlock()
		<-slowRelease
		fSlow.mu.Lock()
		return proto.ClaudeAuthStatus{State: proto.ClaudeNotLoggedIn}, nil
	})
	shown, left := sSlow.WithHealthForPurpose(ctx, dev, "assistant", list, "", false)
	if len(shown) != 1 || shown[0].Name != "claude" || len(left) != 0 {
		t.Fatalf("slow probe must fail open: shown=%+v left=%+v", shown, left)
	}
}

func TestNoteAssistantSignInRefusalScopedToRefusedProfileAndCommandUnknownNotMachineSignedOut(t *testing.T) {
	s, f := launcherHealthHubL2(t)
	ctx := context.Background()
	dev := assistantwire.Device{ID: "l4", Name: "l4", Online: true, Reachable: true}
	f.answerNode(assistantwire.DeviceClaudeAuthStatus, func(_ string, raw json.RawMessage) (any, error) {
		var params map[string]any
		_ = json.Unmarshal(raw, &params)
		if params["purpose"] == "assistant" {
			return proto.ClaudeAuthStatus{State: proto.ClaudeAuthUnknown}, nil
		}
		return proto.ClaudeAuthStatus{State: proto.ClaudeLoggedIn}, nil
	})

	refusal := &rpc.Error{Code: proto.TurnErrorNotLoggedIn, Message: "profile not signed in"}

	// P2-4: machine-level RecordStartFailure must NOT treat CommandUnknown (TurnErrorNotLoggedIn) as machine-wide SignedOut.
	s.RecordStartFailure(ctx, "l4", "claude", refusal)
	if r, ok := s.LauncherHealth(ctx, "l4", "claude"); ok && r.SignedOut(time.Now()) {
		t.Fatalf("RecordStartFailure must not mark TurnErrorNotLoggedIn (CommandUnknown) as machine-wide SignedOut: %+v", r)
	}

	// Recording a refusal for config_dir="" (private assistant profile) affects only assistant, not task ("legacy") or agent.new.
	s.NoteAssistantSignInRefusal(ctx, "l4", "claude", map[string]any{}, refusal)
	list := []assistantwire.ConfiguredLauncher{
		{Launcher: proto.Launcher{Name: "claude", Agent: "claude"}, AgentType: "claude"},
	}
	shownAssist, leftAssist := s.WithHealthForPurpose(ctx, dev, "assistant", list, "", false)
	if len(shownAssist) != 0 || len(leftAssist) != 1 {
		t.Fatalf("assistant picker should exclude refused private profile: shown=%+v left=%+v", shownAssist, leftAssist)
	}
	shownTask, leftTask := s.WithHealthForPurpose(ctx, dev, "task", list, "", false)
	if len(shownTask) != 1 || len(leftTask) != 0 {
		t.Fatalf("task picker (legacy profile) must remain unaffected by private profile refusal: shown=%+v left=%+v", shownTask, leftTask)
	}
	shownTerm, leftTerm := s.WithHealthForPurpose(ctx, dev, "agent.new", list, "", false)
	if len(shownTerm) != 1 || len(leftTerm) != 0 {
		t.Fatalf("terminal picker must remain unaffected when default login is signed in: shown=%+v left=%+v", shownTerm, leftTerm)
	}

	// Non-RPC errors and non-native managed channels are ignored.
	s.NoteAssistantSignInRefusal(ctx, "l4", "claude", nil, errors.New("plain error"))
	s.NoteAssistantSignInRefusal(ctx, "l4", "gw_claude", map[string]any{}, refusal)
}

func TestBuildTrackLaunchersExcludesSignedOutAndKeepsNonSignedOutDefault(t *testing.T) {
	ctx := context.Background()
	dev := assistantwire.Device{ID: "l4", Name: "l4", Online: true, Reachable: true}
	list := []assistantwire.ConfiguredLauncher{
		{Launcher: proto.Launcher{Name: "claude", Agent: "claude", DisplayName: "Claude Code"}, AgentType: "claude"},
		{Launcher: proto.Launcher{Name: "gw_claude", Agent: "claude", BaseURL: "https://gateway.example.com", Source: "persona", DisplayName: "Gateway Claude", Model: "claude-sonnet-4-6"}, AgentType: "claude"},
	}

	// 1. Signed-out default moves to Unavailable and resolves a signed-in stand-in.
	s, f := launcherHealthHubL2(t)
	f.answerNode(assistantwire.DeviceClaudeAuthStatus, func(string, json.RawMessage) (any, error) {
		return proto.ClaudeAuthStatus{State: proto.ClaudeNotLoggedIn}, nil
	})
	out := s.BuildTrackLaunchers(ctx, dev, list, "claude", "claude-opus-4-6", "high", i18n.En, true)
	if len(out.Launchers) != 1 || out.Launchers[0].Name != "gw_claude" {
		t.Fatalf("out.Launchers = %+v, want only gw_claude", out.Launchers)
	}
	if len(out.Unavailable) != 1 || out.Unavailable[0].Name != "claude" || out.Unavailable[0].AuthStatus != assistantwire.LauncherAuthNotLoggedIn {
		t.Fatalf("out.Unavailable = %+v, want claude with auth_status=not_logged_in", out.Unavailable)
	}
	if out.Default.Launcher != "gw_claude" {
		t.Fatalf("out.Default = %+v, want signed-in stand-in gw_claude", out.Default)
	}

	// 2. P2-3: Non-sign-in failure on the configured default preserves keep=default behavior.
	sFail, _ := launcherHealthHubL2(t)
	sFail.RecordHealth(ctx, "l4", "gw_claude", HealthResult{Ok: false, Agent: "claude", Err: "upstream timeout", Source: HealthSourceCheck})
	outFail := sFail.BuildTrackLaunchers(ctx, dev, list, "gw_claude", "claude-sonnet-4-6", "medium", i18n.En, true)
	if !slices.ContainsFunc(outFail.Launchers, func(l assistantwire.TrackLauncher) bool { return l.Name == "gw_claude" }) {
		t.Fatalf("non-signed-out default gw_claude should stay in Launchers (keep=default): %+v", outFail)
	}
	if outFail.Default.Launcher != "gw_claude" {
		t.Fatalf("outFail.Default = %+v, want gw_claude preserved", outFail.Default)
	}
}

func TestMachineHealthSummaryAndExecCatalogExposeNotLoggedIn(t *testing.T) {
	s, _ := launcherHealthHubL2(t)
	ctx := context.Background()
	s.RecordHealth(ctx, "l4", "claude", HealthResult{Ok: false, NotLoggedIn: true, Agent: "claude", Err: "not logged in", Source: HealthSourceCheck})
	s.RecordHealth(ctx, "l4", "work", HealthResult{Ok: false, Agent: "claude", Err: "API Error: 401 invalid api key", Source: HealthSourceCheck})

	failed, failingNames, notLoggedIn, loaded := s.MachineHealthSummary(ctx, "l4")
	if !loaded {
		t.Fatal("expected health loaded")
	}
	if !slices.Equal(failingNames, []string{"work"}) || len(failed) != 1 {
		t.Fatalf("failingNames = %v (len=%d), want [work]", failingNames, len(failed))
	}
	if !slices.Equal(notLoggedIn, []string{"claude"}) {
		t.Fatalf("notLoggedIn = %v, want [claude]", notLoggedIn)
	}

	decl := ExecDecl{
		Machines: map[string]proto.MachineReadiness{
			"l4": {Machine: "l4", Name: "l4", Online: true, Known: true, Runtimes: []string{"claude"}, Channels: []string{proto.NativeChannel("claude")}},
		},
		Runtimes: map[string]proto.RuntimeCapability{},
		Channels: map[string]proto.ChannelSupply{},
	}
	for _, rec := range s.HealthRecords(ctx, "", "l4") {
		decl.foldDispatchHealth(rec, time.Now())
	}
	cat := decl.catalog("l4")
	if len(cat.Machines) != 1 || !slices.Equal(cat.Machines[0].NotLoggedInChannels, []string{proto.NativeChannel("claude")}) {
		t.Fatalf("catalog machines = %+v, want NotLoggedInChannels=[native:claude]", cat.Machines)
	}
}

func TestUnhealthyUnavailableNotLoggedInRouteSetsAuthStatus(t *testing.T) {
	s, f := launcherHealthHubL2(t)
	ctx := context.Background()
	f.mu.Lock()
	f.launcherList = []proto.Launcher{
		{Name: "claude", Agent: "claude"},
		{Name: "gw_claude", Agent: "claude", BaseURL: "https://gateway.example.com", Source: "persona", DisplayName: "Gateway Claude"},
	}
	f.mu.Unlock()
	s.RecordHealth(ctx, "l4", "claude", HealthResult{Ok: false, NotLoggedIn: true, Agent: "claude", Err: "not logged in", Source: HealthSourceCheck})

	for _, path := range []string{
		"/api/v1/machines/l4/launchers?purpose=assistant",
		"/api/v1/machines/l4/launchers?purpose=agent.new",
		"/api/v1/machines/l4/launchers",
	} {
		got := unavailableAt(t, s, path, "en")
		u, ok := got["claude"]
		if !ok {
			t.Fatalf("%s: expected claude in unavailable, got %+v", path, got)
		}
		if u.AuthStatus != assistantwire.LauncherAuthNotLoggedIn {
			t.Fatalf("%s: claude.AuthStatus = %q, want %q", path, u.AuthStatus, assistantwire.LauncherAuthNotLoggedIn)
		}
		if _, gwBlocked := got["gw_claude"]; gwBlocked {
			t.Fatalf("%s: managed gateway launcher must not be marked unavailable", path)
		}
	}
	// Verify JSON status 200 on refresh=1 route path as well.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/machines/l4/launchers?purpose=assistant&refresh=1", nil)
	w := httptest.NewRecorder()
	s.host.(*serviceHost).ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET refresh=1 status = %d, want 200", w.Code)
	}
}
