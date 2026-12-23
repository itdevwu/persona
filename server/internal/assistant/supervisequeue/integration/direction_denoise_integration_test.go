package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

func newDirectionTestHub(extraServerSessions ...proto.Session) *autoReviewHub {
	serverSessions := []proto.Session{
		{SessionID: "main-conv", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		{SessionID: "lead-alpha", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		{SessionID: "lead-beta", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	}
	serverSessions = append(serverSessions, extraServerSessions...)
	return &autoReviewHub{
		hello: assistant.Hello{
			Owner:     "owner",
			Locale:    "en",
			Assistant: assistantwire.Placement{MachineID: "server"},
		},
		sessions: map[string][]proto.Session{
			"server": serverSessions,
			"box": {
				{SessionID: "sess-1", MachineID: "box", Cwd: "/code/app", Agent: "agy", Status: proto.StatusWorking},
				{SessionID: "sess-2", MachineID: "box", Cwd: "/code/app", Agent: "agy", Status: proto.StatusWorking},
				{SessionID: "sess-3", MachineID: "box", Cwd: "/code/app", Agent: "agy", Status: proto.StatusWorking},
				{SessionID: "sess-4", MachineID: "box", Cwd: "/code/app", Agent: "agy", Status: proto.StatusWorking},
				{SessionID: "sess-5", MachineID: "box", Cwd: "/code/app", Agent: "agy", Status: proto.StatusWorking},
				{SessionID: "sess-other", MachineID: "box", Cwd: "/code/app", Agent: "agy", Status: proto.StatusWorking},
			},
		},
		transcript: map[string][]proto.Item{},
	}
}

func newDirectionTestService(hub *autoReviewHub, st *reportQuotaStore) *assistant.Service {
	return assistant.New(assistant.Options{
		Hub:     hub,
		Devices: autoReviewDevices{hub: hub},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    hub.logf,
	})
}

func putAssistantSettingsAPI(t *testing.T, svc *assistant.Service, body string) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body))
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/assistant %s failed: status=%d body=%s", body, rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode PUT /api/v1/assistant response: %v body=%s", err, rec.Body.String())
	}
	return out
}

func getAssistantSettingsAPI(t *testing.T, svc *assistant.Service) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant", nil)
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/assistant failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode GET /api/v1/assistant response: %v body=%s", err, rec.Body.String())
	}
	return out
}

func runDirectionDigestPassWithHub(
	t *testing.T,
	hub *autoReviewHub,
	st *reportQuotaStore,
	pending map[string]any,
	probeTodo string,
	wait time.Duration,
) []recordedSend {
	t.Helper()
	st.seedSetting(relaySettingKey, map[string]any{
		"supervise_pending": pending,
	})
	svc := newDirectionTestService(hub, st)
	_ = callTodoGet(t, svc, probeTodo)
	<-time.After(wait)
	synctest.Wait()
	return slices.Clone(hub.snapshotSends())
}

func runDirectionDigestPass(
	t *testing.T,
	st *reportQuotaStore,
	pending map[string]any,
	probeTodo string,
	wait time.Duration,
) []recordedSend {
	t.Helper()
	return runDirectionDigestPassWithHub(t, newDirectionTestHub(), st, pending, probeTodo, wait)
}

func newDirectionDenoiseStore(now time.Time) *reportQuotaStore {
	base := newBacklogStore(false)
	base.seedSetting("assistant", map[string]any{
		"machine_id":            "server",
		"main":                  "main-conv",
		"leaders":               []string{"lead-alpha", "lead-beta"},
		"auto_supervision_mode": "all",
	})
	base.todos = []db.TodoRow{
		{ID: "todo_p1", Title: "Parallel Feature 1", Origin: "lead-alpha", DirectionID: "lead-alpha", DirectionStored: true, CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
		{ID: "todo_p2", Title: "Parallel Feature 2", Origin: "lead-alpha", DirectionID: "lead-alpha", DirectionStored: true, CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
		{ID: "todo_p3", Title: "Parallel Feature 3", Origin: "lead-alpha", DirectionID: "lead-alpha", DirectionStored: true, CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
		{ID: "todo_p4", Title: "Parallel Feature 4", Origin: "lead-alpha", DirectionID: "lead-alpha", DirectionStored: true, CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
		{ID: "todo_p5", Title: "Parallel Feature 5", Origin: "lead-alpha", DirectionID: "lead-alpha", DirectionStored: true, CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
		{ID: "todo_other_dir", Title: "Other Direction Task", Origin: "lead-beta", DirectionID: "lead-beta", DirectionStored: true, CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
	}
	base.supervision = []db.TodoSupervisionRow{
		{TodoID: "todo_p1", Supervisor: "lead-alpha", SupervisorSource: "plan", UpdatedAt: now},
		{TodoID: "todo_p2", Supervisor: "lead-alpha", SupervisorSource: "plan", UpdatedAt: now},
		{TodoID: "todo_p3", Supervisor: "lead-alpha", SupervisorSource: "plan", UpdatedAt: now},
		{TodoID: "todo_p4", Supervisor: "lead-alpha", SupervisorSource: "plan", UpdatedAt: now},
		{TodoID: "todo_p5", Supervisor: "lead-alpha", SupervisorSource: "plan", UpdatedAt: now},
		{TodoID: "todo_other_dir", Supervisor: "lead-beta", SupervisorSource: "plan", UpdatedAt: now},
	}
	return &reportQuotaStore{
		backlogStore: base,
		agents: []db.TodoAgentRow{
			{TodoID: "todo_p1", MachineID: "box", SessionID: "sess-1", Cwd: "/code/app", Agent: "agy", LinkedAt: now.Add(-30 * time.Minute)},
			{TodoID: "todo_p2", MachineID: "box", SessionID: "sess-2", Cwd: "/code/app", Agent: "agy", LinkedAt: now.Add(-30 * time.Minute)},
			{TodoID: "todo_p3", MachineID: "box", SessionID: "sess-3", Cwd: "/code/app", Agent: "agy", LinkedAt: now.Add(-30 * time.Minute)},
			{TodoID: "todo_p4", MachineID: "box", SessionID: "sess-4", Cwd: "/code/app", Agent: "agy", LinkedAt: now.Add(-30 * time.Minute)},
			{TodoID: "todo_p5", MachineID: "box", SessionID: "sess-5", Cwd: "/code/app", Agent: "agy", LinkedAt: now.Add(-30 * time.Minute)},
			{TodoID: "todo_other_dir", MachineID: "box", SessionID: "sess-other", Cwd: "/code/app", Agent: "agy", LinkedAt: now.Add(-30 * time.Minute)},
		},
	}
}

func sendsForConv(sends []recordedSend, conv string) []recordedSend {
	var out []recordedSend
	for _, s := range sends {
		if s.SessionID == conv {
			out = append(out, s)
		}
	}
	return out
}

func TestDirectionDenoiseSettingsAPIRoundTrip(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	st := newDirectionDenoiseStore(now)
	svc := newDirectionTestService(newDirectionTestHub(), st)

	initial := getAssistantSettingsAPI(t, svc)
	if got, ok := initial["supervision_direction_denoise"].(bool); !ok || got {
		t.Fatalf("default GET must project supervision_direction_denoise=false, got %#v", initial["supervision_direction_denoise"])
	}

	putOn := putAssistantSettingsAPI(t, svc, `{"supervision_direction_denoise":true}`)
	if got, ok := putOn["supervision_direction_denoise"].(bool); !ok || !got {
		t.Fatalf("PUT true response must project supervision_direction_denoise=true, got %#v", putOn["supervision_direction_denoise"])
	}

	readOn := getAssistantSettingsAPI(t, svc)
	if got, ok := readOn["supervision_direction_denoise"].(bool); !ok || !got {
		t.Fatalf("GET after PUT true must read supervision_direction_denoise=true, got %#v", readOn["supervision_direction_denoise"])
	}

	// Partial unrelated update must preserve supervision_direction_denoise=true.
	_ = putAssistantSettingsAPI(t, svc, `{"notes":"unrelated update"}`)
	readPreserved := getAssistantSettingsAPI(t, svc)
	if got, ok := readPreserved["supervision_direction_denoise"].(bool); !ok || !got {
		t.Fatalf("unrelated partial PUT reset supervision_direction_denoise: got %#v", readPreserved["supervision_direction_denoise"])
	}

	// Explicit false turns it back off cleanly.
	_ = putAssistantSettingsAPI(t, svc, `{"supervision_direction_denoise":false}`)
	readOff := getAssistantSettingsAPI(t, svc)
	if got, ok := readOff["supervision_direction_denoise"].(bool); !ok || got {
		t.Fatalf("GET after PUT false must read supervision_direction_denoise=false, got %#v", readOff["supervision_direction_denoise"])
	}
}

func TestDirectionDenoiseSwitchOffPreservesOriginalParallelNotices(t *testing.T) {
	for _, tc := range []struct {
		name     string
		putFalse bool
	}{
		{name: "nil_default", putFalse: false},
		{name: "explicit_false", putFalse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				now := time.Now().UTC().Truncate(time.Microsecond)
				st := newDirectionDenoiseStore(now)
				if tc.putFalse {
					svc := newDirectionTestService(newDirectionTestHub(), st)
					_ = putAssistantSettingsAPI(t, svc, `{"supervision_direction_denoise":false}`)
				}
				pending := map[string]any{
					"todo_p1|stalled": map[string]any{"Todo": "todo_p1", "Kind": "stalled", "Key": "stalled-1", "Detail": "Waiting on shared CI queue", "Minutes": 15, "At": now},
					"todo_p2|stalled": map[string]any{"Todo": "todo_p2", "Kind": "stalled", "Key": "stalled-2", "Detail": "Waiting on shared CI queue", "Minutes": 15, "At": now},
					"todo_p3|stalled": map[string]any{"Todo": "todo_p3", "Kind": "stalled", "Key": "stalled-3", "Detail": "Waiting on shared CI queue", "Minutes": 15, "At": now},
					"todo_p4|stalled": map[string]any{"Todo": "todo_p4", "Kind": "stalled", "Key": "stalled-4", "Detail": "Waiting on shared CI queue", "Minutes": 15, "At": now},
				}
				sends := sendsForConv(runDirectionDigestPass(t, st, pending, "todo_p1", 30*time.Second), "lead-alpha")
				if len(sends) != 1 {
					t.Fatalf("expected 1 digest send to lead-alpha, got %d", len(sends))
				}
				text := sends[0].Text
				if got := strings.Count(text, "signal=stalled"); got != 4 {
					t.Fatalf("switch off must keep all 4 stalled entries separate; got %d in:\n%s", got, text)
				}
				if strings.Contains(text, "[folded ") {
					t.Fatalf("switch off must never emit folded sibling note; got:\n%s", text)
				}
			})
		})
	}
}

func TestDirectionDenoiseFoldsInBatchSuppressesShortWindowAndPreservesUrgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Microsecond)
		st := newDirectionDenoiseStore(now)
		// Enable via the real settings HTTP API instead of seeding store directly.
		_ = putAssistantSettingsAPI(t, newDirectionTestService(newDirectionTestHub(), st), `{"supervision_direction_denoise":true}`)

		// Wave 1: 4 parallel mother tasks in lead-alpha emit identical routine stalled notices,
		// while another direction (lead-beta) emits the same routine text.
		wave1 := map[string]any{
			"todo_p1|stalled":        map[string]any{"Todo": "todo_p1", "Kind": "stalled", "Key": "stalled-1", "Detail": "Waiting on shared CI queue", "Minutes": 15, "At": now},
			"todo_p2|stalled":        map[string]any{"Todo": "todo_p2", "Kind": "stalled", "Key": "stalled-2", "Detail": "Waiting on shared CI queue", "Minutes": 15, "At": now},
			"todo_p3|stalled":        map[string]any{"Todo": "todo_p3", "Kind": "stalled", "Key": "stalled-3", "Detail": "Waiting on shared CI queue", "Minutes": 15, "At": now},
			"todo_p4|stalled":        map[string]any{"Todo": "todo_p4", "Kind": "stalled", "Key": "stalled-4", "Detail": "Waiting on shared CI queue", "Minutes": 15, "At": now},
			"todo_other_dir|stalled": map[string]any{"Todo": "todo_other_dir", "Kind": "stalled", "Key": "stalled-other", "Detail": "Waiting on shared CI queue", "Minutes": 15, "At": now},
		}
		allWave1 := runDirectionDigestPass(t, st, wave1, "todo_p1", 30*time.Second)
		alpha1 := sendsForConv(allWave1, "lead-alpha")
		if len(alpha1) != 1 {
			t.Fatalf("wave 1: expected 1 digest to lead-alpha, got %d", len(alpha1))
		}
		if !strings.Contains(alpha1[0].Text, "[folded 3 sibling task(s) in this direction:") {
			t.Fatalf("wave 1: expected 4 identical sibling notices to fold with 3 siblings noted; got:\n%s", alpha1[0].Text)
		}
		if got := strings.Count(alpha1[0].Text, "signal=stalled"); got != 1 {
			t.Fatalf("wave 1: expected 1 rendered stalled entry after folding, got %d in:\n%s", got, alpha1[0].Text)
		}
		beta1 := sendsForConv(allWave1, "lead-beta")
		if len(beta1) != 1 || !strings.Contains(beta1[0].Text, "todo_other_dir") {
			t.Fatalf("wave 1: different direction lead-beta must deliver independently; got %+v", beta1)
		}

		// Wave 2 (1 minute later, inside the 5-minute window):
		// - todo_p5 sends the same routine stalled notice -> must be suppressed.
		// - todo_p2 sends an urgent blocked report with the same text -> must deliver.
		// - todo_p4 sends a genuine new routine stalled detail -> must deliver.
		<-time.After(1 * time.Minute)
		t2 := time.Now().UTC().Truncate(time.Microsecond)
		wave2 := map[string]any{
			"todo_p5|stalled":        map[string]any{"Todo": "todo_p5", "Kind": "stalled", "Key": "stalled-5a", "Detail": "Waiting on shared CI queue", "Minutes": 16, "At": t2},
			"todo_p2|report:blocked": map[string]any{"Todo": "todo_p2", "Kind": "report", "Report": "blocked", "Key": "blocked-2", "Detail": "Waiting on shared CI queue", "At": t2},
			"todo_p4|stalled":        map[string]any{"Todo": "todo_p4", "Kind": "stalled", "Key": "stalled-4-new", "Detail": "Disk quota exceeded on build host", "Minutes": 17, "At": t2},
		}
		alpha2 := sendsForConv(runDirectionDigestPass(t, st, wave2, "todo_p5", 30*time.Second), "lead-alpha")
		if len(alpha2) != 1 {
			t.Fatalf("wave 2: expected 1 digest to lead-alpha, got %d", len(alpha2))
		}
		if strings.Contains(alpha2[0].Text, "todo_p5") {
			t.Fatalf("wave 2: duplicate routine notice from todo_p5 within short window must be suppressed; got:\n%s", alpha2[0].Text)
		}
		if !strings.Contains(alpha2[0].Text, "todo_p2") {
			t.Fatalf("wave 2: urgent blocked report from todo_p2 must never be suppressed; got:\n%s", alpha2[0].Text)
		}
		if !strings.Contains(alpha2[0].Text, "todo_p4") || !strings.Contains(alpha2[0].Text, "Disk quota exceeded on build host") {
			t.Fatalf("wave 2: genuine new state from todo_p4 must deliver; got:\n%s", alpha2[0].Text)
		}

		// Wave 3 (5 minutes after wave 1, past the short window):
		// todo_p5 sends the routine notice again -> must deliver fresh now that the window expired.
		<-time.After(5 * time.Minute)
		t3 := time.Now().UTC().Truncate(time.Microsecond)
		wave3 := map[string]any{
			"todo_p5|stalled": map[string]any{"Todo": "todo_p5", "Kind": "stalled", "Key": "stalled-5b", "Detail": "Waiting on shared CI queue", "Minutes": 22, "At": t3},
		}
		alpha3 := sendsForConv(runDirectionDigestPass(t, st, wave3, "todo_p5", 30*time.Second), "lead-alpha")
		if len(alpha3) != 1 || !strings.Contains(alpha3[0].Text, "todo_p5") {
			t.Fatalf("wave 3: after short window expires, todo_p5 must deliver fresh; got %+v", alpha3)
		}
	})
}

func TestDirectionDenoiseBypassesMainDirectionlessBackgroundAndCrossDirectionFallback(t *testing.T) {
	t.Run("main_directionless_and_background", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Microsecond)
			base := newBacklogStore(false)
			base.seedSetting("assistant", map[string]any{
				"machine_id":                       "server",
				"main":                             "main-conv",
				"main_supervises_own_tasks":        false,
				"background_supervisor":            "bg-conv",
				"background_supervisor_machine_id": "server",
				"leaders":                          []string{"lead-alpha", "lead-beta"},
				"auto_supervision_mode":            "all",
			})
			base.todos = []db.TodoRow{
				// Main-conversation tasks (no direction).
				{ID: "todo_main_1", Title: "Main Task 1", Origin: "main-conv", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
				{ID: "todo_main_2", Title: "Main Task 2", Origin: "main-conv", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
				// Directionless tasks delivered to a leader conversation.
				{ID: "todo_nodir_1", Title: "Directionless 1", Origin: "lead-alpha", DirectionID: "", DirectionStored: true, CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
				{ID: "todo_nodir_2", Title: "Directionless 2", Origin: "lead-alpha", DirectionID: "", DirectionStored: true, CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
				// Background-supervisor tasks.
				{ID: "todo_bg_1", Title: "Background 1", Origin: "main-conv", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
				{ID: "todo_bg_2", Title: "Background 2", Origin: "main-conv", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
			}
			base.supervision = []db.TodoSupervisionRow{
				{TodoID: "todo_main_1", Supervisor: "main-conv", SupervisorSource: "plan", UpdatedAt: now},
				{TodoID: "todo_main_2", Supervisor: "main-conv", SupervisorSource: "plan", UpdatedAt: now},
				{TodoID: "todo_nodir_1", Supervisor: "lead-alpha", SupervisorSource: "plan", UpdatedAt: now},
				{TodoID: "todo_nodir_2", Supervisor: "lead-alpha", SupervisorSource: "plan", UpdatedAt: now},
				{TodoID: "todo_bg_1", Supervisor: "bg-conv", SupervisorSource: "explicit", UpdatedAt: now},
				{TodoID: "todo_bg_2", Supervisor: "bg-conv", SupervisorSource: "explicit", UpdatedAt: now},
			}
			st := &reportQuotaStore{
				backlogStore: base,
				agents: []db.TodoAgentRow{
					{TodoID: "todo_main_1", MachineID: "box", SessionID: "sess-1", Cwd: "/code/app", Agent: "agy", LinkedAt: now.Add(-30 * time.Minute)},
					{TodoID: "todo_main_2", MachineID: "box", SessionID: "sess-2", Cwd: "/code/app", Agent: "agy", LinkedAt: now.Add(-30 * time.Minute)},
					{TodoID: "todo_nodir_1", MachineID: "box", SessionID: "sess-3", Cwd: "/code/app", Agent: "agy", LinkedAt: now.Add(-30 * time.Minute)},
					{TodoID: "todo_nodir_2", MachineID: "box", SessionID: "sess-4", Cwd: "/code/app", Agent: "agy", LinkedAt: now.Add(-30 * time.Minute)},
					{TodoID: "todo_bg_1", MachineID: "box", SessionID: "sess-5", Cwd: "/code/app", Agent: "agy", LinkedAt: now.Add(-30 * time.Minute)},
					{TodoID: "todo_bg_2", MachineID: "box", SessionID: "sess-other", Cwd: "/code/app", Agent: "agy", LinkedAt: now.Add(-30 * time.Minute)},
				},
			}
			bgSession := proto.Session{SessionID: "bg-conv", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			_ = putAssistantSettingsAPI(t, newDirectionTestService(newDirectionTestHub(bgSession), st), `{"supervision_direction_denoise":true}`)

			pending := map[string]any{
				"todo_main_1|stalled":  map[string]any{"Todo": "todo_main_1", "Kind": "stalled", "Key": "m1", "Detail": "Waiting on shared lock", "Minutes": 15, "At": now},
				"todo_main_2|stalled":  map[string]any{"Todo": "todo_main_2", "Kind": "stalled", "Key": "m2", "Detail": "Waiting on shared lock", "Minutes": 15, "At": now},
				"todo_nodir_1|stalled": map[string]any{"Todo": "todo_nodir_1", "Kind": "stalled", "Key": "nd1", "Detail": "Waiting on shared lock", "Minutes": 15, "At": now},
				"todo_nodir_2|stalled": map[string]any{"Todo": "todo_nodir_2", "Kind": "stalled", "Key": "nd2", "Detail": "Waiting on shared lock", "Minutes": 15, "At": now},
				"todo_bg_1|stalled":    map[string]any{"Todo": "todo_bg_1", "Kind": "stalled", "Key": "bg1", "Detail": "Waiting on shared lock", "Minutes": 15, "To": "bg-conv", "At": now},
				"todo_bg_2|stalled":    map[string]any{"Todo": "todo_bg_2", "Kind": "stalled", "Key": "bg2", "Detail": "Waiting on shared lock", "Minutes": 15, "To": "bg-conv", "At": now},
			}
			all := runDirectionDigestPassWithHub(t, newDirectionTestHub(bgSession), st, pending, "todo_main_1", 30*time.Second)

			mainSends := sendsForConv(all, "main-conv")
			if len(mainSends) != 1 || strings.Count(mainSends[0].Text, "signal=stalled") != 2 || strings.Contains(mainSends[0].Text, "[folded ") {
				t.Fatalf("main conversation tasks must never fold; got %+v", mainSends)
			}
			alphaSends := sendsForConv(all, "lead-alpha")
			if len(alphaSends) != 1 || strings.Count(alphaSends[0].Text, "signal=stalled") != 2 || strings.Contains(alphaSends[0].Text, "[folded ") {
				t.Fatalf("directionless tasks must bypass denoising; got %+v", alphaSends)
			}
			bgSends := sendsForConv(all, "bg-conv")
			if len(bgSends) != 1 || strings.Count(bgSends[0].Text, "signal=stalled") != 2 || strings.Contains(bgSends[0].Text, "[folded ") {
				t.Fatalf("background supervisor tasks must bypass denoising; got %+v", bgSends)
			}
		})
	})

	t.Run("cross_direction_fallback_to_main", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Microsecond)
			base := newBacklogStore(false)
			base.seedSetting("assistant", map[string]any{
				"machine_id":            "server",
				"main":                  "main-conv",
				"leaders":               []string{"lead-alpha", "lead-beta"},
				"auto_supervision_mode": "all",
			})
			base.todos = []db.TodoRow{
				{ID: "todo_fb_a", Title: "Cross-Dir Alpha", Origin: "offline-a", DirectionID: "lead-alpha", DirectionStored: true, CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
				{ID: "todo_fb_b", Title: "Cross-Dir Beta", Origin: "offline-b", DirectionID: "lead-beta", DirectionStored: true, CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
			}
			base.supervision = []db.TodoSupervisionRow{
				{TodoID: "todo_fb_a", Supervisor: "offline-a", UpdatedAt: now},
				{TodoID: "todo_fb_b", Supervisor: "offline-b", UpdatedAt: now},
			}
			st := &reportQuotaStore{
				backlogStore: base,
				agents: []db.TodoAgentRow{
					{TodoID: "todo_fb_a", MachineID: "box", SessionID: "sess-1", Cwd: "/code/app", Agent: "agy", LinkedAt: now.Add(-30 * time.Minute)},
					{TodoID: "todo_fb_b", MachineID: "box", SessionID: "sess-2", Cwd: "/code/app", Agent: "agy", LinkedAt: now.Add(-30 * time.Minute)},
				},
			}
			// offline-a and offline-b are absent from live sessions so routeTo falls back both to main-conv.
			fallbackHub := newDirectionTestHub()
			_ = putAssistantSettingsAPI(t, newDirectionTestService(fallbackHub, st), `{"supervision_direction_denoise":true}`)

			pending := map[string]any{
				"todo_fb_a|stalled": map[string]any{"Todo": "todo_fb_a", "Kind": "stalled", "Key": "fba", "Detail": "Waiting on shared lock", "Minutes": 15, "To": "offline-a", "At": now},
				"todo_fb_b|stalled": map[string]any{"Todo": "todo_fb_b", "Kind": "stalled", "Key": "fbb", "Detail": "Waiting on shared lock", "Minutes": 15, "To": "offline-b", "At": now},
			}
			all := runDirectionDigestPassWithHub(t, fallbackHub, st, pending, "todo_fb_a", 30*time.Second)
			mainSends := sendsForConv(all, "main-conv")
			if len(mainSends) != 1 {
				t.Fatalf("expected cross-direction fallbacks to arrive at main-conv, got %+v", all)
			}
			if got := strings.Count(mainSends[0].Text, "signal=stalled"); got != 2 {
				t.Fatalf("cross-direction tasks falling back to main must never fold together; got %d entries in:\n%s", got, mainSends[0].Text)
			}
			if strings.Contains(mainSends[0].Text, "[folded ") {
				t.Fatalf("cross-direction fallback to main must never show folded note; got:\n%s", mainSends[0].Text)
			}
		})
	})
}

func TestDirectionDenoiseExemptsHighPriorityWhenUnifiedDigestOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Microsecond)
		st := newDirectionDenoiseStore(now)
		// Add high- and urgent-priority tasks in the same direction lead-alpha.
		st.todos = append(st.todos,
			db.TodoRow{ID: "todo_hi", Title: "High Priority Task", Origin: "lead-alpha", DirectionID: "lead-alpha", DirectionStored: true, Priority: "high", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
			db.TodoRow{ID: "todo_urg", Title: "Urgent Priority Task", Origin: "lead-alpha", DirectionID: "lead-alpha", DirectionStored: true, Priority: "urgent", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
			db.TodoRow{ID: "todo_hi2", Title: "Second High Priority Task", Origin: "lead-alpha", DirectionID: "lead-alpha", DirectionStored: true, Priority: "high", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
		)
		st.supervision = append(st.supervision,
			db.TodoSupervisionRow{TodoID: "todo_hi", Supervisor: "lead-alpha", SupervisorSource: "plan", UpdatedAt: now},
			db.TodoSupervisionRow{TodoID: "todo_urg", Supervisor: "lead-alpha", SupervisorSource: "plan", UpdatedAt: now},
			db.TodoSupervisionRow{TodoID: "todo_hi2", Supervisor: "lead-alpha", SupervisorSource: "plan", UpdatedAt: now},
		)
		st.agents = append(st.agents,
			db.TodoAgentRow{TodoID: "todo_hi", MachineID: "box", SessionID: "sess-1", Cwd: "/code/app", Agent: "agy", LinkedAt: now.Add(-30 * time.Minute)},
			db.TodoAgentRow{TodoID: "todo_urg", MachineID: "box", SessionID: "sess-2", Cwd: "/code/app", Agent: "agy", LinkedAt: now.Add(-30 * time.Minute)},
			db.TodoAgentRow{TodoID: "todo_hi2", MachineID: "box", SessionID: "sess-3", Cwd: "/code/app", Agent: "agy", LinkedAt: now.Add(-30 * time.Minute)},
		)

		// Enable direction denoise while keeping unified supervision_digest_enabled explicitly OFF.
		_ = putAssistantSettingsAPI(t, newDirectionTestService(newDirectionTestHub(), st), `{"supervision_digest_enabled":false,"supervision_direction_denoise":true}`)

		// Wave 1: 2 normal siblings fold into 1, while high and urgent tasks with identical routine text pass through unfolded.
		wave1 := map[string]any{
			"todo_p1|stalled":  map[string]any{"Todo": "todo_p1", "Kind": "stalled", "Key": "s1", "Detail": "Waiting on shared CI queue", "Minutes": 15, "At": now},
			"todo_p2|stalled":  map[string]any{"Todo": "todo_p2", "Kind": "stalled", "Key": "s2", "Detail": "Waiting on shared CI queue", "Minutes": 15, "At": now},
			"todo_hi|stalled":  map[string]any{"Todo": "todo_hi", "Kind": "stalled", "Key": "shi", "Detail": "Waiting on shared CI queue", "Minutes": 15, "At": now},
			"todo_urg|stalled": map[string]any{"Todo": "todo_urg", "Kind": "stalled", "Key": "surg", "Detail": "Waiting on shared CI queue", "Minutes": 15, "At": now},
		}
		alpha1 := sendsForConv(runDirectionDigestPass(t, st, wave1, "todo_p1", 30*time.Second), "lead-alpha")
		if len(alpha1) != 1 {
			t.Fatalf("wave 1: expected 1 digest to lead-alpha, got %d", len(alpha1))
		}
		text1 := alpha1[0].Text
		if got := strings.Count(text1, "signal=stalled"); got != 3 {
			t.Fatalf("wave 1: expected 3 stalled entries (1 folded normal + high + urgent), got %d in:\n%s", got, text1)
		}
		if !strings.Contains(text1, "todo_hi") || !strings.Contains(text1, "todo_urg") {
			t.Fatalf("wave 1: high and urgent tasks must be preserved when unified digest is off; got:\n%s", text1)
		}
		if !strings.Contains(text1, "[folded 1 sibling task(s) in this direction: todo_p1]") &&
			!strings.Contains(text1, "[folded 1 sibling task(s) in this direction: todo_p2]") {
			t.Fatalf("wave 1: expected exactly one normal sibling folded; got:\n%s", text1)
		}

		// Wave 2 (1 minute later): normal sibling todo_p3 is suppressed, while high-priority todo_hi2 still delivers.
		<-time.After(1 * time.Minute)
		t2 := time.Now().UTC().Truncate(time.Microsecond)
		wave2 := map[string]any{
			"todo_p3|stalled":  map[string]any{"Todo": "todo_p3", "Kind": "stalled", "Key": "s3", "Detail": "Waiting on shared CI queue", "Minutes": 16, "At": t2},
			"todo_hi2|stalled": map[string]any{"Todo": "todo_hi2", "Kind": "stalled", "Key": "shi2", "Detail": "Waiting on shared CI queue", "Minutes": 16, "At": t2},
		}
		alpha2 := sendsForConv(runDirectionDigestPass(t, st, wave2, "todo_hi2", 30*time.Second), "lead-alpha")
		if len(alpha2) != 1 {
			t.Fatalf("wave 2: expected 1 digest to lead-alpha, got %d", len(alpha2))
		}
		if strings.Contains(alpha2[0].Text, "todo_p3") {
			t.Fatalf("wave 2: normal sibling todo_p3 must remain suppressed within 5m window; got:\n%s", alpha2[0].Text)
		}
		if !strings.Contains(alpha2[0].Text, "todo_hi2") {
			t.Fatalf("wave 2: high-priority todo_hi2 must never be suppressed when unified digest is off; got:\n%s", alpha2[0].Text)
		}
	})
}

func TestDirectionDenoiseCapsOversizedPersistedStoreOnReloadAndConfirm(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Microsecond)
		st := newDirectionDenoiseStore(now)
		_ = putAssistantSettingsAPI(t, newDirectionTestService(newDirectionTestHub(), st), `{"supervision_direction_denoise":true}`)

		// Seed an oversized persisted supervision_dedup map (simulating restart reload):
		// 85 fresh entries for lead-alpha (> 64) + 10 other directions x 55 entries = 635 total (> 512),
		// plus 1 non-direction key that must survive untouched.
		persisted := map[string]any{
			`["todo_keep","stalled"]`: map[string]any{"hash": "keep-hash", "at": now.Add(-time.Minute), "todo": "todo_keep"},
		}
		var oldestDetail, newestDetail string
		for i := range 85 {
			detail := fmt.Sprintf("Seeded alpha detail %03d", i)
			at := now.Add(-4*time.Minute + time.Duration(i)*time.Second)
			content := supervisequeue.BuildDirectionContent("detail="+detail, 0, 0, nil)
			n := supervisequeue.DescribeDirectionNotice("lead-alpha", fmt.Sprintf("todo_seed_%d", i), "stalled", "", content, false, at, fmt.Sprintf("ks-%d", i))
			k, h, ok := supervisequeue.DirectionFingerprint(n)
			if !ok {
				t.Fatalf("expected valid fingerprint for %d", i)
			}
			persisted[supervisequeue.DirectionCompositeKey(k, h)] = map[string]any{"hash": h, "at": at}
			if i == 0 {
				oldestDetail = detail
			}
			if i == 84 {
				newestDetail = detail
			}
		}
		for d := range 10 {
			dir := fmt.Sprintf("lead-seed-%02d", d)
			for i := range 55 {
				detail := fmt.Sprintf("Seeded %s detail %03d", dir, i)
				at := now.Add(-4*time.Minute + time.Duration(d*60+i)*time.Millisecond)
				content := supervisequeue.BuildDirectionContent("detail="+detail, 0, 0, nil)
				n := supervisequeue.DescribeDirectionNotice(dir, fmt.Sprintf("todo_s_%d_%d", d, i), "stalled", "", content, false, at, fmt.Sprintf("kd-%d-%d", d, i))
				k, h, _ := supervisequeue.DirectionFingerprint(n)
				persisted[supervisequeue.DirectionCompositeKey(k, h)] = map[string]any{"hash": h, "at": at}
			}
		}
		st.seedSetting("assistant.supervision_dedup", persisted)

		// Wave 1 triggers reload + prune + reserve + confirm on a fresh Service instance.
		// - todo_p1 repeats the oldest evicted detail -> must pass through (fail-open).
		// - todo_p2 repeats the newest surviving detail -> must be suppressed.
		wave1 := map[string]any{
			"todo_p1|stalled": map[string]any{"Todo": "todo_p1", "Kind": "stalled", "Key": "reload-old", "Detail": oldestDetail, "Minutes": 15, "At": now},
			"todo_p2|stalled": map[string]any{"Todo": "todo_p2", "Kind": "stalled", "Key": "reload-new", "Detail": newestDetail, "Minutes": 15, "At": now},
		}
		alpha1 := sendsForConv(runDirectionDigestPass(t, st, wave1, "todo_p1", 30*time.Second), "lead-alpha")
		if len(alpha1) != 1 {
			t.Fatalf("expected 1 digest send to lead-alpha after reload, got %d", len(alpha1))
		}
		if !strings.Contains(alpha1[0].Text, "todo_p1") || !strings.Contains(alpha1[0].Text, oldestDetail) {
			t.Fatalf("evicted oldest entry must fail open on reload; got:\n%s", alpha1[0].Text)
		}
		if strings.Contains(alpha1[0].Text, "todo_p2") {
			t.Fatalf("surviving newest entry must remain suppressed on reload; got:\n%s", alpha1[0].Text)
		}

		// Read back persisted assistant.supervision_dedup and verify strict per-direction and global bounds.
		var after map[string]map[string]any
		found, err := st.Setting(context.Background(), "assistant.supervision_dedup", &after)
		if err != nil || !found {
			t.Fatalf("read persisted supervision_dedup: found=%v err=%v", found, err)
		}
		if _, ok := after[`["todo_keep","stalled"]`]; !ok {
			t.Fatal("non-direction persisted key must survive direction capping")
		}
		totalDir := 0
		byDir := make(map[string]int)
		for k := range after {
			if !strings.HasPrefix(k, supervisequeue.DirectionDenoiseKeyPrefix) {
				continue
			}
			totalDir++
			rest := strings.TrimPrefix(k, supervisequeue.DirectionDenoiseKeyPrefix)
			if idx := strings.LastIndexByte(rest, '|'); idx > 0 {
				rest = rest[:idx]
			}
			var parts []string
			if json.Unmarshal([]byte(rest), &parts) == nil && len(parts) > 0 {
				byDir[parts[0]]++
			}
		}
		if totalDir > supervisequeue.DefaultMaxDirectionFingerprintsGlobal {
			t.Fatalf("persisted global direction entries = %d, want <= %d", totalDir, supervisequeue.DefaultMaxDirectionFingerprintsGlobal)
		}
		for dir, cnt := range byDir {
			if cnt > supervisequeue.DefaultMaxDirectionFingerprintsPerDirection {
				t.Fatalf("persisted direction %q entries = %d, want <= %d", dir, cnt, supervisequeue.DefaultMaxDirectionFingerprintsPerDirection)
			}
		}
	})
}

type transientFailDirectionHub struct {
	*autoReviewHub
	failSends atomic.Int32
}

func (h *transientFailDirectionHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistantwire.DeviceChannelStart:
		var req assistantwire.ChannelStartRequest
		if json.Unmarshal(call.Params, &req) == nil && req.ID != "" {
			if h.failSends.Add(-1) >= 0 {
				return nil, errors.New("transient channel send failure")
			}
		}
	case assistant.DeviceSessionSend, assistantwire.DeviceSessionSendOnce, assistantwire.DeviceAssistantSend:
		if h.failSends.Add(-1) >= 0 {
			return nil, errors.New("transient session send failure")
		}
	}
	return h.autoReviewHub.DeviceCall(ctx, call)
}

type transientFailDirectionStore struct {
	*reportQuotaStore
	failRelayPut atomic.Int32
}

func (s *transientFailDirectionStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == relaySettingKey && s.failRelayPut.Add(-1) >= 0 {
		return errors.New("transient relay store write error")
	}
	return s.reportQuotaStore.PutSetting(ctx, key, v)
}

func (s *transientFailDirectionStore) CompareSettingRevision(ctx context.Context, key string, expectedRev int64, v any) (int64, bool, error) {
	if key == relaySettingKey && s.failRelayPut.Load() > 0 {
		if raw, err := json.Marshal(v); err == nil && strings.Contains(string(raw), `"queue":{"lead-alpha"`) {
			if s.failRelayPut.Add(-1) >= 0 {
				return 0, false, errors.New("transient relay store write error")
			}
		}
	}
	return s.reportQuotaStore.CompareSettingRevision(ctx, key, expectedRev, v)
}

func TestDirectionDenoiseRetryPreservesFoldedSiblingsAfterDeliveryFailure(t *testing.T) {
	for _, tc := range []struct {
		name        string
		leaderState string
		failSends   int32
	}{
		{name: "direct_send_and_queue_admission_failure", leaderState: proto.StatusIdle, failSends: 1},
		{name: "busy_leader_queue_admission_failure", leaderState: proto.StatusWorking, failSends: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				now := time.Now().UTC().Truncate(time.Microsecond)
				baseStore := newDirectionDenoiseStore(now)
				_ = putAssistantSettingsAPI(t, newDirectionTestService(newDirectionTestHub(), baseStore), `{"supervision_direction_denoise":true}`)

				wave := map[string]any{
					"todo_p1|stalled": map[string]any{"Todo": "todo_p1", "Kind": "stalled", "Key": "stalled-1", "Detail": "Waiting on shared CI queue", "Minutes": 15, "At": now},
					"todo_p2|stalled": map[string]any{"Todo": "todo_p2", "Kind": "stalled", "Key": "stalled-2", "Detail": "Waiting on shared CI queue", "Minutes": 15, "At": now},
					"todo_p3|stalled": map[string]any{"Todo": "todo_p3", "Kind": "stalled", "Key": "stalled-3", "Detail": "Waiting on shared CI queue", "Minutes": 15, "At": now},
					"todo_p4|stalled": map[string]any{"Todo": "todo_p4", "Kind": "stalled", "Key": "stalled-4", "Detail": "Waiting on shared CI queue", "Minutes": 15, "At": now},
				}
				baseStore.seedSetting(relaySettingKey, map[string]any{
					"supervise_pending": wave,
				})

				baseHub := newDirectionTestHub()
				for i := range baseHub.sessions["server"] {
					if baseHub.sessions["server"][i].SessionID == "lead-alpha" {
						baseHub.sessions["server"][i].Status = tc.leaderState
					}
				}
				hub := &transientFailDirectionHub{autoReviewHub: baseHub}
				hub.failSends.Store(tc.failSends)
				st := &transientFailDirectionStore{reportQuotaStore: baseStore}
				st.failRelayPut.Store(1)

				svc := assistant.New(assistant.Options{
					Hub:     hub,
					Devices: autoReviewDevices{hub: baseHub},
					Store:   func() assistant.Store { return st },
					Modules: []modapi.Module{},
					Logf:    baseHub.logf,
				})

				// Trigger initial digest pass: first delivery attempt fails (direct send and/or queue admission).
				_ = callTodoGet(t, svc, "todo_p1")
				<-time.After(30 * time.Second)
				synctest.Wait()

				if got := sendsForConv(baseHub.snapshotSends(), "lead-alpha"); len(got) != 0 {
					t.Fatalf("expected 0 sends after initial transient failure, got %d", len(got))
				}

				// Leader becomes idle before retry so the retried digest delivers directly.
				baseHub.mu.Lock()
				for i := range baseHub.sessions["server"] {
					if baseHub.sessions["server"][i].SessionID == "lead-alpha" {
						baseHub.sessions["server"][i].Status = proto.StatusIdle
					}
				}
				baseHub.mu.Unlock()

				// Advance virtual clock so the scheduled retry runs on the SAME Service instance.
				<-time.After(2 * time.Minute)
				synctest.Wait()

				alphaSends := sendsForConv(baseHub.snapshotSends(), "lead-alpha")
				if len(alphaSends) != 1 {
					t.Fatalf("expected 1 retried digest send to lead-alpha, got %d (logs:\n%s)", len(alphaSends), baseHub.dumpLogs())
				}
				text := alphaSends[0].Text
				if !strings.Contains(text, "[folded 3 sibling task(s) in this direction:") {
					t.Fatalf("retried delivery must retain all 3 folded sibling tasks; got:\n%s", text)
				}
				for _, id := range []string{"todo_p1", "todo_p2", "todo_p3", "todo_p4"} {
					if !strings.Contains(text, id) {
						t.Fatalf("retried delivery lost task %s; got:\n%s", id, text)
					}
				}

				// Confirm that once the retried delivery succeeds, direction deduplication is
				// properly confirmed and suppresses a 5th sibling within the 5-minute window.
				<-time.After(1 * time.Minute)
				t2 := time.Now().UTC().Truncate(time.Microsecond)
				wave2 := map[string]any{
					"todo_p5|stalled": map[string]any{"Todo": "todo_p5", "Kind": "stalled", "Key": "stalled-5", "Detail": "Waiting on shared CI queue", "Minutes": 16, "At": t2},
				}
				alpha2 := sendsForConv(runDirectionDigestPass(t, baseStore, wave2, "todo_p5", 30*time.Second), "lead-alpha")
				if len(alpha2) != 0 {
					t.Fatalf("after successful retry confirmation, 5th sibling within 5m must be suppressed; got %+v", alpha2)
				}
			})
		})
	}
}

func TestDirectionDenoiseAllowsDistinctForegroundStalledEpisodesWithinWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		st := newDirectionDenoiseStore(now)
		_ = putAssistantSettingsAPI(t, newDirectionTestService(newDirectionTestHub(), st), `{"supervision_direction_denoise":true}`)

		const detail = "The Agent may be stuck. Its terminal and work history have stopped changing. Let the owner know and leave the Agent running."
		since1 := now.Add(-2 * time.Minute)
		hub1 := newDirectionTestHub()
		for i := range hub1.sessions["box"] {
			if hub1.sessions["box"][i].SessionID == "sess-1" {
				hub1.sessions["box"][i].State = proto.StateWorking
				hub1.sessions["box"][i].PaneID = "%1"
				hub1.sessions["box"][i].ForegroundStalledSince = proto.UnixTime32Of(since1)
				hub1.sessions["box"][i].UpdatedAt = since1
			}
		}
		key1 := "sess-1@" + since1.UTC().Format(time.RFC3339)
		wave1 := map[string]any{
			"todo_p1|foreground_stalled@box/sess-1": map[string]any{
				"Todo": "todo_p1", "Machine": "box", "Session": "sess-1", "Kind": "foreground_stalled", "Key": key1,
				"Detail": detail, "Minutes": 2, "At": now,
			},
		}
		alpha1 := sendsForConv(runDirectionDigestPassWithHub(t, hub1, st, wave1, "todo_p1", 30*time.Second), "lead-alpha")
		if len(alpha1) != 1 || !strings.Contains(alpha1[0].Text, "signal=foreground_stalled") {
			t.Fatalf("episode 1: expected foreground_stalled delivery to lead-alpha, got %+v", alpha1)
		}

		// Two minutes later (inside the 5-minute direction denoise window), the same task hits
		// a second distinct foreground_stalled episode with a new Key and identical wording.
		<-time.After(2 * time.Minute)
		t2 := time.Now().UTC().Truncate(time.Second)
		since2 := t2.Add(-1 * time.Minute)
		hub2 := newDirectionTestHub()
		for i := range hub2.sessions["box"] {
			if hub2.sessions["box"][i].SessionID == "sess-1" {
				hub2.sessions["box"][i].State = proto.StateWorking
				hub2.sessions["box"][i].PaneID = "%1"
				hub2.sessions["box"][i].ForegroundStalledSince = proto.UnixTime32Of(since2)
				hub2.sessions["box"][i].UpdatedAt = since2
			}
		}
		key2 := "sess-1@" + since2.UTC().Format(time.RFC3339)
		if key1 == key2 {
			t.Fatalf("test setup error: distinct episodes must have distinct keys (%s)", key1)
		}
		wave2 := map[string]any{
			"todo_p1|foreground_stalled@box/sess-1": map[string]any{
				"Todo": "todo_p1", "Machine": "box", "Session": "sess-1", "Kind": "foreground_stalled", "Key": key2,
				"Detail": detail, "Minutes": 1, "At": t2,
			},
		}
		alpha2 := sendsForConv(runDirectionDigestPassWithHub(t, hub2, st, wave2, "todo_p1", 30*time.Second), "lead-alpha")
		if len(alpha2) != 1 || !strings.Contains(alpha2[0].Text, "signal=foreground_stalled") {
			t.Fatalf("episode 2: distinct foreground_stalled episode within 5m must not be suppressed; got %+v", alpha2)
		}
	})
}
