package extmgr

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
)

// TestFreshMemoryOnlyStartupPostgres runs in both the ordinary and persona_core_only test binaries: a real
// database restart keeps a fresh standard built-in out of the plugins table, an unrelated older package keeps
// its row, and the first owner switch inserts only the changed installation.
func TestFreshMemoryOnlyStartupPostgres(t *testing.T) {
	store := isolatedExtensionStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	unrelated := extension.Record{
		ID: "older-package", Source: extension.SourceInstalled, Version: "1.0.0",
		Manifest: json.RawMessage(`{"manifest_version":1,"id":"older-package","name":"Older","version":"1.0.0"}`),
		Enabled:  true, InstalledAt: now, UpdatedAt: now, NewInstallation: true,
	}
	if err := store.PutExtension(ctx, unrelated); err != nil {
		t.Fatal(err)
	}
	manifest, err := extension.Parse([]byte(`{"manifest_version":1,"id":"fresh-standard","name":"Fresh","version":"1.0.0",
		"engines":{"plugin_protocol":1},"activation_events":["on_call"],
		"contributes":{"ui":[{"id":"home","title":"Home","placement":"extension_page"}]},
		"runtime":{"command":"personad","args":["fresh-standard"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	load := func() *extension.Registry {
		t.Helper()
		reg := extension.NewRegistry(t.TempDir(), store, nil, 0)
		if err := reg.AddStandardBuiltin(manifest, true, nil); err != nil {
			t.Fatal(err)
		}
		if err := reg.Load(ctx); err != nil {
			t.Fatal(err)
		}
		p := reg.SnapshotExact("fresh-standard")
		if p == nil || p.Problem != "" || !p.Record.Enabled || !p.Record.MemoryOnlyBuiltin() {
			t.Fatalf("fresh built-in: %+v", p)
		}
		if p.Record.InstalledAt.IsZero() || p.Record.UpdatedAt.IsZero() || !p.Record.TrustedBuiltin() {
			t.Fatalf("runtime identity missing: %+v", p.Record)
		}
		return reg
	}
	first := load()
	load() // restart: still no default row
	rows, err := store.Extensions(ctx)
	if err != nil || len(rows) != 1 || rows[0].ID != "older-package" {
		t.Fatalf("fresh startup wrote defaults or lost the unrelated row: %+v, %v", rows, err)
	}
	if err := first.SetEnabled(ctx, "fresh-standard", false, "owner"); err != nil {
		t.Fatal(err)
	}
	rows, err = store.Extensions(ctx)
	if err != nil || len(rows) != 2 {
		t.Fatalf("first switch rows: %+v, %v", rows, err)
	}
	var saved extension.Record
	for _, row := range rows {
		if row.ID == "fresh-standard" {
			saved = row
		}
	}
	if saved.Enabled || saved.InstalledAt.IsZero() || saved.UpdatedAt.IsZero() {
		t.Fatalf("first switch did not persist the disabled slot: %+v", saved)
	}
}
