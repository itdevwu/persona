package extmgr

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
)

func healthTestExtension(t *testing.T) *extension.Extension {
	t.Helper()
	raw, err := os.ReadFile("../../../extensions/health/persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	full, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	installed := time.UnixMicro(1766476800123456).UTC()
	record := extension.Record{
		ID: healthProviderID, Source: extension.SourceInstalled, Version: full.Version,
		Enabled: true, InstalledAt: installed, UpdatedAt: installed,
		Granted: full.Permissions, GrantedDigest: extension.Digest(full),
	}
	return &extension.Extension{Record: record, Full: full, Manifest: full}
}

func healthTestTarget(p *extension.Extension) db.HealthAuthorityTarget {
	return db.HealthAuthorityTarget{
		Extension: healthProviderID, StorageKey: p.Record.StorageKey(), SpaceID: "space-stable-1",
		InstallationGeneration: p.Record.InstalledAt.UnixMicro(),
	}
}

func TestHealthInstallationMatchesExactClaimedTarget(t *testing.T) {
	p := healthTestExtension(t)
	target := healthTestTarget(p)
	matched, enabled := healthInstallationMatches(p, target.SpaceID, true, target, db.HealthAuthorityEvidence{})
	if !matched || !enabled {
		t.Fatalf("valid claimed installation rejected: matched=%v enabled=%v", matched, enabled)
	}
}

func TestHealthInstallationRejectsWrongSourceSpaceGenerationGrantsAndContributions(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*testing.T, *extension.Extension, *db.HealthAuthorityTarget)
	}{
		{name: "hub.json source", mutate: func(_ *testing.T, p *extension.Extension, _ *db.HealthAuthorityTarget) {
			p.Record.Source = extension.SourceHubJSON
		}},
		{name: "attached remote runtime", mutate: func(_ *testing.T, p *extension.Extension, _ *db.HealthAuthorityTarget) {
			p.Record.Remote = &extension.Remote{Package: true, RPCSocket: "attach.sock"}
		}},
		{name: "different package id", mutate: func(_ *testing.T, p *extension.Extension, _ *db.HealthAuthorityTarget) {
			p.Record.ID = "health-other"
		}},
		{name: "load problem", mutate: func(_ *testing.T, p *extension.Extension, _ *db.HealthAuthorityTarget) {
			p.Problem = "missing program"
		}},
		{name: "wrong storage key", mutate: func(_ *testing.T, _ *extension.Extension, target *db.HealthAuthorityTarget) {
			target.StorageKey = "another-health-space"
		}},
		{name: "wrong stable space", mutate: func(_ *testing.T, _ *extension.Extension, target *db.HealthAuthorityTarget) {
			target.SpaceID = "space-independent-history"
		}},
		{name: "stale installation generation", mutate: func(_ *testing.T, _ *extension.Extension, target *db.HealthAuthorityTarget) {
			target.InstallationGeneration--
		}},
		{name: "missing record grant", mutate: func(_ *testing.T, p *extension.Extension, _ *db.HealthAuthorityTarget) {
			granted := *p.Record.Granted.Storage
			granted.Records = nil
			for _, collection := range p.Record.Granted.Storage.Records {
				if collection != "entries" {
					granted.Records = append(granted.Records, collection)
				}
			}
			p.Record.Granted.Storage = &granted
		}},
		{name: "stale grant digest", mutate: func(_ *testing.T, p *extension.Extension, _ *db.HealthAuthorityTarget) {
			p.Record.GrantedDigest = "stale"
		}},
		{name: "missing required contribution", mutate: func(_ *testing.T, p *extension.Extension, _ *db.HealthAuthorityTarget) {
			p.Full.Contributes["ui"] = []byte(`[]`)
			p.Record.GrantedDigest = extension.Digest(p.Full)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := healthTestExtension(t)
			target := healthTestTarget(p)
			tc.mutate(t, p, &target)
			matched, _ := healthInstallationMatches(p, "space-stable-1", true, target, db.HealthAuthorityEvidence{})
			if matched {
				t.Fatal("invalid installation matched the claimed target")
			}
		})
	}

	t.Run("unsigned or non-official market package", func(t *testing.T) {
		p := healthTestExtension(t)
		target := healthTestTarget(p)
		if matched, _ := healthInstallationMatches(p, target.SpaceID, false, target, db.HealthAuthorityEvidence{}); matched {
			t.Fatal("non-official package matched")
		}
	})
	t.Run("package evidence mismatches", func(t *testing.T) {
		p := healthTestExtension(t)
		target := healthTestTarget(p)
		for _, evidence := range []db.HealthAuthorityEvidence{
			{PackageVersion: "different"},
			{PackageDigest: "sha256:different"},
		} {
			if matched, _ := healthInstallationMatches(p, target.SpaceID, true, target, evidence); matched {
				t.Fatalf("different approved package evidence matched: %+v", evidence)
			}
		}
	})
}

func TestHealthInstallationDisabledDoesNotRevokeExactMatch(t *testing.T) {
	p := healthTestExtension(t)
	target := healthTestTarget(p)
	p.Record.Enabled = false
	matched, enabled := healthInstallationMatches(p, target.SpaceID, true, target, db.HealthAuthorityEvidence{})
	if !matched || enabled {
		t.Fatalf("disabled installation: matched=%v enabled=%v", matched, enabled)
	}

	p = healthTestExtension(t)
	p.Manifest = p.Full.Without([]string{"ui/home"})
	matched, enabled = healthInstallationMatches(p, target.SpaceID, true, target, db.HealthAuthorityEvidence{})
	if !matched || enabled {
		t.Fatalf("disabled contribution: matched=%v enabled=%v", matched, enabled)
	}
}

func TestHealthProviderIdentitiesHaveDifferentLifetimes(t *testing.T) {
	first := healthTestExtension(t)
	firstID := healthProviderIdentity("manager-a", first)
	second := healthTestExtension(t)
	second.Record.InstalledAt = first.Record.InstalledAt.Add(time.Microsecond)
	secondID := healthProviderIdentity("manager-a", second)

	if firstID.DataOwnerRef != secondID.DataOwnerRef || firstID.DataInstallationRef != secondID.DataInstallationRef {
		t.Fatal("reinstall changed the stable business data identity")
	}
	if firstID.InstallationScope == secondID.InstallationScope || firstID.QuickInstallation == secondID.QuickInstallation {
		t.Fatal("reinstall kept the current installation generation")
	}
	if firstID.DeviceInstallationID == secondID.DeviceInstallationID {
		t.Fatal("reinstall kept the phone-visible installation authorization")
	}
	if string(firstID.DeviceInstallationID) == firstID.DataInstallationRef ||
		string(firstID.DeviceInstallationID) == firstID.InstallationScope {
		t.Fatal("device identity aliases a host data or installation identity")
	}
	if strings.Contains(string(firstID.DeviceInstallationID), first.Record.StorageKey()) ||
		strings.Contains(string(firstID.DeviceInstallationID), firstID.InstallationScope) {
		t.Fatal("device identity exposes storage metadata")
	}
}

type healthPolicyStore struct{ authority db.HealthAuthority }

func (s healthPolicyStore) Setting(context.Context, string, any) (bool, error) { return false, nil }
func (s healthPolicyStore) PutSetting(context.Context, string, any) error      { return nil }
func (s healthPolicyStore) ModuleOwnershipSnapshot(context.Context) (db.HealthAuthority, error) {
	return s.authority, nil
}

func TestHealthFormalCallIsolationBeforeClaim(t *testing.T) {
	ctx := t.Context()
	p := healthTestExtension(t)
	manager := &Manager{opts: Options{Store: healthPolicyStore{authority: db.HealthAuthority{
		State: db.HealthAuthorityLegacy, Epoch: 1,
	}}}}
	p.Record.Origin = "market:official/health"
	if manager.healthFormalCallAllowed(ctx, p, false) {
		t.Fatal("unclaimed market Health installation admitted a formal write")
	}
	p.Record.Origin, p.Record.MarketKey = "", ""
	if !manager.healthFormalCallAllowed(ctx, p, false) {
		t.Fatal("local development package lost ordinary extension behavior")
	}
	manager.opts.Store = healthPolicyStore{authority: db.HealthAuthority{State: db.HealthAuthorityFrozen, Epoch: 2}}
	if manager.healthFormalCallAllowed(ctx, p, false) {
		t.Fatal("frozen Health runtime admitted ordinary work")
	}
}
