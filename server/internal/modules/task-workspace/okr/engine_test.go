package okr

import (
	"errors"
	"math"
	"testing"
	"time"
)

var testTime = time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)

func floatPtr(v float64) *float64 { return &v }

func orderPtr(v uint64) *uint64 { return &v }

func testSpec() MetricSpec {
	return MetricSpec{
		ID:                "metric-lines",
		DirectionID:       "direction-1",
		Title:             "Production lines",
		Unit:              "lines",
		Direction:         LowerIsBetter,
		Baseline:          floatPtr(100),
		Target:            floatPtr(80),
		DefinitionVersion: "v1",
	}
}

func testSeries() MetricSeries {
	return MetricSeries{
		ID:             "series-a",
		MetricID:       "metric-lines",
		EnvFingerprint: "env-a",
		Role:           SeriesPrimary,
	}
}

func testObservation(id string, value float64, order uint64) Observation {
	return Observation{
		ID:             ObservationID(id),
		SeriesID:       "series-a",
		Value:          value,
		MeasuredAt:     testTime.Add(time.Duration(order) * time.Minute),
		EnvFingerprint: "env-a",
		MainlineOrder:  orderPtr(order),
		Quality:        QualityVerified,
		IdempotencyKey: "event-" + id,
	}
}

func selfChange(id string, order uint64) Change {
	return Change{
		ID:          ChangeID("change-" + id),
		State:       StateVerifiedSelf,
		DirectionID: "direction-1",
		Order:       order,
		SourceRefs:  []string{"pr-" + id},
	}
}

func externalChange(id string, order uint64) Change {
	return Change{
		ID:         ChangeID("change-" + id),
		State:      StateVerifiedExternal,
		Order:      order,
		SourceRefs: []string{"external-" + id},
	}
}

func reconcileOrFail(t *testing.T, spec MetricSpec, series MetricSeries, observations []Observation, changes []Change) Result {
	t.Helper()
	result, err := Reconcile(spec, series, observations, changes)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if !result.Conserves() {
		t.Fatalf("conservation failed: baseline=%v self=%v external=%v unverified=%v current=%v",
			result.Baseline, result.VerifiedSelf, result.VerifiedExternal, result.Unverified, result.Current)
	}
	return result
}

func requireFloat(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9*math.Max(1, math.Abs(want)) {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
}

func requireEntryState(t *testing.T, entry AttributionEntry, want AttributionState) {
	t.Helper()
	if entry.State != want {
		t.Fatalf("entry %s->%s state = %q, want %q (delta %v)", entry.FromObsID, entry.ToObsID, entry.State, want, entry.Delta)
	}
}

func TestReconcileConservesAndSeparatesProgressFromChangeRate(t *testing.T) {
	spec := testSpec()
	spec.BudgetLimit = floatPtr(95)
	observations := []Observation{
		testObservation("baseline", 100, 100),
		testObservation("after-a", 90, 101),
	}
	result := reconcileOrFail(t, spec, testSeries(), observations, []Change{selfChange("a", 101)})

	if len(result.Entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(result.Entries))
	}
	requireEntryState(t, result.Entries[0], StateVerifiedSelf)
	requireFloat(t, "delta", result.Entries[0].Delta, -10)
	requireFloat(t, "baseline", result.Baseline, 100)
	requireFloat(t, "current", result.Current, 90)
	requireFloat(t, "net", result.NetChange, -10)
	requireFloat(t, "self", result.VerifiedSelf, -10)
	requireFloat(t, "external", result.VerifiedExternal, 0)
	requireFloat(t, "unverified", result.Unverified, 0)
	requireFloat(t, "progress", *result.ProgressRatio, 0.5)
	requireFloat(t, "change rate", *result.ChangeRate, -0.1)
	if result.TargetStatus != TargetNotAchieved {
		t.Fatalf("target status = %q, want %q", result.TargetStatus, TargetNotAchieved)
	}
	if result.BudgetStatus != BudgetWithin {
		t.Fatalf("budget status = %q, want %q", result.BudgetStatus, BudgetWithin)
	}
	if result.MeasurementTrust != MeasurementTrusted {
		t.Fatalf("measurement trust = %q, want trusted", result.MeasurementTrust)
	}
	if result.ChangeSignificance != SignificanceConfirmedChange {
		t.Fatalf("significance = %q, want confirmed change", result.ChangeSignificance)
	}
	if result.AttributionStatus != AttributionSelf {
		t.Fatalf("attribution status = %q, want self", result.AttributionStatus)
	}
	if result.BaselineObservationID != "baseline" || result.CurrentObservationID != "after-a" {
		t.Fatalf("observation anchors = %q -> %q", result.BaselineObservationID, result.CurrentObservationID)
	}
}

// TestBranchReferenceMismatchCannotManufactureExternalRegression is the section 6.2 counterexample. PR A's branch
// estimate is -20 and PR B's is -5, while mainline measured 100 -> 80 -> 90. The +10 on B must not be turned into a
// fictitious +15 external regression; because B's branch reference disagrees with its actual mainline interval, the
// measured +10 stays unverified.
func TestBranchReferenceMismatchCannotManufactureExternalRegression(t *testing.T) {
	spec := testSpec()
	baseline := testObservation("baseline", 100, 100)
	a := testObservation("a", 80, 101)
	a.BranchRefDelta = floatPtr(-20)
	b := testObservation("b", 90, 102)
	b.BranchRefDelta = floatPtr(-5)

	result := reconcileOrFail(t, spec, testSeries(), []Observation{baseline, a, b}, []Change{
		selfChange("a", 101), selfChange("b", 102),
	})

	if len(result.Entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(result.Entries))
	}
	requireEntryState(t, result.Entries[0], StateVerifiedSelf)
	requireEntryState(t, result.Entries[1], StateUnverified)
	requireFloat(t, "A actual delta", result.Entries[0].Delta, -20)
	requireFloat(t, "B actual delta", result.Entries[1].Delta, 10)
	requireFloat(t, "self", result.VerifiedSelf, -20)
	requireFloat(t, "external", result.VerifiedExternal, 0)
	requireFloat(t, "unverified", result.Unverified, 10)
	requireFloat(t, "net", result.NetChange, -10)
	if result.AttributionStatus != AttributionUnverified {
		t.Fatalf("attribution = %q, want unverified", result.AttributionStatus)
	}
	for _, entry := range result.Entries {
		if entry.State == StateVerifiedExternal {
			t.Fatalf("fabricated external entry: %+v", entry)
		}
	}
	foundConflict := false
	for _, breakpoint := range result.Breakpoints {
		if breakpoint.Reason == BreakpointBranchReferenceConflict {
			foundConflict = true
		}
	}
	if !foundConflict {
		t.Fatalf("missing branch-reference conflict breakpoint: %+v", result.Breakpoints)
	}
}

func TestConcurrentMergesAndOutOfOrderReportsSettleByMainlineOrder(t *testing.T) {
	spec := testSpec()
	baseline := testObservation("baseline", 100, 100)
	a := testObservation("a", 80, 101)
	b := testObservation("b", 90, 102)
	changes := []Change{selfChange("b", 102), selfChange("a", 101)}

	result := reconcileOrFail(t, spec, testSeries(), []Observation{b, baseline, a}, changes)
	if len(result.Entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(result.Entries))
	}
	if result.Entries[0].FromObsID != "baseline" || result.Entries[0].ToObsID != "a" {
		t.Fatalf("first interval = %s -> %s, want baseline -> a", result.Entries[0].FromObsID, result.Entries[0].ToObsID)
	}
	if result.Entries[1].FromObsID != "a" || result.Entries[1].ToObsID != "b" {
		t.Fatalf("second interval = %s -> %s, want a -> b", result.Entries[1].FromObsID, result.Entries[1].ToObsID)
	}
	requireFloat(t, "self", result.VerifiedSelf, -10)
	requireFloat(t, "unverified", result.Unverified, 0)
	if result.AttributionStatus != AttributionSelf {
		t.Fatalf("attribution = %q, want self", result.AttributionStatus)
	}

	// Before A's measurement arrives, the 100 -> 90 interval spans an unobserved landing. It cannot claim either PR.
	partial := reconcileOrFail(t, spec, testSeries(), []Observation{baseline, b}, changes)
	if len(partial.Entries) != 1 {
		t.Fatalf("partial entries = %d, want 1", len(partial.Entries))
	}
	requireEntryState(t, partial.Entries[0], StateUnverified)
	requireFloat(t, "partial self", partial.VerifiedSelf, 0)
	requireFloat(t, "partial unverified", partial.Unverified, -10)
	foundGap := false
	for _, breakpoint := range partial.Breakpoints {
		if breakpoint.Reason == BreakpointMissingIntermediate {
			foundGap = true
		}
	}
	if !foundGap {
		t.Fatalf("missing intermediate breakpoint not recorded: %+v", partial.Breakpoints)
	}
}

func TestIdempotencyKeyDeduplicatesAndRejectsContentConflict(t *testing.T) {
	spec := testSpec()
	baseline := testObservation("baseline", 100, 100)
	a := testObservation("a", 90, 101)

	duplicate := a
	duplicate.ID = "retry-with-a-new-id"
	result := reconcileOrFail(t, spec, testSeries(), []Observation{baseline, a, duplicate}, nil)
	if len(result.Entries) != 1 || result.CurrentObservationID != "a" {
		t.Fatalf("duplicate was counted twice: entries=%d current=%q", len(result.Entries), result.CurrentObservationID)
	}

	conflicting := a
	conflicting.Value = 91
	_, err := Reconcile(spec, testSeries(), []Observation{baseline, a, conflicting}, nil)
	if !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("same key different content error = %v, want ErrIdempotencyConflict", err)
	}

	sameIDDifferentEvent := a
	sameIDDifferentEvent.IdempotencyKey = "another-event"
	sameIDDifferentEvent.Value = 92
	_, err = Reconcile(spec, testSeries(), []Observation{baseline, a, sameIDDifferentEvent}, nil)
	if !errors.Is(err, ErrObservationConflict) {
		t.Fatalf("same id different content error = %v, want ErrObservationConflict", err)
	}
}

func TestRevertAppendsActualReverseEntryAndLinksOriginal(t *testing.T) {
	spec := testSpec()
	observations := []Observation{
		testObservation("baseline", 100, 100),
		testObservation("a", 80, 101),
		testObservation("revert", 90, 102),
	}
	revert := selfChange("revert", 102)
	revert.RevertsChangeID = "change-a"

	result := reconcileOrFail(t, spec, testSeries(), observations, []Change{
		selfChange("a", 101), revert,
	})
	if len(result.Entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(result.Entries))
	}
	requireFloat(t, "original delta", result.Entries[0].Delta, -20)
	requireFloat(t, "revert actual delta", result.Entries[1].Delta, 10)
	if result.Entries[1].RevertsEntryID != result.Entries[0].ID {
		t.Fatalf("revert link = %q, want %q", result.Entries[1].RevertsEntryID, result.Entries[0].ID)
	}
	if len(result.Entries[1].RevertsChangeIDs) != 1 || result.Entries[1].RevertsChangeIDs[0] != "change-a" {
		t.Fatalf("revert change refs = %v, want [change-a]", result.Entries[1].RevertsChangeIDs)
	}
	requireFloat(t, "self net", result.VerifiedSelf, -10)
	requireFloat(t, "unverified", result.Unverified, 0)
}

func TestMixedAndIndivisibleIntervalsStayUnverified(t *testing.T) {
	spec := testSpec()
	baseline := testObservation("baseline", 100, 100)
	final := testObservation("final", 90, 102)

	mixed := reconcileOrFail(t, spec, testSeries(), []Observation{baseline, final}, []Change{
		selfChange("a", 101), externalChange("b", 102),
	})
	requireFloat(t, "mixed self", mixed.VerifiedSelf, 0)
	requireFloat(t, "mixed external", mixed.VerifiedExternal, 0)
	requireFloat(t, "mixed unverified", mixed.Unverified, -10)
	requireEntryState(t, mixed.Entries[0], StateUnverified)

	crossDirection := selfChange("shared", 101)
	crossDirection.Indivisible = true
	finalAtOne := testObservation("final-one", 90, 101)
	indivisible := reconcileOrFail(t, spec, testSeries(), []Observation{baseline, finalAtOne}, []Change{crossDirection})
	requireEntryState(t, indivisible.Entries[0], StateUnverified)
	requireFloat(t, "indivisible external", indivisible.VerifiedExternal, 0)
	requireFloat(t, "indivisible unverified", indivisible.Unverified, -10)
	if len(indivisible.Entries[0].SourceRefs) != 1 || indivisible.Entries[0].SourceRefs[0] != "pr-shared" {
		t.Fatalf("source refs were lost: %v", indivisible.Entries[0].SourceRefs)
	}
}

func TestMissingSamplesMarksBreakpointWithoutZeroFill(t *testing.T) {
	spec := testSpec()
	baseline := testObservation("baseline", 100, 100)
	current := testObservation("current", 90, 101)
	current.MissingBefore = true

	result := reconcileOrFail(t, spec, testSeries(), []Observation{baseline, current}, []Change{selfChange("a", 101)})
	if len(result.Entries) != 1 {
		t.Fatalf("entries = %d, want one real adjacent interval", len(result.Entries))
	}
	requireEntryState(t, result.Entries[0], StateUnverified)
	requireFloat(t, "unverified", result.Unverified, -10)
	for _, entry := range result.Entries {
		if entry.Delta == 0 && entry.FromObsID != entry.ToObsID {
			t.Fatalf("unexpected zero-filled interval: %+v", entry)
		}
	}
	found := false
	for _, breakpoint := range result.Breakpoints {
		if breakpoint.Reason == BreakpointMissingSamples {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing-sample breakpoint not recorded: %+v", result.Breakpoints)
	}

	cadenceSeries := testSeries()
	cadenceSeries.ExpectedCadence = time.Hour
	late := testObservation("late", 90, 101)
	late.MeasuredAt = baseline.MeasuredAt.Add(3 * time.Hour)
	byCadence := reconcileOrFail(t, spec, cadenceSeries, []Observation{baseline, late}, []Change{selfChange("a", 101)})
	requireEntryState(t, byCadence.Entries[0], StateUnverified)
	found = false
	for _, breakpoint := range byCadence.Breakpoints {
		if breakpoint.Reason == BreakpointMissingSamples {
			found = true
		}
	}
	if !found {
		t.Fatalf("cadence gap not recorded: %+v", byCadence.Breakpoints)
	}
}

func TestNoiseObservingJitterPendingAndConfirmed(t *testing.T) {
	newObs := func(id string, value float64, order uint64, samples int) Observation {
		obs := testObservation(id, value, order)
		obs.SampleCount = samples
		return obs
	}

	t.Run("insufficient samples is observing", func(t *testing.T) {
		spec := testSpec()
		spec.NoisePolicy = NoisePolicy{AbsoluteThreshold: 30, MinSampleCount: 10, ConfirmationWindows: 2}
		result := reconcileOrFail(t, spec, testSeries(), []Observation{
			newObs("baseline", 100, 100, 10), newObs("current", 140, 101, 5),
		}, nil)
		if result.ChangeSignificance != SignificanceObserving {
			t.Fatalf("significance = %q, want observing", result.ChangeSignificance)
		}
	})

	t.Run("inside band is normal jitter", func(t *testing.T) {
		spec := testSpec()
		spec.NoisePolicy = NoisePolicy{AbsoluteThreshold: 30, MinSampleCount: 10, ConfirmationWindows: 2}
		result := reconcileOrFail(t, spec, testSeries(), []Observation{
			newObs("baseline", 100, 100, 10), newObs("current", 110, 101, 10),
		}, nil)
		if result.ChangeSignificance != SignificanceNormalJitter {
			t.Fatalf("significance = %q, want normal jitter", result.ChangeSignificance)
		}
		if result.Noise.ExceedsBand {
			t.Fatalf("10 ms movement exceeded a 30 ms band")
		}
	})

	t.Run("one window beyond band is pending retest", func(t *testing.T) {
		spec := testSpec()
		spec.NoisePolicy = NoisePolicy{AbsoluteThreshold: 30, MinSampleCount: 10, ConfirmationWindows: 2}
		result := reconcileOrFail(t, spec, testSeries(), []Observation{
			newObs("baseline", 100, 100, 10), newObs("current", 140, 101, 10),
		}, nil)
		if result.ChangeSignificance != SignificancePendingRetest {
			t.Fatalf("significance = %q, want pending retest", result.ChangeSignificance)
		}
		if result.Noise.ConsecutiveWindows != 1 || result.Noise.RequiredWindows != 2 {
			t.Fatalf("windows = %d/%d, want 1/2", result.Noise.ConsecutiveWindows, result.Noise.RequiredWindows)
		}
	})

	t.Run("two consecutive valid windows confirm change", func(t *testing.T) {
		spec := testSpec()
		spec.NoisePolicy = NoisePolicy{AbsoluteThreshold: 30, MinSampleCount: 10, ConfirmationWindows: 2}
		result := reconcileOrFail(t, spec, testSeries(), []Observation{
			newObs("baseline", 100, 100, 10),
			newObs("first", 140, 101, 10),
			newObs("second", 142, 102, 10),
		}, nil)
		if result.ChangeSignificance != SignificanceConfirmedChange {
			t.Fatalf("significance = %q, want confirmed change", result.ChangeSignificance)
		}
		if result.Noise.ConsecutiveWindows != 2 {
			t.Fatalf("consecutive windows = %d, want 2", result.Noise.ConsecutiveWindows)
		}
	})

	t.Run("insufficient previous window breaks confirmation streak", func(t *testing.T) {
		spec := testSpec()
		spec.NoisePolicy = NoisePolicy{AbsoluteThreshold: 30, MinSampleCount: 10, ConfirmationWindows: 2}
		result := reconcileOrFail(t, spec, testSeries(), []Observation{
			newObs("baseline", 100, 100, 10),
			newObs("first", 140, 101, 5),
			newObs("second", 142, 102, 10),
		}, nil)
		if result.ChangeSignificance != SignificancePendingRetest {
			t.Fatalf("significance = %q, want pending retest", result.ChangeSignificance)
		}
		if result.Noise.ConsecutiveWindows != 1 {
			t.Fatalf("consecutive windows = %d, want 1", result.Noise.ConsecutiveWindows)
		}
	})
}

func TestEnvironmentFingerprintIsolation(t *testing.T) {
	spec := testSpec()
	spec.NoisePolicy = NoisePolicy{AbsoluteThreshold: 30, MinSampleCount: 10, ConfirmationWindows: 2}
	baseline := testObservation("baseline", 100, 100)
	current := testObservation("current", 140, 101)
	current.SampleCount = 10
	other := testObservation("other-env", 999, 102)
	other.EnvFingerprint = "env-b"
	other.SeriesID = "series-b"

	result := reconcileOrFail(t, spec, testSeries(), []Observation{baseline, current, other}, nil)
	requireFloat(t, "current", result.Current, 140)
	requireFloat(t, "unverified", result.Unverified, 40)
	if len(result.Isolated) != 1 || len(result.Isolated[0].ObservationIDs) != 1 || result.Isolated[0].ObservationIDs[0] != "other-env" {
		t.Fatalf("isolated groups = %+v, want other-env alone", result.Isolated)
	}
	if result.ChangeSignificance != SignificancePendingRetest {
		t.Fatalf("other environment counted as a confirmation window: %q", result.ChangeSignificance)
	}
}

func TestBudgetIsIndependentFromAttribution(t *testing.T) {
	t.Run("unverified over-budget regression still exceeds budget", func(t *testing.T) {
		spec := testSpec()
		spec.BudgetLimit = floatPtr(180)
		result := reconcileOrFail(t, spec, testSeries(), []Observation{
			testObservation("baseline", 100, 100),
			testObservation("current", 188, 101),
		}, nil)
		if result.BudgetStatus != BudgetExceeded {
			t.Fatalf("budget = %q, want exceeded", result.BudgetStatus)
		}
		if result.AttributionStatus != AttributionUnverified {
			t.Fatalf("attribution = %q, want unverified", result.AttributionStatus)
		}
		requireFloat(t, "unverified", result.Unverified, 88)
	})

	t.Run("external movement within budget is not a budget violation", func(t *testing.T) {
		spec := testSpec()
		spec.Baseline = floatPtr(1000)
		spec.BudgetLimit = floatPtr(1000)
		result := reconcileOrFail(t, spec, testSeries(), []Observation{
			testObservation("baseline", 1000, 100),
			testObservation("current", 870, 101),
		}, []Change{externalChange("other", 101)})
		if result.BudgetStatus != BudgetWithin {
			t.Fatalf("budget = %q, want within", result.BudgetStatus)
		}
		if result.VerifiedExternal != -130 || result.VerifiedSelf != 0 {
			t.Fatalf("external=%v self=%v, want -130 and 0", result.VerifiedExternal, result.VerifiedSelf)
		}
		if result.AttributionStatus != AttributionExternal {
			t.Fatalf("attribution = %q, want external", result.AttributionStatus)
		}
	})
}

func TestRatioDefinitionMigrationDoesNotBecomeFakeRegression(t *testing.T) {
	ratioSpec := func() MetricSpec {
		spec := testSpec()
		spec.Baseline = floatPtr(0.10)
		spec.Target = floatPtr(0.05)
		spec.RatioScope = &RatioScope{NumeratorID: "converted", DenominatorID: "sessions-all", PopulationID: "all-workspaces"}
		return spec
	}
	ratioObs := func(id string, value float64, order uint64, denominatorID DenominatorID, populationID PopulationID, denominator float64) Observation {
		obs := testObservation(id, value, order)
		obs.Ratio = &RatioSnapshot{Numerator: value * denominator, Denominator: denominator, DenominatorID: denominatorID, PopulationID: populationID}
		return obs
	}

	for _, tc := range []struct {
		name          string
		denominatorID DenominatorID
		populationID  PopulationID
	}{
		{name: "denominator definition", denominatorID: "sessions-eligible", populationID: "all-workspaces"},
		{name: "population scope", denominatorID: "sessions-all", populationID: "paid-workspaces"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := ratioSpec()
			baseline := ratioObs("baseline", 0.10, 100, "sessions-all", "all-workspaces", 1000)
			current := ratioObs("current", 0.08, 101, tc.denominatorID, tc.populationID, 1000)
			result := reconcileOrFail(t, spec, testSeries(), []Observation{baseline, current}, nil)

			if result.Migration == nil {
				t.Fatalf("missing definition migration")
			}
			if len(result.Entries) != 0 {
				t.Fatalf("entries across a definition change = %d, want 0", len(result.Entries))
			}
			requireFloat(t, "current trusted", result.Current, 0.10)
			requireFloat(t, "net", result.NetChange, 0)
			if result.MeasurementTrust != MeasurementDefinitionChanged {
				t.Fatalf("measurement trust = %q, want definition changed", result.MeasurementTrust)
			}
			if result.TargetStatus != TargetIncomparable || result.ProgressRatio != nil {
				t.Fatalf("target=%q progress=%v, want incomparable and nil", result.TargetStatus, result.ProgressRatio)
			}
			if result.BudgetStatus != BudgetNotConfigured {
				t.Fatalf("budget = %q, want not configured", result.BudgetStatus)
			}
		})
	}

	t.Run("ordinary denominator count change is not a definition migration", func(t *testing.T) {
		spec := ratioSpec()
		baseline := ratioObs("baseline", 0.10, 100, "sessions-all", "all-workspaces", 1000)
		current := ratioObs("current", 0.12, 101, "sessions-all", "all-workspaces", 1200)
		result := reconcileOrFail(t, spec, testSeries(), []Observation{baseline, current}, nil)
		if result.Migration != nil {
			t.Fatalf("numeric denominator fluctuation was treated as migration: %+v", result.Migration)
		}
		if len(result.Entries) != 1 {
			t.Fatalf("entries = %d, want 1", len(result.Entries))
		}
		requireFloat(t, "current", result.Current, 0.12)
	})
}

func TestTargetSpecialCases(t *testing.T) {
	t.Run("target equals baseline has no misleading progress ratio", func(t *testing.T) {
		spec := testSpec()
		spec.Target = floatPtr(100)
		result := reconcileOrFail(t, spec, testSeries(), []Observation{
			testObservation("baseline", 100, 100),
			testObservation("current", 90, 101),
		}, nil)
		if result.ProgressRatio != nil {
			t.Fatalf("progress = %v, want nil for a zero target denominator", *result.ProgressRatio)
		}
		if result.TargetStatus != TargetAchieved {
			t.Fatalf("target = %q, want achieved at 90 <= 100", result.TargetStatus)
		}
		if result.ChangeRate == nil {
			t.Fatalf("change rate should still be available")
		}
	})

	t.Run("observation-only metric still has an actual change rate", func(t *testing.T) {
		spec := testSpec()
		spec.Target = nil
		result := reconcileOrFail(t, spec, testSeries(), []Observation{
			testObservation("baseline", 100, 100),
			testObservation("current", 110, 101),
		}, nil)
		if result.TargetStatus != TargetNotConfigured || result.ProgressRatio != nil {
			t.Fatalf("target=%q progress=%v, want not configured and nil", result.TargetStatus, result.ProgressRatio)
		}
		if result.ChangeRate == nil || *result.ChangeRate != 0.1 {
			t.Fatalf("change rate = %v, want 0.1", result.ChangeRate)
		}
	})

	t.Run("missing baseline is not zero", func(t *testing.T) {
		spec := testSpec()
		spec.Baseline = nil
		result := reconcileOrFail(t, spec, testSeries(), nil, nil)
		if result.TargetStatus != TargetNoBaseline {
			t.Fatalf("target = %q, want no baseline", result.TargetStatus)
		}
		if result.MeasurementTrust != MeasurementMissing {
			t.Fatalf("measurement = %q, want missing", result.MeasurementTrust)
		}
		if result.ProgressRatio != nil || result.ChangeRate != nil {
			t.Fatalf("ratios must be unavailable without a baseline")
		}
	})
}

func TestQuantileValuesAreNeverAveraged(t *testing.T) {
	spec := testSpec()
	spec.Statistic = "p95"
	result := reconcileOrFail(t, spec, testSeries(), []Observation{
		testObservation("p95-1", 100, 100),
		testObservation("p95-2", 120, 101),
		testObservation("p95-3", 140, 102),
	}, nil)
	requireFloat(t, "current p95", result.Current, 140)
	if result.Current == 120 {
		t.Fatalf("current value is the arithmetic mean of three P95 results; do not average quantiles")
	}
	if len(result.Entries) != 2 {
		t.Fatalf("entries = %d, want 2 measured intervals", len(result.Entries))
	}
}

func TestDefinitionValidation(t *testing.T) {
	cycle := Cycle{
		ID: "cycle-1", DirectionID: "direction-1", TenureID: "tenure-1", Title: "Wave",
		Phase: CyclePhaseTracking, Status: CycleStatusActive,
		PeriodStart: testTime, PeriodEnd: testTime.Add(24 * time.Hour),
	}
	if err := cycle.Validate(); err != nil {
		t.Fatalf("valid cycle: %v", err)
	}
	missingTenure := cycle
	missingTenure.TenureID = ""
	if err := missingTenure.Validate(); err == nil {
		t.Fatalf("cycle without tenure passed validation")
	}
	badPeriod := cycle
	badPeriod.PeriodEnd = badPeriod.PeriodStart
	if err := badPeriod.Validate(); err == nil {
		t.Fatalf("cycle with non-increasing period passed validation")
	}

	spec := testSpec()
	if err := spec.Validate(); err != nil {
		t.Fatalf("valid metric: %v", err)
	}
	invalidNoise := spec
	invalidNoise.NoisePolicy.AbsoluteThreshold = -1
	if err := invalidNoise.Validate(); err == nil {
		t.Fatalf("negative noise threshold passed validation")
	}
	invalidVersion := spec
	invalidVersion.DefinitionVersion = ""
	if err := invalidVersion.Validate(); err == nil {
		t.Fatalf("metric without definition version passed validation")
	}
	invalidValue := testObservation("bad", math.NaN(), 101)
	if err := invalidValue.Validate(); err == nil {
		t.Fatalf("NaN observation passed validation")
	}
	invalidRatio := testObservation("bad-ratio", 0.1, 101)
	invalidRatio.Ratio = &RatioSnapshot{Numerator: 1, Denominator: 0}
	if err := invalidRatio.Validate(); err == nil {
		t.Fatalf("zero ratio denominator passed validation")
	}
}
