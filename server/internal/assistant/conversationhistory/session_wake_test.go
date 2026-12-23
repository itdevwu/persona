package conversationhistory

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func assistantOnly(c proto.Session) bool {
	return c.SessionID != "" && !c.IsDeleted() && c.PaneID == ""
}

func TestSessionWakeTrackerSteadyStateAndTransitions(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	var tracker SessionWakeTracker

	// Empty first list does not wake.
	if tracker.Observe("m1", nil, assistantOnly) {
		t.Fatal("empty initial list should not wake")
	}

	base := proto.Session{
		MachineID: "m1",
		SessionID: "chat-1",
		Assistant: true,
		Status:    proto.StatusIdle,
		State:     proto.StateIdle,
		Rev:       100,
		UpdatedAt: t0,
		Title:     "Chat 1",
	}

	// First non-empty list wakes.
	if !tracker.Observe("m1", []proto.Session{base}, assistantOnly) {
		t.Fatal("initial non-empty list must wake")
	}

	// Identical list and status/UI jitter with same Rev and UpdatedAt must not wake.
	jitterCases := []struct {
		name   string
		mutate func(*proto.Session)
		extra  []proto.Session
	}{
		{name: "identical", mutate: func(*proto.Session) {}},
		{name: "state and activity jitter", mutate: func(s *proto.Session) {
			s.State = proto.StateWorking
			s.Activity = "running checks"
			s.ContextTokens = 42000
			s.BackgroundWorking = true
			s.PendingInteractions = 1
			s.Queued = []string{"follow up"}
			s.Title = "Updated title"
			s.LastText = "preview"
			s.SeenAt = t0.Add(time.Minute)
		}},
		{name: "idle to working without rev change", mutate: func(s *proto.Session) {
			s.Status = proto.StatusWorking
		}},
		{name: "working to blocked mid-turn", mutate: func(s *proto.Session) {
			s.Status = proto.StatusBlocked
		}},
		{name: "blocked back to working", mutate: func(s *proto.Session) {
			s.Status = proto.StatusWorking
		}},
		{name: "working to transient unknown blip", mutate: func(s *proto.Session) {
			s.Status = proto.StatusUnknown
		}},
		{name: "coding agent pane churn ignored", mutate: func(s *proto.Session) {
			s.Status = proto.StatusWorking
		}, extra: []proto.Session{{
			MachineID: "m1",
			SessionID: "agent-pane-1",
			PaneID:    "w1:p1",
			Status:    proto.StatusWorking,
			Rev:       999,
			UpdatedAt: t0.Add(time.Hour),
		}}},
	}
	for _, tc := range jitterCases {
		row := base
		tc.mutate(&row)
		list := append([]proto.Session{row}, tc.extra...)
		if tracker.Observe("m1", list, assistantOnly) {
			t.Fatalf("%s unexpectedly triggered wake", tc.name)
		}
	}

	// Turn end (Working -> Done) at the same Rev and UpdatedAt must wake.
	done := base
	done.Status = proto.StatusDone
	if !tracker.Observe("m1", []proto.Session{done}, assistantOnly) {
		t.Fatal("working -> done turn end must wake")
	}

	// Done -> Idle (user read) with same Rev and UpdatedAt must not wake.
	if tracker.Observe("m1", []proto.Session{base}, assistantOnly) {
		t.Fatal("done -> idle with same rev must not wake")
	}

	// Working -> Unknown(no error) -> Done must preserve working across unknown and wake on Done.
	working := base
	working.Status = proto.StatusWorking
	if tracker.Observe("m1", []proto.Session{working}, assistantOnly) {
		t.Fatal("idle -> working must not wake")
	}
	unknown := base
	unknown.Status = proto.StatusUnknown
	if tracker.Observe("m1", []proto.Session{unknown}, assistantOnly) {
		t.Fatal("working -> unknown(no error) must not wake")
	}
	if !tracker.Observe("m1", []proto.Session{done}, assistantOnly) {
		t.Fatal("working -> unknown -> done turn end must wake")
	}

	// Working -> Unknown with TurnError is an ended turn and must wake.
	if tracker.Observe("m1", []proto.Session{working}, assistantOnly) {
		t.Fatal("done -> working must not wake")
	}
	errRow := base
	errRow.Status = proto.StatusUnknown
	errRow.TurnError = "upstream 503"
	if !tracker.Observe("m1", []proto.Session{errRow}, assistantOnly) {
		t.Fatal("working -> unknown(turn_error) must wake")
	}

	// Rev increase must wake.
	revUp := base
	revUp.Rev = 101
	if !tracker.Observe("m1", []proto.Session{revUp}, assistantOnly) {
		t.Fatal("rev increase must wake")
	}
	if tracker.Observe("m1", []proto.Session{revUp}, assistantOnly) {
		t.Fatal("same rev after increase must not wake")
	}

	// Rev decrease (rewind) must wake.
	revDown := revUp
	revDown.Rev = 90
	if !tracker.Observe("m1", []proto.Session{revDown}, assistantOnly) {
		t.Fatal("rev rewind must wake")
	}

	// Tail UpdatedAt advance at same Rev must wake.
	timeUp := revDown
	timeUp.UpdatedAt = t0.Add(5 * time.Second)
	if !tracker.Observe("m1", []proto.Session{timeUp}, assistantOnly) {
		t.Fatal("tail UpdatedAt advance must wake")
	}

	// Archive change must wake.
	archived := timeUp
	archived.Archived = true
	if !tracker.Observe("m1", []proto.Session{archived}, assistantOnly) {
		t.Fatal("archived toggle must wake")
	}

	// Offline <-> online change must wake.
	offline := archived
	offline.Status = proto.StatusOffline
	if !tracker.Observe("m1", []proto.Session{offline}, assistantOnly) {
		t.Fatal("online -> offline transition must wake")
	}
	if tracker.Observe("m1", []proto.Session{offline}, assistantOnly) {
		t.Fatal("repeated offline row must not wake")
	}
	online := offline
	online.Status = proto.StatusIdle
	if !tracker.Observe("m1", []proto.Session{online}, assistantOnly) {
		t.Fatal("offline -> online transition must wake")
	}

	// LogicalPlaceholder and PendingSwitch changes must wake.
	placeholder := online
	placeholder.LogicalPlaceholder = true
	if !tracker.Observe("m1", []proto.Session{placeholder}, assistantOnly) {
		t.Fatal("logical placeholder change must wake")
	}
	switched := placeholder
	switched.SetPendingChanges(&proto.PendingSwitch{Launcher: "codex", Model: "gpt", At: t0.Add(time.Minute)}, nil)
	if !tracker.Observe("m1", []proto.Session{switched}, assistantOnly) {
		t.Fatal("pending switch set must wake")
	}
	if tracker.Observe("m1", []proto.Session{switched}, assistantOnly) {
		t.Fatal("unchanged pending switch must not wake")
	}
	switched.SetPendingChanges(nil, nil)
	if !tracker.Observe("m1", []proto.Session{switched}, assistantOnly) {
		t.Fatal("pending switch cleared must wake")
	}

	// Membership add, duplicate ID safety, swap, removal, and empty cleanup.
	second := proto.Session{MachineID: "m1", SessionID: "chat-2", Assistant: true, Status: proto.StatusIdle, Rev: 1, UpdatedAt: t0}
	if !tracker.Observe("m1", []proto.Session{switched, second}, assistantOnly) {
		t.Fatal("session addition must wake")
	}
	// Duplicate ID for chat-1 while dropping chat-2 must still detect chat-2 removal.
	if !tracker.Observe("m1", []proto.Session{switched, switched}, assistantOnly) {
		t.Fatal("removal masked by duplicate session ID must still wake")
	}
	// Simultaneous removal of chat-1 and addition of chat-3 must wake.
	third := proto.Session{MachineID: "m1", SessionID: "chat-3", Assistant: true, Status: proto.StatusIdle, Rev: 0, UpdatedAt: t0}
	if !tracker.Observe("m1", []proto.Session{third}, assistantOnly) {
		t.Fatal("session swap must wake")
	}
	// Rev == 0 with UpdatedAt change must wake.
	thirdMoved := third
	thirdMoved.UpdatedAt = t0.Add(-time.Second)
	if !tracker.Observe("m1", []proto.Session{thirdMoved}, assistantOnly) {
		t.Fatal("rev == 0 UpdatedAt change must wake")
	}
	// Emptying machine list wakes once and then stays quiet.
	if !tracker.Observe("m1", nil, assistantOnly) {
		t.Fatal("emptying machine list must wake")
	}
	if tracker.Observe("m1", nil, assistantOnly) {
		t.Fatal("repeated empty list must not wake")
	}
}

func TestSessionWakeTrackerForgetAndRetainMachines(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	var tracker SessionWakeTracker
	if tracker.HasMachines() {
		t.Fatal("empty tracker reported HasMachines")
	}

	sA := proto.Session{MachineID: "m-online", SessionID: "c1", Assistant: true, Status: proto.StatusIdle, Rev: 1, UpdatedAt: t0}
	sB := proto.Session{MachineID: "m-offline", SessionID: "c2", Assistant: true, Status: proto.StatusOffline, Rev: 2, UpdatedAt: t0}
	sC := proto.Session{MachineID: "m-removed", SessionID: "c3", Assistant: true, Status: proto.StatusIdle, Rev: 3, UpdatedAt: t0}
	tracker.Observe("m-online", []proto.Session{sA}, assistantOnly)
	tracker.Observe("m-offline", []proto.Session{sB}, assistantOnly)
	tracker.Observe("m-removed", []proto.Session{sC}, assistantOnly)

	if !tracker.HasMachines() || !tracker.HasMachine("m-online") || !tracker.HasMachine("m-offline") || !tracker.HasMachine("m-removed") {
		t.Fatal("expected all three machines tracked")
	}

	tracker.RetainMachines(func(m string) bool {
		return m == "m-online" || m == "m-offline"
	})
	if tracker.HasMachine("m-removed") {
		t.Fatal("RetainMachines did not drop removed machine")
	}
	if !tracker.HasMachine("m-online") || !tracker.HasMachine("m-offline") {
		t.Fatal("RetainMachines dropped retained machine")
	}
	if tracker.Observe("m-offline", []proto.Session{sB}, assistantOnly) {
		t.Fatal("retained offline machine unexpectedly woke on unchanged list")
	}
	if !tracker.Observe("m-removed", []proto.Session{sC}, assistantOnly) {
		t.Fatal("pruned machine must wake when re-observed")
	}

	tracker.Forget("m-removed")
	if tracker.HasMachine("m-removed") {
		t.Fatal("Forget did not remove machine")
	}
}

func TestSessionWakeTrackerZeroAllocsOnSteadyState(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	var tracker SessionWakeTracker
	list := make([]proto.Session, 32)
	for i := range list {
		list[i] = proto.Session{
			MachineID: "m1",
			SessionID: "chat-" + string(rune('a'+i%26)) + string(rune('0'+i/26)),
			Assistant: true,
			Status:    proto.StatusIdle,
			Rev:       int64(100 + i),
			UpdatedAt: t0,
		}
	}
	if !tracker.Observe("m1", list, assistantOnly) {
		t.Fatal("initial observe must wake")
	}
	allocs := testing.AllocsPerRun(50, func() {
		if tracker.Observe("m1", list, assistantOnly) {
			t.Fatal("steady state list woke")
		}
	})
	if allocs != 0 {
		t.Fatalf("steady state Observe allocs = %v, want 0", allocs)
	}
}

func BenchmarkSessionWakeTrackerUnchangedList(b *testing.B) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	var tracker SessionWakeTracker
	list := make([]proto.Session, 64)
	for i := range list {
		list[i] = proto.Session{
			MachineID: "m1",
			SessionID: "chat-" + string(rune('a'+i%26)) + string(rune('0'+i/26)),
			Assistant: i%2 == 0,
			PaneID:    "",
			Status:    proto.StatusWorking,
			Rev:       int64(100 + i),
			UpdatedAt: t0,
		}
		if i%2 == 1 {
			list[i].PaneID = "w1:p1"
		}
	}
	tracker.Observe("m1", list, assistantOnly)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if tracker.Observe("m1", list, assistantOnly) {
			b.Fatal("unexpected wake")
		}
	}
}
