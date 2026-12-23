package reworkescalation

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/db"
)

type fakeBridgeDeps struct {
	row      *db.ModelRoutingRow
	profile  *models.ModelProfile
	handoffs []handoffCall
	owners   []string
}

type handoffCall struct {
	action   string
	idx      int
	launcher string
	model    string
}

func (d *fakeBridgeDeps) ReworkRouting(context.Context, string) (*db.ModelRoutingRow, error) {
	return d.row, nil
}
func (d *fakeBridgeDeps) ReworkProfile(context.Context) (*models.ModelProfile, error) {
	return d.profile, nil
}
func (d *fakeBridgeDeps) ReworkHandoff(_ context.Context, _, machine, launcher, model, _, tier, _, action string, idx, _ int) error {
	d.handoffs = append(d.handoffs, handoffCall{action: action, idx: idx, launcher: launcher, model: model})
	return nil
}
func (d *fakeBridgeDeps) ReworkEmit(context.Context, map[string]any) {}
func (d *fakeBridgeDeps) ReworkOwner(_ context.Context, id, _ string) error {
	d.owners = append(d.owners, id)
	return nil
}

func overrideCfg() Config {
	cfg := execEnabledCfg()
	cfg.ladders["dev"] = []string{ActionNext, ActionStay}
	return cfg
}

func overrideProfile() *models.ModelProfile {
	return &models.ModelProfile{Tiers: map[string]models.ModelTier{"dev": {
		Candidates: []models.TierCandidate{
			{Launcher: "relay", Model: "seed-serving-dev"},
			{Launcher: "agy", Model: "gemini-4-neon-high"},
		},
	}}}
}

// A candidate=-1 override whose model is outside the tier list must not escalate to next=0: Run hands back to the
// ordinary send on the explicit model and starts no downgrade continuation.
func TestBridgeRunOutsideOverrideNeverNextZero(t *testing.T) {
	deps := &fakeBridgeDeps{
		row:     &db.ModelRoutingRow{Tier: "dev", Candidate: -1, Of: 2, Launcher: "agy", Model: "gemini-4-ultra-outside"},
		profile: overrideProfile(),
	}
	b := NewBridge(deps)
	action, handled, err := b.Run(context.Background(), overrideCfg(), "t1", "mac", "repeated_error", "feedback",
		[]string{"rework"}, []string{"repeated_error"})
	if err != nil {
		t.Fatal(err)
	}
	if handled || action != ActionRetry {
		t.Fatalf("outside override Run = %q handled=%v, want retry/not handled", action, handled)
	}
	if len(deps.handoffs) != 0 {
		t.Fatalf("must not start a continuation, got %+v", deps.handoffs)
	}
}

// A candidate=-1 override that still matches a tier candidate by launcher/model is resolved to its real position and
// may still climb from there.
func TestBridgeRunListedOverrideResolvesPositionAndClimbs(t *testing.T) {
	deps := &fakeBridgeDeps{
		row:     &db.ModelRoutingRow{Tier: "dev", Candidate: -1, Of: 2, Launcher: "relay", Model: "seed-serving-dev"},
		profile: overrideProfile(),
	}
	b := NewBridge(deps)
	action, handled, err := b.Run(context.Background(), overrideCfg(), "t1", "mac", "repeated_error", "feedback",
		[]string{"rework"}, []string{"repeated_error"})
	if err != nil {
		t.Fatal(err)
	}
	if !handled || action != ActionNext {
		t.Fatalf("listed override Run = %q handled=%v, want next/handled", action, handled)
	}
	if len(deps.handoffs) != 1 || deps.handoffs[0].idx != 1 || deps.handoffs[0].action != ActionNext {
		t.Fatalf("handoffs = %+v, want next index 1", deps.handoffs)
	}
}

// At the resolved top, the same override keeps the explicit model on a retry rather than moving backwards.
func TestBridgeRunListedTopOverrideRetriesSameModel(t *testing.T) {
	deps := &fakeBridgeDeps{
		row:     &db.ModelRoutingRow{Tier: "dev", Candidate: -1, Of: 2, Launcher: "agy", Model: "gemini-4-neon-high"},
		profile: overrideProfile(),
	}
	b := NewBridge(deps)
	action, handled, err := b.Run(context.Background(), overrideCfg(), "t1", "mac", "repeated_error", "feedback",
		[]string{"rework"}, []string{"repeated_error"})
	if err != nil {
		t.Fatal(err)
	}
	if handled || action != ActionRetry {
		t.Fatalf("top override Run = %q handled=%v, want retry/not handled", action, handled)
	}
	if len(deps.handoffs) != 0 {
		t.Fatalf("top override must not hand off, got %+v", deps.handoffs)
	}
}
