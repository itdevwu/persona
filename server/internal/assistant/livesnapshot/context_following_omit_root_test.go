package livesnapshot_test

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/prompts"
)

// The inbox section has its own omission step before scheduled follow-ups: its heading and total stay within budget.
func TestFitSnapshotFollowingOmitsBeforeFollowups(t *testing.T) {
	now := time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)
	following := make([]prompts.SnapshotFollowing, 5)
	for i := range following {
		following[i].Title = "不应出现的跟进标题"
	}
	followups := make([]prompts.SnapshotFollowup, 80)
	for i := range followups {
		followups[i] = prompts.SnapshotFollowup{At: now, Label: strings.Repeat("定时跟进", 20)}
	}
	s := prompts.Snapshot{
		Now: now, Zone: "UTC", FollowingEnabled: true, Following: following, FollowingTotal: 7,
		Followups: followups, FollowupsTotal: len(followups),
	}
	if got := utf8.RuneCountInString(prompts.RenderSnapshot(s)); got <= snapshotBudget {
		t.Fatalf("fixture has only %d characters, want more than %d", got, snapshotBudget)
	}
	out := fitSnapshot(s)
	if got := utf8.RuneCountInString(out); got > snapshotBudget {
		t.Fatalf("fitted snapshot has %d characters, budget is %d", got, snapshotBudget)
	}
	want := "- 在跟的事（7 件）：这份快照放不下，没列出来，收件箱在 App 里看"
	if !strings.Contains(out, want) {
		t.Errorf("omitted following section lost its total or explanation %q:\n%s", want, out)
	}
	if strings.Contains(out, "不应出现的跟进标题") {
		t.Errorf("omitted following details remained:\n%s", out)
	}
	if strings.Contains(out, strings.TrimSpace(prompts.SnapshotCut())) {
		t.Errorf("the follow-up omissions should make this fixture fit without cutting:\n%s", out)
	}
}
