package modapi

import "context"

// DeviceInstallationID is the opaque phone-visible pseudonym of one current installation generation.
type DeviceInstallationID string

// StorageSpaceID is the stable Manager storage-space identity of a module's durable records.
type StorageSpaceID string

// InstallationIdentity separates the stable business data identity of a module extension from its current package
// generation, phone-visible pseudonym and live process attempt. The stable refs never contain an installation
// timestamp; the other values are scoped to one generation or process and must not be used as database identities.
type InstallationIdentity struct {
	DataOwnerRef         string
	DataInstallationRef  string
	InstallationScope    string
	QuickInstallation    string
	DeviceInstallationID DeviceInstallationID
	Run                  string
}

// InstallationProvider is one exact, ownership-matched local installation. It carries manager-private storage
// metadata and must never be sent to a device or an extension.
type InstallationProvider struct {
	Extension              string
	StorageKey             string
	SpaceID                StorageSpaceID
	InstallationGeneration int64
	Version                string
	PackageDigest          string
	Identity               InstallationIdentity
}

// Module ownership states are the generic migration states of a module whose durable records outlive its package.
const (
	ModuleOwnershipLegacy  = "LEGACY"
	ModuleOwnershipFrozen  = "FROZEN"
	ModuleOwnershipClaimed = "CLAIMED"
)

// ClaimedInstallationTarget identifies the exact installation generation and stable storage space approved at claim.
type ClaimedInstallationTarget struct {
	Extension              ModuleID
	StorageKey             string
	SpaceID                StorageSpaceID
	InstallationGeneration int64
}

// PackageEvidence records the approved package version and digest when the claim pinned them.
type PackageEvidence struct {
	PackageVersion string
	PackageDigest  string
}

// ModuleOwnership is the durable ownership snapshot supplied by the module's host adapter.
type ModuleOwnership struct {
	State    string
	Epoch    int64
	Target   ClaimedInstallationTarget
	Evidence PackageEvidence
}

// ClaimedModuleContract is the owning module's exact installation inventory and pre-claim admission policy. The
// extension manager applies the same generic verification and identity separation to every contract it receives.
type ClaimedModuleContract struct {
	ID                        ModuleID
	RequiredRecords           []string
	RequiredContributions     []string
	AllowUnclaimedDevelopment bool
}

// ClaimedModulePolicy is implemented by a module host adapter and passed to the extension manager at composition.
type ClaimedModulePolicy interface {
	Contract() ClaimedModuleContract
	ModuleOwnershipSnapshot(context.Context) (ModuleOwnership, error)
}

// InstallationProviderStatus combines persisted module ownership with current installation and runtime facts.
// Matched means provenance, stable space, generation and required grants all agree; Enabled records the owner's
// installation, contribution and persisted module-switch choices; Active means the current process generation is ready.
type InstallationProviderStatus struct {
	Authority string
	Epoch     int64
	Matched   bool
	Enabled   bool
	Active    bool
	Provider  *InstallationProvider
}

// Writes reports whether this exact active target may admit ordinary business work.
func (s InstallationProviderStatus) Writes() bool {
	return s.Authority == ModuleOwnershipClaimed && s.Matched && s.Enabled && s.Active
}

// ModuleProjection is the Manager's visibility and old-module admission decision for one authority-owned module.
type ModuleProjection struct {
	Authority string
	Epoch     int64
	Feature   bool
	Legacy    bool
	Writes    bool
}

// InstallationProviderSource is implemented by the Manager's extension registry. An error fails closed.
type InstallationProviderSource interface {
	ModuleProviderStatus(context.Context) (InstallationProviderStatus, error)
}
