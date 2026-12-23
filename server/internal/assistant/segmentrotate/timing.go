package segmentrotate

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Timing collects how long each step of a switch took and how big what it carried was, for one log line. It holds
// step names, durations and sizes only, never any of the conversation. The zero value is not used: StartTiming.
type Timing struct {
	last  time.Time
	parts []string
}

// StartTiming starts the first step at now.
func StartTiming(now time.Time) *Timing { return &Timing{last: now} }

// Step ends the current step, called name, at now and starts the next.
func (t *Timing) Step(name string, now time.Time) {
	t.parts = append(t.parts, fmt.Sprintf("%s=%s", name, now.Sub(t.last).Round(time.Millisecond)))
	t.last = now
}

// Size notes a size in bytes.
func (t *Timing) Size(name string, bytes int) {
	t.parts = append(t.parts, fmt.Sprintf("%s=%dB", name, bytes))
}

// Handoff notes how big a handoff is, and apart from it what its summary is still to be written from.
func (t *Timing) Handoff(raw json.RawMessage) {
	input := 0
	if due, owed := summaryOwed(raw); owed {
		if raw, err := json.Marshal(due.input); err == nil {
			input = len(raw)
		}
	}
	t.Size("handoff", len(raw)-input)
	if input > 0 {
		t.Size("summary_input", input)
	}
}

// Line is every step and size noted, in order.
func (t *Timing) Line() string { return strings.Join(t.parts, " ") }
