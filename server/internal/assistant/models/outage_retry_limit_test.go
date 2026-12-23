package models

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestOutageHoldDoesNotAlterAccountExhaustionContinuationLimits(t *testing.T) {
	sess := proto.Session{
		MachineID: "box", SessionID: "s1", Agent: "claude", TurnError: "no other eligible account",
	}
	if AccountPoolRetryAllowed(sess, 0, 0) {
		t.Fatal("default account_exhaustion_max_retries=0 must remain disallowed for coding Agents")
	}
	if !AccountPoolRetryAllowed(sess, 0, 1) || AccountPoolRetryAllowed(sess, 1, 1) {
		t.Fatal("explicit opt-in account_exhaustion_max_retries=1 limit must remain unchanged")
	}
}
