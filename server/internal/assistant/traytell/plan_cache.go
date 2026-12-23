// Task-plan projections are cached by a process-wide write generation.
// Successful writes invalidate every owner, so a later read can never reuse the previous generation.
package traytell

import (
	"context"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxOwners = 8
	maxPlans  = 8192
	// maxAge bounds how long an entry can outlive a plan write made by another process or path that
	// did not call Invalidate. Writes in this process still invalidate at once.
	maxAge = 2 * time.Minute
)

var (
	generation atomic.Uint64
	now        = time.Now
)

// Invalidate advances the plan generation after a successful plan write or store replacement.
func Invalidate() { generation.Add(1) }

type keyFlight struct {
	done   chan struct{}
	values any
	err    error
}

type historyFlight struct {
	done   chan struct{}
	limit  int
	since  time.Time
	values any
	err    error
}

type ownerEntry struct {
	used           uint64
	rev            uint64
	born           time.Time
	plans          map[string]any
	planFlights    map[string]*keyFlight
	bindings       map[string]any
	bindingFlights map[string]*keyFlight
	history        historyEntry
	historyFlight  *historyFlight
}

type historyEntry struct {
	valid  bool
	limit  int
	since  time.Time
	values any
}

var cache = struct {
	sync.Mutex
	tick   uint64
	owners map[any]*ownerEntry
}{owners: map[any]*ownerEntry{}}

// owner must be a stable comparable identity, normally the manager pointer.
func ownerLocked(owner any, rev uint64) *ownerEntry {
	cache.tick++
	entry := cache.owners[owner]
	if entry == nil {
		if len(cache.owners) >= maxOwners {
			var oldest any
			var used uint64 = ^uint64(0)
			for candidate, item := range cache.owners {
				if item.used < used {
					oldest, used = candidate, item.used
				}
			}
			delete(cache.owners, oldest)
		}
		entry = &ownerEntry{}
		cache.owners[owner] = entry
	}
	entry.used = cache.tick
	if at := now(); entry.rev != rev || at.Sub(entry.born) > maxAge || at.Before(entry.born) {
		entry.rev, entry.born = rev, at
		entry.plans, entry.planFlights = nil, nil
		entry.bindings, entry.bindingFlights = nil, nil
		entry.history, entry.historyFlight = historyEntry{}, nil
	}
	return entry
}

// uniqueIDs returns deduplicated ids preserving first-seen order.
func uniqueIDs(ids []string) []string {
	unique := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	return unique
}

// loadKeyed implements generation-cached, singleflight-coalesced batch lookup for keyed entries.
func loadKeyed[V any](ctx context.Context, owner any, ids []string,
	getMaps func(*ownerEntry) (map[string]any, map[string]*keyFlight),
	setMaps func(*ownerEntry, map[string]any, map[string]*keyFlight),
	loader func(context.Context, []string) (map[string]V, error),
) (map[string]V, error) {
	if len(ids) == 0 {
		return map[string]V{}, nil
	}
	unique := uniqueIDs(ids)
	for attempt := 0; attempt < 3; attempt++ {
		out := make(map[string]V, len(unique))
		rev := generation.Load()
		var toLoad []string
		var ownFlight *keyFlight
		var waitFlights []*keyFlight
		waitByID := map[string]*keyFlight{}

		cache.Lock()
		entry := ownerLocked(owner, rev)
		values, flights := getMaps(entry)
		seenFlight := map[*keyFlight]bool{}
		for _, id := range unique {
			if cached, ok := values[id]; ok {
				if value, ok := cached.(V); ok {
					out[id] = value
					continue
				}
			}
			if fl := flights[id]; fl != nil {
				waitByID[id] = fl
				if !seenFlight[fl] {
					seenFlight[fl] = true
					waitFlights = append(waitFlights, fl)
				}
				continue
			}
			toLoad = append(toLoad, id)
		}
		if len(toLoad) > 0 {
			if err := ctx.Err(); err != nil {
				cache.Unlock()
				return nil, err
			}
			if flights == nil {
				flights = map[string]*keyFlight{}
				setMaps(entry, values, flights)
			}
			ownFlight = &keyFlight{done: make(chan struct{})}
			for _, id := range toLoad {
				flights[id] = ownFlight
			}
		}
		cache.Unlock()

		if len(toLoad) == 0 && len(waitFlights) == 0 {
			return out, nil
		}

		var loaded map[string]V
		var loadErr error
		if len(toLoad) > 0 {
			loaded, loadErr = runKeyFlight(ctx, owner, rev, toLoad, ownFlight, getMaps, setMaps, loader)
			if loadErr != nil {
				return nil, loadErr
			}
		}

		for _, fl := range waitFlights {
			select {
			case <-fl.done:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if fl.err != nil {
				return nil, fl.err
			}
		}

		if generation.Load() != rev {
			continue // never mix cached hits from one generation with a load from another
		}

		for _, id := range toLoad {
			out[id] = loaded[id]
		}
		mismatch := false
		for id, fl := range waitByID {
			vals, ok := fl.values.(map[string]V)
			if !ok {
				mismatch = true
				break
			}
			out[id] = vals[id]
		}
		if mismatch {
			continue
		}
		return out, nil
	}
	return loader(ctx, unique) // repeated writes: a complete uncached read is still never a mixed answer
}

func runKeyFlight[V any](ctx context.Context, owner any, rev uint64, toLoad []string, ownFlight *keyFlight,
	getMaps func(*ownerEntry) (map[string]any, map[string]*keyFlight),
	setMaps func(*ownerEntry, map[string]any, map[string]*keyFlight),
	loader func(context.Context, []string) (map[string]V, error),
) (loaded map[string]V, loadErr error) {
	defer func() {
		cache.Lock()
		if entry := cache.owners[owner]; entry != nil && entry.rev == rev {
			values, flights := getMaps(entry)
			for _, id := range toLoad {
				if flights[id] == ownFlight {
					delete(flights, id)
				}
			}
			if loadErr == nil && generation.Load() == rev {
				if len(values)+len(toLoad) > maxPlans {
					values = nil
				}
				if values == nil {
					values = map[string]any{}
				}
				for _, id := range toLoad {
					values[id] = loaded[id]
				}
				setMaps(entry, values, flights)
			}
		}
		ownFlight.values, ownFlight.err = loaded, loadErr
		close(ownFlight.done)
		cache.Unlock()
	}()
	return loader(context.WithoutCancel(ctx), toLoad)
}

// Map answers every requested id, including nil for an absent plan. The loader reads only ids not
// already cached, coalescing concurrent misses. Returned values are read-only; the result map itself is owned by the caller.
func Map[T any](ctx context.Context, owner any, ids []string, loader func(context.Context, []string) (map[string]*T, error)) (map[string]*T, error) {
	return loadKeyed(ctx, owner, ids,
		func(e *ownerEntry) (map[string]any, map[string]*keyFlight) { return e.plans, e.planFlights },
		func(e *ownerEntry, v map[string]any, f map[string]*keyFlight) { e.plans, e.planFlights = v, f },
		loader)
}

// Bindings answers every requested todo id with the started plans that bind it (empty when none), using the process
// generation cache and coalescing concurrent misses. Returned slices and plans are read-only.
func Bindings[T any](ctx context.Context, owner any, ids []string, loader func(context.Context, []string) (map[string][]*T, error)) (map[string][]*T, error) {
	return loadKeyed(ctx, owner, ids,
		func(e *ownerEntry) (map[string]any, map[string]*keyFlight) { return e.bindings, e.bindingFlights },
		func(e *ownerEntry, v map[string]any, f map[string]*keyFlight) { e.bindings, e.bindingFlights = v, f },
		loader)
}

// History returns plans whose selected activity timestamp is at or after since, oldest first, capped to the newest
// limit rows. Concurrent cold callers coalesce onto one load.
// A cache entry made at an earlier cutoff remains useful as time advances: expired rows are removed
// without another store read. A later cutoff never satisfies a request for an earlier one.
func History[T any](ctx context.Context, owner any, since time.Time, limit int,
	loader func(context.Context, time.Time) ([]*T, error), created func(*T) time.Time, id func(*T) string,
) ([]*T, error) {
	since = since.Round(0)
	for attempt := 0; attempt < 3; attempt++ {
		rev := generation.Load()
		cache.Lock()
		entry := ownerLocked(owner, rev)
		if entry.history.valid && entry.history.limit == limit && !entry.history.since.After(since) {
			if values, ok := entry.history.values.([]*T); ok {
				out := historyWindow(values, since, limit, created)
				cache.Unlock()
				return out, nil
			}
		}
		if fl := entry.historyFlight; fl != nil && fl.limit == limit && !fl.since.After(since) {
			cache.Unlock()
			select {
			case <-fl.done:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if fl.err != nil {
				return nil, fl.err
			}
			if values, ok := fl.values.([]*T); ok {
				return historyWindow(values, since, limit, created), nil
			}
			continue
		}
		if err := ctx.Err(); err != nil {
			cache.Unlock()
			return nil, err
		}
		fl := &historyFlight{done: make(chan struct{}), limit: limit, since: since}
		entry.historyFlight = fl
		cache.Unlock()

		loaded, err := runHistoryFlight(ctx, owner, rev, since, limit, fl, loader, created, id)
		if err != nil {
			return nil, err
		}
		return slices.Clone(loaded), nil
	}
	loaded, err := loader(ctx, since)
	if err != nil {
		return nil, err
	}
	return normalizeHistory(loaded, since, limit, created, id), nil
}

func runHistoryFlight[T any](ctx context.Context, owner any, rev uint64, since time.Time, limit int, fl *historyFlight,
	loader func(context.Context, time.Time) ([]*T, error), created func(*T) time.Time, id func(*T) string,
) (loaded []*T, loadErr error) {
	defer func() {
		cache.Lock()
		if entry := cache.owners[owner]; entry != nil && entry.rev == rev {
			if entry.historyFlight == fl {
				entry.historyFlight = nil
			}
			if loadErr == nil && generation.Load() == rev {
				if !entry.history.valid || entry.history.limit != limit || entry.history.since.After(since) {
					entry.history = historyEntry{valid: true, limit: limit, since: since, values: loaded}
				}
			}
		}
		fl.values, fl.err = loaded, loadErr
		close(fl.done)
		cache.Unlock()
	}()
	raw, err := loader(context.WithoutCancel(ctx), since)
	if err != nil {
		return nil, err
	}
	return normalizeHistory(raw, since, limit, created, id), nil
}

func normalizeHistory[T any](loaded []*T, since time.Time, limit int, created func(*T) time.Time, id func(*T) string) []*T {
	loaded = slices.Clone(loaded)
	sort.Slice(loaded, func(i, j int) bool {
		a, b := created(loaded[i]).Round(0), created(loaded[j]).Round(0)
		if !a.Equal(b) {
			return a.Before(b)
		}
		return id(loaded[i]) < id(loaded[j])
	})
	return historyWindow(loaded, since, limit, created)
}

func historyWindow[T any](values []*T, since time.Time, limit int, created func(*T) time.Time) []*T {
	start := sort.Search(len(values), func(i int) bool { return !created(values[i]).Round(0).Before(since) })
	if limit > 0 && len(values)-start > limit {
		start = len(values) - limit
	}
	return slices.Clone(values[start:])
}
