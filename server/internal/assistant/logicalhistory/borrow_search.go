package logicalhistory

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/spaceborrow"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// borrowBackTimeout bounds reading back to the start of a turn, borrowSearchTimeout the search after that.
	borrowBackTimeout   = 2 * time.Second
	borrowSearchTimeout = 2 * time.Second
	// borrowOwnerItems is how many items after a borrow are looked through for the owner's next message.
	borrowOwnerItems = 500
)

// Why a handoff goes without its recent messages. Each is a reason for the log, and says nothing of the conversation.
const (
	borrowFound      = "it holds one"
	borrowIncomplete = "the stored history is incomplete"
	borrowFailed     = "the stored history could not be read"
	borrowTimeout    = "the search timed out"
)

// oneBorrowSearch keeps what the search found out, for the later pages of one handoff.
type oneBorrowSearch struct {
	done bool
	why  string
}

type oneBorrowSearchKey struct{}

// WithOneBorrowSearch makes the handoff pages read under ctx, one after another, share one search. They all end at the
// conversation's end, so one that is all one unfinished turn is in the same turn as another that is.
func WithOneBorrowSearch(ctx context.Context) context.Context {
	return context.WithValue(ctx, oneBorrowSearchKey{}, &oneBorrowSearch{})
}

// borrowSearchStore is the part of the stored history the search reads.
type borrowSearchStore interface {
	ConversationHistory(ctx context.Context, machine, session string) (*db.ConversationHistory, error)
	ConversationItems(ctx context.Context, machine, session, history string, after, through, limit int, newest bool) ([]logwire.Item, error)
	ConversationItemsContaining(ctx context.Context, machine, session, history string, after, through int, needle []byte, limit int) ([]logwire.Item, error)
}

// borrowUnderWay says why the owner's turn under way at logical position before may hold a private space's borrow, ""
// when it holds none. It looks in the stored history for the newest borrow. One the owner has written after is over,
// so a borrow of long ago does not count for ever. What can't be told counts as held.
func (s *Component) borrowUnderWay(ctx context.Context, c *db.LogicalConversation, before int) string {
	store, ok := s.host.Store().(borrowSearchStore)
	if !ok {
		return borrowIncomplete
	}
	ctx, cancel := context.WithTimeout(ctx, borrowSearchTimeout)
	defer cancel()
	failed := func(err error) string {
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			return borrowTimeout
		}
		return borrowFailed
	}
	type span struct {
		seg            logwire.Segment
		history        string
		after, through int
	}
	var newer []span // the spans searched so far, newest first
	for _, seg := range slices.Backward(HistorySegments(c, false)) {
		sp := span{seg: seg, after: max(0, intValue(c.ClearFloorSeq)-seg.Offset), through: before - 1 - seg.Offset}
		if seg.FrozenEnd != nil {
			sp.through = min(sp.through, *seg.FrozenEnd)
		}
		if sp.through <= sp.after {
			continue
		}
		h, err := store.ConversationHistory(ctx, seg.MachineID, seg.SessionID)
		if err != nil {
			return failed(err)
		}
		if h == nil || seg.SourceHistory != "" && !db.EquivalentSourceHistory(seg.SourceHistory, h.History) || !logread.Covers(h.Coverage, sp.after, sp.through) {
			return borrowIncomplete
		}
		sp.history = h.History
		newer = append(newer, sp)
		found, err := store.ConversationItemsContaining(ctx, seg.MachineID, seg.SessionID, sp.history, sp.after, sp.through, []byte(spaceborrow.StoredMark), 1)
		if err != nil {
			return failed(err)
		}
		if len(found) == 0 {
			continue
		}
		newer[len(newer)-1].after = found[0].Item.Seq
		for _, sp := range slices.Backward(newer) {
			items, err := store.ConversationItems(ctx, sp.seg.MachineID, sp.seg.SessionID, sp.history, sp.after, sp.through, borrowOwnerItems, false)
			if err != nil {
				return failed(err)
			}
			if slices.ContainsFunc(items, func(row logwire.Item) bool { return spaceborrow.OwnerInput(row.Item) }) {
				return ""
			}
			if len(items) >= borrowOwnerItems {
				break
			}
		}
		return borrowFound
	}
	return ""
}

// withoutBorrow is page's items without a borrowed turn. Only the main conversation borrows. Its page can start inside
// an owner's turn, and then does not show whether that turn holds a borrow: older pages are read back to the message
// that started it. When that can't be reached, the unfinished turn is left out if the page has another after it. A page
// that is all one unfinished turn is left out whole unless the stored history shows that no borrow is under way in it:
// the assistant may have repeated what it read.
func (s *Component) withoutBorrow(ctx context.Context, st LogicalConversationStore, c *db.LogicalConversation, page durablehistory.Page) []proto.Item {
	head := slices.IndexFunc(page.Items, spaceborrow.OwnerInput)
	if head == 0 || len(page.Items) == 0 || page.HasMore == nil || !*page.HasMore || !s.host.IsMain(ctx, c.MachineID, c.SessionID) {
		return spaceborrow.Without(c.SessionID, page.Items)
	}
	known, _ := ctx.Value(oneBorrowSearchKey{}).(*oneBorrowSearch)
	if known == nil {
		known = &oneBorrowSearch{}
	}
	why := known.why
	if head > 0 || !known.done {
		first, items := page.Items[0].Seq, page.Items
		back, cancel := context.WithTimeout(ctx, borrowBackTimeout)
		defer cancel()
		for range handoffBackPages {
			before := items[0].Seq
			older, err := s.page(back, st, c, durablehistory.Params{Before: &before, Limit: handoffBackItems, LazyImages: true}, true)
			if err != nil || older.Partial || len(older.Items) == 0 {
				break // a hole can hide a borrow
			}
			items = append(slices.Clone(older.Items), items...)
			if slices.ContainsFunc(older.Items, spaceborrow.OwnerInput) || older.HasMore == nil || !*older.HasMore {
				kept := spaceborrow.Without(c.SessionID, items)
				return slices.DeleteFunc(slices.Clone(kept), func(it proto.Item) bool { return it.Seq < first })
			}
		}
		if head > 0 {
			return spaceborrow.Without(c.SessionID, page.Items[head:])
		}
		why = borrowFound
		if len(spaceborrow.Without(c.SessionID, items)) == len(items) { // no owner's message among them: one turn, kept or left out whole
			why = s.borrowUnderWay(ctx, c, items[0].Seq)
		}
		*known = oneBorrowSearch{done: true, why: why}
	}
	if why == "" {
		return page.Items
	}
	s.host.Logf("assistant: a handoff of the main conversation goes without its recent messages: the turn under way may hold a private borrow: %s", why)
	return nil
}
