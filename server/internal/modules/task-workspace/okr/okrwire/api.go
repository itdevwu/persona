package okrwire

import "time"

// Controls are the four independent permissions of one direction tenure. Enabling or disabling one field never
// changes another. UI visibility only controls presentation; target acceptance allows a cycle to become active;
// collection authorization allows measured observations to enter the ledger; alert subscription only affects the
// notifications produced by later guidance work.
type Controls struct {
	UIVisible            bool `json:"ui_visible"`
	TargetAccepted       bool `json:"target_accepted"`
	CollectionAuthorized bool `json:"collection_authorized"`
	AlertsSubscribed     bool `json:"alerts_subscribed"`
}

// ControlsPatch changes only the fields that are present. Pointer booleans distinguish an omitted field from an
// explicit false. ExpectedRevision, when nonzero, must match the persisted controls revision.
type ControlsPatch struct {
	DirectionID          DirectionID `json:"direction_id,omitempty"`
	TenureID             TenureID    `json:"tenure_id,omitempty"`
	UIVisible            *bool       `json:"ui_visible,omitempty"`
	TargetAccepted       *bool       `json:"target_accepted,omitempty"`
	CollectionAuthorized *bool       `json:"collection_authorized,omitempty"`
	AlertsSubscribed     *bool       `json:"alerts_subscribed,omitempty"`
	ExpectedRevision     uint64      `json:"expected_revision,omitempty"`
	// Unmute is an explicit recovery command, not a fifth permission. It removes durable guidance mute without changing
	// any of the four controls. It may be sent alone or alongside a control patch.
	Unmute *bool `json:"unmute,omitempty"`
	// Controls accepts the same values as a complete nested object for clients that already hold ControlsState.
	Controls *Controls `json:"controls,omitempty"`
}

// ControlsState is the persisted permission state and its monotonic revision.
type ControlsState struct {
	DirectionID DirectionID `json:"direction_id"`
	TenureID    TenureID    `json:"tenure_id"`
	Controls
	Revision uint64 `json:"revision"`
}

// CycleSnapshot is one complete version of a cycle and its metric and series definitions. Revision is the
// application-level optimistic version; it increases on every successful save.
type CycleSnapshot struct {
	Cycle     Cycle          `json:"cycle"`
	Metrics   []MetricSpec   `json:"metrics"`
	Series    []MetricSeries `json:"series,omitempty"`
	Revision  uint64         `json:"revision"`
	UpdatedAt time.Time      `json:"updated_at"`
}

// CycleInput accepts metric and series definitions either beside a nested cycle object or inside it.
type CycleInput struct {
	Cycle
	Metrics []MetricSpec   `json:"metrics,omitempty"`
	Series  []MetricSeries `json:"series,omitempty"`
}

// CycleSaveRequest creates or replaces a cycle definition. A zero ExpectedRevision creates a new cycle; a nonzero
// value must equal the current CycleSnapshot.Revision. DirectionID comes from the HTTP path and is required for MCP.
//
// The anonymous Cycle fields accept a flat request. NestedCycle accepts {"cycle": {...}}; CycleInput also allows
// metrics and series inside that object.
type CycleSaveRequest struct {
	DirectionID      DirectionID `json:"direction_id,omitempty"`
	TenureID         TenureID    `json:"tenure_id,omitempty"`
	ExpectedRevision uint64      `json:"expected_revision,omitempty"`
	Cycle
	NestedCycle *CycleInput    `json:"cycle,omitempty"`
	Metrics     []MetricSpec   `json:"metrics,omitempty"`
	Series      []MetricSeries `json:"series,omitempty"`
}

// Normalize merges the two accepted request shapes and returns the cycle definition to persist.
func (r CycleSaveRequest) Normalize() (Cycle, []MetricSpec, []MetricSeries, uint64) {
	cycle := r.Cycle
	metrics, series := r.Metrics, r.Series
	if r.NestedCycle != nil {
		cycle = r.NestedCycle.Cycle
		if r.NestedCycle.Metrics != nil {
			metrics = r.NestedCycle.Metrics
		}
		if r.NestedCycle.Series != nil {
			series = r.NestedCycle.Series
		}
	}
	expected := r.ExpectedRevision
	if expected == 0 {
		expected = cycle.Revision
	}
	return cycle, metrics, series, expected
}

// CycleSaveResult returns the saved version.
type CycleSaveResult struct {
	DirectionID DirectionID `json:"direction_id"`
	TenureID    TenureID    `json:"tenure_id"`
	CycleSnapshot
}

// ObservationWriteRequest is one measured fact. The anonymous Observation fields accept a flat request;
// NestedObservation accepts {"observation": {...}}. Attribution state and delta are deliberately absent: the server
// derives them from the authoritative ledger.
type ObservationWriteRequest struct {
	DirectionID DirectionID `json:"direction_id,omitempty"`
	TenureID    TenureID    `json:"tenure_id,omitempty"`
	CycleID     CycleID     `json:"cycle_id,omitempty"`
	Observation
	NestedObservation *Observation `json:"observation,omitempty"`
}

// Normalize returns the supplied observation in either request shape.
func (r ObservationWriteRequest) Normalize() Observation {
	if r.NestedObservation != nil {
		return *r.NestedObservation
	}
	return r.Observation
}

// ObservationWriteResult is the compact authoritative reconciliation produced by the write. Replayed is true when a
// persistent idempotency receipt returned the result of an earlier successful request.
type ObservationWriteResult struct {
	ObservationID ObservationID `json:"observation_id"`
	Replayed      bool          `json:"replayed,omitempty"`
	Reconciliation
	Noise NoiseReport `json:"noise"`
}

// SeriesState is the latest derived result for one independently comparable series.
type SeriesState struct {
	Series MetricSeries `json:"series"`
	Reconciliation
	Noise         NoiseReport          `json:"noise"`
	Migration     *DefinitionMigration `json:"migration,omitempty"`
	RecentEntries []AttributionEntry   `json:"recent_entries,omitempty"`
	UpdatedAt     time.Time            `json:"updated_at"`
}

// MetricBoard joins a metric definition with all of its current series results.
type MetricBoard struct {
	Metric          MetricSpec    `json:"metric"`
	PrimarySeriesID SeriesID      `json:"primary_series_id,omitempty"`
	Series          []SeriesState `json:"series"`
}

// Board is the current direction-tenure snapshot. The server supplies every derived value.
type Board struct {
	DirectionID      DirectionID        `json:"direction_id"`
	TenureID         TenureID           `json:"tenure_id"`
	Controls         Controls           `json:"controls"`
	ControlsRevision uint64             `json:"controls_revision"`
	Cycle            *CycleSnapshot     `json:"cycle,omitempty"`
	Metrics          []MetricBoard      `json:"metrics"`
	RecentChanges    []AttributionEntry `json:"recent_changes,omitempty"`
}

// DirectionQuery identifies one direction and, optionally, one of its tenures. Empty TenureID resolves the current
// tenure bound by the active-cycle pointer and falls back to the initial tenure.
type DirectionQuery struct {
	DirectionID DirectionID `json:"direction_id"`
	TenureID    TenureID    `json:"tenure_id,omitempty"`
}

// EvidenceKind distinguishes an authoritative mainline change from a timeline milestone.
type EvidenceKind string

const (
	// EvidenceChange is a mainline landing that the reconciler may use when its order and provenance are complete.
	EvidenceChange EvidenceKind = "change"
	// EvidenceMilestone is a human timeline event; it never changes attribution by itself.
	EvidenceMilestone EvidenceKind = "milestone"
)

// EvidenceID identifies one evidence or timeline record inside a cycle.
type EvidenceID string

// Evidence is one authoritative change or milestone kept in the evidence collection. Change is required for
// EvidenceChange and ignored for milestones.
type Evidence struct {
	ID         EvidenceID   `json:"id"`
	Kind       EvidenceKind `json:"kind"`
	OccurredAt time.Time    `json:"occurred_at,omitempty"`
	Change     *Change      `json:"change,omitempty"`
	Title      string       `json:"title,omitempty"`
	Detail     string       `json:"detail,omitempty"`
	Reference  string       `json:"reference,omitempty"`
}

// CycleHistory is one historical cycle and the read-only derived states cached for it.
type CycleHistory struct {
	CycleSnapshot
	Series []SeriesState `json:"series,omitempty"`
}

// HistoryPage is one page of cycle history. When a cycle is selected, Entries and Evidence contain its full
// recomputed attribution ledger and evidence timeline.
type HistoryPage struct {
	DirectionID DirectionID        `json:"direction_id"`
	TenureID    TenureID           `json:"tenure_id"`
	Cycles      []CycleHistory     `json:"cycles"`
	Entries     []AttributionEntry `json:"entries,omitempty"`
	Evidence    []Evidence         `json:"evidence,omitempty"`
	NextCursor  string             `json:"next_cursor,omitempty"`
	HasMore     bool               `json:"has_more,omitempty"`
}
