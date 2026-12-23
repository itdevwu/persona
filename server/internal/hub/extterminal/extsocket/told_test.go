package extsocket_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub/extterminal/extsocket"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// toldHub is a hub with computers and pending cards; sent is what it sent the extensions again, in order.
type toldHub struct {
	owners map[string]string // by computer
	rows   map[string][]proto.Session
	cards  []proto.Interaction
	out    map[string][]sessioncache.SentRow
	over   map[*byte]bool // the connections that are not current any more
	sent   []string
}

func (h *toldHub) Owner(machine string) (string, bool) {
	owner, ok := h.owners[machine]
	return owner, ok
}
func (h *toldHub) Current(_ string, conn *byte) bool          { return !h.over[conn] }
func (h *toldHub) Rows(machine string) []proto.Session        { return h.rows[machine] }
func (h *toldHub) Cards() []proto.Interaction                 { return h.cards }
func (h *toldHub) Sent(machine string) []sessioncache.SentRow { return h.out[machine] }
func (h *toldHub) SendSessions(machine string)                { h.sent = append(h.sent, "list "+machine) }
func (h *toldHub) EndCursors()                                { h.sent = append(h.sent, "cursors") }
func (h *toldHub) SendCard(ix proto.Interaction)              { h.sent = append(h.sent, "card "+ix.ID) }
func (h *toldHub) lists(machine string)                       { h.out[machine] = make([]sessioncache.SentRow, 1) }
func (h *toldHub) did() string {
	defer func() { h.sent = nil }()
	slices.Sort(h.sent)
	return strings.Join(h.sent, ", ")
}
func ids(list ...wireids.TodoID) []wireids.TodoID { return list }

func newToldHub() *toldHub {
	return &toldHub{owners: map[string]string{"box": "m1", "mini": "m1", "far": "m2"}, rows: map[string][]proto.Session{"box": {{SessionID: "s", Todo: &proto.TodoRef{ID: "a"}}}, "mini": {{SessionID: "s", Todo: &proto.TodoRef{ID: "a"}}}}, over: map[*byte]bool{}, out: map[string][]sessioncache.SentRow{}}
}

// What is said of a computer goes with its manager and the connection it was said on. The extensions are sent the list again
// when it changed, unless a list went out with it.
func TestToldBookGoesWithTheManagerAndItsConnection(t *testing.T) {
	var b extsocket.ToldBook
	h, one, two := newToldHub(), new(byte), new(byte)
	want := func(when string, named bool, sent string) {
		t.Helper()
		if got := b.Of(h, "box").Names("a"); got != named {
			t.Errorf("%s: named %v, want %v", when, got, named)
		}
		if got := h.did(); got != sent {
			t.Errorf("%s: sent %q, want %q", when, got, sent)
		}
	}
	h.lists("box")
	b.Take(h, "box", "m1", one, ids("a"))()
	want("said with a list that did not change", true, "list box")
	b.Take(h, "box", "m1", one, ids("a"))()
	want("said again", true, "")
	taken := b.Take(h, "box", "m1", one, nil)
	h.lists("box")
	taken()
	want("taken back with a list that went out", false, "cursors")
	b.Take(h, "box", "m1", one, ids("a"))()
	h.did()
	b.Forget(h, "m1", two)
	b.Forget(h, "m2", one)
	b.ForgetOlder(h, "m1", one)
	b.ForgetOlder(h, "m2", two)
	want("another connection ended, and another manager's", true, "")
	h.owners["box"] = "m2"
	want("the computer is another manager's", false, "")
	h.owners["box"] = "m1"
	b.Forget(h, "m1", one)
	want("its connection ended", false, "cursors, list box")
	b.Take(h, "box", "m1", one, ids("a"))()
	h.did()
	b.ForgetOlder(h, "m1", two)
	want("a newer one took over", false, "cursors, list box")
	b.Take(h, "box", "m1", two, ids("a"))()
	h.did()
	b.Untell(h, "mini")
	want("a message about another computer could not be applied", true, "")
	b.Untell(h, "box")
	want("one about it", false, "cursors, list box")
	b.Take(h, "box", "m1", two, ids("a"))()
	h.did()
	dropped := b.Drop(h, "box")
	want("given to another", false, "")
	dropped()
	want("and its list is out", false, "cursors")
	h.over[one] = true
	b.Take(h, "box", "m1", one, ids("a"))()
	want("a list of a connection that was replaced while it was on the way", false, "")
	h.over[one] = false
	b.Take(h, "box", "m1", one, ids("a"))()
	h.did()
	h.over[one] = true
	b.Take(h, "box", "m1", one, nil)()
	want("one that takes a to-do back", false, "cursors, list box")
	b.Take(h, "box", "m1", two, ids("b", "c"))()
	want("to-dos no row names", false, "")
	b.Take(h, "box", "m1", two, ids("b"))()
	want("one of them taken back", false, "cursors")
	b.Take(h, "box", "m1", two, ids("a"))()
	delete(h.owners, "box")
	h.did()
	want("the hub has it no more", false, "")
}

// The titles of a card are said of the card as it was told: nothing of a frame with other titles, which a slow socket may have
// yet to send, and what comes late of an earlier occurrence nothing of a later one.
func TestToldBookTitlesAreOfTheCardAsItWasTold(t *testing.T) {
	var b extsocket.ToldBook
	h, conn, at := newToldHub(), new(byte), time.Now()
	view := b.View(h)
	b.Take(h, "box", "m1", conn, ids("shown"))
	card := func(manager, title string, at time.Time) proto.Interaction {
		return proto.Interaction{ID: "ix", Manager: manager, MachineID: "box", SessionID: "s", CreatedAt: at, TaskTitle: title, SessionTitle: title}
	}
	tell := func(ix proto.Interaction, todo wireids.TodoID) {
		b.KeepTitles(h, ix.Manager, []proto.Interaction{ix}, map[wireids.InteractionID]proto.CardTitles{"ix": {SessionTodo: todo, TaskTodo: todo}})
		h.cards = []proto.Interaction{ix}
	}
	reads := func(when string, ix proto.Interaction, want string) {
		t.Helper()
		if got, _ := view.ToldCard(ix); got.TaskTitle != want || got.SessionTitle != want {
			t.Errorf("%s: it reads %q, %q, want %q", when, got.TaskTitle, got.SessionTitle, want)
		}
	}
	before, now := card("m1", "HIDDEN", at), card("m1", "SHOWN", at)
	tell(before, "hidden")
	reads("about a to-do it is not told of", before, "")
	tell(now, "shown")
	reads("told again with another", now, "SHOWN")
	reads("the frame before", before, "")
	b.KeepTitles(h, "m1", []proto.Interaction{card("m1", "SHOWN", at.Add(-time.Minute))}, nil)
	reads("after a late one of an earlier occurrence", now, "SHOWN")
	b.KeepTitles(h, "m2", []proto.Interaction{card("m2", "HIDDEN", at)}, map[wireids.InteractionID]proto.CardTitles{"ix": {Own: true}})
	reads("after another manager's of the same id", now, "SHOWN")
	copied := now
	copied.ID, copied.MirrorOf = "copy", "ix"
	reads("its copy", copied, "SHOWN")
	h.rows["box"] = []proto.Session{{SessionID: "s", Title: "HIDDEN"}}
	if got, _ := view.ToldCard(before); got.SessionTitle != "HIDDEN" || got.TaskTitle != "" {
		t.Errorf("the title the list has for the session reads %q, its task's %q", got.SessionTitle, got.TaskTitle)
	}
	h.cards = nil
	b.KeepTitles(h, "m1", nil, nil)
	h.rows = nil
	reads("the card is over", now, "")
}

// A card is sent again when it reads otherwise, and only then.
func TestToldBookSendsTheCardsThatReadOtherwise(t *testing.T) {
	var b extsocket.ToldBook
	h, conn := newToldHub(), new(byte)
	h.cards = []proto.Interaction{{ID: "own", Manager: "m1", TodoID: "a"}, {ID: "lent", Manager: "m1", SessionTitle: "T"}, {ID: "none", Manager: "m1", TodoID: "b"}, {ID: "other", Manager: "m2", TodoID: "a"}}
	b.KeepTitles(h, "m1", h.cards[:3], map[wireids.InteractionID]proto.CardTitles{"lent": {SessionTodo: "a"}})
	want := func(when, sent string) {
		t.Helper()
		if got := h.did(); got != sent {
			t.Errorf("%s: sent %q, want %q", when, got, sent)
		}
	}
	b.Take(h, "box", "m1", conn, ids("a"))()
	want("a may be named", "card lent, card own, list box")
	b.Take(h, "mini", "m1", conn, ids("a"))()
	want("so another computer's list says", "list mini")
	b.Take(h, "box", "m1", conn, nil)()
	want("one of the two takes it back", "cursors, list box")
	b.Untell(h, "mini")
	want("so does the other", "card lent, card own, cursors, list mini")
}

// What a computer says of a session has the task it was started for, by id.
func TestToldViewOfASessionsInfo(t *testing.T) {
	var b extsocket.ToldBook
	h := newToldHub()
	view := b.View(h)
	const info, none, other = `{"cwd":"/work", "task_id":"a"}`, `{"cwd":"/work", "task_id":""}`, `["a"]`
	if got := string(view.Info(json.RawMessage(info))); strings.Contains(got, `"a"`) || !strings.Contains(got, `"/work"`) || !strings.Contains(got, `"task_id":""`) {
		t.Errorf("about a task it is not told of: %s", got)
	}
	b.Take(h, "mini", "m1", nil, ids("a"))()
	var all *extsocket.ToldView
	for _, v := range []*extsocket.ToldView{view, all} {
		for _, raw := range []string{info, none, other} {
			if got := string(v.Info(json.RawMessage(raw))); got != raw {
				t.Errorf("%s reads %s", raw, got)
			}
		}
	}
}

// A reader that is told of every to-do gets what it asks for itself.
func TestNoToldViewGivesEachAsItIs(t *testing.T) {
	var none *extsocket.ToldView
	rows, items := []proto.Session{{SessionID: "s", Todo: &proto.TodoRef{ID: "a"}}}, []proto.Item{{ID: "i", Injected: &proto.Injected{TodoID: "a"}}}
	cards := []proto.Interaction{{ID: "ix", TodoID: "a", TaskTitle: "T"}}
	if none.Rows("box", rows)[0].Todo == nil || none.Row("box", rows[0]).Todo == nil || none.Items(items)[0].Injected.TodoID != "a" || none.Cards(cards)[0].TaskTitle != "T" || none.Socket() != nil {
		t.Error("something is left out")
	}
	var b extsocket.ToldBook
	some := b.View(newToldHub())
	if some.Rows("box", rows)[0].Todo != nil || some.Row("box", rows[0]).Todo != nil || some.Items(items)[0].Injected.TodoID != "" || some.Cards(slices.Clone(cards))[0].TaskTitle != "" || some.Socket() == nil {
		t.Error("an extension is told although nothing was said")
	}
	if rows[0].Todo == nil || items[0].Injected.TodoID != "a" {
		t.Error("what was given is changed")
	}
}
