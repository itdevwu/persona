package healthhost

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/modapi"
)

func TestClaimedModuleOwnsExactHealthInventoryAndDevelopmentPolicy(t *testing.T) {
	contract := ClaimedModule(nil).Contract()
	if contract.ID != "health" || !contract.AllowUnclaimedDevelopment {
		t.Fatalf("Health contract = %+v", contract)
	}
	if len(contract.RequiredRecords) != 20 {
		t.Fatalf("required record collections = %d, want 20", len(contract.RequiredRecords))
	}
	if len(contract.RequiredContributions) != 8 {
		t.Fatalf("required contributions = %d, want 8", len(contract.RequiredContributions))
	}

	raw, err := os.ReadFile("../../../extensions/health/persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	full, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, collection := range contract.RequiredRecords {
		if !full.Permissions.Storage.AllowsRecord(extension.RecordCollection(collection)) {
			t.Fatalf("Health manifest does not grant required record collection %q", collection)
		}
	}
	for _, required := range contract.RequiredContributions {
		point, id, _ := strings.Cut(required, "/")
		if !slices.Contains(full.Items(point), id) {
			t.Fatalf("Health manifest lacks required contribution %q", required)
		}
	}
}

type ownershipStoreStub struct {
	authority db.HealthAuthority
	err       error
}

func (s ownershipStoreStub) HealthAuthoritySnapshot(context.Context) (db.HealthAuthority, error) {
	return s.authority, s.err
}

func TestClaimedModuleMapsDurableOwnershipWithoutAnotherTruthSource(t *testing.T) {
	store := ownershipStoreStub{authority: db.HealthAuthority{
		State: db.HealthAuthorityClaimed, Epoch: 7,
		Target: db.HealthAuthorityTarget{
			Extension: "health", StorageKey: "storage-key", SpaceID: "space-1", InstallationGeneration: 42,
		},
		Evidence: db.HealthAuthorityEvidence{PackageVersion: "1.2.3", PackageDigest: "sha256:abc"},
	}}
	got, err := ClaimedModule(store).ModuleOwnershipSnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := modapi.ModuleOwnership{
		State: modapi.ModuleOwnershipClaimed, Epoch: 7,
		Target: modapi.ClaimedInstallationTarget{
			Extension: "health", StorageKey: "storage-key", SpaceID: "space-1", InstallationGeneration: 42,
		},
		Evidence: modapi.PackageEvidence{PackageVersion: "1.2.3", PackageDigest: "sha256:abc"},
	}
	if got != want {
		t.Fatalf("ownership = %+v, want %+v", got, want)
	}
	legacy, err := ClaimedModule(nil).ModuleOwnershipSnapshot(t.Context())
	if err != nil || legacy.State != modapi.ModuleOwnershipLegacy {
		t.Fatalf("nil store = %+v, %v; want legacy", legacy, err)
	}
}
