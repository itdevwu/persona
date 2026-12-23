package cardpolicy_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInternalOutboundResolutionCannotReplaceOwnerConsent(t *testing.T) {
	allow := true
	ix := proto.Interaction{ToolName: "agent_send", ExpiresAt: time.Now().Add(time.Minute)}
	for _, tc := range []struct {
		name string
		r    proto.Resolution
		want bool
	}{
		{"owner", proto.Resolution{Allow: &allow}, true},
		{"supervisor", proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant}, true},
		{"default", proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByDefault}, false},
		{"late", proto.Resolution{Allow: &allow, Late: true}, false},
		{"cancelled", proto.Resolution{Allow: &allow, Cancel: true}, false},
		{"remembered", proto.Resolution{Allow: &allow, Remembered: true}, false},
		{"expired", proto.Resolution{Allow: &allow, Dismiss: true, Reason: proto.DismissedExpired}, false},
	} {
		if got := cardpolicy.ValidInternalAnswer(ix, tc.r, time.Now()); got != tc.want {
			t.Fatalf("%s = %t, want %t", tc.name, got, tc.want)
		}
	}
	ix.OwnerProposal = true
	if cardpolicy.ValidInternalAnswer(ix, proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant}, time.Now()) {
		t.Fatal("supervisor replaced consent for an isolated data boundary")
	}
}
