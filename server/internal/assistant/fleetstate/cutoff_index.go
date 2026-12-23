package fleetstate

import (
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// settledAfter is how long after it closed a to-do stays in the working set a rebuild walks.
const settledAfter = 7 * 24 * time.Hour

// CutoffIndex keeps the SupersededCutoffs of a to-do book between the book's changes. T is the book's to-do.
//
// A read at the generation the map was made for returns that map: no lock, no walk, no allocation. A read after a
// change walks only the working set: the to-dos that are open, closed within settledAfter, or touched since the last
// walk. An older closed to-do is settled: what it adds to the cutoffs is fixed until something touches it, so the
// index keeps that alone. Leaving the working set therefore never changes an answer, and the book keeps every to-do.
//
// The book's writers call Touch, with the book locked for writing, for each to-do whose lifecycle or Agent links they
// change, and then advance the generation. A change to anything else only needs the generation.
//
// The zero CutoffIndex is ready to use. Generation zero is a book that was never loaded, and is never kept.
type CutoffIndex[T any] struct {
	snapshot atomic.Pointer[cutoffSnapshot]

	mu      sync.Mutex
	listed  bool                 // working and settled cover the book
	working map[string]struct{}  // to-do ids the next rebuild walks
	settled map[string]OwnedTask // by to-do id; one in working too is replaced or dropped by the next rebuild
	// settledCutoffs are the cutoffs of settled alone, whichever sessions work for an open to-do now.
	settledCutoffs map[[2]string]time.Time
}

// cutoffSnapshot is one published answer, never written again, with the parts that tell whether the next is the same.
type cutoffSnapshot struct {
	gen     uint64
	cutoffs map[[2]string]time.Time
	recent  map[[2]string]time.Time // the working set's own cutoffs
	current map[[2]string]struct{}  // the sessions that work for an open to-do
}

// Touch says the lifecycle or the Agent links of the to-dos ids changed, or that they came or went. With no ids any
// to-do may have changed, and the next read walks the whole book once.
func (x *CutoffIndex[T]) Touch(ids ...string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if len(ids) == 0 {
		x.listed = false
	}
	if !x.listed {
		return
	}
	for _, id := range ids {
		x.working[id] = struct{}{}
	}
}

// Read returns the cutoffs of the book at gen. Every reader of a generation shares the map: never write to it. locked
// calls its argument with the book's generation and to-dos while it holds the book's read lock, and is only called when
// the kept answer is not gen's. owned is a to-do as the cutoff rule reads it.
func (x *CutoffIndex[T]) Read(gen uint64, now time.Time, locked func(func(gen uint64, book map[string]*T)), owned func(*T) OwnedTask) map[[2]string]time.Time {
	if kept := x.snapshot.Load(); kept != nil && kept.gen == gen {
		return kept.cutoffs
	}
	var out map[[2]string]time.Time
	locked(func(gen uint64, book map[string]*T) { out = x.rebuild(gen, now, book, owned) })
	return out
}

func (x *CutoffIndex[T]) rebuild(gen uint64, now time.Time, book map[string]*T, owned func(*T) OwnedTask) map[[2]string]time.Time {
	if gen == 0 {
		tasks := make([]OwnedTask, 0, len(book))
		for _, t := range book {
			if t != nil {
				tasks = append(tasks, owned(t))
			}
		}
		return SupersededCutoffs(tasks)
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	kept := x.snapshot.Load()
	if kept != nil && kept.gen >= gen {
		return kept.cutoffs // another reader made it, or a later one, while this one waited
	}
	relisted := !x.listed
	if relisted {
		x.list(book)
	}
	tasks, changed := x.walk(now, book, owned)
	changed = changed || relisted                   // listing emptied settled, so its cutoffs are stale even when nothing settles again
	if len(x.working)+len(x.settled) != len(book) { // a to-do came or went without a Touch
		x.list(book)
		tasks, _ = x.walk(now, book, owned)
		changed = true
	}
	if changed {
		x.settledCutoffs = cutoffsOf(slices.Collect(maps.Values(x.settled)), nil)
	}
	next := &cutoffSnapshot{gen: gen, current: currentSessions(tasks)}
	next.recent = cutoffsOf(tasks, next.current)
	if kept != nil && !changed && maps.Equal(kept.recent, next.recent) && maps.Equal(kept.current, next.current) {
		next.cutoffs = kept.cutoffs // the change was to something the cutoffs do not read
	} else {
		next.cutoffs = mergeCutoffs(next.recent, x.settledCutoffs, next.current)
	}
	x.snapshot.Store(next)
	return next.cutoffs
}

// list puts the whole book in the working set.
func (x *CutoffIndex[T]) list(book map[string]*T) {
	x.listed, x.settled, x.working = true, map[string]OwnedTask{}, make(map[string]struct{}, len(book))
	for id := range book {
		x.working[id] = struct{}{}
	}
}

// walk reads the working set, moves what has settled out of it, and returns the rest as the cutoff rule reads it. It
// reports whether what the settled to-dos add may have changed.
func (x *CutoffIndex[T]) walk(now time.Time, book map[string]*T, owned func(*T) OwnedTask) (tasks []OwnedTask, changed bool) {
	tasks = make([]OwnedTask, 0, len(x.working))
	for id := range x.working {
		t, there := book[id]
		var task OwnedTask
		if t != nil {
			task = owned(t)
		}
		before, was := x.settled[id]
		if task.closed && !task.closedAt.IsZero() && now.Sub(task.closedAt) > settledAfter {
			if !was || !before.closedAt.Equal(task.closedAt) || !slices.Equal(before.agents, task.agents) {
				x.settled[id], changed = task, true
			}
			delete(x.working, id)
			continue
		}
		if was {
			delete(x.settled, id)
			changed = true
		}
		if !there {
			delete(x.working, id)
		} else if t != nil {
			tasks = append(tasks, task)
		}
	}
	return tasks, changed
}

// mergeCutoffs is the later cutoff of each session in either map, without the sessions in current.
func mergeCutoffs(recent, settled map[[2]string]time.Time, current map[[2]string]struct{}) map[[2]string]time.Time {
	out := make(map[[2]string]time.Time, len(recent)+len(settled))
	maps.Copy(out, recent)
	for key, cutoff := range settled {
		if _, ok := current[key]; ok {
			continue
		}
		if existing, ok := out[key]; !ok || cutoff.After(existing) {
			out[key] = cutoff
		}
	}
	return out
}
