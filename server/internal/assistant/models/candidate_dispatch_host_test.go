package models

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A start with the previous Agent's dispatch keeps that candidate while it is listed, present and healthy; a clear
// problem (two rework rounds, three failed starts in a row) re-picks among the others with the rule named; a candidate
// gone from the list, another tier, or one this computer cannot run now leaves the usual choice (#14701).
func TestTierPickKeepsThePreviousCandidate(t *testing.T) {
	s, _ := pickerServiceL2(t, map[string]ModelTier{
		"dev":   {Launcher: "fast", Model: "m1", Candidates: []TierCandidate{{Launcher: "fast", Model: "m1"}, {Launcher: "claude", Model: "m2"}}, Aliases: []string{"standard"}},
		"gone":  {Launcher: "missing", Model: "m0", Candidates: []TierCandidate{{Launcher: "missing", Model: "m0"}, {Launcher: "fast", Model: "m1"}}},
		"one":   {Launcher: "claude", Model: "m2"},
		"other": {Launcher: "claude", Model: "m3"},
	})
	ctx := context.Background()
	prev := func(tier string, i int, launcher, model string) TaskDispatch {
		return TaskDispatch{Tier: tier, Candidate: i, Of: 2, Launcher: launcher, Model: model, Reason: "first"}
	}
	cases := []struct {
		name      string
		tier      string
		keep      *TierKeep
		candidate int
		reason    string
		rule      string
	}{
		{name: "no previous dispatch: the usual choice", tier: "dev", candidate: 0, reason: DispatchFirst},
		{name: "kept", tier: "dev", keep: &TierKeep{Prev: prev("dev", 1, "claude", "m2")}, candidate: 1, reason: DispatchKept},
		{name: "kept where the list moved it", tier: "dev", keep: &TierKeep{Prev: prev("dev", 0, "claude", "m2")}, candidate: 1, reason: DispatchKept},
		{name: "kept under an alias of the tier", tier: "dev", keep: &TierKeep{Prev: prev("standard", 1, "claude", "m2")}, candidate: 1, reason: DispatchKept},
		{name: "no longer listed: picked again", tier: "dev", keep: &TierKeep{Prev: prev("dev", 1, "claude", "m9")}, candidate: 0, reason: DispatchFirst},
		{name: "another tier's dispatch is not this one's", tier: "dev", keep: &TierKeep{Prev: prev("other", 0, "claude", "m2")}, candidate: 0, reason: DispatchFirst},
		{name: "not on this computer: picked again", tier: "gone", keep: &TierKeep{Prev: prev("gone", 0, "missing", "m0")}, candidate: 1, reason: DispatchUnavailable},
		{name: "one rework keeps", tier: "dev", keep: &TierKeep{Prev: prev("dev", 1, "claude", "m2"), Rework: 1}, candidate: 1, reason: DispatchKept},
		{name: "two reworks move to a stronger candidate", tier: "dev", keep: &TierKeep{Prev: prev("dev", 0, "fast", "m1"), Rework: 2}, candidate: 1, reason: DispatchSwitched, rule: SwitchRework},
		{name: "two reworks at the top never move backwards", tier: "dev", keep: &TierKeep{Prev: prev("dev", 1, "claude", "m2"), Rework: 2}, candidate: 1, reason: DispatchKept, rule: SwitchRework},
		{name: "three failed starts switch", tier: "dev", keep: &TierKeep{Prev: func() TaskDispatch { d := prev("dev", 0, "fast", "m1"); d.Failed = 3; return d }()},
			candidate: 1, reason: DispatchSwitched, rule: SwitchFailing},
		{name: "one candidate is kept", tier: "one", keep: &TierKeep{Prev: prev("one", 0, "claude", "m2")}, candidate: 0, reason: DispatchKept},
		{name: "one candidate stays despite a rule", tier: "one", keep: &TierKeep{Prev: prev("one", 0, "claude", "m2"), Rework: 3}, candidate: 0, reason: DispatchKept, rule: SwitchRework},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pick, err := s.PickTierCandidate(ctx, c.tier, TierFacts{Machine: "server", Keep: c.keep})
			if err != nil {
				t.Fatal(err)
			}
			if pick.Candidate != c.candidate || pick.Reason != c.reason {
				t.Fatalf("picked %d (%s), want %d (%s): %+v", pick.Candidate, pick.Reason, c.candidate, c.reason, pick)
			}
			if got, _ := pick.Args["rule"].(string); got != c.rule {
				t.Fatalf("rule %q, want %q (%v)", got, c.rule, pick.Args)
			}
			d := pick.Dispatch()
			if c.reason == DispatchKept || c.reason == DispatchSwitched {
				if _, ok := d.Args["from"]; !ok {
					t.Fatalf("a %s dispatch does not say where from: %+v", c.reason, d)
				}
			}
		})
	}
}

// Even when the ranker/scorer proposes an earlier (weaker) candidate after the current one was excluded, a rework
// escalation must accept only a later position; it must never downgrade. A usable later candidate wins.
func TestReworkSwitchNeverAcceptsALowerCandidate(t *testing.T) {
	s, f := pickerServiceL2(t, map[string]ModelTier{
		"dev": {Launcher: "fast", Model: "m0", Candidates: []TierCandidate{
			{Launcher: "fast", Model: "m0"}, {Launcher: "claude", Model: "m1"}, {Launcher: "agy", Model: "m2"},
		}},
	})
	f.launcherList = []proto.Launcher{{Name: "fast", Agent: "claude"}, {Name: "claude", Agent: "claude"}, {Name: "agy", Agent: "agy"}}
	// The ranker ignores direction and proposes candidate 0; the rework guard must override to the usable later slot.
	s.tierRank = func(context.Context, TierRankInput) (int, string, bool) { return 0, "score", true }
	keep := &TierKeep{Prev: TaskDispatch{Tier: "dev", Candidate: 1, Of: 3, Launcher: "claude", Model: "m1", Reason: "first"}, Rework: 2}
	pick, err := s.PickTierCandidate(context.Background(), "dev", TierFacts{Machine: "server", Keep: keep})
	if err != nil {
		t.Fatal(err)
	}
	if pick.Reason != DispatchSwitched || pick.Candidate != 2 {
		t.Fatalf("rework pick = candidate %d (%s), want 2 switched upward: %+v", pick.Candidate, pick.Reason, pick)
	}

	// If no later candidate is usable, keep the current candidate instead of falling back to the ranker's lower pick.
	s.tierRank = func(context.Context, TierRankInput) (int, string, bool) { return 0, "score", true }
	keepTop := &TierKeep{Prev: TaskDispatch{Tier: "dev", Candidate: 2, Of: 3, Launcher: "agy", Model: "m2", Reason: "first"}, Rework: 2}
	pick, err = s.PickTierCandidate(context.Background(), "dev", TierFacts{Machine: "server", Keep: keepTop})
	if err != nil {
		t.Fatal(err)
	}
	if pick.Reason != DispatchKept || pick.Candidate != 2 || pick.Args["no_higher_candidate"] != true {
		t.Fatalf("top rework pick = %d (%s) %v, want kept 2/no_higher_candidate", pick.Candidate, pick.Reason, pick.Args)
	}
}

// Several candidates: the scorer chooses and its lines (score, headroom, efficiency) go to the model_routing detail;
// with no data the first usable candidate wins, as without scoring.
func TestScoredPickRecordsItsDetail(t *testing.T) {
	s, _ := pickerServiceL2(t, map[string]ModelTier{
		"dev": {Launcher: "fast", Model: "m1", Candidates: []TierCandidate{{Launcher: "fast", Model: "m1"}, {Launcher: "claude", Model: "m2"}}},
	})
	pick, err := s.PickTierCandidate(context.Background(), "dev", TierFacts{Machine: "server"})
	if err != nil {
		t.Fatal(err)
	}
	if pick.Candidate != 0 || pick.Reason != DispatchFirst || len(pick.Scores) != 2 || pick.Scores[0].Score == nil || pick.Scores[1].Score == nil {
		t.Fatalf("pick: %+v", pick)
	}
	var detail ModelRoutingDetail
	if err := json.Unmarshal(ModelRoutingOf(pick, "server").Detail, &detail); err != nil || len(detail.Scores) != 2 || detail.Scores[1].Launcher != "claude" {
		t.Fatalf("detail: %+v %v", detail, err)
	}
	// A score that differs lands on the plan card with the candidates' lines.
	pick.Candidate, pick.Reason = 1, DispatchScore
	if d := pick.Dispatch(); d.Reason != DispatchScore || d.Args["candidates"] == nil {
		t.Fatalf("dispatch: %+v", d)
	}
}
