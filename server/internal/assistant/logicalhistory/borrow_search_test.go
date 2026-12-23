package logicalhistory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/spaceborrow"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// storedTurns is the manager's stored history of items, one physical session after another.
type storedTurns struct {
	platform.Store
	sessions map[string][]proto.Item
	missing  bool // the stored history has a hole
	fail     func(context.Context) error
	searches int
}

func (s *storedTurns) ConversationHistory(_ context.Context, _, sid string) (*db.ConversationHistory, error) {
	n := len(s.sessions[sid])
	h := &db.ConversationHistory{History: "h1", TailSeq: &n, Coverage: []logwire.Range{{From: 0, Through: n}}}
	if s.missing {
		h.Coverage = []logwire.Range{{From: 0, Through: 1}, {From: 3, Through: n}}
	}
	return h, nil
}

func (s *storedTurns) between(sid string, after, through int) (out []logwire.Item) {
	for _, it := range s.sessions[sid] {
		if it.Seq > after && it.Seq <= through {
			out = append(out, logwire.Item{Item: it, Complete: true})
		}
	}
	return out
}

func (s *storedTurns) ConversationItems(_ context.Context, _, sid, _ string, after, through, limit int, _ bool) ([]logwire.Item, error) {
	rows := s.between(sid, after, through)
	return rows[:min(limit, len(rows))], nil
}

func (s *storedTurns) ConversationItemsContaining(ctx context.Context, _, sid, _ string, after, through int, needle []byte, limit int) ([]logwire.Item, error) {
	s.searches++
	if s.fail != nil {
		return nil, s.fail(ctx)
	}
	rows := s.between(sid, after, through)
	slices.Reverse(rows)
	rows = slices.DeleteFunc(rows, func(row logwire.Item) bool {
		raw, err := json.Marshal(row.Item)
		return err != nil || !strings.Contains(string(raw), string(needle))
	})
	return rows[:min(limit, len(rows))], nil
}

// A page that is all one turn, with no start within reach, is carried only when the stored history shows that no borrow
// is under way. Whatever stops the search, the handoff goes on without the page, says so, and logs which it was.
func TestAPageOfOneUnfinishedTurnNeedsTheStoredHistory(t *testing.T) {
	text := func(role, words string) proto.Item { return proto.Item{Role: role, Kind: proto.KindText, Text: words} }
	owner, sent := text("user", "Check the report."), text("user", "a report from another conversation")
	sent.From = "other-chat"
	borrow := []proto.Item{owner, {Role: "assistant", Kind: proto.KindToolResult, ToolName: "conversation_read",
		Text: spaceborrow.Envelope("fake-id", "health", 2, "a made-up private line")}}
	round := []proto.Item{sent, text("assistant", "Noted: a made-up line.")}
	const pageItems, back = 40, handoffBackPages*handoffBackItems + 40 // further than the pages read back reach
	for _, tc := range []struct {
		name     string
		before   []proto.Item // what came before a long run of other conversations' messages
		cut      int          // where the second segment starts, 0: within that run
		missing  bool
		noStore  bool
		fail     func(context.Context) error
		carried  bool
		searches int
		log      string
	}{
		{name: "no borrow ever", before: []proto.Item{owner}, carried: true, searches: 1},
		{name: "a borrow the owner has written after", before: append(slices.Clone(borrow), owner), carried: true, searches: 1},
		{name: "written after in the next segment", before: append(slices.Clone(borrow), owner), cut: len(borrow), carried: true, searches: 2},
		{name: "a borrow under way in the later segment", before: slices.Concat([]proto.Item{owner, owner, owner}, borrow), cut: 3, searches: 1, log: borrowFound},
		{name: "a borrow under way", before: borrow, searches: 1, log: borrowFound},
		{name: "a hole in the stored history", before: slices.Concat([]proto.Item{owner}, round, round), missing: true, log: borrowIncomplete},
		{name: "nothing stored", before: []proto.Item{owner}, noStore: true, log: borrowIncomplete},
		{name: "a failed search", before: []proto.Item{owner}, searches: 1, log: borrowFailed,
			fail: func(context.Context) error { return errors.New("made-up database error") }},
		{name: "a search that hangs", before: []proto.Item{owner}, searches: 1, log: borrowTimeout,
			fail: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := slices.Clone(tc.before)
			for len(items) < len(tc.before)+back {
				items = append(items, round...)
			}
			// The run crosses two segments: the first is frozen, and the second's own numbers start again at 1.
			cut := cmp.Or(tc.cut, len(tc.before)+100)
			stored := map[string][]proto.Item{"old": slices.Clone(items[:cut]), "live": slices.Clone(items[cut:])}
			for _, list := range stored {
				for i := range list {
					list[i].ID, list[i].Seq = fmt.Sprint("i", i+1), i+1
				}
			}
			for i := range items {
				items[i].ID, items[i].Seq = fmt.Sprint("i", i+1), i+1
			}
			conv := &db.LogicalConversation{MachineID: "server", SessionID: "main-chat", History: "logical:h1", Segments: []logwire.Segment{
				{ID: "one", Ordinal: 1, MachineID: "server", SessionID: "old", Engine: "claude", SourceHistory: "h1", FrozenEnd: &cut, State: "retired"},
				{ID: "two", Ordinal: 2, MachineID: "server", SessionID: "live", Engine: "claude", SourceHistory: "h1", Offset: cut, State: "active"}}}
			var log []string
			store := &storedTurns{sessions: stored, missing: tc.missing, fail: tc.fail}
			host := segmentPageHost{turnPageHost{fakeHost: fakeHost{platformtest.NewBase(t)}, store: store, log: &log}, stored}
			if tc.noStore {
				host.store = nil
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			if strings.Contains(tc.name, "hangs") {
				cancel()
				ctx, cancel = context.WithTimeout(t.Context(), 200*time.Millisecond)
			}
			defer cancel()
			component := New(host, nil)
			page, err := component.HandoffPage(ctx, &narrowLogicalStore{conv: conv}, conv, durablehistory.Params{Limit: pageItems, LazyImages: true})
			if err != nil {
				t.Fatalf("the handoff failed: %v", err)
			}
			if got := len(page.Items) == pageItems && !page.BorrowSkipped; got != tc.carried || !tc.carried && (len(page.Items) != 0 || !page.BorrowSkipped) {
				t.Fatalf("%d items, skipped=%v, want carried=%v", len(page.Items), page.BorrowSkipped, tc.carried)
			}
			if store.searches != tc.searches {
				t.Errorf("%d searches, want %d", store.searches, tc.searches)
			}
			// The recent turns of the same handoff take the answer as it is.
			if !strings.Contains(tc.name, "hangs") {
				one, before := WithOneBorrowSearch(ctx), store.searches
				if _, err := component.HandoffPage(one, &narrowLogicalStore{conv: conv}, conv, durablehistory.Params{Limit: pageItems, LazyImages: true}); err != nil {
					t.Fatal(err)
				}
				raw, err := component.Call(one, &narrowLogicalStore{conv: conv}, conv, assistantwire.DeviceAssistantHandoff, json.RawMessage(`{}`))
				if err != nil || strings.Contains(string(raw), "made-up line") != tc.carried || store.searches != before+tc.searches {
					t.Errorf("recent turns: %.200s, %d more searches, %v", raw, store.searches-before, err)
				}
			}
			if all := strings.Join(log, "\n"); tc.log == "" && all != "" || !strings.Contains(all, tc.log) || strings.Contains(all, "made-up") {
				t.Errorf("log: %q, want %q and nothing of the conversation or the error", all, tc.log)
			}
		})
	}
}

// segmentPageHost answers for more than one physical session.
type segmentPageHost struct {
	turnPageHost
	sessions map[string][]proto.Item
}

func (h segmentPageHost) HistoryAnswer(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, bool, error) {
	var p struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, true, err
	}
	one := h.turnPageHost
	one.items = h.sessions[p.SessionID]
	return one.HistoryAnswer(ctx, machine, method, raw)
}

// An ordinary handoff reads nothing of the stored history to decide this.
func TestOnlyAPageOfOneUnfinishedTurnIsSearched(t *testing.T) {
	text := func(seq int, role, from string) proto.Item {
		return proto.Item{ID: fmt.Sprint("i", seq), Seq: seq, Role: role, Kind: proto.KindText, Text: "words", From: from}
	}
	var ordinary []proto.Item
	for seq := 1; seq < 1200; seq += 2 {
		ordinary = append(ordinary, text(seq, "user", ""), text(seq+1, "assistant", ""))
	}
	within := slices.Clone(ordinary) // the page starts among other conversations' messages; the owner's is one page back
	for i := 1000; i < len(within); i += 2 {
		within[i].From = "other-chat"
	}
	ending := slices.Clone(within) // and the owner's next message is on the page, with the source unreadable before it
	ending[len(ending)-2].From = ""
	conv := &db.LogicalConversation{MachineID: "server", SessionID: "main-chat", History: "logical:h1",
		Segments: []logwire.Segment{{ID: "one", Ordinal: 1, MachineID: "server", SessionID: "live", Engine: "claude", SourceHistory: "h1", State: "active"}}}
	for name, host := range map[string]turnPageHost{
		"ordinary": {items: ordinary}, "within reach": {items: within}, "another turn on the page": {items: ending, unreadable: 1150},
	} {
		store := &storedTurns{sessions: map[string][]proto.Item{"live": host.items}}
		host.fakeHost, host.store = fakeHost{platformtest.NewBase(t)}, store
		page, err := New(host, nil).HandoffPage(t.Context(), &narrowLogicalStore{conv: conv}, conv, durablehistory.Params{Limit: 40, LazyImages: true})
		if err != nil || len(page.Items) == 0 || store.searches != 0 {
			t.Errorf("%s: %d items, %d searches, %v", name, len(page.Items), store.searches, err)
		}
		if _, err := New(host, nil).Call(t.Context(), &narrowLogicalStore{conv: conv}, conv, assistantwire.DeviceAssistantHandoff, json.RawMessage(`{}`)); err != nil || store.searches != 0 {
			t.Errorf("%s, recent turns: %d searches, %v", name, store.searches, err)
		}
	}
}
