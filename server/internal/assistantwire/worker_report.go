package assistantwire

import (
	"encoding/json"
	"time"
)

// WorkerReportID is the idempotency key of a queued worker report.
type WorkerReportID string

// ReportedFindings carries supplied entries until admission validates each finding.
type ReportedFindings []json.RawMessage

// WorkerReportArgs is the full report_to_supervisor input; the Hub admits it through supervisequeue.
type WorkerReportArgs struct {
	WorkerReportBase
	ReportID   WorkerReportID      `json:"report_id"`
	ReportTask string              `json:"report_todo_id"`
	ReportedAt time.Time           `json:"reported_at"`
	Criteria   []CriterionReport   `json:"criteria"`
	Handoff    *TaskHandoffReceipt `json:"handoff_receipt"`
	Findings   *ReportedFindings   `json:"findings"`
	Watch      *AgentWatchRequest  `json:"watch"`
}

// CriterionReportState is the worker's assessment of one acceptance criterion.
type CriterionReportState string

// CriterionReport identifies evidence by its one-based position in done_when.
type CriterionReport struct {
	Artifacts []CriterionArtifact  `json:"artifacts,omitempty"`
	Number    int                  `json:"number"`
	State     CriterionReportState `json:"state"`
	Evidence  string               `json:"evidence"`
}

// TaskHandoffReceiptID identifies the confirmed send that the receipt answers.
type TaskHandoffReceiptID string

// TaskHandoffReceipt identifies a specific handoff and the evidence checked by its receiver.
type TaskHandoffReceipt struct {
	TodoID      TaskID               `json:"todo_id"`
	ID          TaskHandoffReceiptID `json:"id"`
	Head        string               `json:"head,omitempty"`
	ArtifactRef string               `json:"artifact_ref,omitempty"`
	Check       string               `json:"check"`
}

// AgentWatchRequest is a worker's request to monitor a condition on their own task.
type AgentWatchRequest struct {
	Condition ParkWatchCondition `json:"condition"`
	Until     string             `json:"until"`
	Wake      string             `json:"wake"`
	Target    string             `json:"target"`
}

// ParkWatchCondition is the requested observation; defaults are fixed on admission.
type ParkWatchCondition struct {
	Machine    string   `json:"machine"`
	Command    string   `json:"command"`
	Interval   int      `json:"interval_s,omitempty"`
	Timeout    int      `json:"timeout_s,omitempty"`
	Trigger    string   `json:"trigger"`
	ExitCode   int      `json:"exit_code,omitempty"`
	Match      string   `json:"match,omitempty"`
	MatchAny   []string `json:"match_any,omitempty"`
	MatchRegex string   `json:"match_regex,omitempty"`
	Risk       string   `json:"risk,omitempty"`
	// MaxWaitS is the outer stall bound for this watch, independent of the park Until.
	// 0 means the assistant setting default applies; -1 disables the max-wait guard for this watch.
	MaxWaitS int `json:"max_wait_s,omitempty"`
	// StallAfterS is how long one unchanged reading may repeat before an unchanged-reading stall wakes the supervisor.
	// 0 means the assistant setting default applies; -1 disables the no-change guard for this watch.
	StallAfterS int `json:"stall_after_s,omitempty"`
}
