package traytell

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type uniquePlanMatch[P any] struct {
	plan      *P
	index     int
	ambiguous bool
}

// UniqueStartedBinding returns the unique started plan and task index binding targetID across plans.
// Returns (nil, -1) when absent or ambiguous (matched more than once within or across started plans).
func UniqueStartedBinding[P any](plans []*P, targetID string, isStarted func(*P) bool, eachTask func(*P, func(int, string))) (*P, int) {
	var found *P
	foundAt := -1
	ambiguous := false
	for _, p := range plans {
		if p == nil || !isStarted(p) {
			continue
		}
		eachTask(p, func(i int, todoID string) {
			if todoID != targetID {
				return
			}
			if found != nil {
				ambiguous = true
				return
			}
			found, foundAt = p, i
		})
		if ambiguous {
			return nil, -1
		}
	}
	return found, foundAt
}

// GroupStartedByTodo groups started plans by every requested todoID they reference.
// A plan appears at most once per todoID even when multiple of its tasks reference that todoID.
func GroupStartedByTodo[P any](requested []string, plans []*P, isStarted func(*P) bool, eachTask func(*P, func(int, string))) map[string][]*P {
	out := make(map[string][]*P, len(requested))
	want := make(map[string]bool, len(requested))
	for _, id := range requested {
		want[id] = true
		out[id] = nil
	}
	for _, p := range plans {
		if p == nil || !isStarted(p) {
			continue
		}
		added := map[string]bool{}
		eachTask(p, func(_ int, todoID string) {
			if want[todoID] && !added[todoID] {
				added[todoID] = true
				out[todoID] = append(out[todoID], p)
			}
		})
	}
	return out
}

// NonEmptyIDs collects non-empty keys from items without duplicating caller loops.
func NonEmptyIDs[Item any](items []Item, key func(Item) string) []string {
	var ids []string
	for _, item := range items {
		if id := key(item); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// StartedBindings loads and caches started-plan bindings for todoIDs by process write generation.
// When store is non-nil it uses StartedForTodos; otherwise it uses fallback (in-memory storeless plans).
func StartedBindings[P any](
	ctx context.Context,
	owner any,
	store any,
	todoIDs []string,
	decode func(db.TaskPlanRow) *P,
	fallback func(context.Context) ([]*P, error),
	isStarted func(*P) bool,
	eachTask func(*P, func(int, string)),
) (map[string][]*P, error) {
	return Bindings(ctx, owner, todoIDs, func(ctx context.Context, missing []string) (map[string][]*P, error) {
		var plans []*P
		if store != nil {
			rows, err := StartedForTodos(ctx, store, missing)
			if err != nil {
				return nil, err
			}
			plans = make([]*P, len(rows))
			for i, row := range rows {
				plans[i] = decode(row)
			}
		} else {
			var err error
			if plans, err = fallback(ctx); err != nil {
				return nil, err
			}
		}
		return GroupStartedByTodo(missing, plans, isStarted, eachTask), nil
	})
}

// FindAssignment resolves one item's current plan assignment, reusing cached direct plans when a shared history
// closure is passed and falling back to exact started-plan bindings for cold or truncated history without
// repeating the direct plan lookup.
func FindAssignment[P any](
	ctx context.Context,
	todoID, planID string,
	cold bool,
	directMatch func(*P) int,
	loadDirect func(context.Context, string, bool) (*P, error),
	history func(context.Context) ([]*P, error),
	historyLimit int,
	exactCandidates func(context.Context, string) ([]*P, error),
	isStarted func(*P) bool,
	eachTask func(*P, func(int, string)),
) (*P, int, error) {
	shared := history != nil
	if planID != "" {
		p, err := loadDirect(ctx, planID, shared)
		if err != nil {
			return nil, 0, err
		}
		if i := directMatch(p); i >= 0 {
			return p, i, nil
		}
	}
	if !shared {
		history = func(ctx context.Context) ([]*P, error) { return exactCandidates(ctx, todoID) }
	}
	plans, err := history(ctx)
	if err != nil {
		return nil, 0, err
	}
	if shared && (len(plans) >= historyLimit || cold) {
		if plans, err = exactCandidates(ctx, todoID); err != nil {
			return nil, 0, err
		}
	}
	found, foundAt := UniqueStartedBinding(plans, todoID, isStarted, eachTask)
	if found == nil {
		return nil, 0, nil
	}
	return found, foundAt, nil
}

// ResolveAssignments resolves current plan assignments for items in batched, generation-cached queries:
// one direct TaskPlansByID batch, one shared hot history read, and one StartedTaskPlansForTodos batch for
// cold or truncated unresolved items. Calls visit(itemIndex, plan, taskIndex) for each uniquely resolved item
// and returns the first non-nil load error encountered.
func ResolveAssignments[Item, P any](
	ctx context.Context,
	items []Item,
	planID func(Item) string,
	itemID func(Item) string,
	cold func(Item) bool,
	directMatch func(Item, *P) int,
	loadPlans func(context.Context, []string) (map[string]*P, error),
	history func(context.Context) ([]*P, error),
	historyLimit int,
	loadBindings func(context.Context, []string) (map[string][]*P, error),
	isStarted func(*P) bool,
	eachTask func(*P, func(int, string)),
	visit func(int, *P, int),
) error {
	if len(items) == 0 {
		return nil
	}
	directIDs := NonEmptyIDs(items, planID)
	var (
		directPlans map[string]*P
		directErr   error
		firstErr    error
	)
	if len(directIDs) > 0 {
		directPlans, directErr = loadPlans(ctx, directIDs)
		if directErr != nil {
			firstErr = directErr
		}
	}
	unresolved := make([]int, 0)
	for i, item := range items {
		if pid := planID(item); pid != "" {
			if directErr != nil {
				continue
			}
			if p := directPlans[pid]; p != nil {
				if idx := directMatch(item, p); idx >= 0 {
					visit(i, p, idx)
					continue
				}
			}
		}
		unresolved = append(unresolved, i)
	}
	if len(unresolved) == 0 {
		return firstErr
	}
	plans, histErr := history(ctx)
	if histErr != nil {
		if firstErr == nil {
			firstErr = histErr
		}
		return firstErr
	}
	truncated := len(plans) >= historyLimit
	var (
		hotIndex    map[string]uniquePlanMatch[P]
		coldIndices []int
		coldIDs     []string
	)
	if !truncated {
		hotIndex = make(map[string]uniquePlanMatch[P], len(plans))
		for _, p := range plans {
			if p == nil || !isStarted(p) {
				continue
			}
			eachTask(p, func(idx int, todoID string) {
				if todoID == "" {
					return
				}
				cur := hotIndex[todoID]
				if cur.plan != nil || cur.ambiguous {
					hotIndex[todoID] = uniquePlanMatch[P]{ambiguous: true}
					return
				}
				hotIndex[todoID] = uniquePlanMatch[P]{plan: p, index: idx}
			})
		}
	}
	for _, i := range unresolved {
		item := items[i]
		if truncated || cold(item) {
			coldIndices = append(coldIndices, i)
			coldIDs = append(coldIDs, itemID(item))
			continue
		}
		if b := hotIndex[itemID(item)]; b.plan != nil && !b.ambiguous {
			visit(i, b.plan, b.index)
		}
	}
	if len(coldIndices) == 0 {
		return firstErr
	}
	bindings, bindErr := loadBindings(ctx, coldIDs)
	if bindErr != nil {
		if firstErr == nil {
			firstErr = bindErr
		}
		return firstErr
	}
	for _, i := range coldIndices {
		id := itemID(items[i])
		if p, idx := UniqueStartedBinding(bindings[id], id, isStarted, eachTask); p != nil && idx >= 0 {
			visit(i, p, idx)
		}
	}
	return firstErr
}

// PickBestWorkspace selects the winning dedicated-workspace item matching (effMachine, cwd), preferring active
// items over inactive ones and newer UpdatedAt within each tier.
func PickBestWorkspace[Item, P any](
	items []Item,
	effMachine, cwd string,
	dirKey func(string) string,
	resolveDirKey func() func(string) string,
	workspaceOf func(*P, int) (machine, dir string, dedicated bool),
	activeOf func(Item) bool,
	updatedAtOf func(Item) time.Time,
	scan func(func(int, *P, int)) error,
) (Item, bool, error) {
	var best Item
	wantCwd, emptyWant, bestFound, bestActive := "", false, false, false
	queryErr := scan(func(todoIdx int, p *P, idx int) {
		if emptyWant {
			return
		}
		machine, wsDir, dedicated := workspaceOf(p, idx)
		if !dedicated || machine != effMachine {
			return
		}
		if dirKey == nil {
			dirKey = resolveDirKey()
		}
		if wantCwd == "" {
			if wantCwd = dirKey(cwd); wantCwd == "" {
				emptyWant = true
				return
			}
		}
		if dirKey(wsDir) != wantCwd {
			return
		}
		t := items[todoIdx]
		active := activeOf(t)
		if !bestFound || (active && !bestActive) || (active == bestActive && updatedAtOf(t).After(updatedAtOf(best))) {
			best, bestFound, bestActive = t, true, active
		}
	})
	if emptyWant {
		var zero Item
		return zero, false, nil
	}
	if bestFound {
		return best, true, nil
	}
	return best, false, queryErr
}
