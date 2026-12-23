package assistantrecovery

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// neutralFailure is a plain failure text that matches none of the retry / refusal / route / quota predicates, so the
// scheduler-defer decision is driven solely by the error-kind markers.
const neutralFailure = "the runner ended with an unclassified outcome"

// TestDeferSchedulerUsesModelServiceKind pins the third term of the scheduler-defer predicate to the structured
// model-service marker. The "record" marker is the Claude transcript's own classification and must not stand in for
// it: swapping the two made a record-only turn take the durable-scheduler early return instead of the bounded
// recovery chain (ma-review finding on PR #34554).
func TestDeferSchedulerUsesModelServiceKind(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	classify := func(kinds ...string) Verdict {
		// strict=false makes the outer gate true on !strict alone; every other input is neutral so the kind term
		// is the only thing that can open the defer branch.
		return ClassifyFailure(true, false, false, false, false, false, "claude",
			neutralFailure, "", time.Time{}, now, AnsweredRecently, kinds)
	}

	if !classify(ModelServiceFailure).DeferScheduler() {
		t.Fatal("kinds=[model-service] must defer ordinary service failures to the scheduler")
	}
	if !classify(proto.TurnErrorTransient).DeferScheduler() {
		t.Fatal("kinds[0]=TurnErrorTransient must still defer via the transient-kind term")
	}

	recordOnly := [][]string{
		{RecordKind},
		{"", RecordKind}, // the exact ma-review counterexample: a non-strict Claude turn
		{proto.TurnErrorUsageLimit, RecordKind},
	}
	for _, kinds := range recordOnly {
		if classify(kinds...).DeferScheduler() {
			t.Fatalf("kinds=%q must not defer on the record marker alone; only the model-service marker opens that term", kinds)
		}
	}
}

// TestKindMarkerValues guard the wire literals the node root and Codex notify code produce.
func TestKindMarkerValues(t *testing.T) {
	if RecordKind != "record" {
		t.Fatalf("RecordKind = %q, want \"record\"", RecordKind)
	}
	if ModelServiceFailure != "model-service" {
		t.Fatalf("ModelServiceFailure = %q, want \"model-service\"", ModelServiceFailure)
	}
}

func TestOrdinaryQuotaDefersWithoutLocalRetryOrCatalogSwitch(t *testing.T) {
	const gateway = "API Error: Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at 13:00 UTC (in 60m)"
	for _, tc := range []struct {
		result, kind string
	}{
		{gateway, proto.TurnErrorTransient},
		{gateway, ""},
		{"API Error: 429 Too many requests", proto.TurnErrorTransient},
		{"Usage limit reached", proto.TurnErrorUsageLimit},
	} {
		v := ClassifyFailure(true, false, false, false, false, false, "claude", tc.result, "", time.Time{}, time.Now(), AnsweredRecently, []string{tc.kind, RecordKind})
		if !v.DeferScheduler() && !v.Stop() || v.Ordinary() {
			t.Errorf("unexpected automatic recovery for %q (%s): %+v", tc.result, tc.kind, v)
		}
	}
}
