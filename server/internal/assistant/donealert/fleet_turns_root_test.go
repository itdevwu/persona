package donealert_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/donealert"
	"github.com/nwverse/persona/server/internal/proto"
)

// fleetTimings supplies the zero-value root timing default used by the original fixture.
type fleetTimings struct{}

func (fleetTimings) backgroundHold() time.Duration { return donealert.DefaultBackgroundHold }

func TestTurnTrackerSeenBackgroundReply(t *testing.T) {
	start := time.Unix(1000, 0)
	hold := fleetTimings{}.backgroundHold()
	busy := proto.Session{Status: proto.StatusDone, Background: []proto.BackgroundTask{{ID: "b1", Kind: "shell"}}}
	for _, tc := range []struct {
		name                  string
		wokeByTask, finalSeen bool
		want                  donealert.Verdict
	}{
		{"short follow-up", false, false, donealert.FinishPush},
		{"task wake", true, false, donealert.FinishPush},
		{"seen final reply", true, true, donealert.FinishDrop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := donealert.NewTurns()
			tr.Working("k", start)
			// The delayed check is the first snapshot showing the background task.
			gen := tr.Ended("k", start.Add(10*time.Second), false)
			v, _ := tr.Settle("k", gen, busy, true, false, false, start.Add(70*time.Second), hold)
			if v != donealert.FinishHold || !tr.StartOf("k").Equal(start) {
				t.Fatalf("interim verdict %v, start %v", v, tr.StartOf("k"))
			}

			// Only the full turn clears the default one-minute threshold.
			tr.Working("k", start.Add(2*time.Minute))
			gen = tr.Ended("k", start.Add(140*time.Second), false)
			done := proto.Session{Status: proto.StatusDone, WokeByTask: tc.wokeByTask, Background: []proto.BackgroundTask{{Kind: "shell", Daemon: true}}}
			v, took := tr.Settle("k", gen, done, tc.finalSeen, false, false, start.Add(200*time.Second), hold)
			if v != tc.want || took != 140*time.Second || !tr.StartOf("k").IsZero() {
				t.Fatalf("final verdict %v, duration %v, remaining start %v", v, took, tr.StartOf("k"))
			}
		})
	}

	t.Run("archived session", func(t *testing.T) {
		tr := donealert.NewTurns()
		tr.Working("k", start)
		gen := tr.Ended("k", start.Add(10*time.Second), true)
		archived := busy
		archived.Archived = true
		v, _ := tr.Settle("k", gen, archived, true, false, false, start.Add(70*time.Second), hold)
		if v != donealert.FinishDrop || !tr.StartOf("k").IsZero() {
			t.Fatalf("archived verdict %v, remaining start %v", v, tr.StartOf("k"))
		}
	})

	t.Run("expired hold", func(t *testing.T) {
		tr := donealert.NewTurns()
		tr.Working("k", start)
		gen := tr.Ended("k", start.Add(10*time.Second), true)
		v, _ := tr.Settle("k", gen, busy, true, false, false, start.Add(hold+time.Second), hold)
		if v != donealert.FinishDrop || !tr.StartOf("k").IsZero() {
			t.Fatalf("expired verdict %v, remaining start %v", v, tr.StartOf("k"))
		}
	})
}
