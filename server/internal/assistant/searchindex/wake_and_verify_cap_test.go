package searchindex

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type countingSearchHost struct {
	*fakeHost
	mu        sync.Mutex
	devices   []assistantwire.Device
	convCalls atomic.Int32
}

func (h *countingSearchHost) DeviceList(context.Context) []assistantwire.Device {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.devices)
}

func (h *countingSearchHost) setDevices(devs []assistantwire.Device) {
	h.mu.Lock()
	h.devices = slices.Clone(devs)
	h.mu.Unlock()
}

func (h *countingSearchHost) Conversations(ctx context.Context) ([]proto.Session, string) {
	h.convCalls.Add(1)
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.list), "main"
}

func (h *countingSearchHost) setList(list []proto.Session) {
	h.mu.Lock()
	h.list = slices.Clone(list)
	h.mu.Unlock()
}

type countingIndexStore struct {
	*memIndexStore
	resetCalls  atomic.Int32
	cursorCalls atomic.Int32
	rowsCalls   atomic.Int32
	putCalls    atomic.Int32
}

func newCountingIndexStore() *countingIndexStore {
	return &countingIndexStore{memIndexStore: newMemIndexStore()}
}

func (s *countingIndexStore) SearchReset(ctx context.Context) (int64, error) {
	s.resetCalls.Add(1)
	return s.memIndexStore.SearchReset(ctx)
}

func (s *countingIndexStore) SearchCursors(ctx context.Context) ([]db.SearchCursorRow, error) {
	s.cursorCalls.Add(1)
	return s.memIndexStore.SearchCursors(ctx)
}

func (s *countingIndexStore) SearchIndexRowsAfter(ctx context.Context, machine, session string, afterSeq int, afterItemID string, limit int) ([]db.SearchItemRow, error) {
	s.rowsCalls.Add(1)
	return s.memIndexStore.SearchIndexRowsAfter(ctx, machine, session, afterSeq, afterItemID, limit)
}

func (s *countingIndexStore) PutSearchPage(ctx context.Context, machine, session, history string, afterSeq int, prefixHash string, items []db.SearchItemRow) error {
	s.putCalls.Add(1)
	return s.memIndexStore.PutSearchPage(ctx, machine, session, history, afterSeq, prefixHash, items)
}

func drainSearchWake(c *Component) bool {
	c.search.mu.Lock()
	c.search.init()
	wake := c.search.wake
	c.search.mu.Unlock()
	select {
	case <-wake:
		return true
	default:
		return false
	}
}

func TestSearchObserveSessionsSkipsStatusJitterAndWakesOnChanges(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	base := platformtest.NewBase(t)
	s1 := proto.Session{SessionID: "chat-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Rev: 10, UpdatedAt: t0}
	h := &countingSearchHost{fakeHost: &fakeHost{FakeBase: base, list: []proto.Session{s1}}}
	st := newCountingIndexStore()
	feed := newTestFeed()
	feed.history["chat-1"] = "h1"
	feed.items["chat-1"] = []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "initial indexed phrase", TS: t0},
	}

	c := New(h)
	c.UseIndexFakes(feed.fetch, st)
	c.search.pagePace = time.Microsecond
	c.search.now = func() time.Time { return t0 }

	sweepIfWoken := func() int {
		sweeps := 0
		for drainSearchWake(c) {
			c.searchSweep(t.Context())
			sweeps++
		}
		return sweeps
	}

	// First observation wakes and indexes chat-1.
	if !c.ObserveSessions("server", []proto.Session{s1}) {
		t.Fatal("initial ObserveSessions must wake")
	}
	if sweeps := sweepIfWoken(); sweeps != 1 {
		t.Fatalf("initial sweeps = %d, want 1", sweeps)
	}
	if ans := c.AnswerQuery(t.Context(), "initial"); len(ans.Results) != 1 {
		t.Fatalf("initial search results = %+v, want 1", ans.Results)
	}

	convBefore := h.convCalls.Load()
	resetBefore := st.resetCalls.Load()
	putBefore := st.putCalls.Load()

	// Feed 40 status-only jitter updates and coding-agent pane churn with identical Rev and UpdatedAt.
	for i := range 40 {
		jitter := s1
		jitter.State = proto.StateWorking
		jitter.Activity = fmt.Sprintf("step %d", i)
		jitter.ContextTokens = int32(1000 + i)
		jitter.PendingInteractions = i % 2
		jitter.Title = fmt.Sprintf("title %d", i)
		pane := proto.Session{
			SessionID: "pane-agent",
			MachineID: "server",
			PaneID:    "w1:p1",
			Status:    proto.StatusWorking,
			Rev:       int64(500 + i),
			UpdatedAt: t0.Add(time.Duration(i) * time.Second),
		}
		h.setList([]proto.Session{jitter})
		if c.ObserveSessions("server", []proto.Session{jitter, pane}) {
			t.Fatalf("status jitter iteration %d unexpectedly woke searchIndex", i)
		}
	}
	if sweeps := sweepIfWoken(); sweeps != 0 {
		t.Fatalf("status jitter triggered %d sweeps, want 0", sweeps)
	}
	if got := h.convCalls.Load() - convBefore; got != 0 {
		t.Fatalf("Conversations calls during status jitter = %d, want 0", got)
	}
	if got := st.resetCalls.Load() - resetBefore; got != 0 {
		t.Fatalf("SearchReset SQL calls during status jitter = %d, want 0", got)
	}
	if got := st.putCalls.Load() - putBefore; got != 0 {
		t.Fatalf("PutSearchPage SQL calls during status jitter = %d, want 0", got)
	}

	// Rev bump must wake and index the new message.
	feed.items["chat-1"] = append(feed.items["chat-1"], proto.Item{
		ID: "a2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "revbumped keyword", TS: t0.Add(time.Second),
	})
	s1Rev := s1
	s1Rev.Rev = 11
	h.setList([]proto.Session{s1Rev})
	if !c.ObserveSessions("server", []proto.Session{s1Rev}) {
		t.Fatal("Rev bump must wake searchIndex")
	}
	if sweeps := sweepIfWoken(); sweeps != 1 {
		t.Fatalf("Rev bump sweeps = %d, want 1", sweeps)
	}
	if ans := c.AnswerQuery(t.Context(), "revbumped"); len(ans.Results) != 1 {
		t.Fatalf("search after rev bump = %+v, want 1 hit", ans.Results)
	}

	// Added session must wake and get indexed.
	s2 := proto.Session{SessionID: "chat-2", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Rev: 1, UpdatedAt: t0.Add(2 * time.Second)}
	feed.history["chat-2"] = "h2"
	feed.items["chat-2"] = []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "brandnew chat", TS: t0.Add(2 * time.Second)},
	}
	h.setList([]proto.Session{s1Rev, s2})
	if !c.ObserveSessions("server", []proto.Session{s1Rev, s2}) {
		t.Fatal("added session must wake searchIndex")
	}
	if sweeps := sweepIfWoken(); sweeps != 1 {
		t.Fatalf("add session sweeps = %d, want 1", sweeps)
	}
	if ans := c.AnswerQuery(t.Context(), "brandnew"); len(ans.Results) != 1 {
		t.Fatalf("search after session add = %+v, want 1 hit", ans.Results)
	}

	// Removed/deleted session must wake.
	h.setList([]proto.Session{s1Rev})
	if !c.ObserveSessions("server", []proto.Session{s1Rev}) {
		t.Fatal("removed session must wake searchIndex")
	}
	if sweeps := sweepIfWoken(); sweeps != 1 {
		t.Fatalf("remove session sweeps = %d, want 1", sweeps)
	}

	// Turn end (Working -> Done) at the same Rev must wake and index immediately without waiting for searchWorkingEvery.
	s1Working := s1Rev
	s1Working.Status = proto.StatusWorking
	if c.ObserveSessions("server", []proto.Session{s1Working}) {
		t.Fatal("idle -> working at same Rev must not wake")
	}
	feed.items["chat-1"] = append(feed.items["chat-1"], proto.Item{
		ID: "a3", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "turnend settled phrase", TS: t0.Add(3 * time.Second),
	})
	// Advance rev while working (throttled by searchWorkingEvery at t0), then end turn at same rev.
	s1Working.Rev = 12
	h.setList([]proto.Session{s1Working})
	if !c.ObserveSessions("server", []proto.Session{s1Working}) {
		t.Fatal("working rev advance must wake")
	}
	sweepIfWoken() // skipped because searchWorkingEvery has not elapsed yet
	if ans := c.AnswerQuery(t.Context(), "turnend"); len(ans.Results) != 0 {
		t.Fatalf("expected working throttle before turn end, got %+v", ans.Results)
	}
	s1Done := s1Working
	s1Done.Status = proto.StatusDone
	h.setList([]proto.Session{s1Done})
	if !c.ObserveSessions("server", []proto.Session{s1Done}) {
		t.Fatal("working -> done turn end must wake")
	}
	if sweeps := sweepIfWoken(); sweeps != 1 {
		t.Fatalf("turn end sweeps = %d, want 1", sweeps)
	}
	if ans := c.AnswerQuery(t.Context(), "turnend"); len(ans.Results) != 1 {
		t.Fatalf("search after turn end = %+v, want 1 hit", ans.Results)
	}
}

func TestVerifyStateReleasesRawPageOnYield(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	base := platformtest.NewBase(t)
	sess := proto.Session{SessionID: "big-chat", MachineID: "server", Assistant: true, Rev: 1, UpdatedAt: t0}
	h := &fakeHost{FakeBase: base, list: []proto.Session{sess}}
	st := newMemIndexStore()

	bigBody := strings.Repeat("alpha beta gamma delta ", 1024)
	items := make([]proto.Item, 0, 12)
	for i := 1; i <= 12; i++ {
		items = append(items, proto.Item{
			ID:   fmt.Sprintf("m%03d", i),
			Seq:  i,
			Role: "user",
			Kind: proto.KindText,
			Text: fmt.Sprintf("msg %03d %s", i, bigBody),
			TS:   t0.Add(time.Duration(i) * time.Second),
		})
	}
	feed := newTestFeed()
	feed.history["big-chat"] = "h1"
	feed.items["big-chat"] = items
	feed.page = 6

	c := New(h)
	c.UseIndexFakes(feed.fetch, st)
	c.search.pagePace = time.Microsecond

	// Index initial generation h1.
	for c.searchSweep(t.Context()) == 0 {
	}

	// Switch to new history h2 with identical prefix plus one new item, then yield mid-verification.
	items2 := append(append([]proto.Item(nil), items...), proto.Item{
		ID:   "m013",
		Seq:  13,
		Role: "assistant",
		Kind: proto.KindText,
		Text: "tail after verify",
		TS:   t0.Add(13 * time.Second),
	})
	feed.history["big-chat"] = "h2"
	feed.items["big-chat"] = items2
	sess.Rev = 2
	h.list = []proto.Session{sess}

	var releaseFG func()
	fetchCalls := 0
	c.UseIndexFakes(func(ctx context.Context, machine, session string, afterSeq int) (searchPage, error) {
		fetchCalls++
		p, err := feed.fetch(ctx, machine, session, afterSeq)
		// Trigger a foreground read pause right after the first verification page fetch.
		if fetchCalls == 2 && releaseFG == nil {
			releaseFG = c.ForegroundRead()
		}
		return p, err
	}, st)

	_ = c.searchSweep(t.Context())
	if releaseFG == nil {
		t.Fatal("expected foreground pause during prefix verification")
	}

	c.search.mu.Lock()
	vs := c.search.verify[searchKey{"server", "big-chat"}]
	var rawLen int
	if vs != nil {
		rawLen = len(vs.rawItems)
	}
	c.search.mu.Unlock()

	if vs != nil && rawLen != 0 {
		releaseFG()
		t.Fatalf("verifyState retained %d rawItems across yield, want 0", rawLen)
	}

	// Release foreground read and finish verification cleanly.
	releaseFG()
	c.UseIndexFakes(feed.fetch, st)
	for c.searchSweep(t.Context()) == 0 {
	}
	if ans := c.AnswerQuery(t.Context(), "tail"); len(ans.Results) != 1 {
		t.Fatalf("search after resumed verify = %+v, want 1 hit", ans.Results)
	}
	cur, ok := c.IndexCursorOf("server", "big-chat")
	if !ok || cur.IndexHistory() != "h2" || cur.IndexAfterSeq() != 13 {
		t.Fatalf("cursor after resumed verify = %+v (ok=%v), want h2@13", cur, ok)
	}
}

func TestVerifyStateOverCapReplaysFromPersistedCursor(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	t.Run("multi-conversation global cap evicts oldest checkpoints and replays cleanly", func(t *testing.T) {
		base := platformtest.NewBase(t)
		st := newMemIndexStore()
		feed := newTestFeed()
		feed.page = 4
		body := strings.Repeat("payloadword ", 512) // ~6 KiB per row -> ~12 KiB Body+Folded

		var sessions []proto.Session
		for n := range 4 {
			sid := fmt.Sprintf("chat-%d", n)
			var items []proto.Item
			for seq := 1; seq <= 8; seq++ {
				items = append(items, proto.Item{
					ID:   fmt.Sprintf("%s-m%d", sid, seq),
					Seq:  seq,
					Role: "user",
					Kind: proto.KindText,
					Text: fmt.Sprintf("%s seq%d %s", sid, seq, body),
					TS:   t0.Add(time.Duration(seq) * time.Second),
				})
			}
			feed.history[sid] = "h1"
			feed.items[sid] = items
			sessions = append(sessions, proto.Session{
				SessionID: sid, MachineID: "server", Assistant: true, Rev: 1, UpdatedAt: t0.Add(time.Duration(n) * time.Second),
			})
		}

		h := &fakeHost{FakeBase: base, list: sessions}
		c := New(h)
		c.UseIndexFakes(feed.fetch, st)
		c.search.pagePace = time.Microsecond
		const capBytes int64 = 64 * 1024
		c.search.verifyMaxBytes = capBytes

		for c.searchSweep(t.Context()) == 0 {
		}

		// Rewrite all 4 conversations to h2 (chat-0..2 append a new item; chat-3 diverges at seq 5).
		for n := range 4 {
			sid := fmt.Sprintf("chat-%d", n)
			feed.history[sid] = "h2"
			items := slices.Clone(feed.items[sid])
			if n == 3 {
				items = items[:4]
				items = append(items, proto.Item{
					ID:   "chat-3-rewritten",
					Seq:  5,
					Role: "assistant",
					Kind: proto.KindText,
					Text: "replayed divergent branch",
					TS:   t0.Add(20 * time.Second),
				})
			} else {
				items = append(items, proto.Item{
					ID:   fmt.Sprintf("%s-tail", sid),
					Seq:  9,
					Role: "assistant",
					Kind: proto.KindText,
					Text: fmt.Sprintf("completed %s after replay", sid),
					TS:   t0.Add(20 * time.Second),
				})
			}
			feed.items[sid] = items
			sessions[n].Rev = 2
		}

		// Force each conversation to pause mid-verification and verify the global cap holds after every save.
		for n := range 4 {
			sid := fmt.Sprintf("chat-%d", n)
			h.list = []proto.Session{sessions[n]}
			var release func()
			calls := 0
			c.UseIndexFakes(func(ctx context.Context, machine, session string, afterSeq int) (searchPage, error) {
				calls++
				p, err := feed.fetch(ctx, machine, session, afterSeq)
				if calls == 2 && release == nil {
					release = c.ForegroundRead()
				}
				return p, err
			}, st)
			_ = c.searchSweep(t.Context())
			if release != nil {
				release()
			}
			c.search.mu.Lock()
			retained := c.search.verifyBytes
			count := len(c.search.verify)
			for _, vs := range c.search.verify {
				if len(vs.rawItems) != 0 {
					c.search.mu.Unlock()
					t.Fatalf("checkpoint retained %d rawItems", len(vs.rawItems))
				}
			}
			c.search.mu.Unlock()
			if retained > capBytes {
				t.Fatalf("after yielding %s: verifyBytes = %d exceeds cap %d (entries=%d)", sid, retained, capBytes, count)
			}
		}

		// Resume all 4 conversations without pauses; evicted checkpoints must replay cleanly from persisted cursors.
		h.list = sessions
		c.UseIndexFakes(feed.fetch, st)
		for i := 0; i < 64; i++ {
			if c.searchSweep(t.Context()) != 0 {
				break
			}
		}

		for n := range 4 {
			sid := fmt.Sprintf("chat-%d", n)
			cur, ok := c.IndexCursorOf("server", sid)
			wantSeq := 9
			if n == 3 {
				wantSeq = 5
			}
			if !ok || cur.IndexHistory() != "h2" || cur.IndexAfterSeq() != wantSeq {
				t.Fatalf("%s cursor = %+v (ok=%v), want h2@%d", sid, cur, ok, wantSeq)
			}
		}
		if ans := c.AnswerQuery(t.Context(), "replayed"); len(ans.Results) != 1 || ans.Results[0].SessionID != "chat-3" {
			t.Fatalf("divergent replay search = %+v, want chat-3", ans.Results)
		}
		if ans := c.AnswerQuery(t.Context(), "seq6"); len(ans.Results) != 3 {
			t.Fatalf("retracted chat-3 seq6 must be pruned; hits = %+v", ans.Results)
		}
		c.search.mu.Lock()
		if c.search.verifyBytes != 0 || len(c.search.verify) != 0 {
			c.search.mu.Unlock()
			t.Fatalf("verify cache not empty after completion: bytes=%d len=%d", c.search.verifyBytes, len(c.search.verify))
		}
		c.search.mu.Unlock()
	})

	t.Run("single oversized multi-page sheds row buffers to seq cursor without livelock", func(t *testing.T) {
		base := platformtest.NewBase(t)
		st := newMemIndexStore()
		feed := newTestFeed()
		feed.page = 500
		body := strings.Repeat("largepage ", 128) // ~1.3 KiB per row -> > 1 MiB for 450 rows

		const totalSeq = 450
		items := make([]proto.Item, 0, totalSeq)
		for seq := 1; seq <= totalSeq; seq++ {
			items = append(items, proto.Item{
				ID:   fmt.Sprintf("i%04d", seq),
				Seq:  seq,
				Role: "user",
				Kind: proto.KindText,
				Text: fmt.Sprintf("row %04d %s", seq, body),
				TS:   t0.Add(time.Duration(seq) * time.Second),
			})
		}
		feed.history["huge"] = "h1"
		feed.items["huge"] = items

		sess := proto.Session{SessionID: "huge", MachineID: "server", Assistant: true, Rev: 1, UpdatedAt: t0}
		h := &fakeHost{FakeBase: base, list: []proto.Session{sess}}
		c := New(h)
		c.UseIndexFakes(feed.fetch, st)
		c.search.pagePace = time.Microsecond
		c.search.sweepBudgetOverride = 5 * time.Second
		c.search.readBudgetOverride = 5 * time.Second
		// Tight 4 KiB cap: far smaller than one page of srcRows+stored, large enough for scalar seq cursor.
		const tightCap int64 = 4 * 1024
		c.search.verifyMaxBytes = tightCap

		for i := 0; i < 64; i++ {
			if c.searchSweep(t.Context()) != 0 {
				break
			}
		}
		cur, ok := c.IndexCursorOf("server", "huge")
		if !ok || cur.IndexAfterSeq() != totalSeq {
			t.Fatalf("initial index cursor = %+v (ok=%v), want seq %d", cur, ok, totalSeq)
		}

		// Switch history to h2 with a divergence at seq 430 (past searchVerifyRowsStep=400).
		items2 := slices.Clone(items[:429])
		items2 = append(items2, proto.Item{
			ID:   "i0430-new",
			Seq:  430,
			Role: "assistant",
			Kind: proto.KindText,
			Text: "post-shed divergent tail",
			TS:   t0.Add(500 * time.Second),
		})
		feed.history["huge"] = "h2"
		feed.items["huge"] = items2
		sess.Rev = 2
		h.list = []proto.Session{sess}

		// First sweep hits searchVerifyRowsStep (400), yields with errSearchBudget, and must shed row buffers under tightCap.
		_ = c.searchSweep(t.Context())
		c.search.mu.Lock()
		vs := c.search.verify[searchKey{"server", "huge"}]
		retained := c.search.verifyBytes
		var srcLen, storedLen, rawLen int
		if vs != nil {
			srcLen, storedLen, rawLen = len(vs.srcRows), len(vs.stored), len(vs.rawItems)
		}
		c.search.mu.Unlock()
		if retained > tightCap {
			t.Fatalf("retained verifyBytes = %d, exceeds tightCap %d", retained, tightCap)
		}
		if srcLen != 0 || storedLen != 0 || rawLen != 0 {
			t.Fatalf("expected row buffers shed under tightCap: src=%d stored=%d raw=%d", srcLen, storedLen, rawLen)
		}

		// Subsequent sweeps must complete without livelock and prune seq >= 430 cleanly.
		completed := false
		for i := 0; i < 16; i++ {
			if c.searchSweep(t.Context()) != 0 {
				completed = true
				break
			}
		}
		if !completed {
			t.Fatal("verification did not complete within bounded sweeps (possible livelock)")
		}
		cur, ok = c.IndexCursorOf("server", "huge")
		if !ok || cur.IndexHistory() != "h2" || cur.IndexAfterSeq() != 430 {
			t.Fatalf("final cursor = %+v (ok=%v), want h2@430", cur, ok)
		}
		if ans := c.AnswerQuery(t.Context(), "post-shed"); len(ans.Results) != 1 {
			t.Fatalf("post-shed search = %+v, want 1 hit", ans.Results)
		}
		if ans := c.AnswerQuery(t.Context(), "row 0445"); len(ans.Results) != 0 {
			t.Fatalf("retracted row 0445 must not be searchable: %+v", ans.Results)
		}
	})

	t.Run("single oversized page paused before seq progress drops checkpoint and replays from persisted cursor", func(t *testing.T) {
		base := platformtest.NewBase(t)
		st := newMemIndexStore()
		feed := newTestFeed()
		feed.page = 8
		body := strings.Repeat("oversizedzero ", 1024) // ~14 KiB per row -> > 200 KiB for 8 rows

		items := make([]proto.Item, 0, 8)
		for seq := 1; seq <= 8; seq++ {
			items = append(items, proto.Item{
				ID:   fmt.Sprintf("z%02d", seq),
				Seq:  seq,
				Role: "user",
				Kind: proto.KindText,
				Text: fmt.Sprintf("zero-progress %02d %s", seq, body),
				TS:   t0.Add(time.Duration(seq) * time.Second),
			})
		}
		feed.history["oversize"] = "h1"
		feed.items["oversize"] = items

		sess := proto.Session{SessionID: "oversize", MachineID: "server", Assistant: true, Rev: 1, UpdatedAt: t0}
		h := &fakeHost{FakeBase: base, list: []proto.Session{sess}}
		c := New(h)
		c.UseIndexFakes(feed.fetch, st)
		c.search.pagePace = time.Microsecond
		const tightCap int64 = 16 * 1024
		c.search.verifyMaxBytes = tightCap

		for c.searchSweep(t.Context()) == 0 {
		}

		// Switch to h2 with identical prefix plus a new tail item; pause immediately on the very first verification fetch
		// (before any row is compared) so no seq boundary exists yet.
		feed.history["oversize"] = "h2"
		feed.items["oversize"] = append(slices.Clone(items), proto.Item{
			ID:   "z09",
			Seq:  9,
			Role: "assistant",
			Kind: proto.KindText,
			Text: "replayed from persisted cursor",
			TS:   t0.Add(9 * time.Second),
		})
		sess.Rev = 2
		h.list = []proto.Session{sess}

		var releaseFG func()
		calls := 0
		c.UseIndexFakes(func(ctx context.Context, machine, session string, afterSeq int) (searchPage, error) {
			calls++
			p, err := feed.fetch(ctx, machine, session, afterSeq)
			if calls == 1 && releaseFG == nil {
				// Pause right after the trigger fetch (before verifyPrefix enters its comparison loop).
				releaseFG = c.ForegroundRead()
			}
			return p, err
		}, st)

		// Also save an oversized zero-progress checkpoint directly to exercise the zero-progress drop branch.
		_ = c.searchSweep(t.Context())
		if releaseFG != nil {
			releaseFG()
		}
		zeroProg := newVerifyState(searchCursor{history: "h1", afterSeq: 8}, "h2")
		zeroProg.seedPage("oversize", searchPage{Items: items, History: "h2"})
		c.saveVerifyState(searchKey{"server", "oversize"}, zeroProg)

		c.search.mu.Lock()
		_, kept := c.search.verify[searchKey{"server", "oversize"}]
		retained := c.search.verifyBytes
		c.search.mu.Unlock()
		if kept || retained != 0 {
			t.Fatalf("oversized zero-progress checkpoint should be dropped: kept=%v verifyBytes=%d", kept, retained)
		}

		// Resume without pauses: must replay from persisted cursor h1@8 and finish h2@9 cleanly.
		c.UseIndexFakes(feed.fetch, st)
		for c.searchSweep(t.Context()) == 0 {
		}
		cur, ok := c.IndexCursorOf("server", "oversize")
		if !ok || cur.IndexHistory() != "h2" || cur.IndexAfterSeq() != 9 {
			t.Fatalf("cursor after zero-progress replay = %+v (ok=%v), want h2@9", cur, ok)
		}
		if ans := c.AnswerQuery(t.Context(), "replayed"); len(ans.Results) != 1 {
			t.Fatalf("search after zero-progress replay = %+v, want 1 hit", ans.Results)
		}
	})
}

func TestVerifyStateSameSeqOverCapConvergesViaFullRebuild(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	t.Run("oversized single seq at start converges without livelock", func(t *testing.T) {
		base := platformtest.NewBase(t)
		st := newMemIndexStore()
		feed := newTestFeed()
		feed.page = 600
		body := strings.Repeat("sameseqpayload ", 80) // ~1.2 KiB per row -> remaining 50 rows > 4 KiB cap

		const sameSeqRows = 450
		items := make([]proto.Item, 0, sameSeqRows)
		for i := 1; i <= sameSeqRows; i++ {
			items = append(items, proto.Item{
				ID:   fmt.Sprintf("g1-%04d", i),
				Seq:  1,
				Role: "user",
				Kind: proto.KindText,
				Text: fmt.Sprintf("group1 row%04d %s", i, body),
				TS:   t0.Add(time.Duration(i) * time.Millisecond),
			})
		}
		feed.history["same-seq-1"] = "h1"
		feed.items["same-seq-1"] = items

		sess := proto.Session{SessionID: "same-seq-1", MachineID: "server", Assistant: true, Rev: 1, UpdatedAt: t0}
		h := &fakeHost{FakeBase: base, list: []proto.Session{sess}}
		c := New(h)
		c.UseIndexFakes(feed.fetch, st)
		c.search.pagePace = time.Microsecond
		c.search.sweepBudgetOverride = 5 * time.Second
		c.search.readBudgetOverride = 5 * time.Second
		const tightCap int64 = 4 * 1024
		c.search.verifyMaxBytes = tightCap

		for i := 0; i < 32; i++ {
			if c.searchSweep(t.Context()) != 0 {
				break
			}
		}

		// Switch history to h2 with a replacement item in seq 1 and a new seq 2 tail.
		items2 := slices.Clone(items)
		items2[sameSeqRows-1].Text = "group1 updatedfinalmarker " + body
		items2 = append(items2, proto.Item{
			ID:   "g2-tail",
			Seq:  2,
			Role: "assistant",
			Kind: proto.KindText,
			Text: "converged tail after same-seq rebuild",
			TS:   t0.Add(time.Second),
		})
		feed.history["same-seq-1"] = "h2"
		feed.items["same-seq-1"] = items2
		sess.Rev = 2
		h.list = []proto.Session{sess}

		converged := false
		for i := 0; i < 16; i++ {
			next := c.searchSweep(t.Context())
			c.search.mu.Lock()
			retained := c.search.verifyBytes
			c.search.mu.Unlock()
			if retained > tightCap {
				t.Fatalf("sweep %d verifyBytes = %d, exceeds tightCap %d", i, retained, tightCap)
			}
			if next != 0 {
				converged = true
				break
			}
		}
		if !converged {
			t.Fatal("oversized same-seq verification did not converge within 16 sweeps")
		}
		cur, ok := c.IndexCursorOf("server", "same-seq-1")
		if !ok || cur.IndexHistory() != "h2" || cur.IndexAfterSeq() != 2 {
			t.Fatalf("final cursor = %+v (ok=%v), want h2@2", cur, ok)
		}
		if ans := c.AnswerQuery(t.Context(), "updatedfinalmarker"); len(ans.Results) != 1 {
			t.Fatalf("updated same-seq row search = %+v, want 1 hit", ans.Results)
		}
		if ans := c.AnswerQuery(t.Context(), "converged"); len(ans.Results) != 1 {
			t.Fatalf("tail search after rebuild = %+v, want 1 hit", ans.Results)
		}
		if ans := c.AnswerQuery(t.Context(), "row0450"); len(ans.Results) != 0 {
			t.Fatalf("replaced row0450 must not remain searchable: %+v", ans.Results)
		}
	})

	t.Run("oversized same-seq after prior matched seq converges without rewinding", func(t *testing.T) {
		base := platformtest.NewBase(t)
		st := newMemIndexStore()
		feed := newTestFeed()
		feed.page = 600
		body := strings.Repeat("seqtwooverflow ", 80)

		items := make([]proto.Item, 0, 460)
		for i := 1; i <= 10; i++ {
			items = append(items, proto.Item{
				ID:   fmt.Sprintf("s1-%02d", i),
				Seq:  1,
				Role: "user",
				Kind: proto.KindText,
				Text: fmt.Sprintf("prefix seq1 item %d", i),
				TS:   t0.Add(time.Duration(i) * time.Millisecond),
			})
		}
		for i := 1; i <= 450; i++ {
			items = append(items, proto.Item{
				ID:   fmt.Sprintf("s2-%04d", i),
				Seq:  2,
				Role: "assistant",
				Kind: proto.KindText,
				Text: fmt.Sprintf("seq2 row%04d %s", i, body),
				TS:   t0.Add(time.Second + time.Duration(i)*time.Millisecond),
			})
		}
		feed.history["same-seq-2"] = "h1"
		feed.items["same-seq-2"] = items

		sess := proto.Session{SessionID: "same-seq-2", MachineID: "server", Assistant: true, Rev: 1, UpdatedAt: t0}
		h := &fakeHost{FakeBase: base, list: []proto.Session{sess}}
		c := New(h)
		c.UseIndexFakes(feed.fetch, st)
		c.search.pagePace = time.Microsecond
		c.search.sweepBudgetOverride = 5 * time.Second
		c.search.readBudgetOverride = 5 * time.Second
		const tightCap int64 = 4 * 1024
		c.search.verifyMaxBytes = tightCap

		for i := 0; i < 32; i++ {
			if c.searchSweep(t.Context()) != 0 {
				break
			}
		}

		// Switch history to h2 adding seq 3; remaining seq 2 rows after rowsBudget=400 exceed tightCap.
		items2 := append(slices.Clone(items), proto.Item{
			ID:   "s3-01",
			Seq:  3,
			Role: "user",
			Kind: proto.KindText,
			Text: "seqthree post-rebuild marker",
			TS:   t0.Add(5 * time.Second),
		})
		feed.history["same-seq-2"] = "h2"
		feed.items["same-seq-2"] = items2
		sess.Rev = 2
		h.list = []proto.Session{sess}

		converged := false
		for i := 0; i < 16; i++ {
			next := c.searchSweep(t.Context())
			c.search.mu.Lock()
			retained := c.search.verifyBytes
			c.search.mu.Unlock()
			if retained > tightCap {
				t.Fatalf("sweep %d verifyBytes = %d, exceeds tightCap %d", i, retained, tightCap)
			}
			if next != 0 {
				converged = true
				break
			}
		}
		if !converged {
			t.Fatal("oversized seq 2 verification did not converge within 16 sweeps")
		}
		cur, ok := c.IndexCursorOf("server", "same-seq-2")
		if !ok || cur.IndexHistory() != "h2" || cur.IndexAfterSeq() != 3 {
			t.Fatalf("final cursor = %+v (ok=%v), want h2@3", cur, ok)
		}
		if ans := c.AnswerQuery(t.Context(), "seqthree"); len(ans.Results) != 1 {
			t.Fatalf("seqthree search = %+v, want 1 hit", ans.Results)
		}
		if ans := c.AnswerQuery(t.Context(), "row0450"); len(ans.Results) != 1 {
			t.Fatalf("seq2 row0450 search = %+v, want 1 hit", ans.Results)
		}
	})

	t.Run("same-seq within cap finishes seq and yields at complete seq boundary", func(t *testing.T) {
		base := platformtest.NewBase(t)
		st := newMemIndexStore()
		feed := newTestFeed()
		feed.page = 600

		items := make([]proto.Item, 0, 422)
		for i := 1; i <= 420; i++ {
			items = append(items, proto.Item{
				ID:   fmt.Sprintf("b1-%04d", i),
				Seq:  1,
				Role: "user",
				Kind: proto.KindText,
				Text: fmt.Sprintf("smallseq1 %d", i),
				TS:   t0.Add(time.Duration(i) * time.Millisecond),
			})
		}
		items = append(items, proto.Item{
			ID:   "b2-0001",
			Seq:  2,
			Role: "assistant",
			Kind: proto.KindText,
			Text: "seq2 existing",
			TS:   t0.Add(2 * time.Second),
		})
		feed.history["boundary"] = "h1"
		feed.items["boundary"] = items

		sess := proto.Session{SessionID: "boundary", MachineID: "server", Assistant: true, Rev: 1, UpdatedAt: t0}
		h := &fakeHost{FakeBase: base, list: []proto.Session{sess}}
		c := New(h)
		c.UseIndexFakes(feed.fetch, st)
		c.search.pagePace = time.Microsecond
		c.search.sweepBudgetOverride = 5 * time.Second
		c.search.readBudgetOverride = 5 * time.Second

		for i := 0; i < 32; i++ {
			if c.searchSweep(t.Context()) != 0 {
				break
			}
		}

		// Switch history to h2 appending seq 3; default 4 MiB cap fits all small rows.
		feed.history["boundary"] = "h2"
		feed.items["boundary"] = append(slices.Clone(items), proto.Item{
			ID:   "b3-0001",
			Seq:  3,
			Role: "user",
			Kind: proto.KindText,
			Text: "boundarytail",
			TS:   t0.Add(3 * time.Second),
		})
		sess.Rev = 2
		h.list = []proto.Session{sess}

		// First sweep finishes all 420 rows of seq 1 and yields at the seq 1/2 boundary without pruning.
		_ = c.searchSweep(t.Context())
		c.search.mu.Lock()
		vs := c.search.verify[searchKey{"server", "boundary"}]
		c.search.mu.Unlock()
		if vs == nil || vs.lastMatchedSeq != 1 || !vs.atSeqBoundary() {
			t.Fatalf("expected checkpoint at complete seq 1 boundary, got %+v", vs)
		}
		if len(st.prunes) != 0 {
			t.Fatalf("unexpected prune before completing small same-seq group: %+v", st.prunes)
		}

		for i := 0; i < 16; i++ {
			if c.searchSweep(t.Context()) != 0 {
				break
			}
		}
		cur, ok := c.IndexCursorOf("server", "boundary")
		if !ok || cur.IndexHistory() != "h2" || cur.IndexAfterSeq() != 3 {
			t.Fatalf("final cursor = %+v (ok=%v), want h2@3", cur, ok)
		}
		if len(st.prunes) != 0 {
			t.Fatalf("identical prefix should not trigger prune/rebuild, got %+v", st.prunes)
		}
	})
}

func TestCompactSearchRowsDetachesBackingArrayWhenLenEqualsCap(t *testing.T) {
	backing := make([]db.SearchItemRow, 64)
	for i := range backing {
		backing[i] = db.SearchItemRow{
			Seq:    i + 1,
			ItemID: fmt.Sprintf("row-%02d", i+1),
			Role:   "user",
			Body:   fmt.Sprintf("payload-%02d", i+1),
			Folded: fmt.Sprintf("payload-%02d", i+1),
		}
	}

	// Tail subslice from a larger array has len == cap, yet still pins backing[0:50].
	tail := backing[50:64]
	if len(tail) != cap(tail) {
		t.Fatalf("precondition failed: len(tail)=%d cap(tail)=%d", len(tail), cap(tail))
	}
	compactedTail := compactSearchRows(tail)
	if len(compactedTail) != len(tail) {
		t.Fatalf("compacted tail len = %d, want %d", len(compactedTail), len(tail))
	}
	if &compactedTail[0] == &tail[0] {
		t.Fatal("compactSearchRows returned original slice sharing backing array when len == cap (tail)")
	}
	compactedTail[0].Body = "detached-tail"
	if backing[50].Body == "detached-tail" {
		t.Fatal("mutating compacted tail mutated original backing array")
	}

	// Middle 3-index subslice also has len == cap while pinning backing[0:10] and backing[20:].
	mid := backing[10:20:20]
	if len(mid) != cap(mid) {
		t.Fatalf("precondition failed: len(mid)=%d cap(mid)=%d", len(mid), cap(mid))
	}
	compactedMid := compactSearchRows(mid)
	if len(compactedMid) != len(mid) {
		t.Fatalf("compacted mid len = %d, want %d", len(compactedMid), len(mid))
	}
	if &compactedMid[0] == &mid[0] {
		t.Fatal("compactSearchRows returned original slice sharing backing array when len == cap (mid)")
	}
	backing[10].Body = "mutated-backing"
	if compactedMid[0].Body == "mutated-backing" {
		t.Fatal("mutating original backing array leaked into compacted mid slice")
	}

	// Verify saveVerifyState detaches both srcRows and stored when len == cap.
	base := platformtest.NewBase(t)
	c := New(&fakeHost{FakeBase: base})
	srcBack := slices.Clone(backing)
	storedBack := slices.Clone(backing)
	srcSub := srcBack[55:64]
	storedSub := storedBack[55:64]
	st := newVerifyState(searchCursor{history: "h1", afterSeq: 64}, "h2")
	st.srcRows = srcSub
	st.stored = storedSub
	if !c.saveVerifyState(searchKey{"server", "detach"}, st) {
		t.Fatal("saveVerifyState unexpectedly dropped small checkpoint")
	}
	c.search.mu.Lock()
	saved := c.search.verify[searchKey{"server", "detach"}]
	c.search.mu.Unlock()
	if saved == nil || len(saved.srcRows) != len(srcSub) || len(saved.stored) != len(storedSub) {
		t.Fatalf("unexpected saved checkpoint: %+v", saved)
	}
	if &saved.srcRows[0] == &srcSub[0] {
		t.Fatal("saved srcRows still shares original backing array")
	}
	if &saved.stored[0] == &storedSub[0] {
		t.Fatal("saved stored still shares original backing array")
	}
}

func TestSearchSweepPrunesRemovedMachineKeepsOfflineMachine(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	base := platformtest.NewBase(t)
	sOnline := proto.Session{SessionID: "c-on", MachineID: "online-box", Assistant: true, Status: proto.StatusIdle, Rev: 10, UpdatedAt: t0}
	sOffline := proto.Session{SessionID: "c-off", MachineID: "offline-box", Assistant: true, Status: proto.StatusOffline, Rev: 20, UpdatedAt: t0}
	sOther := proto.Session{SessionID: "c-oth", MachineID: "other-mgr-box", Assistant: true, Status: proto.StatusIdle, Rev: 25, UpdatedAt: t0}
	sRemoved := proto.Session{SessionID: "c-rem", MachineID: "removed-box", Assistant: true, Status: proto.StatusIdle, Rev: 30, UpdatedAt: t0}

	h := &countingSearchHost{
		fakeHost: &fakeHost{FakeBase: base, list: []proto.Session{sOnline, sOffline, sOther, sRemoved}},
		devices: []assistantwire.Device{
			{ID: "online-box", Online: true},
			{ID: "offline-box", Online: false},
		},
	}
	st := newCountingIndexStore()
	feed := newTestFeed()
	c := New(h)
	c.UseIndexFakes(feed.fetch, st)
	c.search.pagePace = time.Microsecond

	if !c.ObserveSessions("online-box", []proto.Session{sOnline}) {
		t.Fatal("initial online-box observe must wake")
	}
	if !c.ObserveSessions("offline-box", []proto.Session{sOffline}) {
		t.Fatal("initial offline-box observe must wake")
	}
	if !c.ObserveSessions("other-mgr-box", []proto.Session{sOther}) {
		t.Fatal("initial other-mgr-box observe must wake")
	}
	if !c.ObserveSessions("removed-box", []proto.Session{sRemoved}) {
		t.Fatal("initial removed-box observe must wake")
	}
	drainSearchWake(c)

	// Non-empty DeviceList paired with a non-empty but incomplete (complete=false) DeviceDevicesList reply
	// must never prune any tracked machine snapshot.
	base.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		if target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList {
			return map[string]any{
				"devices":  []assistantwire.Device{{ID: "online-box", Online: true}, {ID: "offline-box", Online: false}},
				"complete": false,
				"others":   []string{},
			}, nil
		}
		return nil, fmt.Errorf("unexpected call %s %s", target, method)
	})
	c.searchSweep(t.Context())
	for _, m := range []string{"online-box", "offline-box", "other-mgr-box", "removed-box"} {
		if !c.search.wakeDiff.HasMachine(m) {
			t.Fatalf("incomplete inventory (complete=false) mistakenly pruned %s", m)
		}
	}

	// A complete=true inventory prunes removed-box while keeping online-box, offline-box, and others.
	base.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		if target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList {
			return map[string]any{
				"devices":  []assistantwire.Device{{ID: "online-box", Online: true}, {ID: "offline-box", Online: false}},
				"complete": true,
				"others":   []string{"other-mgr-box"},
			}, nil
		}
		return nil, fmt.Errorf("unexpected call %s %s", target, method)
	})
	h.setList([]proto.Session{sOnline, sOffline})
	c.searchSweep(t.Context())

	if c.search.wakeDiff.HasMachine("removed-box") {
		t.Fatal("formally removed machine snapshot was not pruned from searchindex wake tracker")
	}
	if !c.search.wakeDiff.HasMachine("online-box") {
		t.Fatal("online machine snapshot was unexpectedly pruned")
	}
	if !c.search.wakeDiff.HasMachine("offline-box") {
		t.Fatal("ordinary offline machine snapshot was mistakenly pruned")
	}
	if !c.search.wakeDiff.HasMachine("other-mgr-box") {
		t.Fatal("machine listed in others was mistakenly pruned")
	}

	// Re-observing unchanged list on offline-box must not wake (snapshot intact).
	if c.ObserveSessions("offline-box", []proto.Session{sOffline}) {
		t.Fatal("unchanged offline-box list woke after sweep; offline snapshot was lost")
	}
	// If removed-box ever returns, its first observation must wake cleanly.
	if !c.ObserveSessions("removed-box", []proto.Session{sRemoved}) {
		t.Fatal("re-added removed-box did not wake after being pruned")
	}
	drainSearchWake(c)

	// Unavailable hub inventory (RPC error) must not prune snapshots.
	base.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		return nil, fmt.Errorf("hub unavailable for %s %s", target, method)
	})
	h.setDevices(nil)
	c.searchSweep(t.Context())
	if !c.search.wakeDiff.HasMachine("online-box") || !c.search.wakeDiff.HasMachine("offline-box") {
		t.Fatal("unavailable hub inventory must not prune snapshots")
	}

	// A complete empty inventory from the hub proves all remaining machines were formally removed.
	base.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		if target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList {
			return map[string]any{"devices": []any{}, "complete": true, "others": []string{}}, nil
		}
		return nil, fmt.Errorf("unexpected call %s %s", target, method)
	})
	c.searchSweep(t.Context())
	if c.search.wakeDiff.HasMachines() {
		t.Fatal("complete empty hub inventory should prune all formally removed machines")
	}
}

func BenchmarkSearchObserveSessionsStatusJitter(b *testing.B) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	base := platformtest.NewBase(b)
	c := New(&fakeHost{FakeBase: base})
	list := make([]proto.Session, 64)
	for i := range list {
		list[i] = proto.Session{
			MachineID: "server",
			SessionID: fmt.Sprintf("chat-%02d", i),
			Assistant: i%2 == 0,
			Status:    proto.StatusWorking,
			Rev:       int64(100 + i),
			UpdatedAt: t0,
		}
		if i%2 == 1 {
			list[i].PaneID = "w1:p1"
		}
	}
	c.ObserveSessions("server", list)
	drainSearchWake(c)
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		list[0].ContextTokens = int32(i)
		if c.ObserveSessions("server", list) {
			b.Fatal("unexpected wake on status jitter")
		}
	}
}

func BenchmarkVerifyStateLargePageYieldMemory(b *testing.B) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	base := platformtest.NewBase(b)
	c := New(&fakeHost{FakeBase: base})
	c.search.verifyMaxBytes = 256 * 1024

	body := strings.Repeat("benchmark payload text ", 512) // ~11 KiB
	makeRows := func(n int) []db.SearchItemRow {
		rows := make([]db.SearchItemRow, n)
		for i := range n {
			rows[i] = db.SearchItemRow{
				Seq:    i + 1,
				ItemID: fmt.Sprintf("id-%04d", i+1),
				Role:   "user",
				Body:   body,
				Folded: body,
			}
		}
		return rows
	}
	raw := make([]proto.Item, 64)
	for i := range raw {
		raw[i] = proto.Item{ID: fmt.Sprintf("id-%04d", i+1), Seq: i + 1, Role: "user", Kind: proto.KindText, Text: body, TS: t0}
	}

	templateRows := makeRows(64)
	var maxRetained int64
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		st := newVerifyState(searchCursor{history: "h1", afterSeq: 64}, "h2")
		st.rawItems = raw
		st.srcFetched = true
		st.srcRows = templateRows[1:]
		st.stored = templateRows[1:]
		st.haveMatched = true
		st.lastMatchedSeq = 1
		st.lastMatchedID = "id-0001"
		k := searchKey{"server", fmt.Sprintf("s-%d", i%8)}
		c.saveVerifyState(k, st)
		c.search.mu.Lock()
		if c.search.verifyBytes > maxRetained {
			maxRetained = c.search.verifyBytes
		}
		if c.search.verifyBytes > c.search.verifyMaxBytes {
			c.search.mu.Unlock()
			b.Fatalf("verifyBytes %d exceeded cap %d", c.search.verifyBytes, c.search.verifyMaxBytes)
		}
		c.search.mu.Unlock()
	}
	b.ReportMetric(float64(maxRetained), "max-retained-B")
}
