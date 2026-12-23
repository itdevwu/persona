package traytell

import (
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	maxRowOwners  = 4
	maxCachedRows = 8192
)

type cachedRows struct {
	used  uint64
	gen   uint64
	valid bool
	rows  []assistantwire.TrayTodo
}

var rowsCache = struct {
	sync.Mutex
	tick   uint64
	owners map[any]*cachedRows
}{owners: map[any]*cachedRows{}}

// CachedRows lazily builds and caches one manager's typed tray rows for one to-do generation.
// The generation is the invalidation token: a to-do push advances it before a new tray round
// can consume the rows. Once materialized, the builder closure is cleared so callers' larger
// list structures are not retained on the heap. The returned slice is read-only and owned by
// the cache.
func CachedRows(owner any, gen uint64, build func() []assistantwire.TrayTodo) func() []assistantwire.TrayTodo {
	var once sync.Once
	var local []assistantwire.TrayTodo
	return func() []assistantwire.TrayTodo {
		rowsCache.Lock()
		entry := rowsCache.owners[owner]
		if entry != nil && entry.valid && entry.gen == gen {
			rows := entry.rows
			rowsCache.Unlock()
			return rows
		}
		rowsCache.Unlock()
		once.Do(func() {
			if build != nil {
				local = build()
				build = nil
			}
		})
		rows := local
		if len(rows) > maxCachedRows {
			return rows
		}
		rowsCache.Lock()
		defer rowsCache.Unlock()
		rowsCache.tick++
		entry = rowsCache.owners[owner]
		if entry == nil {
			if len(rowsCache.owners) >= maxRowOwners {
				var oldest any
				var used uint64 = ^uint64(0)
				for candidate, item := range rowsCache.owners {
					if item.used < used {
						oldest, used = candidate, item.used
					}
				}
				delete(rowsCache.owners, oldest)
			}
			entry = &cachedRows{}
			rowsCache.owners[owner] = entry
		}
		entry.used = rowsCache.tick
		if entry.valid && entry.gen == gen {
			return entry.rows
		}
		entry.gen, entry.rows, entry.valid = gen, rows, true
		return rows
	}
}
