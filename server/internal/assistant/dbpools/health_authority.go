package dbpools

import (
	"context"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/writerlease"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type healthAuthorityStartup interface {
	EnableHealthAuthority(context.Context) error
	InstallHealthAuthorityGuards(context.Context) error
	RequireHealthAuthorityLease() error
	CheckHealthAuthorityStartup(context.Context) error
}

func healthStartup(store HandoverLeaseStore) (healthAuthorityStartup, error) {
	h, ok := store.(healthAuthorityStartup)
	if !ok {
		return nil, fmt.Errorf("health authority: store does not support durable ownership")
	}
	return h, nil
}

// SettleMainHandoverRestoreWithHealth preserves handover settlement and then installs the Health fence before the
// Manager serves. Normal startup also requires the live writer lease; probation enables strict admission when it
// confirms below.
func SettleMainHandoverRestoreWithHealth(
	ctx context.Context,
	store HandoverLeaseStore,
	handoverStore writerlease.HandoverStore,
	sess *WriterLeaseSession,
	leaseStart MainLeaseStart,
	restore func(context.Context) (int64, error),
	confirm func(context.Context, int64) error,
	logf func(string, ...any),
) (int64, error) {
	generation, err := SettleMainHandoverRestore(ctx, store, handoverStore, sess, leaseStart, restore, confirm, logf)
	if err != nil {
		return generation, err
	}
	h, err := healthStartup(store)
	if err != nil {
		return generation, err
	}
	if leaseStart.InProbation() {
		err = h.InstallHealthAuthorityGuards(ctx)
		if err == nil {
			err = h.RequireHealthAuthorityLease()
		}
	} else {
		err = h.EnableHealthAuthority(ctx)
	}
	if err != nil {
		return generation, fmt.Errorf("health authority startup: %w", err)
	}
	if err := h.CheckHealthAuthorityStartup(ctx); err != nil {
		return generation, fmt.Errorf("health authority startup: %w", err)
	}
	return generation, nil
}

// ConfirmMainProbationWithHealth preserves the existing confirmation flow and rechecks the fence before the start
// gate opens. Strict Health admission was already fail-closed during probation; the session swaps in the confirmed
// non-probation lease.
func ConfirmMainProbationWithHealth(
	ctx context.Context,
	store HandoverLeaseStore,
	sess *WriterLeaseSession,
	handoverGen int64,
	restoredGen int64,
	confirmSnapshot func(context.Context, int64) error,
	notifyHub func(context.Context, assistantwire.ManagerHandover) error,
	closeProbationConn func(),
	notifyNodes func(context.Context, assistantwire.ManagerHandover) int,
	logf func(string, ...any),
) error {
	if err := ConfirmMainProbation(ctx, store, sess, handoverGen, restoredGen, confirmSnapshot, notifyHub,
		closeProbationConn, notifyNodes, logf); err != nil {
		return err
	}
	h, err := healthStartup(store)
	if err != nil {
		return err
	}
	if err := h.CheckHealthAuthorityStartup(ctx); err != nil {
		return fmt.Errorf("health authority confirmed: %w", err)
	}
	return nil
}
