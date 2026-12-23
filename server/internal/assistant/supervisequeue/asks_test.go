package supervisequeue

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestQueuedDecisionNeedsMain(t *testing.T) {
	now := time.Now()
	asked := now.Add(-time.Minute)
	for _, tc := range []struct {
		name string
		live Decision
		want bool
	}{
		{"pending", NewDecision(asked, true, "", false), true},
		{"answered", NewDecision(asked, false, "", false), false},
		{"withdrawn", Decision{}, false},
		{"replaced", NewDecision(now.Add(-time.Second), true, "", false), false},
		{"card posted", NewDecision(asked, true, "card", false), false},
		{"held for briefing", NewDecision(asked, true, "", true), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.live.NeedsMain(asked, now, false); got != tc.want {
				t.Fatalf("NeedsMain = %v, want %v", got, tc.want)
			}
		})
	}
	live := NewDecision(asked, true, "", false)
	if !live.NeedsMain(time.Time{}, now, false) || live.NeedsMain(time.Time{}, asked.Add(-time.Second), false) {
		t.Fatal("legacy escalation did not respect the queue timestamp")
	}
	live = NewDecision(asked, true, "", true)
	if !live.NeedsMain(asked, now, true) {
		t.Fatal("a pending held fallback lost its wake")
	}
}

func TestHeldAsksAtDelivery(t *testing.T) {
	now := time.Now()
	var list HeldAsks
	card := proto.Interaction{ID: "pending", CreatedAt: now, ExpiresAt: now.Add(time.Minute)}
	list.Add(card, 1, true, true, now)
	card.ID = "answered"
	list.Add(card, 0, false, false, now)
	card.ID = "expired"
	list.Add(card, 0, false, true, card.ExpiresAt)
	card.ID, card.CreatedAt = "older", now.Add(-time.Minute)
	list.Add(card, 0, false, true, now)
	got := list.Render(func(id string) string { return id }, func(ix proto.Interaction) string { return ix.ID })
	if len(got) != 2 || got[0].ID != "older" || got[1].ID != "pending" || !got[1].Raised || !got[1].Reminded {
		t.Fatalf("live asks in delivery order: %+v", got)
	}
}
