package healthhost

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/modapi"
)

// Authority states are the persisted Health data-ownership states. They are deliberately strings at this seam so
// the core package adds no named primitive or exported record type to the legacy healthhost package.
const (
	AuthorityLegacy  = modapi.ModuleOwnershipLegacy
	AuthorityFrozen  = modapi.ModuleOwnershipFrozen
	AuthorityClaimed = modapi.ModuleOwnershipClaimed
)

var ErrAuthorityClosed = errors.New("health writes are closed by authority")

// Authority is the narrow application port used by the composition root and migration orchestration. Implementations
// must check the writer lease and the database row in the same transaction as a protected write.
type Authority interface {
	HealthAuthorityState(context.Context) (string, int64, error)
	EnableHealthAuthority(context.Context) error
	CheckHealthAuthorityStartup(context.Context) error
	CloseHealthAdmission()
}

// HealthWriter is implemented by the Manager store and used by host-side Health writers that do not go through the
// optional module (tell delivery and workout receipts).
type HealthWriter interface {
	PutHealthHostChatSetting(context.Context, string, any) error
}

// AuthorityState reports whether legacy business writes are currently allowed. An unavailable authority fails
// closed: callers must not interpret an error or unknown state as LEGACY.
func AuthorityState(ctx context.Context, a Authority) (state string, epoch int64, err error) {
	if a == nil {
		return "", 0, errors.New("health authority store is unavailable")
	}
	return a.HealthAuthorityState(ctx)
}

// LegacyWritesAllowed is true only for an explicitly read LEGACY row.
func LegacyWritesAllowed(ctx context.Context, a Authority) (bool, error) {
	state, _, err := AuthorityState(ctx, a)
	if err != nil {
		return false, err
	}
	return state == AuthorityLegacy, nil
}
