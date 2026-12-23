package extension

import (
	"context"
	"maps"
	"slices"
	"time"
)

// BuiltinBootstrap runs a built-in's one-time migration. inserted says the transaction created this
// installation's row; enabled is the switch the row (or a fresh memory-only slot) settled on. A fresh
// installation with nothing to migrate returns inserted=false and writes no row.
type BuiltinBootstrap func(context.Context, Store, Record, func() error) (inserted, enabled bool, err error)

func (registry *Registry) bootstrapBuiltins(ctx context.Context) {
	for _, id := range slices.Sorted(maps.Keys(registry.Bootstraps)) {
		bootstrap := registry.Bootstraps[id]
		provider := registry.SnapshotExact(id)
		if provider == nil || !provider.Record.standardBuiltin {
			continue
		}
		row := provider.Record
		row.NewInstallation = true
		row.InstalledAt = registry.now().UTC().Truncate(time.Microsecond)
		row.UpdatedAt = row.InstalledAt
		row.Enabled = true
		inserted, enabled, err := bootstrap(ctx, registry.store, row, func() error { return registry.canEnable(ctx, row, provider.Manifest) })
		registry.mu.Lock()
		current := registry.extensions[id]
		current.Record.Enabled = enabled
		current.bootstrapFailed = err != nil
		current.problemErr, current.Problem = err, ""
		if err != nil {
			current.Problem = err.Error()
		} else if inserted {
			current.Record.InstalledAt = row.InstalledAt
			current.Record.UpdatedAt = row.UpdatedAt
			current.Record.memoryOnlyBuiltin = false
		}
		registry.mu.Unlock()
		if err != nil {
			registry.logf("bootstrap %s: %v", id, err)
		}
	}
}

// ContributionProvider resolves one exact registry snapshot. Built-in state
// follows a verified handoff even if the catalog is offline. A fresh provider
// can serve the alias without acquiring the built-in's installation identity.
func (r *Registry) ContributionProvider(ctx context.Context, p *Extension) bool {
	if p == nil || p.Problem != "" || p.Full == nil || p.Full.ID != p.Record.ID {
		return false
	}
	row := p.Record
	if row.TrustedBuiltin() {
		return true
	}
	return row.freshPackage() && p.Full.Version == row.Version && r.VerifyContribution != nil &&
		r.VerifyContribution(ctx, p) == OfficialSigned()
}

// TrustedBuiltin is authority over built-in state. A fresh official provider
// may serve a contribution but can never gain this authority by doing so. The
// memory-only standard built-in keeps its compiled identity and nonzero runtime
// generation; this says nothing about a persisted row, which storage paths that
// require one check separately.
func (row Record) TrustedBuiltin() bool {
	return row.ID == row.StorageKey() && !row.InstalledAt.IsZero() &&
		(row.Source == SourceBuiltin && row.standardBuiltin || row.VerifiedBuiltinPredecessor())
}

// MemoryOnlyBuiltin reports whether the slot is served by a compiled standard
// built-in that has no persisted installation yet. It is deliberately read-only
// outside this package and never part of the record's serialized form.
func (row Record) MemoryOnlyBuiltin() bool { return row.memoryOnlyBuiltin }
