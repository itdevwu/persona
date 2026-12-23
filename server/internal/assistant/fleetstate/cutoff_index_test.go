package fleetstate

import (
	"maps"
	"math/rand"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var indexNow = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

// indexedBook is a to-do book as its owner keeps it: a lock, a generation and the index beside the to-dos.
type indexedBook struct {
	mu    sync.RWMutex
	gen   atomic.Uint64
	todos map[string]*cutoffBookTask
	index CutoffIndex[cutoffBookTask]
	walks atomic.Int64 // to-dos the index read
}

func newIndexedBook(todos map[string]*cutoffBookTask) *indexedBook {
	b := &indexedBook{todos: todos}
	b.gen.Store(1)
	return b
}

func (b *indexedBook) read(now time.Time) map[[2]string]time.Time {
	return b.index.Read(b.gen.Load(), now, func(read func(uint64, map[string]*cutoffBookTask)) {
		b.mu.RLock()
		defer b.mu.RUnlock()
		read(b.gen.Load(), b.todos)
	}, func(t *cutoffBookTask) OwnedTask {
		b.walks.Add(1)
		return cutoffBuild([]cutoffBookTask{*t})[0]
	})
}

// write changes the book under its lock and names the to-dos it changed.
func (b *indexedBook) write(change func(), ids ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	change()
	b.index.Touch(ids...)
	b.gen.Add(1)
}

// whole is the answer without an index: the reference over every to-do of the book.
func (b *indexedBook) whole() map[[2]string]time.Time {
	b.mu.RLock()
	defer b.mu.RUnlock()
	all := make([]cutoffBookTask, 0, len(b.todos))
	for _, t := range b.todos {
		all = append(all, *t)
	}
	return cutoffReference(all)
}

func (b *indexedBook) check(t *testing.T, now time.Time, step string) map[[2]string]time.Time {
	t.Helper()
	got, want := b.read(now), b.whole()
	if !maps.EqualFunc(got, want, time.Time.Equal) {
		t.Fatalf("%s: index %v, whole book %v", step, got, want)
	}
	return got
}

func closedTask(at time.Time, session string) *cutoffBookTask {
	return &cutoffBookTask{closed: true, closedAt: at, links: []cutoffBookLink{{m: "m", s: session, active: true}}}
}

func openTask(session string) *cutoffBookTask {
	return &cutoffBookTask{links: []cutoffBookLink{{m: "m", s: session, active: true}}}
}

func sameMap(a, b map[[2]string]time.Time) bool {
	return reflect.ValueOf(a).Pointer() == reflect.ValueOf(b).Pointer()
}

// A read between changes returns the kept map, without a walk or an allocation.
func TestCutoffIndexReadsAreFreeBetweenChanges(t *testing.T) {
	todos := map[string]*cutoffBookTask{}
	for i := range 500 {
		todos[strconv.Itoa(i)] = closedTask(indexNow.Add(-time.Duration(i)*time.Hour), "s"+strconv.Itoa(i))
	}
	b := newIndexedBook(todos)
	first := b.check(t, indexNow, "first read")
	if got := b.walks.Load(); got != 500 {
		t.Fatalf("the first read walked %d of 500 to-dos", got)
	}
	gen := b.gen.Load()
	unread := func(func(uint64, map[string]*cutoffBookTask)) { t.Error("a kept answer took the book's lock") }
	if allocs := testing.AllocsPerRun(200, func() {
		if !sameMap(first, b.index.Read(gen, indexNow, unread, nil)) {
			t.Error("a read between changes made another map")
		}
	}); allocs != 0 {
		t.Errorf("a read between changes allocates %v times", allocs)
	}
}

// A change walks the working set alone, and one the cutoffs do not depend on keeps the map itself.
func TestCutoffIndexWalksOnlyTheWorkingSet(t *testing.T) {
	todos := map[string]*cutoffBookTask{"open": openTask("live"), "recent": closedTask(indexNow.Add(-time.Hour), "recent")}
	for i := range 1000 {
		todos["old"+strconv.Itoa(i)] = closedTask(indexNow.Add(-30*24*time.Hour), "old"+strconv.Itoa(i))
	}
	b := newIndexedBook(todos)
	first := b.check(t, indexNow, "first read")
	b.walks.Store(0)
	b.write(func() {}, "open")
	if !sameMap(first, b.check(t, indexNow, "an unrelated edit")) {
		t.Error("an edit the cutoffs do not read made another map")
	}
	if got := b.walks.Load(); got != 2 {
		t.Errorf("an edit walked %d to-dos, want the open one and the recent one", got)
	}
	b.walks.Store(0)
	b.write(func() {}, "old7")
	if !sameMap(first, b.check(t, indexNow, "an edit of a settled to-do")) {
		t.Error("a settled to-do edited without a change to its links made another map")
	}
	if got := b.walks.Load(); got != 3 {
		t.Errorf("an edit of one settled to-do walked %d to-dos, want 3", got)
	}
	if len(b.todos) != 1002 || len(first) != 1001 {
		t.Errorf("the book has %d to-dos and %d cutoffs: settling must drop neither", len(b.todos), len(first))
	}
}

// The seven-day boundary moves a to-do out of the walk and nothing else: its cutoff reads the same on both sides.
func TestCutoffIndexSevenDayBoundary(t *testing.T) {
	closed := indexNow.Add(-settledAfter)
	key := [2]string{"m", "s"}
	b := newIndexedBook(map[string]*cutoffBookTask{"t": closedTask(closed, "s")})
	for _, c := range []struct {
		name  string
		now   time.Time
		walks int64
	}{
		{"1ns inside", indexNow.Add(-time.Nanosecond), 1},
		{"exactly seven days", indexNow, 1},
		{"1ns past", indexNow.Add(time.Nanosecond), 1}, // the walk that settles it
		{"settled", indexNow.Add(time.Hour), 0},
	} {
		b.gen.Add(1)
		b.walks.Store(0)
		if got := b.check(t, c.now, c.name); !got[key].Equal(closed) {
			t.Errorf("%s: cutoff %v, want %v", c.name, got[key], closed)
		}
		if got := b.walks.Load(); got != c.walks {
			t.Errorf("%s: walked %d to-dos, want %d", c.name, got, c.walks)
		}
	}
}

// What happens to a to-do after it settled shows in the next read.
func TestCutoffIndexSettledTodoChanges(t *testing.T) {
	old := indexNow.Add(-90 * 24 * time.Hour)
	key := [2]string{"m", "s"}
	for _, c := range []struct {
		name   string
		change func(b *indexedBook)
		want   time.Time // zero: the session is not superseded
	}{
		{"reopened", func(b *indexedBook) { b.write(func() { b.todos["old"].closed = false }, "old") }, time.Time{}},
		{"reopened and closed again", func(b *indexedBook) {
			b.write(func() { b.todos["old"].closed = false }, "old")
			b.read(indexNow)
			b.write(func() { b.todos["old"] = closedTask(indexNow, "s") }, "old")
		}, indexNow},
		{"released late", func(b *indexedBook) {
			b.write(func() { b.todos["old"].links[0] = cutoffBookLink{m: "m", s: "s", released: indexNow} }, "old")
		}, indexNow},
		{"unlinked", func(b *indexedBook) { b.write(func() { b.todos["old"].links = nil }, "old") }, time.Time{}},
		{"deleted", func(b *indexedBook) { b.write(func() { delete(b.todos, "old") }, "old") }, time.Time{}},
		{"deleted untold", func(b *indexedBook) { b.mu.Lock(); delete(b.todos, "old"); b.gen.Add(1); b.mu.Unlock() }, time.Time{}},
		{"changed by an unnamed write", func(b *indexedBook) { b.write(func() { b.todos["old"].closed = false }) }, time.Time{}},
		{"its session took an open to-do", func(b *indexedBook) {
			b.write(func() { b.todos["new"] = openTask("s") }, "new")
		}, time.Time{}},
		{"and that one closed", func(b *indexedBook) {
			b.write(func() { b.todos["new"] = openTask("s") }, "new")
			b.read(indexNow)
			b.write(func() { delete(b.todos, "new") }, "new")
		}, old},
		{"a later close of the session", func(b *indexedBook) {
			b.write(func() { b.todos["new"] = closedTask(indexNow.Add(-time.Hour), "s") }, "new")
		}, indexNow.Add(-time.Hour)},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newIndexedBook(map[string]*cutoffBookTask{"old": closedTask(old, "s"), "other": closedTask(old, "x")})
			b.check(t, indexNow, "settled")
			c.change(b)
			got, ok := b.check(t, indexNow, c.name)[key]
			if ok == c.want.IsZero() || !got.Equal(c.want) {
				t.Errorf("cutoff %v (present %v), want %v", got, ok, c.want)
			}
		})
	}
}

// An unnamed write after which nothing has settled drops what the last settled to-do added.
func TestCutoffIndexUnnamedWriteLeavesNothingSettled(t *testing.T) {
	key := [2]string{"m", "s"}
	for _, c := range []struct {
		name   string
		change func(b *indexedBook)
	}{
		{"deleted", func(b *indexedBook) { b.write(func() { delete(b.todos, "old") }) }},
		{"reopened", func(b *indexedBook) { b.write(func() { b.todos["old"].closed = false }) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newIndexedBook(map[string]*cutoffBookTask{"old": closedTask(indexNow.Add(-90*24*time.Hour), "s")})
			if _, ok := b.check(t, indexNow, "settled")[key]; !ok {
				t.Fatal("the settled to-do adds no cutoff")
			}
			c.change(b)
			if got, ok := b.check(t, indexNow, c.name)[key]; ok {
				t.Errorf("cutoff %v kept after the only settled to-do went", got)
			}
		})
	}
}

// A generation of zero is a book nothing loaded: every read is made anew.
func TestCutoffIndexKeepsNothingAtGenerationZero(t *testing.T) {
	b := newIndexedBook(map[string]*cutoffBookTask{"t": closedTask(indexNow, "s")})
	b.gen.Store(0)
	b.check(t, indexNow, "before")
	b.todos["t"].closed = false // no generation to move
	b.check(t, indexNow, "after")
}

// Random books over weeks of random changes read as the whole book does, whatever has settled.
func TestCutoffIndexAgainstWholeBook(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for range 150 {
		b := newIndexedBook(map[string]*cutoffBookTask{})
		now := indexNow
		for range 120 {
			id := strconv.Itoa(rng.Intn(12))
			b.write(func() {
				if rng.Intn(8) == 0 {
					delete(b.todos, id)
					return
				}
				task := &cutoffBookTask{closed: rng.Intn(3) != 0}
				if task.closed {
					task.closedAt = now.Add(-time.Duration(rng.Intn(20*24)) * time.Hour)
				}
				for range rng.Intn(4) {
					l := cutoffBookLink{m: "m" + strconv.Itoa(rng.Intn(2)), s: []string{"a", "b", "c", "d", ""}[rng.Intn(5)], active: rng.Intn(2) == 0}
					if !l.active {
						l.released = now.Add(-time.Duration(rng.Intn(20*24)) * time.Hour)
					}
					task.links = append(task.links, l)
				}
				b.todos[id] = task
			}, id)
			if rng.Intn(3) > 0 {
				b.check(t, now, "random change")
			}
			now = now.Add(time.Duration(rng.Intn(36)) * time.Hour)
		}
	}
}

// Readers share maps nobody writes again, while a writer keeps changing the book. Run with -race.
func TestCutoffIndexConcurrentReaders(t *testing.T) {
	b := newIndexedBook(map[string]*cutoffBookTask{})
	for i := range 40 {
		b.todos[strconv.Itoa(i)] = closedTask(indexNow.Add(-time.Duration(i)*12*time.Hour), "s"+strconv.Itoa(i))
	}
	stop := make(chan struct{})
	var readers sync.WaitGroup
	for range 8 {
		readers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				kept := b.read(indexNow)
				before := maps.Clone(kept)
				b.read(indexNow)
				if !maps.Equal(kept, before) {
					t.Error("a map a reader holds changed")
					return
				}
			}
		})
	}
	for i := range 2000 {
		id := strconv.Itoa(i % 40)
		b.write(func() {
			if i%3 == 0 {
				b.todos[id] = openTask("s" + id)
			} else {
				b.todos[id] = closedTask(indexNow.Add(-time.Duration(i%400)*time.Hour), "s"+id)
			}
		}, id)
	}
	close(stop)
	readers.Wait()
	b.check(t, indexNow, "after the writer")
}
