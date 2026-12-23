package logicalhistory

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/spaceborrow"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// borrowBackTimeout bounds reading back to the start of a turn, borrowSearchTimeout the search after that. The pages
	// of one handoff share both (WithBorrowBudget).
	borrowBackTimeout   = 2 * time.Second
	borrowSearchTimeout = 2 * time.Second
	borrowScanItems     = 500
)

// Why a handoff goes without a turn. Each is a reason for the log, and says nothing of the conversation.
const (
	borrowFound      = "it holds one"
	borrowIncomplete = "the stored history is incomplete"
	borrowFailed     = "the stored history could not be read"
	borrowTimeout    = "the search timed out"
)

// borrowBudget is the time the pages of one handoff have left.
type borrowBudget struct{ back, search time.Duration }

type borrowBudgetKey struct{}

// WithBorrowBudget makes the handoff pages read under ctx, one after another, share one budget of time.
func WithBorrowBudget(ctx context.Context) context.Context {
	return context.WithValue(ctx, borrowBudgetKey{}, &borrowBudget{back: borrowBackTimeout, search: borrowSearchTimeout})
}

// spend is ctx for as long as left allows; done takes what was used off left.
func spend(ctx context.Context, left *time.Duration) (limited context.Context, done func()) {
	began := time.Now()
	limited, cancel := context.WithTimeout(ctx, *left)
	return limited, func() {
		cancel()
		*left = max(0, *left-time.Since(began))
	}
}

// borrowSearchStore is the part of the stored history the search reads.
type borrowSearchStore interface {
	ConversationHistory(ctx context.Context, machine, session string) (*db.ConversationHistory, error)
	ConversationItems(ctx context.Context, machine, session, history string, after, through, limit int, newest bool) ([]logwire.Item, error)
	ConversationItemsContaining(ctx context.Context, machine, session, history string, after, through int, needle []byte, limit int) ([]logwire.Item, error)
}

// storedSpan is a run of one segment's stored items without a hole, in the segment's own numbers: (after, through].
type storedSpan struct {
	seg            logwire.Segment
	history        string
	after, through int
}

// storedBefore is the stored history before a logical position, newest span first, back to the first hole; whole when
// it goes back to where the conversation starts.
func storedBefore(ctx context.Context, store borrowSearchStore, c *db.LogicalConversation, before int) (spans []storedSpan, whole bool, err error) {
	for _, seg := range slices.Backward(HistorySegments(c, false)) {
		sp := storedSpan{seg: seg, after: max(0, intValue(c.ClearFloorSeq)-seg.Offset), through: before - 1 - seg.Offset}
		if seg.FrozenEnd != nil {
			sp.through = min(sp.through, *seg.FrozenEnd)
		}
		if sp.through <= sp.after {
			continue
		}
		h, err := store.ConversationHistory(ctx, seg.MachineID, seg.SessionID)
		if err != nil {
			return nil, false, err
		}
		if h == nil || seg.SourceHistory != "" && !db.EquivalentSourceHistory(seg.SourceHistory, h.History) {
			return spans, false, nil
		}
		at := slices.IndexFunc(h.Coverage, func(r logwire.Range) bool { return r.From < sp.through && r.Through >= sp.through })
		if at < 0 {
			return spans, false, nil
		}
		hole := h.Coverage[at].From > sp.after
		sp.history, sp.after = h.History, max(sp.after, h.Coverage[at].From)
		spans = append(spans, sp)
		if hole {
			return spans, false, nil
		}
	}
	return spans, true, nil
}

// ownerWrote says whether the owner wrote a message in spans, which are newest first. It reads them oldest first.
func ownerWrote(ctx context.Context, store borrowSearchStore, spans []storedSpan) (bool, error) {
	for _, sp := range slices.Backward(spans) {
		for {
			items, err := store.ConversationItems(ctx, sp.seg.MachineID, sp.seg.SessionID, sp.history, sp.after, sp.through, borrowScanItems, false)
			if err != nil {
				return false, err
			}
			if slices.ContainsFunc(items, func(row logwire.Item) bool { return spaceborrow.OwnerInput(handoffItem(sp.seg, row.Item)) }) {
				return true, nil
			}
			if len(items) < borrowScanItems {
				break
			}
			last := items[len(items)-1].Item.Seq
			sp.after = max(sp.after+1, last-1) // items can share a number across the page's edge
		}
	}
	return false, nil
}

// borrowUnderWay says why the owner's turn under way at logical position before may hold a private space's borrow, ""
// when it holds none. The turn holds none when the owner has written after the newest stored borrow, so one of long ago
// does not count for ever, and a hole in the stored history matters only when the turn may reach back to it. What can't
// be told counts as held.
func (s *Component) borrowUnderWay(ctx context.Context, c *db.LogicalConversation, before int) string {
	store, ok := s.host.Store().(borrowSearchStore)
	if !ok {
		return borrowIncomplete
	}
	failed := func(err error) string {
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			return borrowTimeout
		}
		return borrowFailed
	}
	spans, whole, err := storedBefore(ctx, store, c, before)
	if err != nil {
		return failed(err)
	}
	why := borrowIncomplete
	for i, sp := range spans {
		found, err := store.ConversationItemsContaining(ctx, sp.seg.MachineID, sp.seg.SessionID, sp.history, sp.after, sp.through, []byte(spaceborrow.StoredMark), 1)
		if err != nil {
			return failed(err)
		}
		if len(found) > 0 {
			spans, whole, why = spans[:i+1], false, borrowFound
			spans[i].after = found[0].Item.Seq
			break
		}
	}
	if whole {
		return ""
	}
	wrote, err := ownerWrote(ctx, store, spans)
	if err != nil {
		return failed(err)
	}
	if wrote {
		return ""
	}
	return why
}

// withoutBorrow is page's items without a borrowed turn. Only the main conversation borrows. Its page can start inside
// an owner's turn, and then does not show whether that turn holds a borrow: older pages are read back to the message
// that started it. When that can't be reached, the stored history tells. A turn that may hold a borrow is left out: the
// assistant may have repeated what it read.
func (s *Component) withoutBorrow(ctx context.Context, st LogicalConversationStore, c *db.LogicalConversation, page durablehistory.Page) ([]proto.Item, error) {
	more := func(p durablehistory.Page) bool { return p.HasMore != nil && *p.HasMore }
	head := slices.IndexFunc(page.Items, spaceborrow.OwnerInput)
	if head == 0 || len(page.Items) == 0 || !more(page) || !s.host.IsMain(ctx, c.MachineID, c.SessionID) {
		return spaceborrow.Without(c.SessionID, page.Items), nil
	}
	budget, _ := ctx.Value(borrowBudgetKey{}).(*borrowBudget)
	if budget == nil {
		budget = &borrowBudget{back: borrowBackTimeout, search: borrowSearchTimeout}
	}
	first, items := page.Items[0].Seq, page.Items
	started := false
	back, done := spend(ctx, &budget.back)
	for range handoffBackPages {
		before := items[0].Seq
		older, err := s.page(back, st, c, durablehistory.Params{Before: &before, Limit: handoffBackItems, LazyImages: true}, true)
		if err != nil || older.Partial { // a hole can hide a borrow
			break
		}
		items = append(slices.Clone(older.Items), items...)
		if started = !more(older) || slices.ContainsFunc(older.Items, spaceborrow.OwnerInput); started || len(older.Items) == 0 {
			break
		}
	}
	done()
	if !started {
		turn := items // up to the page's first message of the owner's
		if head > 0 {
			turn = items[:len(items)-len(page.Items)+head]
		}
		why := borrowFound
		if len(spaceborrow.Without(c.SessionID, turn)) == len(turn) {
			search, done := spend(ctx, &budget.search)
			why = s.borrowUnderWay(search, c, turn[0].Seq)
			done()
		}
		if err := ctx.Err(); err != nil { // the caller gave up: nothing was found out
			return nil, err
		}
		if why != "" {
			s.host.Logf("assistant: a handoff of the main conversation goes without a turn that may hold a private borrow: %s", why)
			if head < 0 {
				return nil, nil
			}
			return spaceborrow.Without(c.SessionID, page.Items[head:]), nil
		}
	}
	kept := spaceborrow.Without(c.SessionID, items)
	return slices.DeleteFunc(slices.Clone(kept), func(it proto.Item) bool { return it.Seq < first }), nil
}

// handoffItem is an item of seg as a handoff reads it: with agy's own wrapping of the owner's messages removed.
func handoffItem(seg logwire.Segment, it proto.Item) proto.Item {
	if it.Kind == proto.KindText && it.Role == "user" && (proto.AssistantEngineKind(seg.Engine) == "agy" || seg.Engine == "antigravity") {
		it.Text = compat.CleanAgyHandoffUserText(it.Text)
	}
	return it
}
