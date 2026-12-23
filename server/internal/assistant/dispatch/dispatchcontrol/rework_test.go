package dispatchcontrol

import (
	"testing"
	"time"
)

func TestKeepReworkRoundsExcludesExternalInputAndPriorCycle(t *testing.T) {
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	reopen := base.Add(24 * time.Hour)
	at := func(hours float64) time.Time { return base.Add(time.Duration(hours * float64(time.Hour))) }
	reviews := []struct {
		at        time.Time
		verdict   string
		kind      string
		userCheck bool
	}{
		// Before the reopen: old-cycle reworks must not count.
		{at(1), "rework", "repeated_error", false},
		{at(2), "rework", "external_input", false},
		{at(3), "accepted", "", false},
		// New cycle: two real quality reworks plus one external input.
		{reopen.Add(time.Hour), "rework", "repeated_error", false},
		{reopen.Add(2 * time.Hour), "rework", "external_input", false},
		{reopen.Add(3 * time.Hour), "rework", "substantive_new", false},
	}
	read := func(i int) (time.Time, string, string, bool) {
		r := reviews[i]
		return r.at, r.verdict, r.kind, r.userCheck
	}
	if got := KeepReworkRounds(&reopen, len(reviews), read); got != 2 {
		t.Fatalf("KeepReworkRounds = %d, want 2 (two non-external new-cycle reworks)", got)
	}
	// Without a reopen anchor the middle acceptance closes the older window, but the newer reworks after it count:
	// two non-external rounds (the external_input is excluded).
	if got := KeepReworkRounds(nil, len(reviews), read); got != 2 {
		t.Fatalf("KeepReworkRounds without reopen = %d, want 2 (newer window after acceptance)", got)
	}
}

// A task sent back only for the owner's added requirements (external_input), even repeatedly, must read zero
// escalation rounds: keepSwitch then keeps the current candidate instead of re-picking (the old Supervision.Round
// counted these and could trigger a model switch after pure external follow-ups).
func TestKeepReworkRoundsIgnoresPureExternalInput(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	reviews := []struct {
		verdict string
		kind    string
	}{
		{"rework", "external_input"},
		{"rework", "external_input"},
		{"rework", "external_input"},
	}
	read := func(i int) (time.Time, string, string, bool) {
		return now, reviews[i].verdict, reviews[i].kind, false
	}
	if got := KeepReworkRounds(nil, len(reviews), read); got != 0 {
		t.Fatalf("pure external_input rounds = %d, want 0", got)
	}
}

func TestKeepReworkRoundsStopsAtAcceptanceAndCancellation(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	reviews := []struct {
		verdict   string
		kind      string
		userCheck bool
	}{
		{"rework", "repeated_error", false},
		{"accepted", "", true}, // owner user_check acceptance does not close the blocking window
		{"rework", "low_roi_edge", false},
		{"accepted", "", false},
		{"rework", "repeated_error", false},
	}
	read := func(i int) (time.Time, string, string, bool) {
		r := reviews[i]
		return now, r.verdict, r.kind, r.userCheck
	}
	// The latest rework counts; the plain acceptance before it stops the walk, so the older reworks do not.
	if got := KeepReworkRounds(nil, len(reviews), read); got != 1 {
		t.Fatalf("KeepReworkRounds = %d, want 1", got)
	}
	reviews[3].verdict = "cancelled"
	if got := KeepReworkRounds(nil, len(reviews), read); got != 1 {
		t.Fatalf("cancelled boundary: KeepReworkRounds = %d, want 1", got)
	}
}

func TestLadderHistoryFoldsPreReopenReviewsToAccepted(t *testing.T) {
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	reopen := base.Add(24 * time.Hour)
	reviews := []ReworkReview{
		NewReworkReview("rework", "repeated_error", false, 1, base.Add(time.Hour), nil),
		NewReworkReview("rework", "repeated_error", false, 2, reopen.Add(time.Hour), nil),
	}
	read := func(i int) ReworkReview { return reviews[i] }
	vs, ks := LadderHistory(read, len(reviews), &reopen)
	if vs[0] != ReworkAcceptedVerdict || ks[0] != "" {
		t.Fatalf("pre-reopen row = %q/%q, want accepted/empty", vs[0], ks[0])
	}
	if vs[1] != "rework" || ks[1] != "repeated_error" {
		t.Fatalf("post-reopen row = %q/%q, want rework/repeated_error", vs[1], ks[1])
	}
	// No reopen anchor: rows pass through unchanged.
	vs, ks = LadderHistory(read, len(reviews), nil)
	if vs[0] != "rework" || ks[0] != "repeated_error" {
		t.Fatalf("untruncated history = %q/%q", vs[0], ks[0])
	}
}
