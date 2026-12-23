package traytell

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
)

// CountsTracker holds the manager's latest to-do counts and typed tray-row snapshot, and serializes
// background recounts one read at a time. The zero CountsTracker is ready.
type CountsTracker struct {
	mu      sync.Mutex
	counts  opt.Option[assistantwire.TodoCounts]
	rows    func() []assistantwire.TrayTodo
	gen     uint64
	failing bool
	armed   bool
	timer   *time.Timer
}

// Kept returns the last recorded to-do counts, or none before the to-dos were first counted.
func (c *CountsTracker) Kept() opt.Option[assistantwire.TodoCounts] {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.counts
}

// Snapshot returns the latest generation and its typed tray-row provider (nil before the first read).
func (c *CountsTracker) Snapshot() (uint64, func() []assistantwire.TrayTodo) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gen, c.rows
}

// Accept records counts and tray rows read at gen unless a newer generation was already recorded.
// It returns true when the snapshot advanced and callers should wake the live loop.
func (c *CountsTracker) Accept(gen uint64, counts assistantwire.TodoCounts, rows func() []assistantwire.TrayTodo) bool {
	return c.AcceptFenced(gen, counts, rows, nil)
}

// AcceptFenced records counts and tray rows read at gen while invoking withFence under the tracker lock
// so callers can serialize write-fence checks without altering lock ordering.
func (c *CountsTracker) AcceptFenced(gen uint64, counts assistantwire.TodoCounts, rows func() []assistantwire.TrayTodo, withFence func(commit func(fresh bool))) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	accepted := false
	commit := func(fresh bool) {
		if gen < c.gen || !fresh {
			return
		}
		c.counts, c.gen, c.failing, c.rows = opt.Some(counts), gen, false, rows
		accepted = true
	}
	if withFence != nil {
		withFence(commit)
	} else {
		commit(true)
	}
	return accepted
}

// Stale reports whether gen is older than the generation already kept.
func (c *CountsTracker) Stale(gen uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return gen < c.gen
}

// Schedule arms a single recount after delay unless one is already waiting or running.
func (c *CountsTracker) Schedule(delay time.Duration, runs *sync.WaitGroup, after func(time.Duration, func()), recount func()) {
	c.mu.Lock()
	if c.armed {
		c.mu.Unlock()
		return
	}
	c.armed = true
	if after != nil {
		c.mu.Unlock()
		after(delay, recount)
		return
	}
	runs.Add(1)
	c.timer = time.AfterFunc(delay, func() {
		defer runs.Done()
		recount()
	})
	c.mu.Unlock()
}

// Recount runs read at most once for the current generation, releasing the single-flight guard
// before re-arming if another push occurred while waiting or reading.
func (c *CountsTracker) Recount(genFn func() uint64, alive func() bool, read func(), reschedule func()) {
	gen := genFn()
	c.mu.Lock()
	c.timer = nil
	counted := !c.counts.IsNone() && c.gen >= gen
	c.mu.Unlock()
	if !counted && alive() {
		read()
	}
	c.mu.Lock()
	c.armed = false
	c.mu.Unlock()
	if genFn() > gen {
		reschedule()
	}
}

// MarkFailing marks the last recount as failed and reports whether the caller should log the failure
// (only once until a subsequent Accept succeeds).
func (c *CountsTracker) MarkFailing() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	logged := c.failing
	c.failing = true
	return !logged
}

// Stop cancels a pending recount timer on shutdown.
func (c *CountsTracker) Stop(runs *sync.WaitGroup) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer != nil && c.timer.Stop() {
		runs.Done()
		c.armed = false
	}
	c.timer = nil
}
