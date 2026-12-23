package records

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"
)

// What is kept of closed tasks' details and of their briefs, by the size of the documents in the database; decoded they
// take about as much memory. The to-do list reads all of them at each build, so what does not fit is read again for each
// (docs/assistant/todos.md, "Older closed tasks").
const (
	todoHistoryBytes  = 32 << 20
	briefHistoryBytes = 8 << 20
)

// historyCache keeps the closed records' details that were read, decoded and never written to: a record that is written
// moves into the live book, which wins over what is kept here. When they do not all fit, those read last stay; a read
// of more than fits keeps as much of it as there is room for and leaves what it used itself alone, so the same large
// read finds the same part here the next time.
type historyCache[T any] struct {
	mu    sync.Mutex
	limit int
	kept  map[string]*keptRecord[T]
	bytes int
	reads uint64
}

type keptRecord[T any] struct {
	value *T
	bytes int
	read  uint64 // the last read that used it
}

// keepRecord hands a loader's record over: its id, its value and its stored size.
type keepRecord[T any] func(id string, value *T, bytes int)

// fetch answers the records of ids, those not kept through load. keep is false for a read whose answer may never be
// committed: it uses what is here and adds nothing.
func (h *historyCache[T]) fetch(ctx context.Context, ids []string, keep bool, load func(context.Context, []string, keepRecord[T]) error) (map[string]*T, error) {
	out := make(map[string]*T, len(ids))
	h.mu.Lock()
	h.reads++
	read := h.reads
	var missing []string
	for _, id := range ids {
		if k := h.kept[id]; k != nil {
			k.read = read
			out[id] = k.value
		} else {
			missing = append(missing, id)
		}
	}
	h.mu.Unlock()
	if len(missing) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	sizes := make(map[string]int, len(missing))
	// A missing or malformed record is not handed over, and must not hide the rest of the list.
	if err := load(ctx, missing, func(id string, value *T, bytes int) { out[id], sizes[id] = value, bytes }); err != nil {
		return nil, err
	}
	if keep {
		h.admit(out, sizes, read)
	}
	return out, nil
}

// admit keeps the loaded records of out that fit, in place of ones no read has used since read began.
func (h *historyCache[T]) admit(out map[string]*T, sizes map[string]int, read uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.kept == nil {
		h.kept = make(map[string]*keptRecord[T])
	}
	var oldest []string // the ones that may go, the longest unused last; worked out when room is first needed
	sorted := false
	for id, size := range sizes {
		if k := h.kept[id]; k != nil { // another read brought it meanwhile
			out[id] = k.value
			continue
		}
		if h.bytes+size > h.limit && !sorted {
			sorted = true
			for other, k := range h.kept {
				if k.read < read {
					oldest = append(oldest, other)
				}
			}
			slices.SortFunc(oldest, func(a, b string) int { return cmp.Compare(h.kept[b].read, h.kept[a].read) })
		}
		for h.bytes+size > h.limit && size <= h.limit && len(oldest) > 0 {
			last := len(oldest) - 1
			h.dropLocked(oldest[last])
			oldest = oldest[:last]
		}
		if h.bytes+size > h.limit {
			continue
		}
		h.kept[id] = &keptRecord[T]{value: out[id], bytes: size, read: read}
		h.bytes += size
	}
}

// cached is the kept record of id, nil when it is not here.
func (h *historyCache[T]) cached(id string) *T {
	h.mu.Lock()
	defer h.mu.Unlock()
	k := h.kept[id]
	if k == nil {
		return nil
	}
	h.reads++
	k.read = h.reads
	return k.value
}

// drop lets go of a record that moved into the live book.
func (h *historyCache[T]) drop(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropLocked(id)
}

func (h *historyCache[T]) dropLocked(id string) {
	if k := h.kept[id]; k != nil {
		h.bytes -= k.bytes
		delete(h.kept, id)
	}
}
