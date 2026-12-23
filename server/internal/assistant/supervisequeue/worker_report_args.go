package supervisequeue

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// workerReportTime accepts an empty string only at worker-report admission.
type workerReportTime struct{ time.Time }

func (t *workerReportTime) UnmarshalJSON(raw []byte) error {
	if string(raw) == `""` {
		*t = workerReportTime{}
		return nil
	}
	return t.Time.UnmarshalJSON(raw)
}

// DecodeWorkerReport treats recognized client placeholders as omitted arguments.
func DecodeWorkerReport(raw json.RawMessage) (assistantwire.WorkerReportArgs, error) {
	var a assistantwire.WorkerReportArgs
	// Shadow only the two typed deadlines; keep shared wire codecs strict.
	input := struct {
		*assistantwire.WorkerReportArgs
		ReportedAt workerReportTime `json:"reported_at"`
		Wait       *struct {
			assistantwire.TaskWaitState
			Until workerReportTime `json:"until"`
		} `json:"wait_state"`
	}{WorkerReportArgs: &a}
	if err := json.Unmarshal(raw, &input); err != nil {
		return assistantwire.WorkerReportArgs{}, err
	}
	a.ReportedAt = input.ReportedAt.Time
	if a.Phase != nil && *a.Phase == "" {
		a.Phase = nil
	}
	var padded bool
	if w := input.Wait; w != nil {
		w.TaskWaitState.Until = w.Until.Time
		if (a.Phase == nil || *a.Phase != assistantwire.TaskPhaseWaiting) &&
			(w.WaitingOn == "" || w.WaitingOn.Valid()) && (w.Target.Kind == "" || w.Target.Kind.Valid()) &&
			strings.TrimSpace(w.Reason) == "" && strings.TrimSpace(w.Target.Ref) == "" && strings.TrimSpace(w.Target.Summary) == "" {
			padded = true
		} else {
			a.Wait = &w.TaskWaitState
		}
	}
	if h := a.Handoff; h != nil && *h == (assistantwire.TaskHandoffReceipt{}) {
		a.Handoff, padded = nil, true
	}
	if w := a.Watch; w != nil && isWorkerWatchPlaceholder(*w) {
		a.Watch, padded = nil, true
	}
	// A standalone empty quiet_until explicitly clears a previously declared window.
	if padded && a.QuietUntil != nil && *a.QuietUntil == "" {
		a.QuietUntil = nil
	}
	return a, nil
}

// AdmitReportFindings checks findings after the caller has resolved the effective report kind.
func AdmitReportFindings(a *assistantwire.WorkerReportArgs) error {
	if a.Findings == nil || a.Handoff == nil && (a.Kind == "done" || a.Kind == "blocked") {
		return nil
	}
	if len(*a.Findings) != 0 {
		return errors.New("investigation findings are for the task’s done or blocked report")
	}
	a.Findings = nil
	return nil
}

func isWorkerWatchPlaceholder(w assistantwire.AgentWatchRequest) bool {
	c := w.Condition
	if c.Machine != "" || c.Command != "" || w.Target != "" || w.Wake != "" ||
		c.Match != "" || len(c.MatchAny) != 0 || c.MatchRegex != "" || c.Risk != "" || c.ExitCode != 0 {
		return false
	}
	// A client may fill schema defaults, minimums or a trigger without an observation.
	if c.MaxWaitS != 0 && c.MaxWaitS != -1 || c.StallAfterS != 0 && c.StallAfterS != -1 ||
		c.Interval != 0 && c.Interval != 60 && c.Interval != 300 ||
		c.Timeout != 0 && c.Timeout != 1 && c.Timeout != 5 && c.Timeout != 30 {
		return false
	}
	switch c.Trigger {
	case "", "exit_code", "changed", "match", "match_any", "match_regex":
	default:
		return false
	}
	if w.Until == "" {
		return true
	}
	// A well-formed timestamp alone does not identify an observation.
	_, err := time.Parse(time.RFC3339, w.Until)
	return err == nil
}
