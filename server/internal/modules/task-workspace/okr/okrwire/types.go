// Package okrwire holds the pure records, enumerations and validation rules for direction OKR cycles.
//
// It depends only on the Go standard library. The attribution engine lives in the parent okr package.
//
//persona:layer contract
package okrwire

import (
	"fmt"
	"math"
	"time"
)

// Stable identifiers. Distinct ID kinds keep a direction, series, observation, change and ledger entry from being
// substituted for one another at a call boundary.
type (
	CycleID       string
	DirectionID   string
	TenureID      string
	MetricID      string
	SeriesID      string
	ObservationID string
	ChangeID      string
	EntryID       string
	NumeratorID   string
	DenominatorID string
	PopulationID  string
)

// CyclePhase is the working phase of a cycle. It describes the workflow, while CycleStatus describes whether the
// cycle is currently usable.
type CyclePhase string

const (
	CyclePhasePlanning CyclePhase = "planning"
	CyclePhaseTracking CyclePhase = "tracking"
	CyclePhaseReview   CyclePhase = "review"
	CyclePhaseClosed   CyclePhase = "closed"
)

// CycleStatus is the lifecycle state of a cycle.
type CycleStatus string

const (
	CycleStatusDraft     CycleStatus = "draft"
	CycleStatusActive    CycleStatus = "active"
	CycleStatusPaused    CycleStatus = "paused"
	CycleStatusCompleted CycleStatus = "completed"
	CycleStatusArchived  CycleStatus = "archived"
)

// Cycle is one independent objective period for a direction and a single tenure.
type Cycle struct {
	ID              CycleID     `json:"id"`
	DirectionID     DirectionID `json:"direction_id"`
	TenureID        TenureID    `json:"tenure_id"`
	Title           string      `json:"title"`
	Objective       string      `json:"objective,omitempty"`
	Phase           CyclePhase  `json:"phase"`
	PeriodStart     time.Time   `json:"period_start"`
	PeriodEnd       time.Time   `json:"period_end"`
	Status          CycleStatus `json:"status"`
	PreviousCycleID CycleID     `json:"previous_cycle_id,omitempty"`
	Revision        uint64      `json:"revision,omitempty"`
}

// Validate checks the identity and period of a cycle at an external input boundary.
func (c Cycle) Validate() error {
	switch {
	case c.ID == "":
		return fmt.Errorf("okr: cycle id is required")
	case c.DirectionID == "":
		return fmt.Errorf("okr: cycle %q has no direction id", c.ID)
	case c.TenureID == "":
		return fmt.Errorf("okr: cycle %q has no tenure id", c.ID)
	case c.Title == "":
		return fmt.Errorf("okr: cycle %q has no title", c.ID)
	}
	switch c.Phase {
	case CyclePhasePlanning, CyclePhaseTracking, CyclePhaseReview, CyclePhaseClosed:
	default:
		return fmt.Errorf("okr: cycle %q has invalid phase %q", c.ID, c.Phase)
	}
	switch c.Status {
	case CycleStatusDraft, CycleStatusActive, CycleStatusPaused, CycleStatusCompleted, CycleStatusArchived:
	default:
		return fmt.Errorf("okr: cycle %q has invalid status %q", c.ID, c.Status)
	}
	if c.PeriodStart.IsZero() || c.PeriodEnd.IsZero() {
		return fmt.Errorf("okr: cycle %q needs both period start and end", c.ID)
	}
	if !c.PeriodEnd.After(c.PeriodStart) {
		return fmt.Errorf("okr: cycle %q period end must be after its start", c.ID)
	}
	return nil
}

// MetricDirection says which movement is an improvement. It is not the direction's ID.
type MetricDirection string

const (
	LowerIsBetter  MetricDirection = "lower_is_better"
	HigherIsBetter MetricDirection = "higher_is_better"
)

// NoisePolicy configures the noise band and retest requirement for one metric. Thresholds are independent: a change
// outside either configured threshold exceeds the band. RelativeThreshold is a fraction of the absolute baseline, so
// 0.05 means five percent. ConfirmationWindows counts consecutive valid, same-environment measurement windows.
//
// Zero thresholds disable that test when the other threshold is configured. If both are zero, any nonzero movement
// exceeds the band. A policy with no sample minimum, no confirmation requirement and no thresholds is deterministic:
// an actual nonzero change is confirmed immediately.
type NoisePolicy struct {
	AbsoluteThreshold   float64 `json:"absolute_threshold,omitempty"`
	RelativeThreshold   float64 `json:"relative_threshold,omitempty"`
	MinSampleCount      int     `json:"min_sample_count,omitempty"`
	ConfirmationWindows int     `json:"confirmation_windows,omitempty"`
}

// RatioScope identifies the definitions behind a ratio. The IDs describe what is counted, not the numeric size of the
// denominator. A changing denominator count is normal for a rate; a changing denominator or population ID is a
// definition migration and invalidates direct comparison.
type RatioScope struct {
	NumeratorID   NumeratorID   `json:"numerator_id"`
	DenominatorID DenominatorID `json:"denominator_id"`
	PopulationID  PopulationID  `json:"population_id,omitempty"`
}

// MetricSpec is one versioned key result definition. Baseline, Target and BudgetLimit are pointers so that zero is a
// valid value while an absent value remains distinct.
type MetricSpec struct {
	ID                MetricID        `json:"id"`
	DirectionID       DirectionID     `json:"direction_id"`
	Title             string          `json:"title"`
	Unit              string          `json:"unit,omitempty"`
	Statistic         string          `json:"statistic,omitempty"`
	Direction         MetricDirection `json:"direction"`
	Baseline          *float64        `json:"baseline,omitempty"`
	Target            *float64        `json:"target,omitempty"`
	BudgetLimit       *float64        `json:"budget_limit,omitempty"`
	DefinitionVersion string          `json:"definition_version"`
	RatioScope        *RatioScope     `json:"ratio_scope,omitempty"`
	NoisePolicy       NoisePolicy     `json:"noise_policy,omitempty"`
}

// Validate checks a metric definition at an external input boundary.
func (m MetricSpec) Validate() error {
	if m.ID == "" {
		return fmt.Errorf("okr: metric id is required")
	}
	if m.DirectionID == "" {
		return fmt.Errorf("okr: metric %q has no direction id", m.ID)
	}
	if m.Title == "" {
		return fmt.Errorf("okr: metric %q has no title", m.ID)
	}
	if m.DefinitionVersion == "" {
		return fmt.Errorf("okr: metric %q has no definition version", m.ID)
	}
	if err := m.validateCalculation(); err != nil {
		return err
	}
	if m.RatioScope != nil && (m.RatioScope.NumeratorID == "" || m.RatioScope.DenominatorID == "") {
		return fmt.Errorf("okr: metric %q ratio scope needs numerator and denominator ids", m.ID)
	}
	return nil
}

func (m MetricSpec) validateCalculation() error {
	switch m.Direction {
	case LowerIsBetter, HigherIsBetter:
	default:
		return fmt.Errorf("okr: metric %q has invalid improvement direction %q", m.ID, m.Direction)
	}
	for _, check := range []struct {
		name  string
		value *float64
	}{
		{name: "baseline", value: m.Baseline},
		{name: "target", value: m.Target},
		{name: "budget limit", value: m.BudgetLimit},
	} {
		if check.value != nil && !isFinite(*check.value) {
			return fmt.Errorf("okr: metric %q %s must be finite", m.ID, check.name)
		}
	}
	if m.BudgetLimit != nil && *m.BudgetLimit < 0 {
		return fmt.Errorf("okr: metric %q budget limit must not be negative", m.ID)
	}
	p := m.NoisePolicy
	if !isFinite(p.AbsoluteThreshold) || p.AbsoluteThreshold < 0 {
		return fmt.Errorf("okr: metric %q absolute noise threshold must be finite and non-negative", m.ID)
	}
	if !isFinite(p.RelativeThreshold) || p.RelativeThreshold < 0 {
		return fmt.Errorf("okr: metric %q relative noise threshold must be finite and non-negative", m.ID)
	}
	if p.MinSampleCount < 0 {
		return fmt.Errorf("okr: metric %q minimum sample count must not be negative", m.ID)
	}
	if p.ConfirmationWindows < 0 {
		return fmt.Errorf("okr: metric %q confirmation window count must not be negative", m.ID)
	}
	return nil
}

// SeriesRole marks how a series is used. Control and history series never replace the primary series in a target
// progress calculation.
type SeriesRole string

const (
	SeriesPrimary SeriesRole = "primary"
	SeriesControl SeriesRole = "control"
	SeriesHistory SeriesRole = "history"
)

// MetricSeries is one independently comparable environment and measurement setup. Observations from different
// environments or series are never added together.
type MetricSeries struct {
	ID                    SeriesID      `json:"id"`
	MetricID              MetricID      `json:"metric_id"`
	EnvFingerprint        string        `json:"env_fingerprint"`
	Role                  SeriesRole    `json:"role"`
	BaselineObservationID ObservationID `json:"baseline_observation_id,omitempty"`
	ExpectedCadence       time.Duration `json:"expected_cadence,omitempty"`
}

// Validate checks a series definition at an external input boundary.
func (s MetricSeries) Validate() error {
	switch {
	case s.ID == "":
		return fmt.Errorf("okr: series id is required")
	case s.MetricID == "":
		return fmt.Errorf("okr: series %q has no metric id", s.ID)
	case s.EnvFingerprint == "":
		return fmt.Errorf("okr: series %q has no environment fingerprint", s.ID)
	}
	switch s.Role {
	case SeriesPrimary, SeriesControl, SeriesHistory:
	default:
		return fmt.Errorf("okr: series %q has invalid role %q", s.ID, s.Role)
	}
	if s.ExpectedCadence < 0 {
		return fmt.Errorf("okr: series %q expected cadence must not be negative", s.ID)
	}
	return nil
}

// ObservationQuality records known measurement problems. The empty quality means that no quality annotation was
// supplied; it is usable by the calculator, but only the ingestion boundary may decide that it is trustworthy enough
// for a target or an attribution.
type ObservationQuality string

const (
	QualityUnspecified ObservationQuality = ""
	QualityVerified    ObservationQuality = "verified"
	QualityProvisional ObservationQuality = "provisional"
	QualitySuspect     ObservationQuality = "suspect"
	QualityInvalid     ObservationQuality = "invalid"
)

// RatioSnapshot preserves the raw parts of a ratio. Numerator and Denominator are values from the same measurement
// window. DenominatorID and PopulationID identify their definitions; changing either means the ratio is no longer
// comparable, even when the numeric rate looks like an improvement or regression.
type RatioSnapshot struct {
	Numerator     float64       `json:"numerator"`
	Denominator   float64       `json:"denominator"`
	DenominatorID DenominatorID `json:"denominator_id,omitempty"`
	PopulationID  PopulationID  `json:"population_id,omitempty"`
}

// Observation is one measured value. Value must already be the configured statistic for the series. In particular,
// never put an arithmetic mean of several P95 results here and call it a P95: combine raw samples or a mergeable
// distribution summary under the agreed statistic instead.
type Observation struct {
	ID                ObservationID      `json:"id"`
	SeriesID          SeriesID           `json:"series_id,omitempty"`
	Value             float64            `json:"value"`
	MeasuredAt        time.Time          `json:"measured_at"`
	EnvFingerprint    string             `json:"env_fingerprint"`
	SampleCount       int                `json:"sample_count,omitempty"`
	Dispersion        *float64           `json:"dispersion,omitempty"`
	MainCommit        string             `json:"main_commit,omitempty"`
	MainlineOrder     *uint64            `json:"mainline_order,omitempty"`
	BranchRefDelta    *float64           `json:"branch_ref_delta,omitempty"`
	IdempotencyKey    string             `json:"idempotency_key,omitempty"`
	Quality           ObservationQuality `json:"quality,omitempty"`
	Ratio             *RatioSnapshot     `json:"ratio,omitempty"`
	DefinitionVersion string             `json:"definition_version,omitempty"`
	MissingBefore     bool               `json:"missing_before,omitempty"`
	ArtifactRef       string             `json:"artifact_ref,omitempty"`
}

// Validate checks one reported observation at the ingestion boundary.
func (o Observation) Validate() error {
	if o.ID == "" {
		return fmt.Errorf("okr: observation id is required")
	}
	if !isFinite(o.Value) {
		return fmt.Errorf("okr: observation %q value must be finite", o.ID)
	}
	if o.SampleCount < 0 {
		return fmt.Errorf("okr: observation %q sample count must not be negative", o.ID)
	}
	if o.Dispersion != nil && (!isFinite(*o.Dispersion) || *o.Dispersion < 0) {
		return fmt.Errorf("okr: observation %q dispersion must be finite and non-negative", o.ID)
	}
	if o.BranchRefDelta != nil && !isFinite(*o.BranchRefDelta) {
		return fmt.Errorf("okr: observation %q branch reference delta must be finite", o.ID)
	}
	switch o.Quality {
	case QualityUnspecified, QualityVerified, QualityProvisional, QualitySuspect, QualityInvalid:
	default:
		return fmt.Errorf("okr: observation %q has invalid quality %q", o.ID, o.Quality)
	}
	if o.Ratio != nil {
		if !isFinite(o.Ratio.Numerator) || !isFinite(o.Ratio.Denominator) {
			return fmt.Errorf("okr: observation %q ratio parts must be finite", o.ID)
		}
		if o.Ratio.Denominator <= 0 {
			return fmt.Errorf("okr: observation %q ratio denominator must be positive", o.ID)
		}
	}
	if o.MeasuredAt.IsZero() && o.MainlineOrder == nil {
		return fmt.Errorf("okr: observation %q needs a measurement time or mainline order", o.ID)
	}
	return nil
}

// AttributionState is one of the three mutually exclusive ledger states.
type AttributionState string

const (
	// StateVerifiedSelf means authoritative evidence proves that this direction caused the whole interval delta.
	StateVerifiedSelf AttributionState = "verified_self"
	// StateVerifiedExternal means authoritative evidence proves that another specific change caused the whole delta.
	StateVerifiedExternal AttributionState = "verified_external"
	// StateUnverified means the measured delta is real but its source is not proven. It is the only safe default.
	StateUnverified AttributionState = "unverified"
)

// Change is one authoritative mainline landing, not a producer's claim about its own contribution. Order is the
// gapless landing order used by the reconciler. ParentOrder and the commit fields are optional extra proof for a
// landing whose order numbers are not contiguous.
type Change struct {
	ID              ChangeID         `json:"id"`
	State           AttributionState `json:"state"`
	DirectionID     DirectionID      `json:"direction_id,omitempty"`
	Order           uint64           `json:"order"`
	ParentOrder     *uint64          `json:"parent_order,omitempty"`
	Commit          string           `json:"commit,omitempty"`
	ParentCommit    string           `json:"parent_commit,omitempty"`
	SourceRefs      []string         `json:"source_refs,omitempty"`
	RevertsChangeID ChangeID         `json:"reverts_change_id,omitempty"`
	Indivisible     bool             `json:"indivisible,omitempty"`
}

// AttributionEntry is the actual measured change over one interval between two settled observations. Entries are
// adjacent and non-overlapping. Delta is always To value minus From value; it is never a branch estimate.
type AttributionEntry struct {
	ID             EntryID          `json:"id"`
	FromObsID      ObservationID    `json:"from_obs_id"`
	ToObsID        ObservationID    `json:"to_obs_id"`
	Delta          float64          `json:"delta"`
	State          AttributionState `json:"state"`
	SourceRefs     []string         `json:"source_refs,omitempty"`
	ChangeIDs      []ChangeID       `json:"change_ids,omitempty"`
	RevertsEntryID EntryID          `json:"reverts_entry_id,omitempty"`
	// RevertsChangeIDs preserves the authoritative revert references even when the original entry is outside the
	// retained reconciliation range and therefore has no RevertsEntryID here.
	RevertsChangeIDs []ChangeID `json:"reverts_change_ids,omitempty"`
}

// MeasurementTrust is the independent quality state of the current comparable measurement.
type MeasurementTrust string

const (
	MeasurementMissing           MeasurementTrust = "missing"
	MeasurementTrusted           MeasurementTrust = "trusted"
	MeasurementProvisional       MeasurementTrust = "provisional"
	MeasurementUntrusted         MeasurementTrust = "untrusted"
	MeasurementDefinitionChanged MeasurementTrust = "definition_changed"
)

// TargetStatus is the independent state of target completion.
type TargetStatus string

const (
	TargetNotConfigured TargetStatus = "not_configured"
	TargetNoBaseline    TargetStatus = "no_baseline"
	TargetNoMeasurement TargetStatus = "no_measurement"
	TargetAchieved      TargetStatus = "achieved"
	TargetNotAchieved   TargetStatus = "not_achieved"
	TargetIncomparable  TargetStatus = "incomparable"
)

// BudgetStatus is the independent state of the optional upper budget. It never depends on attribution.
type BudgetStatus string

const (
	BudgetNotConfigured BudgetStatus = "not_configured"
	BudgetUnknown       BudgetStatus = "unknown"
	BudgetWithin        BudgetStatus = "within"
	BudgetExceeded      BudgetStatus = "exceeded"
)

// ChangeSignificance is the independent noise/retest state of the current movement.
type ChangeSignificance string

const (
	SignificanceObserving       ChangeSignificance = "observing"
	SignificanceNormalJitter    ChangeSignificance = "normal_jitter"
	SignificancePendingRetest   ChangeSignificance = "pending_retest"
	SignificanceConfirmedChange ChangeSignificance = "confirmed_change"
	SignificanceNoChange        ChangeSignificance = "no_change"
	SignificanceIncomparable    ChangeSignificance = "incomparable"
)

// AttributionStatus summarizes the ledger. The summed amounts remain authoritative for partial attribution.
type AttributionStatus string

const (
	AttributionNone       AttributionStatus = "none"
	AttributionSelf       AttributionStatus = "verified_self"
	AttributionExternal   AttributionStatus = "verified_external"
	AttributionMixed      AttributionStatus = "mixed"
	AttributionUnverified AttributionStatus = "unverified"
)

// Reconciliation is the conserved cycle-to-date result for one metric definition and one environment series.
//
// NetChange is Current minus Baseline. ProgressRatio uses the target denominator and is deliberately not clipped;
// ChangeRate is NetChange divided by the absolute baseline. A nil ratio means that the corresponding calculation is
// undefined or unavailable, and TargetStatus explains why.
type Reconciliation struct {
	Baseline         float64  `json:"baseline"`
	Current          float64  `json:"current"`
	NetChange        float64  `json:"net_change"`
	VerifiedSelf     float64  `json:"verified_self"`
	VerifiedExternal float64  `json:"verified_external"`
	Unverified       float64  `json:"unverified"`
	ProgressRatio    *float64 `json:"progress_ratio,omitempty"`
	ChangeRate       *float64 `json:"change_rate,omitempty"`

	MeasurementTrust   MeasurementTrust   `json:"measurement_trust"`
	TargetStatus       TargetStatus       `json:"target_status"`
	BudgetStatus       BudgetStatus       `json:"budget_status"`
	ChangeSignificance ChangeSignificance `json:"change_significance"`
	AttributionStatus  AttributionStatus  `json:"attribution_status"`

	BaselineObservationID ObservationID `json:"baseline_observation_id,omitempty"`
	CurrentObservationID  ObservationID `json:"current_observation_id,omitempty"`
}

// Conserves reports whether Baseline + VerifiedSelf + VerifiedExternal + Unverified equals Current up to the
// rounding error of floating-point addition. Unverified also absorbs the tiny telescoping residual, so an exact
// decimal input closes exactly.
func (r Reconciliation) Conserves() bool {
	sum := r.Baseline + r.VerifiedSelf + r.VerifiedExternal + r.Unverified
	scale := math.Max(1, math.Max(math.Abs(r.Baseline), math.Abs(r.Current)))
	scale = math.Max(scale, math.Max(math.Abs(r.VerifiedSelf), math.Abs(r.VerifiedExternal)))
	scale = math.Max(scale, math.Abs(r.Unverified))
	return math.Abs(sum-r.Current) <= 1e-12*scale
}

// BreakpointReason explains why an interval is not a continuous, fully observed comparison.
type BreakpointReason string

const (
	BreakpointMissingSamples          BreakpointReason = "missing_samples"
	BreakpointMissingIntermediate     BreakpointReason = "missing_intermediate_observation"
	BreakpointUntrustedObservation    BreakpointReason = "untrusted_observation"
	BreakpointDefinitionMigration     BreakpointReason = "definition_migration"
	BreakpointBranchReferenceConflict BreakpointReason = "branch_reference_conflict"
	BreakpointRatioSnapshotMissing    BreakpointReason = "ratio_snapshot_missing"
)

// Breakpoint marks a gap or incomparable boundary. The reconciler never inserts a zero-valued observation to fill it.
type Breakpoint struct {
	FromObsID ObservationID    `json:"from_obs_id"`
	ToObsID   ObservationID    `json:"to_obs_id"`
	Reason    BreakpointReason `json:"reason"`
}

// DefinitionMigration records a statistical definition or ratio-scope change. The new value is not compared with the
// old baseline, because doing so could turn a denominator or population change into a fake regression.
type DefinitionMigration struct {
	FromObsID             ObservationID `json:"from_obs_id"`
	ToObsID               ObservationID `json:"to_obs_id"`
	FromDefinitionVersion string        `json:"from_definition_version"`
	ToDefinitionVersion   string        `json:"to_definition_version"`
	FromDenominatorID     DenominatorID `json:"from_denominator_id,omitempty"`
	ToDenominatorID       DenominatorID `json:"to_denominator_id,omitempty"`
	FromPopulationID      PopulationID  `json:"from_population_id,omitempty"`
	ToPopulationID        PopulationID  `json:"to_population_id,omitempty"`
}

// NoiseReport exposes the consecutive-window evidence behind ChangeSignificance.
type NoiseReport struct {
	State              ChangeSignificance `json:"state"`
	ExceedsBand        bool               `json:"exceeds_band"`
	ConsecutiveWindows int                `json:"consecutive_windows"`
	RequiredWindows    int                `json:"required_windows"`
}

// IsolatedGroup lists observations that were not mixed into this series because their series or environment differed.
type IsolatedGroup struct {
	SeriesID       SeriesID        `json:"series_id,omitempty"`
	EnvFingerprint string          `json:"env_fingerprint"`
	ObservationIDs []ObservationID `json:"observation_ids"`
}

// Result is a complete deterministic recomputation from a set of facts.
type Result struct {
	Reconciliation
	Entries     []AttributionEntry   `json:"entries"`
	Breakpoints []Breakpoint         `json:"breakpoints,omitempty"`
	Noise       NoiseReport          `json:"noise"`
	Migration   *DefinitionMigration `json:"migration,omitempty"`
	Isolated    []IsolatedGroup      `json:"isolated,omitempty"`
}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}
