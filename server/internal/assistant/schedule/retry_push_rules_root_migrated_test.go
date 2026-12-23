package schedule_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/limitwait"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
)

// Without a stand-in, the retry goes a minute or so after the reset, and from now when the reset is already past.
func TestLimitRetryWait(t *testing.T) {
	var c schedule.Component
	now := time.Now()
	for _, reset := range []time.Time{now.Add(2 * time.Hour), now.Add(-time.Hour)} {
		d := c.LimitRetryWait(reset, now)
		from := max(reset.Sub(now), 0)
		if d < from+limitwait.LimitContinueAfter || d >= from+limitwait.LimitContinueAfter+limitwait.LimitContinueSpread {
			t.Errorf("reset %v from now: waits %v", reset.Sub(now), d)
		}
	}
}

// Built-in default morning/evening briefings still push every run.
func TestDefaultRoutinesPushEveryRun(t *testing.T) {
	for _, def := range schedule.TasksFrom(schedule.DefaultRoutines("zh-Hans"), nil) {
		if def.Push != schedule.PushEvery {
			t.Fatalf("default routine %s push = %q, want %q", def.ID, def.Push, schedule.PushEvery)
		}
	}
}
