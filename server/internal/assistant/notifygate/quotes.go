package notifygate

import (
	"context"
	"slices"
	"sync"
	"time"
)

const (
	usedQuotesKey   = "assistant.notify_owner_quotes"
	maxUsedQuotes   = 200
	usedQuoteMaxAge = 14 * 24 * time.Hour
)

// usedQuote is one owner request that rang the owner, as the store keeps it.
type usedQuote struct {
	Key string    `json:"key"`
	At  time.Time `json:"at"`
}

// Quotes is the book of the owner requests (typed messages and card answers, by token) that authorized a notice: the
// used ones, kept in the store, and the ones a notice on its way holds, kept in memory only. Checking a request and
// holding it is one step, so two calls that quote it at the same time cannot both ring. The root's Service holds the
// one book; the zero Quotes is ready to use.
type Quotes struct {
	mu     sync.Mutex
	loaded bool
	used   []usedQuote
	held   map[string]*Reservation
}

// Reservation holds one owner request for a notice on its way: Use makes it permanent once the notice went out, and
// Release, deferred by the caller, gives the request back when it did not (an error, a hold, a cancelled call, a
// panic). The nil Reservation holds nothing.
type Reservation struct {
	c     *Component
	token string
}

// Release gives the request back unless Use made it permanent. It is safe to call again.
func (r *Reservation) Release() {
	if r == nil || r.token == "" {
		return
	}
	q := r.c.host.Quotes()
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.held[r.token] == r {
		delete(q.held, r.token)
	}
}

// Use records that the notice went out, for good and past a restart, also when the call it was made in is cancelled.
func (r *Reservation) Use(ctx context.Context) {
	if r == nil || r.token == "" {
		return
	}
	r.c.useQuote(context.WithoutCancel(ctx), r.token, time.Now())
}

// takeQuote holds the request token for this decision when it reserves, and otherwise only looks; false when it
// already rang or another notice holds it.
func (c *Component) takeQuote(ctx context.Context, token string, now time.Time) bool {
	q := c.host.Quotes()
	q.mu.Lock()
	defer q.mu.Unlock()
	c.loadQuotesLocked(ctx, q)
	cutoff := now.Add(-usedQuoteMaxAge)
	if q.held[token] != nil || slices.ContainsFunc(q.used, func(u usedQuote) bool {
		return u.Key == token && (u.At.IsZero() || u.At.After(cutoff))
	}) {
		return false
	}
	if c.reserving != nil {
		if q.held == nil {
			q.held = map[string]*Reservation{}
		}
		c.reserving.token, q.held[token] = token, c.reserving
	}
	return true
}

func (c *Component) useQuote(ctx context.Context, token string, now time.Time) {
	q := c.host.Quotes()
	q.mu.Lock()
	defer q.mu.Unlock()
	c.loadQuotesLocked(ctx, q)
	cutoff := now.Add(-usedQuoteMaxAge)
	q.used = slices.DeleteFunc(q.used, func(u usedQuote) bool {
		return u.Key == token || (!u.At.IsZero() && u.At.Before(cutoff))
	})
	q.used = append(q.used, usedQuote{Key: token, At: now.UTC()})
	if len(q.used) > maxUsedQuotes {
		q.used = slices.Clone(q.used[len(q.used)-maxUsedQuotes:])
	}
	delete(q.held, token)
	if st := c.host.Store(); st != nil && q.loaded {
		if err := st.PutSetting(ctx, usedQuotesKey, q.used); err != nil {
			c.host.Logf("assistant: save consumed owner quotes: %v", err)
		}
	}
}

// loadQuotesLocked reads the used requests once; a store that failed is read again next time, and what rang meanwhile
// stays used.
func (c *Component) loadQuotesLocked(ctx context.Context, q *Quotes) {
	if q.loaded {
		return
	}
	if st := c.host.Store(); st != nil {
		var saved []usedQuote
		found, err := st.Setting(ctx, usedQuotesKey, &saved)
		if err != nil {
			c.host.Logf("assistant: load consumed owner quotes: %v", err)
			return
		}
		if found {
			q.used = append(saved, q.used...)
		}
	}
	q.loaded = true
}
