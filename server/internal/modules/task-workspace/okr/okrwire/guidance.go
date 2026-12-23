package okrwire

import "time"

// ProposalID identifies one direction-tenure proposal across all of its revisions.
type ProposalID string

// GuidanceState is the user-visible state of proactive OKR guidance for one direction tenure.
type GuidanceState string

const (
	// GuidanceSilentObserving means the leader may gather evidence but must not send a proposal.
	GuidanceSilentObserving GuidanceState = "silent_observing"
	// GuidanceDraftReady means an evidence-backed draft exists but has not been proposed.
	GuidanceDraftReady GuidanceState = "draft_ready"
	// GuidanceProposed means one proposal is waiting for the user's decision.
	GuidanceProposed GuidanceState = "proposed"
	// GuidanceTracking means an accepted target is being tracked.
	GuidanceTracking GuidanceState = "tracking"
	// GuidanceSnoozed means proactive proposals are cooling down.
	GuidanceSnoozed GuidanceState = "snoozed"
	// GuidanceMuted means the user asked for durable silence for this direction.
	GuidanceMuted GuidanceState = "muted"
)

// ProposalKind distinguishes a first target draft from a calibration or a next-cycle proposal.
type ProposalKind string

const (
	ProposalInitialDraft ProposalKind = "initial_draft"
	ProposalCalibration  ProposalKind = "calibration"
	ProposalNextCycle    ProposalKind = "next_cycle"
)

// ProposalStatus is the workflow status of the current proposal.
type ProposalStatus string

const (
	ProposalDraft             ProposalStatus = "draft"
	ProposalProposed          ProposalStatus = "proposed"
	ProposalAdjustmentRequest ProposalStatus = "adjustment_requested"
	ProposalAccepted          ProposalStatus = "accepted"
	ProposalSnoozed           ProposalStatus = "snoozed"
	ProposalWithdrawn         ProposalStatus = "withdrawn"
)

// DecisionAction is one explicit user response to a proposal.
type DecisionAction string

const (
	DecisionAccept DecisionAction = "accept"
	DecisionAdjust DecisionAction = "adjust"
	DecisionSnooze DecisionAction = "snooze"
	DecisionMute   DecisionAction = "mute"
	DecisionUnmute DecisionAction = "unmute"
)

// RolloverAction is the user's chosen end-of-cycle action.
type RolloverAction string

const (
	RolloverArchiveAndStartNext RolloverAction = "archive_and_start_next"
	RolloverArchiveOnly         RolloverAction = "archive_only"
	RolloverKeepObserving       RolloverAction = "keep_observing"
)

// GuidanceReason is a stable machine-readable explanation for a suppressed proposal or rejected confirmation.
type GuidanceReason string

const (
	ReasonInvalidRequest      GuidanceReason = "invalid_request"
	ReasonUnavailable         GuidanceReason = "storage_unavailable"
	ReasonDirectionNotFound   GuidanceReason = "direction_not_found"
	ReasonDirectionEnded      GuidanceReason = "direction_ended"
	ReasonMuted               GuidanceReason = "muted"
	ReasonCooldown            GuidanceReason = "cooldown"
	ReasonDuplicateEvidence   GuidanceReason = "duplicate_evidence"
	ReasonNoNewEvidence       GuidanceReason = "no_new_evidence"
	ReasonEvidenceRequired    GuidanceReason = "evidence_required"
	ReasonBaselineRequired    GuidanceReason = "baseline_required"
	ReasonTooManyKeyResults   GuidanceReason = "too_many_key_results"
	ReasonTargetRelaxed       GuidanceReason = "target_relaxed"
	ReasonBudgetRelaxed       GuidanceReason = "budget_relaxed"
	ReasonBaselineReset       GuidanceReason = "baseline_reset_forbidden"
	ReasonProposalNotFound    GuidanceReason = "proposal_not_found"
	ReasonProposalStale       GuidanceReason = "proposal_stale"
	ReasonProposalExpired     GuidanceReason = "proposal_expired"
	ReasonProposalNotActive   GuidanceReason = "proposal_not_active"
	ReasonBaselineChanged     GuidanceReason = "baseline_changed"
	ReasonCycleChanged        GuidanceReason = "cycle_changed"
	ReasonRolloverConflict    GuidanceReason = "rollover_conflict"
	ReasonNextCycleRequired   GuidanceReason = "next_cycle_required"
	ReasonIdempotencyConflict GuidanceReason = "idempotency_conflict"
)

// GuidanceProblem is the structured error returned for guidance rule violations. The HTTP boundary encodes it as
// JSON, and MCP receives the same stable code in its error text.
type GuidanceProblem struct {
	Code             GuidanceReason `json:"code"`
	Message          string         `json:"message"`
	State            GuidanceState  `json:"state,omitempty"`
	RetryAt          time.Time      `json:"retry_at,omitzero"`
	ProposalID       ProposalID     `json:"proposal_id,omitempty"`
	ProposalRevision uint64         `json:"proposal_revision,omitempty"`
}

func (p *GuidanceProblem) Error() string {
	if p == nil {
		return "okr guidance: unavailable"
	}
	return "okr guidance " + string(p.Code) + ": " + p.Message
}

// Proposal is one versioned suggestion. Draft contains the cycle and metric definitions that accepting it would
// persist. Revision increases whenever the proposal content or a user adjustment changes it.
type Proposal struct {
	ID                  ProposalID     `json:"id"`
	Kind                ProposalKind   `json:"kind"`
	Status              ProposalStatus `json:"status"`
	Revision            uint64         `json:"revision"`
	EvidenceFingerprint string         `json:"evidence_fingerprint"`
	EvidenceRefs        []string       `json:"evidence_refs,omitempty"`
	EvidenceSummary     string         `json:"evidence_summary,omitempty"`
	SourceCycleID       CycleID        `json:"source_cycle_id,omitempty"`
	SourceCycleRevision uint64         `json:"source_cycle_revision,omitempty"`
	BaselineFingerprint string         `json:"baseline_fingerprint,omitempty"`
	BoundCycleID        CycleID        `json:"bound_cycle_id,omitempty"`
	ExpiresAt           time.Time      `json:"expires_at"`
	Feedback            string         `json:"feedback,omitempty"`
	Draft               CycleInput     `json:"draft"`
	CreatedAt           time.Time      `json:"created_at"`
	UpdatedAt           time.Time      `json:"updated_at"`
	ProposedAt          time.Time      `json:"proposed_at,omitzero"`
	AcceptedCycleID     CycleID        `json:"accepted_cycle_id,omitempty"`
}

// ProposalRequest creates or updates a proposal. DirectionID comes from the HTTP path and is required for MCP.
// ExpectedRevision is the proposal revision; zero means the caller does not require compare-and-swap for an update.
// Evidence may be supplied as structured records, stable references, an explicit fingerprint, or any combination.
type ProposalRequest struct {
	DirectionID           DirectionID  `json:"direction_id,omitempty"`
	TenureID              TenureID     `json:"tenure_id,omitempty"`
	ProposalID            ProposalID   `json:"proposal_id,omitempty"`
	Kind                  ProposalKind `json:"kind,omitempty"`
	Type                  ProposalKind `json:"type,omitempty"`
	ExpectedRevision      uint64       `json:"expected_revision,omitempty"`
	ExpectedVersion       uint64       `json:"expected_version,omitempty"`
	ExpectedCycleRevision uint64       `json:"expected_cycle_revision,omitempty"`
	EvidenceFingerprint   string       `json:"evidence_fingerprint,omitempty"`
	Fingerprint           string       `json:"fingerprint,omitempty"`
	EvidenceRefs          []string     `json:"evidence_refs,omitempty"`
	Evidence              []Evidence   `json:"evidence,omitempty"`
	EvidenceSummary       string       `json:"evidence_summary,omitempty"`
	SourceCycleID         CycleID      `json:"source_cycle_id,omitempty"`
	ExpiresAt             time.Time    `json:"expires_at,omitzero"`
	DraftOnly             bool         `json:"draft_only,omitempty"`
	Draft                 *CycleInput  `json:"draft,omitempty"`
	NestedCycle           *CycleInput  `json:"cycle,omitempty"`
	Cycle
	Metrics []MetricSpec   `json:"metrics,omitempty"`
	Series  []MetricSeries `json:"series,omitempty"`
}

// NormalizeKind accepts "type" as an alias for "kind".
func (r ProposalRequest) NormalizeKind() ProposalKind {
	if r.Kind != "" {
		return r.Kind
	}
	return r.Type
}

// NormalizeExpected returns the proposal version from either supported field.
func (r ProposalRequest) NormalizeExpected() (uint64, error) {
	if r.ExpectedRevision != 0 && r.ExpectedVersion != 0 && r.ExpectedRevision != r.ExpectedVersion {
		return 0, &GuidanceProblem{Code: ReasonInvalidRequest, Message: "expected_revision and expected_version disagree"}
	}
	if r.ExpectedRevision != 0 {
		return r.ExpectedRevision, nil
	}
	return r.ExpectedVersion, nil
}

// NormalizeDraft merges the flat, "cycle", "draft" and "next_cycle" request shapes.
func (r ProposalRequest) NormalizeDraft() CycleInput {
	draft := CycleInput{Cycle: r.Cycle, Metrics: r.Metrics, Series: r.Series}
	if r.NestedCycle != nil {
		draft = *r.NestedCycle
	}
	if r.Draft != nil {
		draft = *r.Draft
	}
	if draft.Metrics == nil {
		draft.Metrics = r.Metrics
	}
	if draft.Series == nil {
		draft.Series = r.Series
	}
	return draft
}

// ProposalResult reports whether a proposal was written. Anti-nagging suppression is a successful read-like result:
// Suppressed is true and Reason explains why no new proposal version was created.
type ProposalResult struct {
	DirectionID      DirectionID    `json:"direction_id"`
	TenureID         TenureID       `json:"tenure_id"`
	State            GuidanceState  `json:"state"`
	Proposal         *Proposal      `json:"proposal,omitempty"`
	GuidanceRevision uint64         `json:"guidance_revision"`
	Replayed         bool           `json:"replayed,omitempty"`
	Suppressed       bool           `json:"suppressed,omitempty"`
	Reason           GuidanceReason `json:"reason,omitempty"`
	RetryAt          time.Time      `json:"retry_at,omitzero"`
}

// DecisionRequest is one user confirmation. ExpectedVersion must equal the proposal revision. Decision may be sent as
// either "decision" or "action". Unmute is accepted by the guidance and controls convenience endpoints.
type DecisionRequest struct {
	DirectionID      DirectionID    `json:"direction_id,omitempty"`
	TenureID         TenureID       `json:"tenure_id,omitempty"`
	ProposalID       ProposalID     `json:"proposal_id,omitempty"`
	ExpectedVersion  uint64         `json:"expected_version,omitempty"`
	ExpectedRevision uint64         `json:"expected_revision,omitempty"`
	Decision         DecisionAction `json:"decision,omitempty"`
	Action           DecisionAction `json:"action,omitempty"`
	Feedback         string         `json:"feedback,omitempty"`
	IdempotencyKey   string         `json:"idempotency_key,omitempty"`
	SnoozeDays       int            `json:"snooze_days,omitempty"`
	SnoozeUntil      time.Time      `json:"snooze_until,omitzero"`
	Unmute           bool           `json:"unmute,omitempty"`
}

// NormalizeAction resolves the action aliases and the unmute command.
func (r DecisionRequest) NormalizeAction() (DecisionAction, error) {
	action := r.Decision
	if action == "" {
		action = r.Action
	}
	if r.Action != "" && r.Decision != "" && r.Action != r.Decision {
		return "", &GuidanceProblem{Code: ReasonInvalidRequest, Message: "decision and action disagree"}
	}
	if r.Unmute {
		if action != "" && action != DecisionUnmute {
			return "", &GuidanceProblem{Code: ReasonInvalidRequest, Message: "unmute cannot be combined with another decision"}
		}
		action = DecisionUnmute
	}
	return action, nil
}

// NormalizeExpected resolves the proposal version alias.
func (r DecisionRequest) NormalizeExpected() (uint64, error) {
	if r.ExpectedVersion != 0 && r.ExpectedRevision != 0 && r.ExpectedVersion != r.ExpectedRevision {
		return 0, &GuidanceProblem{Code: ReasonInvalidRequest, Message: "expected_version and expected_revision disagree"}
	}
	if r.ExpectedVersion != 0 {
		return r.ExpectedVersion, nil
	}
	return r.ExpectedRevision, nil
}

// DecisionResult is the outcome of the first valid confirmation. Replayed is true when a retry returned the stored
// receipt without applying the decision again.
type DecisionResult struct {
	DirectionID      DirectionID    `json:"direction_id"`
	TenureID         TenureID       `json:"tenure_id"`
	ProposalID       ProposalID     `json:"proposal_id,omitempty"`
	ProposalRevision uint64         `json:"proposal_revision,omitempty"`
	Decision         DecisionAction `json:"decision"`
	State            GuidanceState  `json:"state"`
	GuidanceRevision uint64         `json:"guidance_revision"`
	Replayed         bool           `json:"replayed,omitempty"`
	Proposal         *Proposal      `json:"proposal,omitempty"`
	Cycle            *CycleSnapshot `json:"cycle,omitempty"`
}

// DecisionReceipt persists the first outcome for one proposal version.
type DecisionReceipt struct {
	RequestHash string         `json:"request_hash"`
	Result      DecisionResult `json:"result"`
}

// GuidanceRecord is the per-tenure persisted guidance state. It deliberately contains no summary numbers; those
// are always recomputed from the same board facts as the dashboard.
type GuidanceRecord struct {
	DirectionID               DirectionID   `json:"direction_id"`
	TenureID                  TenureID      `json:"tenure_id"`
	State                     GuidanceState `json:"state"`
	Revision                  uint64        `json:"revision"`
	Proposal                  *Proposal     `json:"proposal,omitempty"`
	SnoozedUntil              time.Time     `json:"snoozed_until,omitzero"`
	SnoozeEvidenceFingerprint string        `json:"snooze_evidence_fingerprint,omitempty"`
	AdjustmentAllowed         bool          `json:"adjustment_allowed,omitempty"`
	UpdatedAt                 time.Time     `json:"updated_at"`
}

// MuteState is the direction-level durable mute. It intentionally lives outside any one cycle or tenure so that an
// explicit mute survives rollover and a later leader assignment.
type MuteState struct {
	DirectionID DirectionID `json:"direction_id"`
	MutedAt     time.Time   `json:"muted_at"`
	Revision    uint64      `json:"revision"`
}

// ProposalEvidenceReceipt records that one evidence fingerprint was already actively proposed in a tenure.
type ProposalEvidenceReceipt struct {
	Fingerprint string     `json:"fingerprint"`
	ProposalID  ProposalID `json:"proposal_id"`
	ProposedAt  time.Time  `json:"proposed_at"`
}

// ReadinessGap names one missing prerequisite for a proactive first draft.
type ReadinessGap string

const (
	ReadinessNoDelivery ReadinessGap = "no_delivery_evidence"
	ReadinessNoBaseline ReadinessGap = "no_quantified_baseline"
)

// Readiness is the read-only result of silent evidence gathering. Missing explains why no draft may be proposed.
type Readiness struct {
	Ready               bool           `json:"ready"`
	DeliveryEvidence    bool           `json:"delivery_evidence"`
	BaselineEvidence    bool           `json:"baseline_evidence"`
	EvidenceFingerprint string         `json:"evidence_fingerprint,omitempty"`
	Missing             []ReadinessGap `json:"missing"`
	CheckedAt           time.Time      `json:"checked_at"`
}

// MetricReview reports whether one target has a trustworthy, sustained final result.
type MetricReview struct {
	MetricID         MetricID         `json:"metric_id"`
	Achieved         bool             `json:"achieved"`
	TargetStatus     TargetStatus     `json:"target_status"`
	MeasurementTrust MeasurementTrust `json:"measurement_trust"`
	Reason           string           `json:"reason,omitempty"`
}

// CycleReview is the server-computed end-of-cycle review. Ready means every configured target has a trustworthy
// achieved result and no performance result is waiting for another confirmation window.
type CycleReview struct {
	CycleID   CycleID        `json:"cycle_id,omitempty"`
	Ready     bool           `json:"ready"`
	Achieved  bool           `json:"achieved"`
	Metrics   []MetricReview `json:"metrics"`
	Missing   []string       `json:"missing,omitempty"`
	CheckedAt time.Time      `json:"checked_at"`
}

// Summary is the single server-computed numbers object shared by leader reports and the future dashboard.
type Summary struct {
	Board
	GeneratedAt time.Time `json:"generated_at"`
}

// GuidanceStatus is the GET guidance response: effective low-noise state, current proposal, readiness, review and
// the same summary values returned by the board API.
type GuidanceStatus struct {
	DirectionID     DirectionID   `json:"direction_id"`
	TenureID        TenureID      `json:"tenure_id"`
	State           GuidanceState `json:"state"`
	Revision        uint64        `json:"revision"`
	Muted           bool          `json:"muted"`
	DirectionEnded  bool          `json:"direction_ended,omitempty"`
	CanPropose      bool          `json:"can_propose"`
	CanDecide       bool          `json:"can_decide"`
	SnoozedUntil    time.Time     `json:"snoozed_until,omitzero"`
	Proposal        *Proposal     `json:"proposal,omitempty"`
	ProposalExpired bool          `json:"proposal_expired,omitempty"`
	Readiness       Readiness     `json:"readiness"`
	Review          CycleReview   `json:"review"`
	Summary         Summary       `json:"summary"`
}

// RolloverRequest ends or continues one cycle. ExpectedRevision is the current cycle snapshot revision. Next is
// required for archive_and_start_next and may be supplied as next_cycle, next, cycle, or flat cycle fields.
type RolloverRequest struct {
	DirectionID      DirectionID    `json:"direction_id,omitempty"`
	TenureID         TenureID       `json:"tenure_id,omitempty"`
	CycleID          CycleID        `json:"cycle_id,omitempty"`
	ExpectedRevision uint64         `json:"expected_revision,omitempty"`
	Action           RolloverAction `json:"action"`
	ReviewConfirmed  bool           `json:"review_confirmed,omitempty"`
	IdempotencyKey   string         `json:"idempotency_key,omitempty"`
	NextCycle        *CycleInput    `json:"next_cycle,omitempty"`
	Next             *CycleInput    `json:"next,omitempty"`
	NestedCycle      *CycleInput    `json:"cycle,omitempty"`
	Cycle
	Metrics []MetricSpec   `json:"metrics,omitempty"`
	Series  []MetricSeries `json:"series,omitempty"`
}

// NormalizeNext returns the first supplied next-cycle shape.
func (r RolloverRequest) NormalizeNext() *CycleInput {
	switch {
	case r.NextCycle != nil:
		return r.NextCycle
	case r.Next != nil:
		return r.Next
	case r.NestedCycle != nil:
		return r.NestedCycle
	case r.Cycle.ID != "" || r.Cycle.Title != "" || len(r.Metrics) > 0 || len(r.Series) > 0:
		return &CycleInput{Cycle: r.Cycle, Metrics: r.Metrics, Series: r.Series}
	default:
		return nil
	}
}

// RolloverResult reports the archived and newly active snapshots. Replayed is reserved for an already-applied
// idempotent retry of the same operation.
type RolloverResult struct {
	DirectionID DirectionID    `json:"direction_id"`
	TenureID    TenureID       `json:"tenure_id"`
	Action      RolloverAction `json:"action"`
	Replayed    bool           `json:"replayed,omitempty"`
	Archived    *CycleSnapshot `json:"archived_cycle,omitempty"`
	Next        *CycleSnapshot `json:"next_cycle,omitempty"`
	Review      CycleReview    `json:"review"`
}
