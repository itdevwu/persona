package conversationhistory

import (
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// SessionWakeTracker tracks per-machine, per-session version and lifecycle fingerprints so background
// sweeps (chat search indexing and durable conversation history) wake only when a listed conversation's
// revision, tail update time, membership, archive/assistant/offline/logical state changes, or a turn ends.
// Status-only heartbeats and UI metadata jitter do not trigger wakes. The zero value is ready to use.
type SessionWakeTracker struct {
	mu       sync.Mutex
	gen      uint64
	machines map[string]map[string]sessionWakeMark
}

type sessionWakeMark struct {
	rev                int64
	updatedNano        int64
	pendingSwitchAt    int64
	pendingSwitchKey   string
	archived           bool
	assistant          bool
	wasWorking         bool
	offline            bool
	logicalPlaceholder bool
	hasPendingSwitch   bool
	gen                uint64
}

func sessionUpdatedNano(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func pendingSwitchSignature(ps *proto.PendingSwitch) (has bool, at int64, key string) {
	if ps == nil {
		return false, 0, ""
	}
	return true, sessionUpdatedNano(ps.At), ps.Launcher + "\x00" + ps.Model + "\x00" + ps.Effort + "\x00" + ps.Agent
}

func sessionWakeFingerprint(c proto.Session, prevWorking bool, gen uint64) (mark sessionWakeMark, turnEnded bool) {
	isWorking := c.Status == proto.StatusWorking
	isTransientPause := c.Status == proto.StatusBlocked || (c.Status == proto.StatusUnknown && strings.TrimSpace(c.TurnError) == "")
	nextWorking := isWorking || (prevWorking && isTransientPause)
	hasSwitch, switchAt, switchKey := pendingSwitchSignature(c.PendingSwitchValue())
	mark = sessionWakeMark{
		rev:                c.Rev,
		updatedNano:        sessionUpdatedNano(c.UpdatedAt),
		pendingSwitchAt:    switchAt,
		pendingSwitchKey:   switchKey,
		archived:           c.Archived,
		assistant:          c.Assistant,
		wasWorking:         nextWorking,
		offline:            c.Status == proto.StatusOffline,
		logicalPlaceholder: c.LogicalPlaceholder,
		hasPendingSwitch:   hasSwitch,
		gen:                gen,
	}
	return mark, prevWorking && !nextWorking
}

func sessionWakeChanged(old, next sessionWakeMark, turnEnded bool) bool {
	if turnEnded {
		return true
	}
	if next.rev != old.rev ||
		next.updatedNano > old.updatedNano ||
		(next.rev == 0 && next.updatedNano != old.updatedNano) ||
		next.archived != old.archived ||
		next.assistant != old.assistant ||
		next.offline != old.offline ||
		next.logicalPlaceholder != old.logicalPlaceholder ||
		next.hasPendingSwitch != old.hasPendingSwitch {
		return true
	}
	if next.hasPendingSwitch && (next.pendingSwitchAt != old.pendingSwitchAt || next.pendingSwitchKey != old.pendingSwitchKey) {
		return true
	}
	return false
}

// Observe compares machine's latest session list against the last observed snapshot for rows accepted by include
// (when include is nil, all non-empty non-deleted session IDs are tracked). It returns true when a sweep wake is
// needed and updates the stored snapshot in place without allocating on unchanged steady-state lists.
func (t *SessionWakeTracker) Observe(machine string, list []proto.Session, include func(proto.Session) bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.gen++
	gen := t.gen
	prev := t.machines[machine]
	prevCount := len(prev)
	seenExisting := 0
	changed := false

	for i := range list {
		c := list[i]
		if c.SessionID == "" || c.IsDeleted() {
			continue
		}
		if include != nil && !include(c) {
			continue
		}
		if prev == nil {
			if t.machines == nil {
				t.machines = make(map[string]map[string]sessionWakeMark)
			}
			prev = make(map[string]sessionWakeMark, len(list)-i)
			t.machines[machine] = prev
		}
		old, existed := prev[c.SessionID]
		if !existed {
			next, _ := sessionWakeFingerprint(c, false, gen)
			prev[c.SessionID] = next
			changed = true
			continue
		}
		if old.gen != gen {
			seenExisting++
		}
		next, turnEnded := sessionWakeFingerprint(c, old.wasWorking, gen)
		if sessionWakeChanged(old, next, turnEnded) {
			changed = true
		}
		prev[c.SessionID] = next
	}

	if seenExisting < prevCount {
		for id, m := range prev {
			if m.gen != gen {
				delete(prev, id)
			}
		}
		changed = true
	}
	if prev != nil && len(prev) == 0 {
		delete(t.machines, machine)
	}
	return changed
}

// HasMachines reports whether the tracker holds any per-machine snapshot.
func (t *SessionWakeTracker) HasMachines() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.machines) > 0
}

// HasMachine reports whether machine currently has a retained snapshot.
func (t *SessionWakeTracker) HasMachine(machine string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.machines[machine]
	return ok
}

// Forget removes a formally removed machine's snapshot from the tracker.
func (t *SessionWakeTracker) Forget(machine string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.machines, machine)
}

// RetainMachines drops tracked snapshots for machines where keep returns false.
func (t *SessionWakeTracker) RetainMachines(keep func(machine string) bool) {
	if keep == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for machine := range t.machines {
		if !keep(machine) {
			delete(t.machines, machine)
		}
	}
}
