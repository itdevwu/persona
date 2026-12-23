package healthhost

import (
	"context"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

// ProviderID is the extension id selected by the Health ownership claim. It is intentionally absent from the generic
// extension aliases: installing or enabling the package never claims ownership.
const ProviderID = ModuleID

var providerRequiredRecords = []string{
	"entries", "operations", "state",
	"archive_samples", "archive_observations", "archive_progress", "archive_batches",
	"archive_settings", "archive_refs", "archive_parts", "archive_sweeps",
	"strength_exercises", "strength_sets", "strength_workouts",
	"strength_plans", "strength_drafts", "strength_receipts",
	"devices_tells", "devices_clients", "devices_workouts",
}

var providerRequiredContributions = []string{
	"ui/home",
	"shortcuts/water_today", "shortcuts/water_drink", "shortcuts/water_amount", "shortcuts/health_tell",
	"shortcuts/reminder_drink", "shortcuts/reminder_log", "shortcuts/reminder_snooze",
}

// OwnershipStore reads the durable Health authority row. *db.DB implements it; a nil store preserves the legacy
// behavior of older embedded managers and unit-test doubles.
type OwnershipStore interface {
	HealthAuthoritySnapshot(context.Context) (db.HealthAuthority, error)
}

type claimedModule struct {
	store OwnershipStore
}

// ClaimedModule supplies Health's exact package inventory and ownership policy to the generic extension manager.
// Before an explicit claim, locally built development/test packages keep ordinary extension behavior while official
// market packages stay isolated. After a claim, only the exact enabled target is admitted.
func ClaimedModule(store OwnershipStore) modapi.ClaimedModulePolicy {
	return claimedModule{store: store}
}

func (claimedModule) Contract() modapi.ClaimedModuleContract {
	return modapi.ClaimedModuleContract{
		ID:                        ProviderID,
		RequiredRecords:           providerRequiredRecords,
		RequiredContributions:     providerRequiredContributions,
		AllowUnclaimedDevelopment: true,
	}
}

func (m claimedModule) ModuleOwnershipSnapshot(ctx context.Context) (modapi.ModuleOwnership, error) {
	if m.store == nil {
		return modapi.ModuleOwnership{State: modapi.ModuleOwnershipLegacy}, nil
	}
	authority, err := m.store.HealthAuthoritySnapshot(ctx)
	if err != nil {
		return modapi.ModuleOwnership{}, err
	}
	return modapi.ModuleOwnership{
		State: authority.State,
		Epoch: authority.Epoch,
		Target: modapi.ClaimedInstallationTarget{
			Extension:              modapi.ModuleID(authority.Target.Extension),
			StorageKey:             authority.Target.StorageKey,
			SpaceID:                modapi.StorageSpaceID(authority.Target.SpaceID),
			InstallationGeneration: authority.Target.InstallationGeneration,
		},
		Evidence: modapi.PackageEvidence{
			PackageVersion: authority.Evidence.PackageVersion,
			PackageDigest:  authority.Evidence.PackageDigest,
		},
	}, nil
}
