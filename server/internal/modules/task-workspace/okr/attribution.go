package okr

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
)

var (
	// ErrIdempotencyConflict means one event key was reused with different content.
	ErrIdempotencyConflict = errors.New("okr: idempotency key reused with different observation content")
	// ErrObservationConflict means one observation ID was reused with different content.
	ErrObservationConflict = errors.New("okr: observation id reused with different content")
	// ErrBaselineConflict means the frozen metric baseline and its named observation disagree.
	ErrBaselineConflict = errors.New("okr: baseline value does not match its observation")
	// ErrBaselineNotFound means a named baseline observation is absent and no frozen baseline value exists.
	ErrBaselineNotFound = errors.New("okr: baseline observation not found")
	// ErrAmbiguousOrder means observations without a complete mainline order also lack usable measurement times.
	ErrAmbiguousOrder = errors.New("okr: observations need either a complete mainline order or measurement times")
)

// Reconcile deterministically rebuilds one metric series from raw observations and authoritative mainline changes.
//
// Observations from another series or environment are isolated and never mixed into the result. Idempotency keys are
// deduplicated before ordering. Mainline order takes precedence over arrival order; measurement time is used when no
// complete mainline order is available. Only an exact before/after interval for one fully evidenced landing can be
// attributed. Every other measured difference remains unverified, and no residual is ever promoted to
// verified_external merely because it does not belong to this direction.
func Reconcile(spec MetricSpec, series MetricSeries, observations []Observation, changes []Change) (Result, error) {
	if err := spec.Validate(); err != nil {
		return Result{}, err
	}
	if series.ExpectedCadence < 0 {
		return Result{}, fmt.Errorf("okr: series %q expected cadence must not be negative", series.ID)
	}

	unique, err := deduplicateObservations(observations)
	if err != nil {
		return Result{}, err
	}
	selected, isolated := isolateObservations(series, unique)
	if err := orderObservations(selected); err != nil {
		return Result{}, err
	}
	orderedChanges, changeByID, err := prepareChanges(changes)
	if err != nil {
		return Result{}, err
	}

	result := Result{Isolated: isolated}
	if spec.Baseline != nil {
		result.Baseline = *spec.Baseline
	}

	baseline, baselineAvailable, prev, start, err := chooseBaseline(spec, series, selected)
	if err != nil {
		return Result{}, err
	}
	result.Baseline = baseline
	baselineAvailable = baselineAvailable || prev != nil
	baselineID := ObservationID("")
	if prev != nil {
		baselineID = prev.ID
	}

	var (
		current             float64
		currentID           ObservationID
		currentAvailable    bool
		latestQuality       ObservationQuality
		latestRejected      bool
		pendingGap          bool
		migration           *DefinitionMigration
		windows             []noiseWindow
		selfSum             float64
		externalSum         float64
		hasSelfEffect       bool
		hasExternalEffect   bool
		hasUnverifiedEffect bool
	)
	if prev != nil && prev.ID != "" {
		current = prev.Value
		currentID = prev.ID
		currentAvailable = true
		latestQuality = prev.Quality
	}

	if prev != nil && observationMismatchesSpec(spec, *prev) {
		migration = &DefinitionMigration{
			ToObsID:               prev.ID,
			FromDefinitionVersion: spec.DefinitionVersion,
			ToDefinitionVersion:   effectiveDefinitionVersion(spec, *prev),
			ToDenominatorID:       ratioDenominatorID(*prev),
			ToPopulationID:        ratioPopulationID(*prev),
		}
	}

	for i := start; i < len(selected) && migration == nil; i++ {
		obs := selected[i]
		if !observationUsable(obs) {
			appendBreakpoint(&result.Breakpoints, Breakpoint{FromObsID: prev.ID, ToObsID: obs.ID, Reason: BreakpointUntrustedObservation})
			latestRejected = true
			pendingGap = true
			continue
		}

		if m := migrationBetween(spec, *prev, obs); m != nil {
			migration = m
			appendBreakpoint(&result.Breakpoints, Breakpoint{FromObsID: prev.ID, ToObsID: obs.ID, Reason: BreakpointDefinitionMigration})
			break
		}

		delta := obs.Value - prev.Value
		inRange := changesBetween(orderedChanges, *prev, obs)
		evidence := classifyInterval(spec, *prev, obs, delta, inRange)

		sampleGap := pendingGap || obs.MissingBefore
		if !sampleGap && series.ExpectedCadence > 0 && !prev.MeasuredAt.IsZero() && !obs.MeasuredAt.IsZero() {
			sampleGap = obs.MeasuredAt.Sub(prev.MeasuredAt) > 2*series.ExpectedCadence
		}
		if pendingGap {
			appendBreakpoint(&result.Breakpoints, Breakpoint{FromObsID: prev.ID, ToObsID: obs.ID, Reason: BreakpointUntrustedObservation})
			pendingGap = false
		}
		if obs.MissingBefore || (series.ExpectedCadence > 0 && sampleGap) {
			appendBreakpoint(&result.Breakpoints, Breakpoint{FromObsID: prev.ID, ToObsID: obs.ID, Reason: BreakpointMissingSamples})
		}
		if evidence.missingIntermediate {
			appendBreakpoint(&result.Breakpoints, Breakpoint{FromObsID: prev.ID, ToObsID: obs.ID, Reason: BreakpointMissingIntermediate})
		}
		if evidence.branchConflict {
			appendBreakpoint(&result.Breakpoints, Breakpoint{FromObsID: prev.ID, ToObsID: obs.ID, Reason: BreakpointBranchReferenceConflict})
		}
		if evidence.ratioIncomplete {
			appendBreakpoint(&result.Breakpoints, Breakpoint{FromObsID: prev.ID, ToObsID: obs.ID, Reason: BreakpointRatioSnapshotMissing})
		}

		state := evidence.state
		if sampleGap || evidence.missingIntermediate || evidence.ratioIncomplete || !qualityAllowsAttribution(prev.Quality) || !qualityAllowsAttribution(obs.Quality) {
			state = StateUnverified
		}

		entry := AttributionEntry{
			ID:               EntryID("interval:" + string(prev.ID) + "->" + string(obs.ID)),
			FromObsID:        prev.ID,
			ToObsID:          obs.ID,
			Delta:            delta,
			State:            state,
			SourceRefs:       evidence.sourceRefs,
			ChangeIDs:        evidence.changeIDs,
			RevertsChangeIDs: evidence.revertChangeIDs,
		}
		result.Entries = append(result.Entries, entry)
		switch state {
		case StateVerifiedSelf:
			selfSum += delta
			hasSelfEffect = hasSelfEffect || delta != 0
		case StateVerifiedExternal:
			externalSum += delta
			hasExternalEffect = hasExternalEffect || delta != 0
		default:
			hasUnverifiedEffect = hasUnverifiedEffect || delta != 0
		}

		windows = append(windows, noiseWindow{observation: obs, gapBefore: sampleGap || evidence.missingIntermediate})
		current = obs.Value
		currentID = obs.ID
		currentAvailable = true
		latestQuality = obs.Quality
		latestRejected = false
		prev = &selected[i]
	}

	linkReverts(result.Entries, changeByID)

	netChange := 0.0
	if baselineAvailable && currentAvailable {
		netChange = current - baseline
	}
	unverified := netChange - selfSum - externalSum

	result.Baseline = baseline
	result.Current = baseline
	if currentAvailable {
		result.Current = current
	}
	result.NetChange = netChange
	result.VerifiedSelf = selfSum
	result.VerifiedExternal = externalSum
	result.Unverified = unverified
	result.BaselineObservationID = baselineID
	if currentAvailable {
		result.CurrentObservationID = currentID
	}

	applyTargetAndRate(&result.Reconciliation, spec, baselineAvailable, currentAvailable, migration != nil)
	applyBudget(&result.Reconciliation, spec, currentAvailable, latestRejected, migration != nil)
	applyMeasurementTrust(&result.Reconciliation, len(selected) > 0, currentAvailable, latestRejected, latestQuality, migration != nil)
	result.Noise = evaluateNoise(spec, baseline, baselineAvailable, current, currentAvailable, latestRejected, migration != nil, prev, windows)
	result.ChangeSignificance = result.Noise.State
	applyAttributionStatus(&result.Reconciliation, hasSelfEffect, hasExternalEffect, hasUnverifiedEffect, unverified)
	result.Migration = migration

	return result, nil
}

func deduplicateObservations(observations []Observation) ([]Observation, error) {
	byKey := make(map[string]string, len(observations))
	byID := make(map[ObservationID]string, len(observations))
	unique := make([]Observation, 0, len(observations))
	for _, obs := range observations {
		if err := obs.Validate(); err != nil {
			return nil, err
		}
		keyPayload, err := canonicalObservation(obs, true)
		if err != nil {
			return nil, err
		}
		if obs.IdempotencyKey != "" {
			if previous, ok := byKey[obs.IdempotencyKey]; ok {
				if previous != keyPayload {
					return nil, fmt.Errorf("%w: %q", ErrIdempotencyConflict, obs.IdempotencyKey)
				}
				continue
			}
			byKey[obs.IdempotencyKey] = keyPayload
		}
		idPayload, err := canonicalObservation(obs, false)
		if err != nil {
			return nil, err
		}
		if previous, ok := byID[obs.ID]; ok {
			if previous != idPayload {
				return nil, fmt.Errorf("%w: %q", ErrObservationConflict, obs.ID)
			}
			continue
		}
		byID[obs.ID] = idPayload
		unique = append(unique, obs)
	}
	return unique, nil
}

func canonicalObservation(obs Observation, ignoreID bool) (string, error) {
	if ignoreID {
		obs.ID = ""
	}
	obs.MeasuredAt = obs.MeasuredAt.UTC()
	encoded, err := json.Marshal(obs)
	if err != nil {
		return "", fmt.Errorf("okr: encode observation %q: %w", obs.ID, err)
	}
	return string(encoded), nil
}

func isolateObservations(series MetricSeries, observations []Observation) ([]Observation, []IsolatedGroup) {
	selected := make([]Observation, 0, len(observations))
	groups := make(map[string]*IsolatedGroup)
	for _, obs := range observations {
		sameSeries := series.ID == "" || obs.SeriesID == "" || obs.SeriesID == series.ID
		if sameSeries && obs.EnvFingerprint == series.EnvFingerprint {
			selected = append(selected, obs)
			continue
		}
		key := string(obs.SeriesID) + "\x00" + obs.EnvFingerprint
		group := groups[key]
		if group == nil {
			group = &IsolatedGroup{SeriesID: obs.SeriesID, EnvFingerprint: obs.EnvFingerprint}
			groups[key] = group
		}
		group.ObservationIDs = append(group.ObservationIDs, obs.ID)
	}

	isolated := make([]IsolatedGroup, 0, len(groups))
	for _, group := range groups {
		slices.Sort(group.ObservationIDs)
		isolated = append(isolated, *group)
	}
	sort.Slice(isolated, func(i, j int) bool {
		if isolated[i].EnvFingerprint != isolated[j].EnvFingerprint {
			return isolated[i].EnvFingerprint < isolated[j].EnvFingerprint
		}
		return isolated[i].SeriesID < isolated[j].SeriesID
	})
	return selected, isolated
}

func orderObservations(observations []Observation) error {
	allOrdered := true
	for _, obs := range observations {
		if obs.MainlineOrder == nil {
			allOrdered = false
			break
		}
	}
	if allOrdered {
		sort.Slice(observations, func(i, j int) bool {
			left, right := *observations[i].MainlineOrder, *observations[j].MainlineOrder
			if left != right {
				return left < right
			}
			if !observations[i].MeasuredAt.Equal(observations[j].MeasuredAt) {
				return observations[i].MeasuredAt.Before(observations[j].MeasuredAt)
			}
			return observations[i].ID < observations[j].ID
		})
		return nil
	}

	for _, obs := range observations {
		if obs.MeasuredAt.IsZero() {
			return fmt.Errorf("%w: %q has no measurement time", ErrAmbiguousOrder, obs.ID)
		}
	}
	sort.Slice(observations, func(i, j int) bool {
		if !observations[i].MeasuredAt.Equal(observations[j].MeasuredAt) {
			return observations[i].MeasuredAt.Before(observations[j].MeasuredAt)
		}
		if observations[i].MainlineOrder != nil && observations[j].MainlineOrder != nil {
			if left, right := *observations[i].MainlineOrder, *observations[j].MainlineOrder; left != right {
				return left < right
			}
		}
		return observations[i].ID < observations[j].ID
	})
	return nil
}

func prepareChanges(changes []Change) ([]Change, map[ChangeID]Change, error) {
	ordered := append([]Change(nil), changes...)
	byID := make(map[ChangeID]Change, len(changes))
	for _, change := range changes {
		switch change.State {
		case "", StateUnverified, StateVerifiedSelf, StateVerifiedExternal:
		default:
			return nil, nil, fmt.Errorf("okr: change %q has invalid state %q", change.ID, change.State)
		}
		if change.ID != "" {
			if _, exists := byID[change.ID]; exists {
				return nil, nil, fmt.Errorf("okr: duplicate change id %q", change.ID)
			}
			byID[change.ID] = change
		}
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].Order != ordered[j].Order {
			return ordered[i].Order < ordered[j].Order
		}
		return ordered[i].ID < ordered[j].ID
	})
	return ordered, byID, nil
}

func chooseBaseline(spec MetricSpec, series MetricSeries, observations []Observation) (float64, bool, *Observation, int, error) {
	if series.BaselineObservationID != "" {
		for i := range observations {
			if observations[i].ID != series.BaselineObservationID {
				continue
			}
			obs := observations[i]
			if !observationUsable(obs) {
				return 0, false, nil, 0, fmt.Errorf("okr: baseline observation %q is not usable", obs.ID)
			}
			if spec.Baseline != nil && !sameNumber(*spec.Baseline, obs.Value) {
				return 0, false, nil, 0, fmt.Errorf("%w: metric baseline %v, observation %q value %v", ErrBaselineConflict, *spec.Baseline, obs.ID, obs.Value)
			}
			return obs.Value, true, &observations[i], i + 1, nil
		}
		if spec.Baseline == nil {
			return 0, false, nil, 0, fmt.Errorf("%w: %q", ErrBaselineNotFound, series.BaselineObservationID)
		}
	}

	if spec.Baseline != nil {
		baseline := *spec.Baseline
		if series.BaselineObservationID == "" {
			if i := firstUsableObservation(observations); i >= 0 && sameNumber(observations[i].Value, baseline) {
				return baseline, true, &observations[i], i + 1, nil
			}
		}
		synthetic := Observation{ID: series.BaselineObservationID, Value: baseline, EnvFingerprint: series.EnvFingerprint}
		return baseline, true, &synthetic, 0, nil
	}

	if i := firstUsableObservation(observations); i >= 0 {
		return observations[i].Value, true, &observations[i], i + 1, nil
	}
	return 0, false, nil, 0, nil
}

func firstUsableObservation(observations []Observation) int {
	for i := range observations {
		if observationUsable(observations[i]) {
			return i
		}
	}
	return -1
}

func observationUsable(obs Observation) bool {
	return obs.Quality != QualitySuspect && obs.Quality != QualityInvalid
}

func qualityAllowsAttribution(quality ObservationQuality) bool {
	return quality == QualityUnspecified || quality == QualityVerified
}

func changesBetween(ordered []Change, from, to Observation) []Change {
	if from.MainlineOrder == nil || to.MainlineOrder == nil {
		return nil
	}
	low, high := *from.MainlineOrder, *to.MainlineOrder
	if high <= low {
		return nil
	}
	start := sort.Search(len(ordered), func(i int) bool { return ordered[i].Order > low })
	end := sort.Search(len(ordered), func(i int) bool { return ordered[i].Order > high })
	return ordered[start:end]
}

type intervalEvidence struct {
	state               AttributionState
	sourceRefs          []string
	changeIDs           []ChangeID
	revertChangeIDs     []ChangeID
	missingIntermediate bool
	branchConflict      bool
	ratioIncomplete     bool
}

func classifyInterval(spec MetricSpec, from, to Observation, delta float64, inRange []Change) intervalEvidence {
	evidence := intervalEvidence{state: StateUnverified}
	for _, change := range inRange {
		evidence.changeIDs = append(evidence.changeIDs, change.ID)
		evidence.sourceRefs = append(evidence.sourceRefs, change.SourceRefs...)
		if change.RevertsChangeID != "" {
			evidence.revertChangeIDs = append(evidence.revertChangeIDs, change.RevertsChangeID)
		}
	}
	evidence.sourceRefs = uniqueSortedNonEmpty(evidence.sourceRefs)
	evidence.changeIDs = uniqueSortedNonEmpty(evidence.changeIDs)
	evidence.revertChangeIDs = uniqueSortedNonEmpty(evidence.revertChangeIDs)

	if from.MainlineOrder == nil || to.MainlineOrder == nil || *to.MainlineOrder <= *from.MainlineOrder {
		return evidence
	}
	low, high := *from.MainlineOrder, *to.MainlineOrder
	directLanding := len(inRange) == 1 && inRange[0].ParentOrder != nil && *inRange[0].ParentOrder == low && inRange[0].Order == high
	if high-low > 1 && !directLanding {
		evidence.missingIntermediate = true
	}
	if len(inRange) != 1 {
		return evidence
	}

	change := inRange[0]
	parentOK := false
	switch {
	case change.ParentOrder != nil:
		parentOK = *change.ParentOrder == low
	case high == low+1:
		parentOK = true
	}
	if change.Order != high || !parentOK || evidence.missingIntermediate || change.Indivisible {
		return evidence
	}
	if to.MainCommit != "" && change.Commit != "" && to.MainCommit != change.Commit {
		return evidence
	}
	if from.MainCommit != "" && change.ParentCommit != "" && from.MainCommit != change.ParentCommit {
		return evidence
	}
	if len(change.SourceRefs) == 0 {
		return evidence
	}

	state := change.State
	switch state {
	case StateVerifiedSelf:
		if change.DirectionID == "" || (spec.DirectionID != "" && change.DirectionID != spec.DirectionID) {
			return evidence
		}
	case StateVerifiedExternal:
	default:
		return evidence
	}

	if to.BranchRefDelta != nil && !sameNumber(*to.BranchRefDelta, delta) {
		evidence.branchConflict = true
		return evidence
	}
	if spec.RatioScope != nil && (from.Ratio == nil || to.Ratio == nil) {
		evidence.ratioIncomplete = true
		return evidence
	}
	evidence.state = state
	return evidence
}

func uniqueSortedNonEmpty[T ~string](values []T) []T {
	seen := make(map[T]struct{}, len(values))
	out := make([]T, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	slices.Sort(out)
	return out
}

func linkReverts(entries []AttributionEntry, changes map[ChangeID]Change) {
	entryByChange := make(map[ChangeID]EntryID)
	for _, entry := range entries {
		for _, id := range entry.ChangeIDs {
			entryByChange[id] = entry.ID
		}
	}
	for i := range entries {
		var linked EntryID
		for _, revertID := range entries[i].RevertsChangeIDs {
			change, ok := changes[revertID]
			if !ok || change.ID == "" {
				continue
			}
			originalEntry, ok := entryByChange[revertID]
			if !ok {
				continue
			}
			if linked == "" {
				linked = originalEntry
			} else if linked != originalEntry {
				linked = ""
				break
			}
		}
		entries[i].RevertsEntryID = linked
	}
}

func appendBreakpoint(breakpoints *[]Breakpoint, breakpoint Breakpoint) {
	if n := len(*breakpoints); n > 0 && (*breakpoints)[n-1] == breakpoint {
		return
	}
	*breakpoints = append(*breakpoints, breakpoint)
}

func effectiveDefinitionVersion(spec MetricSpec, obs Observation) string {
	if obs.DefinitionVersion != "" {
		return obs.DefinitionVersion
	}
	return spec.DefinitionVersion
}

func ratioDenominatorID(obs Observation) DenominatorID {
	if obs.Ratio == nil {
		return ""
	}
	return obs.Ratio.DenominatorID
}

func ratioPopulationID(obs Observation) PopulationID {
	if obs.Ratio == nil {
		return ""
	}
	return obs.Ratio.PopulationID
}

func observationMismatchesSpec(spec MetricSpec, obs Observation) bool {
	if obs.DefinitionVersion != "" && spec.DefinitionVersion != "" && obs.DefinitionVersion != spec.DefinitionVersion {
		return true
	}
	if spec.RatioScope == nil || obs.Ratio == nil {
		return false
	}
	if spec.RatioScope.DenominatorID != "" && obs.Ratio.DenominatorID != "" && obs.Ratio.DenominatorID != spec.RatioScope.DenominatorID {
		return true
	}
	return spec.RatioScope.PopulationID != "" && obs.Ratio.PopulationID != "" && obs.Ratio.PopulationID != spec.RatioScope.PopulationID
}

func migrationBetween(spec MetricSpec, from, to Observation) *DefinitionMigration {
	fromVersion := effectiveDefinitionVersion(spec, from)
	toVersion := effectiveDefinitionVersion(spec, to)
	fromDen, toDen := ratioDenominatorID(from), ratioDenominatorID(to)
	fromPop, toPop := ratioPopulationID(from), ratioPopulationID(to)

	changed := fromVersion != "" && toVersion != "" && fromVersion != toVersion
	changed = changed || (fromDen != "" && toDen != "" && fromDen != toDen)
	changed = changed || (fromPop != "" && toPop != "" && fromPop != toPop)
	if spec.RatioScope != nil && to.Ratio != nil {
		if spec.RatioScope.DenominatorID != "" && toDen != "" && toDen != spec.RatioScope.DenominatorID {
			changed = true
		}
		if spec.RatioScope.PopulationID != "" && toPop != "" && toPop != spec.RatioScope.PopulationID {
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return &DefinitionMigration{
		FromObsID:             from.ID,
		ToObsID:               to.ID,
		FromDefinitionVersion: fromVersion,
		ToDefinitionVersion:   toVersion,
		FromDenominatorID:     fromDen,
		ToDenominatorID:       toDen,
		FromPopulationID:      fromPop,
		ToPopulationID:        toPop,
	}
}

func applyTargetAndRate(rec *Reconciliation, spec MetricSpec, baselineAvailable, currentAvailable, migrated bool) {
	if migrated {
		if spec.Target != nil {
			rec.TargetStatus = TargetIncomparable
		} else {
			rec.TargetStatus = TargetNotConfigured
		}
		return
	}
	if baselineAvailable && currentAvailable && rec.Baseline != 0 {
		rate := rec.NetChange / math.Abs(rec.Baseline)
		rec.ChangeRate = &rate
	}
	if spec.Target == nil {
		rec.TargetStatus = TargetNotConfigured
		return
	}
	switch {
	case !baselineAvailable:
		rec.TargetStatus = TargetNoBaseline
		return
	case !currentAvailable:
		rec.TargetStatus = TargetNoMeasurement
		return
	}

	achieved := false
	switch spec.Direction {
	case LowerIsBetter:
		achieved = rec.Current <= *spec.Target
	case HigherIsBetter:
		achieved = rec.Current >= *spec.Target
	}
	if achieved {
		rec.TargetStatus = TargetAchieved
	} else {
		rec.TargetStatus = TargetNotAchieved
	}

	if *spec.Target != rec.Baseline {
		progress := (rec.Current - rec.Baseline) / (*spec.Target - rec.Baseline)
		rec.ProgressRatio = &progress
	}
}

func applyBudget(rec *Reconciliation, spec MetricSpec, currentAvailable, latestRejected, migrated bool) {
	if spec.BudgetLimit == nil {
		rec.BudgetStatus = BudgetNotConfigured
		return
	}
	if !currentAvailable || latestRejected || migrated {
		rec.BudgetStatus = BudgetUnknown
		return
	}
	if rec.Current > *spec.BudgetLimit {
		rec.BudgetStatus = BudgetExceeded
	} else {
		rec.BudgetStatus = BudgetWithin
	}
}

func applyMeasurementTrust(rec *Reconciliation, anyObservation, currentAvailable, latestRejected bool, latestQuality ObservationQuality, migrated bool) {
	switch {
	case migrated:
		rec.MeasurementTrust = MeasurementDefinitionChanged
	case latestRejected:
		rec.MeasurementTrust = MeasurementUntrusted
	case !currentAvailable:
		if anyObservation {
			rec.MeasurementTrust = MeasurementUntrusted
		} else {
			rec.MeasurementTrust = MeasurementMissing
		}
	case latestQuality == QualityProvisional:
		rec.MeasurementTrust = MeasurementProvisional
	default:
		rec.MeasurementTrust = MeasurementTrusted
	}
}

func applyAttributionStatus(rec *Reconciliation, self, external, unverified bool, unverifiedTotal float64) {
	switch {
	case unverified || !sameNumber(unverifiedTotal, 0):
		rec.AttributionStatus = AttributionUnverified
	case self && external:
		rec.AttributionStatus = AttributionMixed
	case self:
		rec.AttributionStatus = AttributionSelf
	case external:
		rec.AttributionStatus = AttributionExternal
	default:
		rec.AttributionStatus = AttributionNone
	}
}
