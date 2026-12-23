//go:build !assistant_shard || assistant_models

package leaderdown_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/leaderdown"
	"github.com/nwverse/persona/server/internal/proto"
)

const agyQuotaFailure = "⚠ RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 2h30m."

func limitOfTurn(sess proto.Session) proto.Session { return leaderdown.LimitOfTurn(sess) }

func checkAgyQuotaClassification(t *testing.T, at time.Time) {
	got := limitOfTurn(proto.Session{TurnError: agyQuotaFailure, UpdatedAt: at})
	if got.TurnErrorKind != proto.TurnErrorUsageLimit || got.TurnErrorResetsAt == nil || !got.TurnErrorResetsAt.Equal(at.Add(2*time.Hour+30*time.Minute)) {
		t.Fatalf("agy quota was not decorated: %+v", got)
	}
}

func TestLimitFallbackAgyQuotaClassification(t *testing.T) {
	at := time.Now().Add(-time.Minute)
	checkAgyQuotaClassification(t, at)
}
