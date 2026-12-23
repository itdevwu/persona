// Package okr computes deterministic three-state attribution for direction OKR metric series.
//
// It depends only on the Go standard library and the pure okrwire contract package. It has no database, HTTP, clock,
// identity or Persona Core dependency: callers supply authoritative facts, and every result can be recomputed from
// those facts. The aliases keep the engine's public contract under okr while the record shapes live in okrwire.
//
//persona:layer library
package okr

import (
	"math"

	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

type (
	CycleID       = okrwire.CycleID
	DirectionID   = okrwire.DirectionID
	TenureID      = okrwire.TenureID
	MetricID      = okrwire.MetricID
	SeriesID      = okrwire.SeriesID
	ObservationID = okrwire.ObservationID
	ChangeID      = okrwire.ChangeID
	EntryID       = okrwire.EntryID
	NumeratorID   = okrwire.NumeratorID
	DenominatorID = okrwire.DenominatorID
	PopulationID  = okrwire.PopulationID

	Cycle               = okrwire.Cycle
	CyclePhase          = okrwire.CyclePhase
	CycleStatus         = okrwire.CycleStatus
	MetricDirection     = okrwire.MetricDirection
	NoisePolicy         = okrwire.NoisePolicy
	RatioScope          = okrwire.RatioScope
	MetricSpec          = okrwire.MetricSpec
	SeriesRole          = okrwire.SeriesRole
	MetricSeries        = okrwire.MetricSeries
	ObservationQuality  = okrwire.ObservationQuality
	RatioSnapshot       = okrwire.RatioSnapshot
	Observation         = okrwire.Observation
	AttributionState    = okrwire.AttributionState
	Change              = okrwire.Change
	AttributionEntry    = okrwire.AttributionEntry
	MeasurementTrust    = okrwire.MeasurementTrust
	TargetStatus        = okrwire.TargetStatus
	BudgetStatus        = okrwire.BudgetStatus
	ChangeSignificance  = okrwire.ChangeSignificance
	AttributionStatus   = okrwire.AttributionStatus
	Reconciliation      = okrwire.Reconciliation
	BreakpointReason    = okrwire.BreakpointReason
	Breakpoint          = okrwire.Breakpoint
	DefinitionMigration = okrwire.DefinitionMigration
	NoiseReport         = okrwire.NoiseReport
	IsolatedGroup       = okrwire.IsolatedGroup
	Result              = okrwire.Result

	ProposalID              = okrwire.ProposalID
	GuidanceState           = okrwire.GuidanceState
	ProposalKind            = okrwire.ProposalKind
	ProposalStatus          = okrwire.ProposalStatus
	DecisionAction          = okrwire.DecisionAction
	RolloverAction          = okrwire.RolloverAction
	GuidanceReason          = okrwire.GuidanceReason
	GuidanceProblem         = okrwire.GuidanceProblem
	Proposal                = okrwire.Proposal
	ProposalRequest         = okrwire.ProposalRequest
	ProposalResult          = okrwire.ProposalResult
	DecisionRequest         = okrwire.DecisionRequest
	DecisionResult          = okrwire.DecisionResult
	DecisionReceipt         = okrwire.DecisionReceipt
	GuidanceRecord          = okrwire.GuidanceRecord
	MuteState               = okrwire.MuteState
	ProposalEvidenceReceipt = okrwire.ProposalEvidenceReceipt
	Readiness               = okrwire.Readiness
	ReadinessGap            = okrwire.ReadinessGap
	MetricReview            = okrwire.MetricReview
	CycleReview             = okrwire.CycleReview
	Summary                 = okrwire.Summary
	GuidanceStatus          = okrwire.GuidanceStatus
	RolloverRequest         = okrwire.RolloverRequest
	RolloverResult          = okrwire.RolloverResult
)

const (
	CyclePhasePlanning = okrwire.CyclePhasePlanning
	CyclePhaseTracking = okrwire.CyclePhaseTracking
	CyclePhaseReview   = okrwire.CyclePhaseReview
	CyclePhaseClosed   = okrwire.CyclePhaseClosed

	CycleStatusDraft     = okrwire.CycleStatusDraft
	CycleStatusActive    = okrwire.CycleStatusActive
	CycleStatusPaused    = okrwire.CycleStatusPaused
	CycleStatusCompleted = okrwire.CycleStatusCompleted
	CycleStatusArchived  = okrwire.CycleStatusArchived

	LowerIsBetter  = okrwire.LowerIsBetter
	HigherIsBetter = okrwire.HigherIsBetter

	SeriesPrimary = okrwire.SeriesPrimary
	SeriesControl = okrwire.SeriesControl
	SeriesHistory = okrwire.SeriesHistory

	QualityUnspecified = okrwire.QualityUnspecified
	QualityVerified    = okrwire.QualityVerified
	QualityProvisional = okrwire.QualityProvisional
	QualitySuspect     = okrwire.QualitySuspect
	QualityInvalid     = okrwire.QualityInvalid

	StateVerifiedSelf     = okrwire.StateVerifiedSelf
	StateVerifiedExternal = okrwire.StateVerifiedExternal
	StateUnverified       = okrwire.StateUnverified

	MeasurementMissing           = okrwire.MeasurementMissing
	MeasurementTrusted           = okrwire.MeasurementTrusted
	MeasurementProvisional       = okrwire.MeasurementProvisional
	MeasurementUntrusted         = okrwire.MeasurementUntrusted
	MeasurementDefinitionChanged = okrwire.MeasurementDefinitionChanged

	TargetNotConfigured = okrwire.TargetNotConfigured
	TargetNoBaseline    = okrwire.TargetNoBaseline
	TargetNoMeasurement = okrwire.TargetNoMeasurement
	TargetAchieved      = okrwire.TargetAchieved
	TargetNotAchieved   = okrwire.TargetNotAchieved
	TargetIncomparable  = okrwire.TargetIncomparable

	BudgetNotConfigured = okrwire.BudgetNotConfigured
	BudgetUnknown       = okrwire.BudgetUnknown
	BudgetWithin        = okrwire.BudgetWithin
	BudgetExceeded      = okrwire.BudgetExceeded

	SignificanceObserving       = okrwire.SignificanceObserving
	SignificanceNormalJitter    = okrwire.SignificanceNormalJitter
	SignificancePendingRetest   = okrwire.SignificancePendingRetest
	SignificanceConfirmedChange = okrwire.SignificanceConfirmedChange
	SignificanceNoChange        = okrwire.SignificanceNoChange
	SignificanceIncomparable    = okrwire.SignificanceIncomparable

	AttributionNone       = okrwire.AttributionNone
	AttributionSelf       = okrwire.AttributionSelf
	AttributionExternal   = okrwire.AttributionExternal
	AttributionMixed      = okrwire.AttributionMixed
	AttributionUnverified = okrwire.AttributionUnverified

	BreakpointMissingSamples          = okrwire.BreakpointMissingSamples
	BreakpointMissingIntermediate     = okrwire.BreakpointMissingIntermediate
	BreakpointUntrustedObservation    = okrwire.BreakpointUntrustedObservation
	BreakpointDefinitionMigration     = okrwire.BreakpointDefinitionMigration
	BreakpointBranchReferenceConflict = okrwire.BreakpointBranchReferenceConflict
	BreakpointRatioSnapshotMissing    = okrwire.BreakpointRatioSnapshotMissing

	GuidanceSilentObserving = okrwire.GuidanceSilentObserving
	GuidanceDraftReady      = okrwire.GuidanceDraftReady
	GuidanceProposed        = okrwire.GuidanceProposed
	GuidanceTracking        = okrwire.GuidanceTracking
	GuidanceSnoozed         = okrwire.GuidanceSnoozed
	GuidanceMuted           = okrwire.GuidanceMuted

	ProposalInitialDraft = okrwire.ProposalInitialDraft
	ProposalCalibration  = okrwire.ProposalCalibration
	ProposalNextCycle    = okrwire.ProposalNextCycle

	ProposalDraft             = okrwire.ProposalDraft
	ProposalProposed          = okrwire.ProposalProposed
	ProposalAdjustmentRequest = okrwire.ProposalAdjustmentRequest
	ProposalAccepted          = okrwire.ProposalAccepted
	ProposalSnoozed           = okrwire.ProposalSnoozed
	ProposalWithdrawn         = okrwire.ProposalWithdrawn

	DecisionAccept = okrwire.DecisionAccept
	DecisionAdjust = okrwire.DecisionAdjust
	DecisionSnooze = okrwire.DecisionSnooze
	DecisionMute   = okrwire.DecisionMute
	DecisionUnmute = okrwire.DecisionUnmute

	RolloverArchiveAndStartNext = okrwire.RolloverArchiveAndStartNext
	RolloverArchiveOnly         = okrwire.RolloverArchiveOnly
	RolloverKeepObserving       = okrwire.RolloverKeepObserving

	ReasonInvalidRequest      = okrwire.ReasonInvalidRequest
	ReasonUnavailable         = okrwire.ReasonUnavailable
	ReasonDirectionNotFound   = okrwire.ReasonDirectionNotFound
	ReasonDirectionEnded      = okrwire.ReasonDirectionEnded
	ReasonMuted               = okrwire.ReasonMuted
	ReasonCooldown            = okrwire.ReasonCooldown
	ReasonDuplicateEvidence   = okrwire.ReasonDuplicateEvidence
	ReasonNoNewEvidence       = okrwire.ReasonNoNewEvidence
	ReasonProposalStale       = okrwire.ReasonProposalStale
	ReasonProposalExpired     = okrwire.ReasonProposalExpired
	ReasonProposalNotActive   = okrwire.ReasonProposalNotActive
	ReasonBaselineChanged     = okrwire.ReasonBaselineChanged
	ReasonCycleChanged        = okrwire.ReasonCycleChanged
	ReasonNextCycleRequired   = okrwire.ReasonNextCycleRequired
	ReasonIdempotencyConflict = okrwire.ReasonIdempotencyConflict

	ReadinessNoDelivery = okrwire.ReadinessNoDelivery
	ReadinessNoBaseline = okrwire.ReadinessNoBaseline
)

func sameNumber(a, b float64) bool {
	if a == b {
		return true
	}
	diff := math.Abs(a - b)
	scale := math.Max(1, math.Max(math.Abs(a), math.Abs(b)))
	return diff <= 1e-12*scale
}
