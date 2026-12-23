package extension

import (
	"context"
	"errors"
	"slices"
	"time"
)

// StorageScope is trusted manager metadata, never source-supplied request params.
// Data identity is the persisted installation epoch, not the public name alone.
type StorageScope struct {
	Plugin      string
	PublicID    string
	InstalledAt time.Time
	UpdatedAt   time.Time
	Run         string
	Granted     *StoragePermission
	Secrets     *SecretsPermission
	// Owner is set only from authenticated manager caller metadata for explicit
	// retention actions, never from a source operation or HTTP request body.
	Owner bool
	// Start is set only by the exact host initialization attempt to bind a new
	// runtime. Ordinary calls cannot replace the active run with a stale one.
	Start bool
	// ModuleID and ManagerID are set only by the manager's built-in module host for structured record calls.
	// They are never populated from extension input or an HTTP body. Module spaces have no plugin installation
	// row or runtime attempt; the database derives their stable space from both identities.
	ModuleID  string
	ManagerID string
}

// ModuleRecordScope is the trusted scope of one built-in module's declared record collections. The module id
// becomes a "module:" storage key, which no extension id can use, and the manager id separates managers that
// share a database. Module spaces use a fixed epoch and run because a compiled-in module has neither an
// installation generation nor a guest process attempt.
func ModuleRecordScope(managerID, moduleID string, collections []string) StorageScope {
	if managerID == "" {
		managerID = "local"
	}
	records := slices.Clone(collections)
	slices.Sort(records)
	return StorageScope{
		Plugin:      "module:" + moduleID,
		PublicID:    moduleID,
		InstalledAt: time.Unix(0, 0).UTC(),
		UpdatedAt:   time.Unix(0, 0).UTC(),
		Run:         "builtin-module",
		Granted:     &StoragePermission{Records: records},
		ModuleID:    moduleID,
		ManagerID:   managerID,
	}
}

// StorageRetentionStore detaches business state and deletes installation secrets
// atomically on uninstall; legacy Stores keep their existing contract.
type StorageRetentionStore interface {
	DeleteExtensionRecordRetainingData(context.Context, Record, bool) error
	PrepareExtensionReinstall(context.Context, *Record) error
}

// RetainedSlotInspector reports whether an uninstalled generation's retained
// settings occupy id's storage slot. The unattended built-in handoff uses it to
// fail closed on a collision instead of adopting the retained configuration.
type RetainedSlotInspector interface {
	RetainedSlotExists(context.Context, string) (bool, error)
}

// Storage scope errors carry categories only, never data, logical key content,
// SQL details, account credentials or a host-generated opaque handle.
var (
	ErrStorageScope  = errors.New("storage installation or runtime retired")
	ErrStorageQuota  = errors.New("storage quota exceeded")
	ErrStorageDenied = errors.New("storage permission denied")
)
