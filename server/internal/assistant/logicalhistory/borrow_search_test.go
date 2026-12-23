package logicalhistory

import (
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
	hole     map[string]int // a session's stored items from 2 up to this one are missing
	other    bool           // what is stored is of another generation
	fail     func(context.Context) error
	searches int
}

func (s *storedTurns) ConversationHistory(_ context.Context, _, sid string) (*db.ConversationHistory, error) {
	n := len(s.sessions[sid])
	h := &db.ConversationHistory{History: "h1", TailSeq: &n, Coverage: []logwire.Range{{From: 0, Through: n}}}
	if at := s.hole[sid]; at > 0 {
		h.Coverage = []logwire.Range{{From: 0, Through: 1}, {From: at, Through: n}}
	}
	if s.other {
		h.History = "h2"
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

// numbered gives items their numbers from 1 in each of the sessions they are split into, and overall.
func numbered(items []proto.Item, cuts ...int) (all []proto.Item, stored map[string][]proto.Item, conv *db.LogicalConversation) {
	number := func(list []proto.Item) []proto.Item {
		list = slices.Clone(list)
		for i := range list {
			list[i].ID, list[i].Seq = fmt.Sprint("i", i+1), i+1
		}
		return list
	}
	conv = &db.LogicalConversation{MachineID: "server", SessionID: "main-chat", History: "logical:h1"}
	stored, from := map[string][]proto.Item{}, 0
	for i, cut := range append(cuts, len(items)) {
		seg := logwire.Segment{ID: fmt.Sprint("seg", i), Ordinal: i + 1, MachineID: "server", SessionID: fmt.Sprint("s", i+1), Engine: "claude", SourceHistory: "h1", Offset: from, State: "active"}
		if i < len(cuts) {
			end := cut - from
			seg.State, seg.FrozenEnd = "retired", &end
		}
		stored[seg.SessionID] = number(items[from:cut])
		conv.Segments, from = append(conv.Segments, seg), cut
	}
	return number(items), stored, conv
}

func words(role, text string) proto.Item {
	return proto.Item{Role: role, Kind: proto.KindText, Text: text}
}

func relayed(text string) proto.Item {
	it := words("user", text)
	it.From = "other-chat"
	return it
}

// A turn whose start is out of reach is carried only when the stored history shows that it holds no borrow. Whatever
// stops the search, the handoff goes on without the turn, says so, and logs which it was.
func TestATurnWithNoStartInReachNeedsTheStoredHistory(t *testing.T) {
	owner := words("user", "Check the report.")
	borrow := []proto.Item{owner, {Role: "assistant", Kind: proto.KindToolResult, ToolName: "conversation_read",
		Text: spaceborrow.Envelope("fake-id", "health", 2, "a made-up private line")}}
	round := []proto.Item{relayed("a report from another conversation"), words("assistant", "Noted: a made-up line.")}
	run := func(n int) []proto.Item { return slices.Repeat(round, n/2) }
	const pageItems, back = 40, handoffBackPages*handoffBackItems + 40 // further than the pages read back reach
	for _, tc := range []struct {
		name   string
		before []proto.Item // what came before a long run of other conversations' messages
		amid   []proto.Item // what is in the middle of that run
		cuts   []int        // where the later segments start
		store  storedTurns
		none   bool // no stored history at all
		want   string
	}{
		{name: "no borrow ever", before: []proto.Item{owner}},
		{name: "a borrow the owner has written after", before: append(slices.Clone(borrow), owner)},
		{name: "written after much later", before: slices.Concat(borrow, run(1300), []proto.Item{owner})},
		{name: "written after in the next segment", before: append(slices.Clone(borrow), owner), cuts: []int{len(borrow)}},
		{name: "a borrow under way", before: borrow, want: borrowFound},
		{name: "a borrow in the pages read back", before: []proto.Item{owner}, amid: borrow[1:], none: true, want: borrowFound},
		{name: "a borrow under way, long ago", before: slices.Concat(borrow, run(1300)), want: borrowFound},
		{name: "a borrow under way in the later segment", before: slices.Concat([]proto.Item{owner, owner, owner}, borrow), cuts: []int{3}, want: borrowFound},
		{name: "a borrow under way across a segment", before: slices.Concat([]proto.Item{owner}, borrow, run(4)), cuts: []int{5}, want: borrowFound},
		{name: "a hole the turn may reach back to", before: slices.Concat([]proto.Item{owner}, run(8)), cuts: []int{9}, store: storedTurns{hole: map[string]int{"s1": 5}}, want: borrowIncomplete},
		{name: "a hole before the turn", before: slices.Concat(run(8), []proto.Item{owner}), cuts: []int{9}, store: storedTurns{hole: map[string]int{"s1": 5}}},
		{name: "a hole in an older segment", before: slices.Concat(run(8), []proto.Item{owner}), cuts: []int{8}, store: storedTurns{hole: map[string]int{"s1": 5}}},
		{name: "another generation stored", before: []proto.Item{owner}, store: storedTurns{other: true}, want: borrowIncomplete},
		{name: "nothing stored", before: []proto.Item{owner}, none: true, want: borrowIncomplete},
		{name: "a failed search", before: []proto.Item{owner}, want: borrowFailed,
			store: storedTurns{fail: func(context.Context) error { return errors.New("made-up database error") }}},
		{name: "a search that hangs", before: []proto.Item{owner}, want: borrowTimeout,
			store: storedTurns{fail: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}},
	} {
		for _, writes := range []bool{false, true} { // whether the owner writes again within the page
			t.Run(fmt.Sprintf("%s, written on the page %v", tc.name, writes), func(t *testing.T) {
				items := slices.Concat(tc.before, run(back/2), tc.amid, run(back/2))
				kept := pageItems
				if writes {
					items[len(items)-4] = owner
					kept = 4
				}
				_, stored, conv := numbered(items, tc.cuts...)
				var log []string
				store := tc.store
				store.sessions = stored
				host := segmentPageHost{turnPageHost{fakeHost: fakeHost{platformtest.NewBase(t)}, store: &store, log: &log}, stored}
				if tc.none {
					host.store = nil
				}
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				if tc.want == borrowTimeout {
					ctx = context.WithValue(ctx, borrowBudgetKey{}, &borrowBudget{back: borrowBackTimeout, search: 200 * time.Millisecond})
				}
				defer cancel()
				page, err := New(host, nil).HandoffPage(ctx, &narrowLogicalStore{conv: conv}, conv, durablehistory.Params{Limit: pageItems, LazyImages: true})
				if err != nil {
					t.Fatalf("the handoff failed: %v", err)
				}
				want := pageItems
				if tc.want != "" {
					want = kept % pageItems // the rest of the page stays, or nothing
				}
				if len(page.Items) != want || page.BorrowSkipped != (tc.want != "") {
					t.Fatalf("%d items, want %d; skipped=%v", len(page.Items), want, page.BorrowSkipped)
				}
				if all := strings.Join(log, "\n"); tc.want == "" && all != "" || !strings.Contains(all, tc.want) || strings.Contains(all, "made-up") {
					t.Errorf("log: %q, want %q and nothing of the conversation or the error", all, tc.want)
				}
			})
		}
	}
}

// What a page shows by itself, or older pages do, needs no search; nor does a conversation that never borrows.
func TestTheSearchRunsOnlyWithNoStartInReach(t *testing.T) {
	owner, answer := words("user", "Check the report."), words("assistant", "It has 42 rows.")
	ordinary := slices.Repeat([]proto.Item{owner, answer}, 600)
	background := slices.Repeat([]proto.Item{relayed("a report"), answer}, 100)
	envelope := proto.Item{Role: "assistant", Kind: proto.KindToolResult, Text: spaceborrow.Envelope("fake-id", "health", 2, "a private line")}
	within := slices.Concat(ordinary, background)
	held := slices.Concat(ordinary, []proto.Item{owner, envelope}, background)
	out := slices.Repeat([]proto.Item{relayed("a report"), answer}, 1500)
	for _, tc := range []struct {
		name     string
		host     turnPageHost
		searches int
		kept     int
	}{
		{"ordinary", turnPageHost{items: ordinary}, 0, 40},
		{"the start one page back", turnPageHost{items: within}, 0, 40},
		{"a borrow one page back", turnPageHost{items: held}, 0, 0},
		{"not the main conversation", turnPageHost{items: out, aside: true}, 0, 40},
		{"the start of the conversation in reach", turnPageHost{items: background}, 0, 40},
		{"out of reach", turnPageHost{items: out}, 1, 40},
		{"an older page with a hole", turnPageHost{items: within, partial: true}, 1, 40},
		{"the source away", turnPageHost{items: within, unreadable: 1390}, 1, 40},
		{"a source that hangs", turnPageHost{items: within, slow: time.Hour}, 1, 40},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items, stored, conv := numbered(tc.host.items)
			store := &storedTurns{sessions: stored}
			tc.host.items, tc.host.fakeHost, tc.host.store = items, fakeHost{platformtest.NewBase(t)}, store
			ctx, budget := WithBorrowBudget(t.Context()), 0
			if tc.host.slow > 0 { // the time to read back is short here
				ctx = context.WithValue(ctx, borrowBudgetKey{}, &borrowBudget{back: 50 * time.Millisecond, search: borrowSearchTimeout})
				budget = 1
			}
			began := time.Now()
			page, err := New(tc.host, nil).HandoffPage(ctx, &narrowLogicalStore{conv: conv}, conv, durablehistory.Params{Limit: 40, LazyImages: true})
			if err != nil || len(page.Items) != tc.kept || store.searches != tc.searches || budget > 0 && time.Since(began) > 10*time.Second {
				t.Fatalf("%d items, %d searches, %v after %s", len(page.Items), store.searches, err, time.Since(began))
			}
			if left := ctx.Value(borrowBudgetKey{}).(*borrowBudget); budget > 0 && left.back != 0 {
				t.Fatalf("%s left to read back after it ran out", left.back)
			}
		})
	}
}

// The pages of one handoff share the time: a search that hangs costs it once.
func TestTheBorrowBudgetIsShared(t *testing.T) {
	items, stored, conv := numbered(slices.Repeat([]proto.Item{relayed("a report"), words("assistant", "Noted.")}, 1500))
	store := &storedTurns{sessions: stored, fail: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
	component := New(turnPageHost{fakeHost: fakeHost{platformtest.NewBase(t)}, items: items, store: store}, nil)
	ctx := context.WithValue(t.Context(), borrowBudgetKey{}, &borrowBudget{back: time.Minute, search: 100 * time.Millisecond})
	began := time.Now()
	for range 3 {
		if page, err := component.HandoffPage(ctx, &narrowLogicalStore{conv: conv}, conv, durablehistory.Params{Limit: 40, LazyImages: true}); err != nil || len(page.Items) != 0 {
			t.Fatal(len(page.Items), err)
		}
	}
	if took := time.Since(began); took > borrowSearchTimeout {
		t.Fatalf("three pages took %s", took)
	}
	// Whoever takes a partial handoff as one to wait for is told only when nothing is left; a switch always is.
	raw, err := component.Call(ctx, &narrowLogicalStore{conv: conv}, conv, assistantwire.DeviceAssistantHandoff, json.RawMessage(`{}`))
	if err != nil || !strings.Contains(string(raw), `"partial":true`) {
		t.Fatalf("%.200s %v", raw, err)
	}
}

// A stored row that agy's own wrapping surrounds is read as the handoff reads it: a relayed message is not the owner's.
func TestTheSearchReadsAgyRowsUnwrapped(t *testing.T) {
	inner := `<persona-context kind="message-source" title="">` + "\n" + `{"kind":"supervision","title":"other"}` + "\n</persona-context>\na report"
	if spaceborrow.OwnerInput(words("user", inner)) {
		t.Skip("the made-up relay reads as the owner's by itself")
	}
	wrapped := words("user", "<USER_REQUEST>"+inner+"</USER_REQUEST>")
	if got := spaceborrow.OwnerInput(handoffItem(logwire.Segment{Engine: "agy"}, wrapped)); got {
		t.Fatal("a wrapped relay counts as the owner's message")
	}
	if got := handoffItem(logwire.Segment{Engine: "claude"}, wrapped); got.Text != wrapped.Text {
		t.Fatal("another engine's text is changed")
	}
	envelope := proto.Item{Role: "assistant", Kind: proto.KindToolResult, Text: spaceborrow.Envelope("fake-id", "health", 2, "a private line")}
	_, stored, conv := numbered(slices.Concat([]proto.Item{words("user", "Check the report."), envelope}, slices.Repeat([]proto.Item{wrapped, words("assistant", "Noted.")}, 1100)))
	conv.Segments[0].Engine = "agy"
	var log []string
	host := segmentPageHost{turnPageHost{fakeHost: fakeHost{platformtest.NewBase(t)}, store: &storedTurns{sessions: stored}, log: &log}, stored}
	page, err := New(host, nil).HandoffPage(t.Context(), &narrowLogicalStore{conv: conv}, conv, durablehistory.Params{Limit: 40, LazyImages: true})
	if err != nil || len(page.Items) != 0 || !page.BorrowSkipped {
		t.Fatalf("a wrapped relay ended the owner's turn: %d items, %v", len(page.Items), err)
	}
}

// A caller that gave up is told so: nothing was found out about the turn.
func TestACancelledHandoffIsNoTimeout(t *testing.T) {
	_, stored, conv := numbered(slices.Repeat([]proto.Item{relayed("a report"), words("assistant", "Noted.")}, 1100))
	ctx, cancel := context.WithCancel(t.Context())
	store := &storedTurns{sessions: stored, fail: func(ctx context.Context) error { cancel(); <-ctx.Done(); return ctx.Err() }}
	var log []string
	host := segmentPageHost{turnPageHost{fakeHost: fakeHost{platformtest.NewBase(t)}, store: store, log: &log}, stored}
	_, err := New(host, nil).HandoffPage(ctx, &narrowLogicalStore{conv: conv}, conv, durablehistory.Params{Limit: 40, LazyImages: true})
	if !errors.Is(err, context.Canceled) || len(log) != 0 {
		t.Fatalf("%v, log %q", err, log)
	}
}

// With only background rounds and a borrowed turn on the page nothing said is left, and whoever waits for a whole
// handoff is told so.
func TestAHandoffWithNothingSaidLeftIsPartial(t *testing.T) {
	envelope := proto.Item{Role: "assistant", Kind: proto.KindToolResult, Text: spaceborrow.Envelope("fake-id", "health", 2, "a private line")}
	round := words("user", "a made-up check")
	round.Source = &proto.MessageSource{Kind: proto.SourceSupervision}
	items := slices.Concat(slices.Repeat([]proto.Item{round, words("assistant", "Noted.")}, 9),
		[]proto.Item{words("user", "Check the report."), envelope, words("assistant", "It says so.")})
	_, stored, conv := numbered(items)
	var log []string
	host := segmentPageHost{turnPageHost{fakeHost: fakeHost{platformtest.NewBase(t)}, store: &storedTurns{sessions: stored}, log: &log}, stored}
	raw, err := New(host, nil).Call(t.Context(), &narrowLogicalStore{conv: conv}, conv, assistantwire.DeviceAssistantHandoff, json.RawMessage(`{"skip_background":true}`))
	if err != nil || !strings.Contains(string(raw), `"partial":true`) {
		t.Fatalf("%.200s %v", raw, err)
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
