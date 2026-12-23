package okr

import "math"

type noiseWindow struct {
	observation Observation
	gapBefore   bool
}

// evaluateNoise classifies movement without using attribution. A change must first have enough samples, then exceed
// the configured noise band, and finally persist for the required number of consecutive valid windows in the same
// environment. The caller has already isolated the environment and removed rejected observations from windows.
func evaluateNoise(
	spec MetricSpec,
	baseline float64,
	baselineAvailable bool,
	current float64,
	currentAvailable bool,
	latestRejected bool,
	migrated bool,
	latest *Observation,
	windows []noiseWindow,
) NoiseReport {
	policy := spec.NoisePolicy
	required := policy.ConfirmationWindows
	if required < 1 {
		required = 1
	}
	report := NoiseReport{RequiredWindows: required}

	switch {
	case migrated:
		report.State = SignificanceIncomparable
		return report
	case !baselineAvailable || !currentAvailable || latestRejected:
		report.State = SignificanceObserving
		return report
	case policy.MinSampleCount > 0 && (latest == nil || latest.SampleCount < policy.MinSampleCount):
		report.State = SignificanceObserving
		return report
	}

	configured := policy.AbsoluteThreshold > 0 || policy.RelativeThreshold > 0 ||
		policy.MinSampleCount > 0 || policy.ConfirmationWindows > 0
	if !configured {
		if current == baseline {
			report.State = SignificanceNoChange
			return report
		}
		report.State = SignificanceConfirmedChange
		report.ExceedsBand = true
		report.ConsecutiveWindows = 1
		return report
	}

	report.ExceedsBand = exceedsNoiseBand(policy, baseline, current)
	if !report.ExceedsBand {
		report.State = SignificanceNormalJitter
		return report
	}

	direction := 1.0
	if current < baseline {
		direction = -1
	}
	count := 0
	for i := len(windows) - 1; i >= 0; i-- {
		window := windows[i]
		if policy.MinSampleCount > 0 && window.observation.SampleCount < policy.MinSampleCount {
			break
		}
		delta := window.observation.Value - baseline
		if delta == 0 || math.Signbit(delta) != math.Signbit(direction) || !exceedsNoiseBand(policy, baseline, window.observation.Value) {
			break
		}
		count++
		if window.gapBefore {
			break
		}
	}
	report.ConsecutiveWindows = count
	if count < required {
		report.State = SignificancePendingRetest
		return report
	}
	report.State = SignificanceConfirmedChange
	return report
}

func exceedsNoiseBand(policy NoisePolicy, baseline, current float64) bool {
	delta := math.Abs(current - baseline)
	if delta == 0 {
		return false
	}
	if policy.AbsoluteThreshold <= 0 && policy.RelativeThreshold <= 0 {
		return true
	}
	if policy.AbsoluteThreshold > 0 && delta > policy.AbsoluteThreshold {
		return true
	}
	if policy.RelativeThreshold > 0 {
		if baseline == 0 {
			return true
		}
		if delta > policy.RelativeThreshold*math.Abs(baseline) {
			return true
		}
	}
	return false
}
