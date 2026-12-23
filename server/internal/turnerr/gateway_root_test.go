//go:build !assistant_shard || assistant_conversation

package turnerr_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/turnerr"
)

// apiErrorTurn keeps the fields the gateway rule reads: the ended turn's error text and kind.
func apiErrorTurn(id, text string) proto.Session {
	return proto.Session{SessionID: id, Status: proto.StatusDone, TurnError: text}
}

func gatewayOrUpstreamTurnFailure(c proto.Session) (string, bool) {
	return turnerr.GatewayOrUpstreamTurnFailure(c)
}

// A context-overflow turn is neither an upstream streak nor a gateway/upstream failure to count.
func TestContextTooLongIsNotUpstreamTurnFailure(t *testing.T) {
	for _, text := range []string{
		"Prompt is too long",
		"prompt length 1202961 exceeds max length 1040384",
		"context_length_exceeded",
	} {
		c := apiErrorTurn("s1", text)
		if _, ok := gatewayOrUpstreamTurnFailure(c); ok {
			t.Errorf("gatewayOrUpstreamTurnFailure(%q) = true, want false", text)
		}
	}
}
