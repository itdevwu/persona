package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/health/internal/legacyio"
)

func TestLegacyMigrationModeIsolatedFromOrdinaryProgram(t *testing.T) {
	ordinary := newService(Options{}).program()
	if ordinary.Namespaces[legacyMigrationNamespace] != nil {
		t.Fatal("ordinary Health program exposes the migration namespace")
	}
	if ordinary.UI[homeUI].Render == nil || len(ordinary.Shortcuts) == 0 {
		t.Fatal("ordinary program lost its home/shortcuts")
	}

	if !legacyMigrationProcess([]string{"--health-legacy-migration"}) {
		t.Fatal("migration argv not recognized")
	}
	if legacyMigrationProcess(nil) || legacyMigrationProcess([]string{"--other"}) {
		t.Fatal("unrelated argv entered migration mode")
	}

	migration := newService(Options{})
	migration.migrationMode = true
	migration.migration = &migrationService{context: legacyMigrationContext{Token: "secret", Installation: "install"}}
	program := migration.program()
	if program.UI != nil || program.Shortcuts != nil {
		t.Fatal("migration process exposes ordinary contributions")
	}
	if program.Namespaces[legacyMigrationNamespace] == nil {
		t.Fatal("migration namespace missing")
	}
}

func TestLegacyMigrationHandlerRequiresContextAndDeterministic(t *testing.T) {
	svc := &migrationService{context: legacyMigrationContext{Token: "secret", Installation: "install"}}
	rows := json.RawMessage(`{"installation_id":"install","tells":[{"id":"t1","client_id":"c1","created_at":"2026-12-22T00:00:00Z","updated_at":"2026-12-22T00:00:00Z","status":"received","text":"x"}]}`)
	call := func(token, domain string) (any, error) {
		params, _ := json.Marshal(map[string]any{
			"version": legacyio.FormatVersion, "domain": domain, "token": token, "rows": rows,
		})
		return svc.handler(context.Background(), "convert", params)
	}
	if _, err := call("wrong", "devices"); err == nil {
		t.Fatal("accepted wrong token")
	}
	if _, err := call("secret", "unknown"); err == nil {
		t.Fatal("accepted unknown domain")
	}
	first, err := call("secret", "devices")
	if err != nil {
		t.Fatal(err)
	}
	second, err := call("secret", "devices")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(second)
	if string(a) != string(b) {
		t.Fatal("same input produced different responses")
	}
	if _, err := svc.handler(context.Background(), "publish", nil); err == nil {
		t.Fatal("accepted non-convert method")
	}
}

func TestAllLegacyDomainsRegistered(t *testing.T) {
	for _, domain := range []string{"intake", "strength", "archive", "devices"} {
		if legacyConverters[domain] == nil {
			t.Fatalf("domain %s not registered", domain)
		}
	}
	if len(legacyConverters) != 4 {
		t.Fatalf("converter count = %d, want exactly the four Health domains", len(legacyConverters))
	}
}

var _ = ext.Protocol
