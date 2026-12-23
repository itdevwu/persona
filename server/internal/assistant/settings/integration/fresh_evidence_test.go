package integration_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

// TestFreshDatabasePriorManagerEvidence is build-tag free: a Core-only first start seeds its sandbox, and the
// early freeze must record "no previous manager" before that seed. A later Full start then cannot mistake the
// Core-only sandbox for old-manager evidence and switch Weekly Review on.
func TestFreshDatabasePriorManagerEvidence(t *testing.T) {
	store := moduleSettingsStore(t)
	ctx := t.Context()
	if err := store.FreezeBuiltinPriorManager(ctx); err != nil {
		t.Fatal(err)
	}
	// The sandbox seed happens after the freeze in the real startup.
	if err := store.PutSetting(ctx, "extension_sandbox", map[string]any{"seeded": true}); err != nil {
		t.Fatal(err)
	}
	if err := store.FreezeBuiltinPriorManager(ctx); err != nil {
		t.Fatal(err)
	}
	var prior bool
	found, err := store.Setting(ctx, db.BuiltinPriorManagerKey, &prior)
	if err != nil || !found || prior {
		t.Fatalf("prior-manager evidence = %v, %v, %v; want a frozen false", found, prior, err)
	}
}

// TestExplicitLegacyChoiceIsPriorManagerEvidence keeps the upgrade signal for a real old install even when no
// weekly settings survive.
func TestExplicitLegacyChoiceIsPriorManagerEvidence(t *testing.T) {
	store := moduleSettingsStore(t)
	ctx := t.Context()
	if err := store.PutSetting(ctx, db.ModulesSettingKey, db.ModuleSwitch{Disabled: []string{"briefing"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.FreezeBuiltinPriorManager(ctx); err != nil {
		t.Fatal(err)
	}
	var prior bool
	if found, err := store.Setting(ctx, db.BuiltinPriorManagerKey, &prior); err != nil || !found || !prior {
		t.Fatalf("prior-manager evidence = %v, %v, %v; want true", found, prior, err)
	}
}
