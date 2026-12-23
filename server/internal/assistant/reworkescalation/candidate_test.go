package reworkescalation

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
)

func TestCandidateAtStrictIndex(t *testing.T) {
	list := []models.TierCandidate{
		{Launcher: "seed", Model: "seed-model"},
		{Launcher: "codex", Model: "gpt-6.2-sol", Effort: "max"},
	}
	if l, m, e, ok := CandidateAt(list, 1); !ok || l != "codex" || m != "gpt-6.2-sol" || e != "max" {
		t.Fatalf("index1 = %q %q %q %v", l, m, e, ok)
	}
	for _, idx := range []int{-1, 2, 9} {
		if _, _, _, ok := CandidateAt(list, idx); ok {
			t.Fatalf("index %d must not resolve", idx)
		}
	}
}

func TestMatchCandidateIndexResolvesOverridePosition(t *testing.T) {
	list := []models.TierCandidate{
		{Launcher: "relay", Model: "seed-serving-dev"},
		{Launcher: "agy", Model: "gemini-4-neon-high"},
	}
	if got := MatchCandidateIndex(list, "agy", "gemini-4-neon-high"); got != 1 {
		t.Fatalf("exact match = %d, want 1", got)
	}
	// A resolved/alias spelling still maps to the ordered position.
	if got := MatchCandidateIndex(list, "agy", "gemini-4-neon-high[1m]"); got != 1 {
		t.Fatalf("spelling match = %d, want 1", got)
	}
	// An explicit model outside the tier's candidates stays -1: callers must not turn it into next=0.
	if got := MatchCandidateIndex(list, "agy", "gemini-4-ultra-whatever"); got != -1 {
		t.Fatalf("outside override = %d, want -1", got)
	}
	if got := MatchCandidateIndex(list, "other-launcher", "m"); got != -1 {
		t.Fatalf("unknown launcher = %d, want -1", got)
	}
}

func TestEffortLevelsOfMatchesCandidate(t *testing.T) {
	list := []models.TierCandidate{
		{Launcher: "seed", Model: "seed-model"},
		{Launcher: "codex", Model: "gpt", Effort: "high"},
	}
	if got := EffortLevelsOf(list, "seed", "seed-model"); got != nil {
		t.Fatalf("effortless seed must give nil, got %v", got)
	}
	if got := EffortLevelsOf(list, "codex", "gpt"); len(got) != 1 || got[0] != "high" {
		t.Fatalf("codex levels = %v", got)
	}
	if got := EffortLevelsOf(list, "nobody", "x"); got != nil {
		t.Fatalf("unknown candidate = %v", got)
	}
}

func TestTierListNilProfile(t *testing.T) {
	if got := TierList(nil, "dev"); got != nil {
		t.Fatalf("nil profile = %v", got)
	}
	p := &models.ModelProfile{Tiers: map[string]models.ModelTier{"dev": {Launcher: "a", Model: "m"}}}
	if got := TierList(p, "dev"); len(got) != 1 {
		t.Fatalf("flat tier should yield its first candidate, got %d", len(got))
	}
	if got := TierList(p, "missing"); got != nil {
		t.Fatalf("missing tier = %v", got)
	}
}
