package assistant

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Leave unrelated operations unimplemented: an unexpected write, for example
// while an approval owns the conversation, must fail the test.
type boundaryProbe struct {
	EditRuntime
	blocked bool
	retries int
	refusal error
}

func (p *boundaryProbe) EditBlocked(string) bool { return p.blocked }
func (p *boundaryProbe) RetryEdit()              { p.retries++ }
func (p *boundaryProbe) ApplyCodexPick(context.Context, string, string, string) error {
	return p.refusal
}

func TestModeEditWaitsForTheSameIdleConversation(t *testing.T) {
	var s Sessions
	probe := &boundaryProbe{refusal: errors.New("runtime denied the edit")}
	apply := func() (string, error) {
		return s.ApplyAtBoundary(t.Context(), probe, "chat", proto.ModeBypass, "high", true)
	}
	unlock := s.Life().Take("chat")
	kind, err := apply()
	unlock()
	if kind != "queued" || err != nil || probe.retries != 1 {
		t.Fatalf("during recovery: %q, %v, retries %d", kind, err, probe.retries)
	}
	probe.blocked = true
	if kind, err := apply(); kind != "queued" || err != nil || probe.retries != 2 {
		t.Fatalf("during approval: %q, %v, retries %d", kind, err, probe.retries)
	}
	probe.blocked = false
	if kind, err := apply(); kind != "" || !errors.Is(err, probe.refusal) || probe.retries != 2 {
		t.Fatalf("after refusal: %q, %v, retries %d", kind, err, probe.retries)
	}
	if release, ok := s.Life().TryTake("chat"); !ok {
		t.Fatal("refusal left the session locked")
	} else {
		release()
	}
}
