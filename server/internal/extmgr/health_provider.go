package extmgr

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/modapi"
)

// Health is not a generic module alias. Selection is explicit and authority-driven: an installation cannot claim the
// id by itself, and installing or enabling it never changes data ownership. These are the contributions and record
// collections required by the formal Health runtime before a claimed generation may serve business calls.
const healthProviderID = "health"

var healthRequiredRecords = []string{
	"entries", "operations", "state",
	"archive_samples", "archive_observations", "archive_progress", "archive_batches",
	"archive_settings", "archive_refs", "archive_parts", "archive_sweeps",
	"strength_exercises", "strength_sets", "strength_workouts",
	"strength_plans", "strength_drafts", "strength_receipts",
	"devices_tells", "devices_clients", "devices_workouts",
}

var healthRequiredContributions = []string{
	"ui/home",
	"shortcuts/water_today", "shortcuts/water_drink", "shortcuts/water_amount", "shortcuts/health_tell",
	"shortcuts/reminder_drink", "shortcuts/reminder_log", "shortcuts/reminder_snooze",
}

type authoritySnapshotStore interface {
	ModuleOwnershipSnapshot(context.Context) (db.HealthAuthority, error)
}

type recordSpaceStore interface {
	ExtensionStorageSpaceID(context.Context, string, time.Time) (string, bool, error)
}

// ModuleProviderStatus verifies the exact claimed target. Unlike reportModules it does not put Health into a generic
// provider list and it never treats a running process as proof of ownership.
func (h *Manager) ModuleProviderStatus(ctx context.Context) (modapi.InstallationProviderStatus, error) {
	if h == nil || h.opts.Store == nil {
		return modapi.InstallationProviderStatus{Authority: db.HealthAuthorityLegacy}, nil
	}
	store, ok := h.opts.Store.(authoritySnapshotStore)
	if !ok {
		// Older stores and unit-test doubles predate the authority row; the production Manager database implements it.
		return modapi.InstallationProviderStatus{Authority: db.HealthAuthorityLegacy}, nil
	}
	authority, err := store.ModuleOwnershipSnapshot(ctx)
	if err != nil {
		return modapi.InstallationProviderStatus{}, err
	}
	return h.healthProviderStatus(ctx, authority)
}

func (h *Manager) healthProviderStatus(ctx context.Context, authority db.HealthAuthority) (modapi.InstallationProviderStatus, error) {
	status := modapi.InstallationProviderStatus{Authority: authority.State, Epoch: authority.Epoch}
	if authority.State != db.HealthAuthorityClaimed || h.extensions == nil {
		return status, nil
	}
	p, epoch := h.extensions.reg.SnapshotExactWithSettingsEpoch(healthProviderID)
	if p == nil || p.Full == nil {
		return status, nil
	}
	spaces, ok := h.opts.Store.(recordSpaceStore)
	if !ok {
		return status, errors.New("health authority target cannot be matched to a storage space")
	}
	spaceID, found, err := spaces.ExtensionStorageSpaceID(ctx, p.Record.StorageKey(), p.Record.InstalledAt)
	if err != nil {
		return status, err
	}
	if !found {
		spaceID = ""
	}
	official := officialPackage(p.Record, h.signedMarketSpec(ctx))
	matched, enabled := healthInstallationMatches(p, spaceID, official, authority.Target, authority.Evidence)
	status.Matched, status.Enabled = matched, enabled
	if !matched {
		return status, nil
	}
	generation := p.Record.InstalledAt.UTC().UnixMicro()
	identity := healthProviderIdentity(h.opts.ManagerID, p)
	provider := &modapi.InstallationProvider{
		Extension: healthProviderID, StorageKey: p.Record.StorageKey(), SpaceID: modapi.StorageSpaceID(spaceID),
		InstallationGeneration: generation, Version: p.Record.Version, PackageDigest: p.Record.PackageDigest,
		Identity: identity,
	}
	status.Provider = provider
	if enabled {
		slot := Installation{host: h, provider: p, epoch: epoch}
		if runtime := slot.activeRuntime(); runtime != nil && runtime.proc != nil {
			status.Active = true
			provider.Identity.Run = strconv.FormatUint(runtime.proc.Generation(), 10)
		}
	}
	return status, nil
}

// healthInstallationMatches is the pure verification matrix. The caller supplies the stable space id read from the
// Manager database and the current official-market verdict; no field from the package manifest chooses a space.
func healthInstallationMatches(p *extension.Extension, spaceID string, official bool,
	target db.HealthAuthorityTarget, evidence db.HealthAuthorityEvidence) (matched, enabled bool) {
	if p == nil || p.Full == nil || p.Problem != "" || !official || p.Record.Remote != nil ||
		p.Record.ID != healthProviderID || p.Record.Source != extension.SourceInstalled ||
		!p.Full.Runtime.SpeaksRPC() || p.Record.GrantedDigest == "" ||
		p.Record.GrantedDigest != extension.Digest(p.Full) ||
		target.Extension != healthProviderID || target.StorageKey != p.Record.StorageKey() ||
		target.SpaceID == "" || target.SpaceID != spaceID || target.InstallationGeneration <= 0 ||
		target.InstallationGeneration != p.Record.InstalledAt.UTC().UnixMicro() ||
		evidence.PackageVersion != "" && evidence.PackageVersion != p.Record.Version ||
		evidence.PackageDigest != "" && evidence.PackageDigest != p.Record.PackageDigest {
		return false, false
	}
	for _, collection := range healthRequiredRecords {
		if !p.Record.Granted.Storage.AllowsRecord(extension.RecordCollection(collection)) {
			return false, false
		}
	}
	for _, required := range healthRequiredContributions {
		point, id, _ := strings.Cut(required, "/")
		if !slices.Contains(p.Full.Items(point), id) {
			return false, false
		}
	}
	enabled = p.Record.Enabled
	for _, required := range healthRequiredContributions {
		point, id, _ := strings.Cut(required, "/")
		if p.Manifest == nil || !slices.Contains(p.Manifest.Items(point), id) {
			enabled = false
		}
	}
	return true, enabled
}

// healthProviderIdentity derives each identity only for its own purpose. The stable record refs do not contain the
// installation timestamp; the quick/scope and device pseudonyms do, so a reinstall invalidates old device consent and
// quick tickets without changing the durable business namespace.
func healthProviderIdentity(managerID string, p *extension.Extension) modapi.InstallationIdentity {
	ownerRef, dataInstallationRef := recordInitializationRefs(managerID, p.Record.StorageKey())
	generation := p.Record.InstalledAt.UTC().UnixMicro()
	return modapi.InstallationIdentity{
		DataOwnerRef:         ownerRef,
		DataInstallationRef:  dataInstallationRef,
		InstallationScope:    db.ExtensionInstallationScope(p.Record.StorageKey(), p.Record.InstalledAt),
		QuickInstallation:    quickInstallation(p),
		DeviceInstallationID: modapi.DeviceInstallationID(deviceRelayInstallationID(deviceRelayManagerID(managerID), p.Record.StorageKey(), generation)),
	}
}

// healthFormalCallAllowed gates the formal Health takeover surfaces. Non-official development/test packages keep the
// ordinary extension behavior; they are not trusted takeover targets. An official unclaimed package may be installed,
// inspected and used by the offline converter, but cannot write records, run quick/Tell actions, relay devices or
// invoke tools. FROZEN blocks every ordinary runtime. CLAIMED admits only the exact active target.
func (h *Manager) healthFormalCallAllowed(ctx context.Context, p *extension.Extension, guestRun bool) bool {
	if p == nil {
		return true
	}
	if p.Record.ID != healthProviderID {
		return true
	}
	if h == nil {
		return false
	}
	store, ok := h.opts.Store.(authoritySnapshotStore)
	if !ok {
		return true
	}
	authority, err := store.ModuleOwnershipSnapshot(ctx)
	if err != nil {
		return false
	}
	if authority.State == db.HealthAuthorityLegacy {
		// Locally built development/test packages have no market origin and remain ordinary extensions. Any
		// market-origin Health package is a possible takeover target and stays isolated until an explicit claim,
		// including when the current market cannot be read; provenance failure must not fail open.
		return p.Record.Origin == "" && p.Record.MarketKey == ""
	}
	if authority.State != db.HealthAuthorityClaimed {
		return false
	}
	status, err := h.healthProviderStatus(ctx, authority)
	if err != nil || !status.Writes() || status.Provider == nil || status.Provider.StorageKey != p.Record.StorageKey() {
		return false
	}
	if !guestRun {
		return true
	}
	runtime := h.extensions.runtimeAt(p.Record.ID)
	return runtime != nil && runtime.proc != nil && runtime.proc.OwnsInvocation(ctx)
}
