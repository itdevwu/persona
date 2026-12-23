package supervisequeue

import (
	"encoding/json"
	"testing"
)

func TestWorkerWatchPlaceholders(t *testing.T) {
	for _, tc := range []struct {
		name, condition, extra string
		preserve               bool
	}{
		{"empty condition", `{}`, "", false},
		{"schema timeout minimum", `{"timeout_s":1,"interval_s":300,"trigger":"changed"}`, `,"until":"2030-01-01T00:00:00Z"`, false},
		{"disabled maximum wait", `{"max_wait_s":-1,"trigger":"exit_code"}`, `,"until":"0001-01-01T00:00:00Z"`, false},
		{"disabled stall guard", `{"stall_after_s":-1}`, `,"until":""`, false},
		{"match without pattern", `{"trigger":"match","match":""}`, "", false},
		{"match_any without pattern", `{"trigger":"match_any","match_any":[]}`, "", false},
		{"match_regex without pattern", `{"trigger":"match_regex","match_regex":""}`, "", false},
		{"combined defaults", `{"trigger":"match","timeout_s":1,"max_wait_s":-1,"stall_after_s":-1,"interval_s":60,"match_any":[]}`, "", false},
		{"match text", `{"trigger":"match","match":"Ready"}`, "", true},
		{"match list", `{"trigger":"match_any","match_any":["Ready"]}`, "", true},
		{"match expression", `{"trigger":"match_regex","match_regex":"^Ready$"}`, "", true},
		{"nonzero exit code", `{"trigger":"exit_code","exit_code":1}`, "", true},
		{"unknown trigger", `{"trigger":"unknown"}`, "", true},
		{"out-of-range timeout", `{"timeout_s":-1}`, "", true},
		{"nonplaceholder timeout", `{"timeout_s":120}`, "", true},
		{"nonplaceholder interval", `{"interval_s":120}`, "", true},
		{"explicit wait bound", `{"max_wait_s":60}`, "", true},
		{"explicit stall bound", `{"stall_after_s":60}`, "", true},
		{"command", `{"command":"git status","trigger":"changed","timeout_s":1}`, "", true},
		{"machine", `{"machine":"box"}`, "", true},
		{"risk", `{"risk":"read"}`, "", true},
		{"target", `{}`, `,"target":"Build"`, true},
		{"wake", `{}`, `,"wake":"Results available"`, true},
		{"invalid timestamp", `{}`, `,"until":"not-a-time"`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args, err := DecodeWorkerReport(json.RawMessage(`{"kind":"done","text":"Example report","watch":{"condition":` + tc.condition + tc.extra + `}}`))
			if err != nil {
				t.Fatal(err)
			}
			if (args.Watch != nil) != tc.preserve {
				t.Fatalf("decoded watch = %+v, want present: %t", args.Watch, tc.preserve)
			}
		})
	}
}

func TestWorkerReportFindingsAdmission(t *testing.T) {
	for _, tc := range []struct {
		name, fields       string
		preserve, rejected bool
	}{
		{"done omitted", `"kind":"done"`, false, false},
		{"done null", `"kind":"done","findings":null`, false, false},
		{"done with empty findings", `"kind":"done","findings":[]`, true, false},
		{"blocked with empty findings", `"kind":"blocked","findings":[]`, true, false},
		{"done declares no findings", `"kind":"done","findings":[],"handoff_receipt":{}`, true, false},
		{"blocked with findings", `"kind":"blocked","findings":[{"id":"finding-1"}],"handoff_receipt":{}`, true, false},
		{"progress with empty findings", `"kind":"progress","findings":[]`, false, false},
		{"progress with nonempty findings", `"kind":"progress","findings":[{"id":"finding-1"}]`, true, true},
		{"handoff with empty findings", `"kind":"blocked","findings":[],"handoff_receipt":{"id":"example"}`, false, false},
		{"handoff with nonempty findings", `"kind":"blocked","findings":[{"id":"finding-1"}],"handoff_receipt":{"id":"example"}`, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args, err := DecodeWorkerReport(json.RawMessage(`{` + tc.fields + `}`))
			if err != nil {
				t.Fatal(err)
			}
			if err := AdmitReportFindings(&args); (err != nil) != tc.rejected {
				t.Fatalf("findings admission = %v, want rejected: %t", err, tc.rejected)
			}
			if (args.Findings != nil) != tc.preserve {
				t.Fatalf("decoded findings = %v, want present: %t", args.Findings, tc.preserve)
			}
		})
	}
}
