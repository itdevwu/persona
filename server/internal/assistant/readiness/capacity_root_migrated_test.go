package readiness_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/readiness"
	"github.com/nwverse/persona/server/internal/proto"
)

// A temporary capacity shortage never blocks readiness or locks the composer.
func TestCapacityUnavailableDoesNotBlockReadiness(t *testing.T) {
	if readiness.Blocks(readiness.ReadinessStep{State: readiness.StepProblem, Code: proto.TurnErrorCapacityUnavailable}) {
		t.Fatal("capacity_unavailable must not block readiness or lock composer")
	}
}
