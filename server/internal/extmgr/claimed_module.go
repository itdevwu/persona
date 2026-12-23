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

type recordSpaceStore interface {
	ExtensionStorageSpaceID(context.Context, string, time.Time) (string, bool, error)
}

func (h *Manager) claimedModuleFor(id string) modapi.ClaimedModulePolicy {
	if h == nil || h.opts.ClaimedModule == nil || h.opts.ClaimedModule.Contract().ID != modapi.ModuleID(id) {
		return nil
	}
	return h.opts.ClaimedModule
}

// ModuleProviderStatus verifies the exact target named by the configured module policy. It does not add that module
// to a generic provider list, and a running process is never proof of ownership.
func (h *Manager) ModuleProviderStatus(ctx context.Context) (modapi.InstallationProviderStatus, error) {
	if h == nil || h.opts.ClaimedModule == nil {
		// Older stores and unit-test doubles predate the authority row and retain the legacy behavior.
		return modapi.InstallationProviderStatus{Authority: modapi.ModuleOwnershipLegacy}, nil
	}
	return h.moduleProviderStatus(ctx, h.opts.ClaimedModule)
}

func (h *Manager) moduleProviderStatus(ctx context.Context, policy modapi.ClaimedModulePolicy) (modapi.InstallationProviderStatus, error) {
	contract := policy.Contract()
	authority, err := policy.ModuleOwnershipSnapshot(ctx)
	if err != nil {
		return modapi.InstallationProviderStatus{}, err
	}
	status := modapi.InstallationProviderStatus{Authority: authority.State, Epoch: authority.Epoch}
	if authority.State != modapi.ModuleOwnershipClaimed || h.extensions == nil {
		return status, nil
	}
	p, epoch := h.extensions.reg.SnapshotExactWithSettingsEpoch(string(contract.ID))
	if p == nil || p.Full == nil {
		return status, nil
	}
	spaces, ok := h.opts.Store.(recordSpaceStore)
	if !ok {
		return status, errors.New("claimed module target cannot be matched to a storage space")
	}
	spaceID, found, err := spaces.ExtensionStorageSpaceID(ctx, p.Record.StorageKey(), p.Record.InstalledAt)
	if err != nil {
		return status, err
	}
	if !found {
		spaceID = ""
	}
	official := officialPackage(p.Record, h.signedMarketSpec(ctx))
	matched, enabled := claimedInstallationMatches(p, modapi.StorageSpaceID(spaceID), official, authority.Target, authority.Evidence,
		contract, h.modules().On(string(contract.ID)))
	status.Matched, status.Enabled = matched, enabled
	if !matched {
		return status, nil
	}
	generation := p.Record.InstalledAt.UTC().UnixMicro()
	identity := claimedProviderIdentity(h.opts.ManagerID, p)
	provider := &modapi.InstallationProvider{
		Extension: string(contract.ID), StorageKey: p.Record.StorageKey(), SpaceID: modapi.StorageSpaceID(spaceID),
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

// claimedInstallationMatches is the pure verification matrix. The caller supplies the stable space id read from the
// Manager database, the current official-market verdict, the host-owned contract and the persisted module switch;
// no field from the package manifest chooses a space or overrides that switch.
func claimedInstallationMatches(p *extension.Extension, spaceID modapi.StorageSpaceID, official bool,
	target modapi.ClaimedInstallationTarget, evidence modapi.PackageEvidence,
	contract modapi.ClaimedModuleContract, moduleOn bool) (matched, enabled bool) {
	if p == nil || p.Full == nil || p.Problem != "" || !official || p.Record.Remote != nil ||
		p.Record.ID != string(contract.ID) || p.Record.Source != extension.SourceInstalled ||
		!p.Full.Runtime.SpeaksRPC() || p.Record.GrantedDigest == "" ||
		p.Record.GrantedDigest != extension.Digest(p.Full) ||
		target.Extension != contract.ID || target.StorageKey != p.Record.StorageKey() ||
		target.SpaceID == "" || target.SpaceID != spaceID || target.InstallationGeneration <= 0 ||
		target.InstallationGeneration != p.Record.InstalledAt.UTC().UnixMicro() ||
		evidence.PackageVersion != "" && evidence.PackageVersion != p.Record.Version ||
		evidence.PackageDigest != "" && evidence.PackageDigest != p.Record.PackageDigest {
		return false, false
	}
	for _, collection := range contract.RequiredRecords {
		if !p.Record.Granted.Storage.AllowsRecord(extension.RecordCollection(collection)) {
			return false, false
		}
	}
	for _, required := range contract.RequiredContributions {
		point, id, _ := strings.Cut(required, "/")
		if !slices.Contains(p.Full.Items(point), id) {
			return false, false
		}
	}
	enabled = p.Record.Enabled && moduleOn
	for _, required := range contract.RequiredContributions {
		point, id, _ := strings.Cut(required, "/")
		if p.Manifest == nil || !slices.Contains(p.Manifest.Items(point), id) {
			enabled = false
		}
	}
	return true, enabled
}

// claimedProviderIdentity derives each identity only for its own purpose. The stable record refs do not contain the
// installation timestamp; the quick/scope and device pseudonyms do, so a reinstall invalidates old device consent and
// quick tickets without changing the durable business namespace.
func claimedProviderIdentity(managerID string, p *extension.Extension) modapi.InstallationIdentity {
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

// moduleCallAllowed gates the formal write surfaces of a configured ownership-protected module. Extensions without a
// policy keep their ordinary behavior. In LEGACY the host policy decides whether local development packages remain
// ordinary; FROZEN and unknown states deny every runtime. CLAIMED admits only the exact enabled active target and, for
// guest callbacks, the process that owns the invocation.
func (h *Manager) moduleCallAllowed(ctx context.Context, p *extension.Extension, guestRun bool) bool {
	if h == nil {
		return false
	}
	if p == nil {
		return true
	}
	policy := h.claimedModuleFor(p.Record.ID)
	if policy == nil {
		return true
	}
	authority, err := policy.ModuleOwnershipSnapshot(ctx)
	if err != nil {
		return false
	}
	contract := policy.Contract()
	if authority.State == modapi.ModuleOwnershipLegacy {
		// A locally built development/test package has no market origin and may retain ordinary extension behavior.
		// Any market-origin package is a possible takeover target and stays isolated until an explicit claim,
		// including when the current market cannot be read; provenance failure must not fail open.
		return contract.AllowUnclaimedDevelopment && p.Record.Origin == "" && p.Record.MarketKey == ""
	}
	if authority.State != modapi.ModuleOwnershipClaimed {
		return false
	}
	status, err := h.moduleProviderStatus(ctx, policy)
	if err != nil || !status.Writes() || status.Provider == nil || status.Provider.StorageKey != p.Record.StorageKey() {
		return false
	}
	if !guestRun {
		return true
	}
	runtime := h.extensions.runtimeAt(p.Record.ID)
	return runtime != nil && runtime.proc != nil && runtime.proc.OwnsInvocation(ctx)
}
