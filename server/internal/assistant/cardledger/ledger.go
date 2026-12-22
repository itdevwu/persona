// Package cardledger is the assistant's card ledger: daily counts of cards and pushes to the owner by source and
// decision-rights category, with durable storage and idempotent settlement of pushes replayed from the manager
// outbox. Only outcomes that actually reached a device route count as pushed; held outcomes are counted separately.
//
//persona:layer application
package cardledger

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Settings keys and retention used by the ledger (the historical root names stay the same).
const (
	DaysKey    = "assistant.card_ledger"
	ToldKey    = "assistant.card_ledger_told"
	PendingKey = "assistant.card_ledger_pending"
	SettledKey = "assistant.card_ledger_settled"
	Days       = 8

	// PendingMax bounds queued notification identities waiting for outbox replay. It matches the manager outbox's
	// push capacity (assistant.outbox pushesKept) so a full outbox never has its oldest queued notification evicted
	// from settlement tracking.
	PendingMax    = 1000
	pendingMaxAge = Days * 24 * time.Hour
)

var (
	errLedgerLoad       = errors.New("card ledger could not be loaded")
	errNoAtomicSettings = errors.New("card ledger store does not support atomic batched settings")
)

// Store is the settings storage the ledger reads and writes; platform.Store satisfies it.
type Store interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

// batchSettingsStore writes several settings rows in one transaction. The production database store and the
// in-memory stores support it; settlement requires it so card counts, pending removal and the settled-ID tombstone
// commit atomically.
type batchSettingsStore interface {
	PutSettings(ctx context.Context, values map[string]any) error
}

// pending is a queued notification's card identity, kept until the hub's replay settles it by notification ID.
type pendingEntry struct {
	Source string    `json:"source"`
	Owner  string    `json:"owner"`
	At     time.Time `json:"at"`
}

// Ledger holds the counts by the owner's local day (2006-01-02), the last day told, queued cards pending
// settlement, and recently settled notification IDs that make replayed results idempotent across restarts.
// The zero value is ready to use; without a store the state is kept in memory only.
type Ledger struct {
	mu      sync.Mutex
	loaded  bool
	days    map[string][]cardpolicy.LedgerCount
	told    string
	pending map[string]pendingEntry
	settled map[string]time.Time
}

// Count adds c to the day of at, drops days past Days and saves.
func (l *Ledger) Count(ctx context.Context, st Store, at time.Time, c cardpolicy.LedgerCount, logf func(string, ...any)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.loadLocked(ctx, st, logf) {
		return
	}
	days := cloneDays(l.days)
	addCount(days, at, c)
	if err := l.saveDaysLocked(ctx, st, days, logf); err != nil {
		return
	}
	l.days = days
}

func cloneDays(src map[string][]cardpolicy.LedgerCount) map[string][]cardpolicy.LedgerCount {
	out := make(map[string][]cardpolicy.LedgerCount, len(src))
	for day, rows := range src {
		out[day] = slices.Clone(rows)
	}
	return out
}

func clonePending(src map[string]pendingEntry) map[string]pendingEntry {
	out := make(map[string]pendingEntry, len(src))
	for id, p := range src {
		out[id] = p
	}
	return out
}

func cloneSettled(src map[string]time.Time) map[string]time.Time {
	out := make(map[string]time.Time, len(src))
	for id, at := range src {
		out[id] = at
	}
	return out
}

func addCount(days map[string][]cardpolicy.LedgerCount, at time.Time, c cardpolicy.LedgerCount) {
	day := at.Format(time.DateOnly)
	rows := days[day]
	if i := slices.IndexFunc(rows, func(r cardpolicy.LedgerCount) bool { return r.Source == c.Source && r.Owner == c.Owner }); i >= 0 {
		rows[i].N += c.N
		rows[i].Held += c.Held
		rows[i].Category = c.Category
	} else {
		rows = append(rows, c)
	}
	days[day] = rows
	oldest := at.AddDate(0, 0, -Days).Format(time.DateOnly)
	for d := range days {
		if d < oldest {
			delete(days, d)
		}
	}
}

// RecordResult attributes the outcome of a NotifyRequest to source/owner. A push counts only when a device route
// took it (or an older hub did not report device counts); a hold counts as held; a queued push is remembered under
// id for SettleOutbox and counts nothing yet; every other outcome counts neither.
func (l *Ledger) RecordResult(ctx context.Context, st Store, at time.Time, source, owner, id string, res assistantwire.NotifyResult, logf func(string, ...any)) {
	source = cmp.Or(source, "untagged")
	cat := cardpolicy.CategoryOf(source)
	if res.Queued {
		if id != "" {
			if _, err := l.RegisterPending(ctx, st, at, id, source, owner, logf); err != nil && logf != nil {
				logf("assistant: remember queued card: %v", err)
			}
		}
		return
	}
	switch {
	case res.Held:
		if logf != nil {
			logf("assistant: card held by push grading: kind %d, source %s, owner %q, reason %q", cat, source, owner, res.Reason)
		}
		l.Count(ctx, st, at, cardpolicy.LedgerCount{Source: source, Category: cat, Owner: owner, Held: 1}, logf)
	case pushgrade.Delivered(res):
		if logf != nil {
			logf("assistant: card to the owner: kind %d, source %s, owner %q", cat, source, owner)
		}
		l.Count(ctx, st, at, cardpolicy.LedgerCount{Source: source, Category: cat, Owner: owner, N: 1}, logf)
	}
}

// RegisterPending persists a queued notification's card identity by ID before the outbox replay may be woken.
// It is idempotent: an existing pending entry or an already settled ID is left unchanged and created is false.
// On a write error the in-memory ledger is unchanged and the caller must roll back or fail the enqueue.
func (l *Ledger) RegisterPending(ctx context.Context, st Store, at time.Time, id, source, owner string, logf func(string, ...any)) (created bool, err error) {
	if id == "" {
		return false, nil
	}
	source = cmp.Or(source, "untagged")
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.loadLocked(ctx, st, logf) {
		return false, errLedgerLoad
	}
	if _, done := l.settled[id]; done {
		return false, nil
	}
	if _, exists := l.pending[id]; exists {
		return false, nil
	}
	pending := clonePending(l.pending)
	cutoff := at.Add(-pendingMaxAge)
	for key, p := range pending {
		if !p.At.IsZero() && p.At.Before(cutoff) {
			delete(pending, key)
		}
	}
	if len(pending) >= PendingMax {
		oldestID := ""
		var oldestAt time.Time
		for key, p := range pending {
			if oldestID == "" || p.At.Before(oldestAt) || p.At.Equal(oldestAt) && key < oldestID {
				oldestID, oldestAt = key, p.At
			}
		}
		delete(pending, oldestID)
	}
	pending[id] = pendingEntry{Source: source, Owner: owner, At: at}
	if err := l.savePendingLocked(ctx, st, pending); err != nil {
		return false, err
	}
	l.pending = pending
	return true, nil
}

// UnregisterPending removes an ID whose enqueue failed after RegisterPending inserted it. A missing ID is a no-op.
func (l *Ledger) UnregisterPending(ctx context.Context, st Store, id string, logf func(string, ...any)) error {
	if id == "" {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.loadLocked(ctx, st, logf) {
		return errLedgerLoad
	}
	if _, exists := l.pending[id]; !exists {
		return nil
	}
	pending := clonePending(l.pending)
	delete(pending, id)
	if err := l.savePendingLocked(ctx, st, pending); err != nil {
		return err
	}
	l.pending = pending
	return nil
}

// SettleOutbox credits queued notifications by notification ID once their replay reaches a final result. Held
// outcomes count as held; actual device deliveries count as pushed; missed outcomes neither. Settlement removes the
// pending ID, records a settled tombstone, and updates the day's counts in one atomic persistent commit. A settled
// ID is never counted again by repeated, stale or late re-registered replays; on a write error nothing changes in
// memory or storage and the caller retries the same results.
func (l *Ledger) SettleOutbox(ctx context.Context, st Store, at time.Time, results []assistantwire.OutboxNotificationResult, logf func(string, ...any)) error {
	if len(results) == 0 {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.loadLocked(ctx, st, logf) {
		return errLedgerLoad
	}
	days := cloneDays(l.days)
	pending := clonePending(l.pending)
	settled := cloneSettled(l.settled)
	changed := false
	for _, item := range results {
		res := item.Result
		id := string(item.ID)
		if id == "" || !res.OK || res.Unknown || res.Queued {
			continue
		}
		if _, already := settled[id]; already {
			continue
		}
		p, ok := pending[id]
		if !ok {
			continue
		}
		delete(pending, id)
		settled[id] = at
		changed = true
		cat := cardpolicy.CategoryOf(p.Source)
		switch {
		case res.Held:
			if logf != nil {
				logf("assistant: outbox card held: kind %d, source %s, owner %q, reason %q", cat, p.Source, p.Owner, res.Reason)
			}
			addCount(days, at, cardpolicy.LedgerCount{Source: p.Source, Category: cat, Owner: p.Owner, Held: 1})
		case pushgrade.Delivered(res):
			if logf != nil {
				logf("assistant: outbox card dispatched: kind %d, source %s, owner %q", cat, p.Source, p.Owner)
			}
			addCount(days, at, cardpolicy.LedgerCount{Source: p.Source, Category: cat, Owner: p.Owner, N: 1})
		}
	}
	if !changed {
		return nil
	}
	pruneSettled(settled, at)
	if err := l.saveStateLocked(ctx, st, days, pending, settled, logf); err != nil {
		return err
	}
	l.days, l.pending, l.settled = days, pending, settled
	return nil
}

func pruneSettled(settled map[string]time.Time, at time.Time) {
	cutoff := at.Add(-pendingMaxAge)
	for id, t := range settled {
		if !t.IsZero() && t.Before(cutoff) {
			delete(settled, id)
		}
	}
	if len(settled) <= PendingMax {
		return
	}
	oldestID := ""
	var oldestAt time.Time
	for id, t := range settled {
		if oldestID == "" || t.Before(oldestAt) || t.Equal(oldestAt) && id < oldestID {
			oldestID, oldestAt = id, t
		}
	}
	delete(settled, oldestID)
}

// CardsOn is a copy of the counts of day (2006-01-02) and whether the ledger loaded cleanly.
func (l *Ledger) CardsOn(ctx context.Context, st Store, day string, logf func(string, ...any)) ([]cardpolicy.LedgerCount, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.loadLocked(ctx, st, logf) {
		return nil, false
	}
	return slices.Clone(l.days[day]), true
}

// ReportDay returns a copy of day's rows and whether the day still needs its report (the ledger loaded and told
// is before day).
func (l *Ledger) ReportDay(ctx context.Context, st Store, day string, logf func(string, ...any)) ([]cardpolicy.LedgerCount, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.loadLocked(ctx, st, logf) || l.told >= day {
		return nil, false
	}
	return slices.Clone(l.days[day]), true
}

// MarkTold records that day's card-ledger report was handed to the main conversation.
func (l *Ledger) MarkTold(ctx context.Context, st Store, day string, logf func(string, ...any)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.loadLocked(ctx, st, logf) {
		return
	}
	l.told = day
	if st != nil {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := st.PutSetting(wctx, ToldKey, day); err != nil && logf != nil {
			logf("assistant: save the card ledger's last report: %v", err)
		}
	}
}

func (l *Ledger) loadLocked(ctx context.Context, st Store, logf func(string, ...any)) bool {
	if l.loaded {
		return true
	}
	days := map[string][]cardpolicy.LedgerCount{}
	var told string
	pending := map[string]pendingEntry{}
	settled := map[string]time.Time{}
	if st != nil {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := st.Setting(wctx, DaysKey, &days); err != nil {
			if logf != nil {
				logf("assistant: load the card ledger: %v", err)
			}
			return false
		}
		if _, err := st.Setting(wctx, ToldKey, &told); err != nil {
			if logf != nil {
				logf("assistant: load the card ledger's last report: %v", err)
			}
			return false
		}
		if _, err := st.Setting(wctx, PendingKey, &pending); err != nil {
			if logf != nil {
				logf("assistant: load the card ledger's pending outbox: %v", err)
			}
			return false
		}
		if _, err := st.Setting(wctx, SettledKey, &settled); err != nil {
			if logf != nil {
				logf("assistant: load the card ledger's settled ids: %v", err)
			}
			return false
		}
	}
	if days == nil {
		days = map[string][]cardpolicy.LedgerCount{}
	}
	if pending == nil {
		pending = map[string]pendingEntry{}
	}
	if settled == nil {
		settled = map[string]time.Time{}
	}
	l.days, l.told, l.pending, l.settled, l.loaded = days, told, pending, settled, true
	return true
}

func (l *Ledger) saveDaysLocked(ctx context.Context, st Store, days map[string][]cardpolicy.LedgerCount, logf func(string, ...any)) error {
	if st == nil {
		return nil
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := st.PutSetting(wctx, DaysKey, days); err != nil {
		if logf != nil {
			logf("assistant: save the card ledger: %v", err)
		}
		return err
	}
	return nil
}

func (l *Ledger) savePendingLocked(ctx context.Context, st Store, pending map[string]pendingEntry) error {
	if st == nil {
		return nil
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return st.PutSetting(wctx, PendingKey, pending)
}

// saveStateLocked commits counts, pending removal and the settled tombstone in one batch transaction. A store that
// cannot write them atomically fails instead of leaving a partial settlement that would under- or over-count.
func (l *Ledger) saveStateLocked(ctx context.Context, st Store, days map[string][]cardpolicy.LedgerCount, pending map[string]pendingEntry, settled map[string]time.Time, logf func(string, ...any)) error {
	if st == nil {
		return nil
	}
	batch, ok := st.(batchSettingsStore)
	if !ok {
		if logf != nil {
			logf("assistant: save the settled card ledger: %v", errNoAtomicSettings)
		}
		return errNoAtomicSettings
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := batch.PutSettings(wctx, map[string]any{
		DaysKey:    days,
		PendingKey: pending,
		SettledKey: settled,
	}); err != nil {
		if logf != nil {
			logf("assistant: save the settled card ledger: %v", err)
		}
		return err
	}
	return nil
}
