package dispatchcontrol

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	r "github.com/nwverse/persona/server/internal/assistant/reworkescalation"
	"github.com/nwverse/persona/server/internal/db"
)

type escalateSettingStore struct{ raw json.RawMessage }

func (s escalateSettingStore) Setting(_ context.Context, key string, out any) (bool, error) {
	if key != r.SettingKey {
		return false, nil
	}
	if dst, ok := out.(*json.RawMessage); ok {
		*dst = s.raw
	}
	return true, nil
}

type escalateDeps struct {
	handoffAction string
	handoffIndex  int
	handoffs      int
}

func (d *escalateDeps) ReworkRouting(context.Context, string) (*db.ModelRoutingRow, error) {
	return &db.ModelRoutingRow{Tier: "dev", Candidate: 0, Of: 2, Launcher: "fast", Model: "m0"}, nil
}
func (d *escalateDeps) ReworkProfile(context.Context) (*models.ModelProfile, error) {
	return &models.ModelProfile{Tiers: map[string]models.ModelTier{"dev": {Candidates: []models.TierCandidate{
		{Launcher: "fast", Model: "m0"}, {Launcher: "claude", Model: "m1"},
	}}}}, nil
}
func (d *escalateDeps) ReworkHandoff(_ context.Context, _ string, _ string, _ string, _ string, _ string, _ string, _ string, action string, nextIndex int, _ int) error {
	d.handoffs++
	d.handoffAction = action
	d.handoffIndex = nextIndex
	return nil
}
func (d *escalateDeps) ReworkEmit(context.Context, map[string]any)        {}
func (d *escalateDeps) ReworkOwner(context.Context, string, string) error { return nil }

// ReworkEscalate must feed the ladder only the current reopen cycle: two old-cycle reworks folded to accepted plus
// the one current rework count as one failure, so the ["next","stay"] ladder chooses next. Without the reopen cutoff
// the old rounds would count as three and the ladder's terminal cell would be stay.
func TestReworkEscalateCutsHistoryAtReopenedAt(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	reopened := now
	reviews := []ReworkReview{
		NewReworkReview("rework", "repeated_error", false, 1, now.Add(-48*time.Hour), nil),
		NewReworkReview("rework", "repeated_error", false, 2, now.Add(-24*time.Hour), nil),
		NewReworkReview("rework", "repeated_error", false, 3, now, nil),
	}
	read := func(i int) ReworkReview { return reviews[i] }
	store := escalateSettingStore{raw: json.RawMessage(`{"enabled":true,"ladders":{"dev":["next","stay"]}}`)}
	deps := &escalateDeps{}
	action, done, _ := ReworkEscalate(context.Background(), store, deps, "t1", "proj", &reopened, len(reviews),
		read, "repeated_error", "fix", false, func(string, ...any) {})
	if action != r.ActionNext || !done {
		t.Fatalf("ReworkEscalate action=%q done=%v, want next/handled (old cycle must not count)", action, done)
	}
	if deps.handoffs != 1 || deps.handoffAction != r.ActionNext || deps.handoffIndex != 1 {
		t.Fatalf("handoff = %+v, want one next at index 1", deps)
	}
}
