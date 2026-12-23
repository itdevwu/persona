package projectreview

import (
	"testing"
)

func TestProjectReviewOutcomeTriageOnlyIsReviewOnly(t *testing.T) {
	cases := []struct {
		reply          string
		triage, scoped bool
		want           string
	}{
		{"done\nPROJECT_REVIEW_RECEIPT id-1 triage_only", true, false, "triage_only"},
		{"PROJECT_REVIEW_RECEIPT id-1 triage_only", false, true, ""},
		{"PROJECT_REVIEW_RECEIPT id-1 facts_recorded", false, true, "facts_recorded"},
		{"PROJECT_REVIEW_RECEIPT id-1 facts_recorded", true, false, ""},
		{"PROJECT_REVIEW_RECEIPT id-2 no_change", false, true, ""},
		// downgraded: the scoped attempt may have landed before the triage resend
		{"PROJECT_REVIEW_RECEIPT id-1 no_change", true, true, "no_change"},
		{"PROJECT_REVIEW_RECEIPT id-1 triage_only", true, true, "triage_only"},
	}
	for _, c := range cases {
		if got := Outcome(c.reply, "id-1", c.triage, c.scoped); got != c.want {
			t.Errorf("%q triage=%v scoped=%v: got %q, want %q", c.reply, c.triage, c.scoped, got, c.want)
		}
	}
}
