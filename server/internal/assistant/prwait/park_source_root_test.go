//go:build !assistant_shard || assistant_repo_pr

package prwait_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/prwait"
)

func TestParkWaitsOnRecordedSource(t *testing.T) {
	const source = "https://github.com/example/app/pull/12"
	for _, tc := range []struct {
		name, kind, waiting, url string
		ready, want              bool
	}{
		{"recorded source", "merge_review", "someone_else", source, true, true},
		{"canonical object", "merge_review", "someone_else", "https://GitHub.com/Example/App/pull/12/?tab=checks#discussion", true, true},
		{"different repository", "merge_review", "someone_else", "https://github.com/example/other/pull/12", true, false},
		{"different number", "merge_review", "someone_else", "https://github.com/example/app/pull/120", true, false},
		{"different provider", "merge_review", "someone_else", "https://git.example.org/example/app/-/merge_requests/12", true, false},
		{"missing source", "merge_review", "someone_else", "", true, false},
		{"path is not the object", "merge_review", "someone_else", source + "/files", true, false},
		{"source embedded in another URL", "merge_review", "someone_else", "https://example.org/redirect/" + source, true, false},
		{"not ready", "merge_review", "someone_else", source, false, false},
		{"person reply", "person_reply", "someone_else", "", false, false},
		{"external event", "external_event", "external_event", source, false, false},
		{"date", "date", "date", "", false, false},
		{"inconsistent kind", "merge_review", "external_event", source, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evidence := prwait.NewParkEvidence(tc.kind, tc.url, tc.ready)
			r := prwait.NewParkReview(tc.waiting, "PR #12: "+source, evidence, false, false)
			if got := prwait.ParkWaitsOnPR(r, source); got != tc.want {
				t.Fatalf("recorded source match = %v, want %v", got, tc.want)
			}
		})
	}
	legacy := prwait.NewParkReview("someone_else", "Waiting for PR #12", nil, false, false)
	if !prwait.ParkWaitsOnPR(legacy, source) {
		t.Fatal("a legacy park lost its reason-based compatibility")
	}
}

func TestParkWaitsOnPR(t *testing.T) {
	url := "https://github.com/example/app/pull/12"
	for reason, want := range map[string]bool{
		"Waiting for the maintainers to merge " + url:                   true,
		"Waiting for review of https://github.com/Example/App/pull/12":  true,
		"PR #12 waits for the maintainer":                               true,
		"The design team has to pick the icon set first":                false,
		"Waiting for https://github.com/example/app/pull/120 to merge":  false,
		"Waiting for https://github.com/example/other/pull/12 to merge": false,
		"Release 2.1 has to ship first (#120)":                          false,
	} {
		r := prwait.NewParkReview("someone_else", reason, nil, false, false)
		if got := prwait.ParkWaitsOnPR(r, url); got != want {
			t.Errorf("%q: %v, want %v", reason, got, want)
		}
	}
	datePark := prwait.NewParkReview("date", "PR #12", nil, false, false)
	if prwait.ParkWaitsOnPR(datePark, url) {
		t.Error("a date park waits on the PR")
	}
}
