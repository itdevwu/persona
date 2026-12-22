// Package cardledger is the assistant's card ledger: daily counts of cards and pushes to the owner by source and
// decision-rights category, with durable storage and idempotent settlement of pushes replayed from the manager
// outbox. Only outcomes that actually reached a device route count as pushed; held outcomes are counted separately.
//
//persona:layer application
package cardledger

import (
	"cmp"
	"context"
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
	Days       = 8

	pendingMax    = 500
	pendingMaxAge = Days * 24 * time.Hour
)

// Store is the settings storage the ledger reads and writes; platform.Store satisfies it.
type Store interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

// pending is a queued notification's card identity, kept until the hub's replay settles it by notification ID.
type pendingEntry struct {
	Source string    `json:"source"`
	Owner  string    `json:"owner"`
	At     time.Time `json:"at"`
}

// Ledger holds the counts by the owner's local day (2006-01-02), the last day told, and queued cards pending
// settlement. The zero value is ready to use; without a store the state is kept in memory only.
type Ledger struct {
	mu      sync.Mutex
	loaded  bool
	days    map[string][]cardpolicy.LedgerCount
	told    string
	pending map[string]pendingEntry
}

// Count adds c to the day of at, drops days past Days and saves.
func (l *Ledger) Count(ctx context.Context, st Store, at time.Time, c cardpolicy.LedgerCount, logf func(string, ...any)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.loadLocked(ctx, st, logf) {
		return
	}
	l.addLocked(at, c)
	l.saveDaysLocked(ctx, st, logf)
}

func (l *Ledger) addLocked(at time.Time, c cardpolicy.LedgerCount) {
	day := at.Format(time.DateOnly)
	rows := l.days[day]
	if i := slices.IndexFunc(rows, func(r cardpolicy.LedgerCount) bool { return r.Source == c.Source && r.Owner == c.Owner }); i >= 0 {
		rows[i].N += c.N
		rows[i].Held += c.Held
		rows[i].Category = c.Category
	} else {
		rows = append(rows, c)
	}
	l.days[day] = rows
	oldest := at.AddDate(0, 0, -Days).Format(time.DateOnly)
	for d := range l.days {
		if d < oldest {
			delete(l.days, d)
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
			l.rememberPending(ctx, st, at, id, source, owner, logf)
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

func (l *Ledger) rememberPending(ctx context.Context, st Store, at time.Time, id, source, owner string, logf func(string, ...any)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.loadLocked(ctx, st, logf) {
		return
	}
	if l.pending == nil {
		l.pending = map[string]pendingEntry{}
	}
	cutoff := at.Add(-pendingMaxAge)
	for key, p := range l.pending {
		if !p.At.IsZero() && p.At.Before(cutoff) {
			delete(l.pending, key)
		}
	}
	if _, exists := l.pending[id]; !exists && len(l.pending) >= pendingMax {
		oldestID, oldestAt := "", at
		for key, p := range l.pending {
			if oldestID == "" || p.At.Before(oldestAt) {
				oldestID, oldestAt = key, p.At
			}
		}
		delete(l.pending, oldestID)
	}
	l.pending[id] = pendingEntry{Source: source, Owner: owner, At: at}
	l.savePendingLocked(ctx, st, logf)
}

// SettleOutbox credits queued notifications by notification ID once their replay reaches a final result. Held
// outcomes count as held; actual device deliveries count as pushed; missed outcomes neither. A settled ID is
// removed from the pending map, so repeated or stale replays never count twice.
func (l *Ledger) SettleOutbox(ctx context.Context, st Store, at time.Time, results []assistantwire.OutboxNotificationResult, logf func(string, ...any)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(results) == 0 || !l.loadLocked(ctx, st, logf) {
		return
	}
	changed := false
	for _, item := range results {
		res := item.Result
		id := string(item.ID)
		if id == "" || !res.OK || res.Unknown || res.Queued {
			continue
		}
		p, ok := l.pending[id]
		if !ok {
			continue
		}
		delete(l.pending, id)
		changed = true
		cat := cardpolicy.CategoryOf(p.Source)
		switch {
		case res.Held:
			if logf != nil {
				logf("assistant: outbox card held: kind %d, source %s, owner %q, reason %q", cat, p.Source, p.Owner, res.Reason)
			}
			l.addLocked(at, cardpolicy.LedgerCount{Source: p.Source, Category: cat, Owner: p.Owner, Held: 1})
		case pushgrade.Delivered(res):
			if logf != nil {
				logf("assistant: outbox card dispatched: kind %d, source %s, owner %q", cat, p.Source, p.Owner)
			}
			l.addLocked(at, cardpolicy.LedgerCount{Source: p.Source, Category: cat, Owner: p.Owner, N: 1})
		}
	}
	if !changed {
		return
	}
	l.saveDaysLocked(ctx, st, logf)
	l.savePendingLocked(ctx, st, logf)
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
	}
	if days == nil {
		days = map[string][]cardpolicy.LedgerCount{}
	}
	if pending == nil {
		pending = map[string]pendingEntry{}
	}
	l.days, l.told, l.pending, l.loaded = days, told, pending, true
	return true
}

func (l *Ledger) saveDaysLocked(ctx context.Context, st Store, logf func(string, ...any)) {
	if st == nil {
		return
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := st.PutSetting(wctx, DaysKey, l.days); err != nil && logf != nil {
		logf("assistant: save the card ledger: %v", err)
	}
}

func (l *Ledger) savePendingLocked(ctx context.Context, st Store, logf func(string, ...any)) {
	if st == nil {
		return
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := st.PutSetting(wctx, PendingKey, l.pending); err != nil && logf != nil {
		logf("assistant: save the card ledger's pending outbox: %v", err)
	}
}
