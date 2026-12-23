package extsocket

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ToldBook is what the managers said of the to-dos extensions may be told of by name on a session and on a card
// (docs/extensions/extensions.md "Never shown to extensions"). A manager judges them and says which with each list of a computer
// (assistantwire.FleetSessions TodosTold), and with each card whose its titles are (FleetInteraction Titles); the hub leaves the
// others out of what an extension's token reads (ToldView). Nothing said, by an older manager, one that is gone or before its
// first list, names none. The zero ToldBook is ready to use.
type ToldBook struct {
	mu     sync.Mutex
	said   map[string]toldBy        // by computer
	titles map[[2]string]cardTitles // by manager and card
}

// toldBy is what manager said of one computer, with the connection it said it on.
type toldBy struct {
	sessioncache.Told
	manager string
	conn    *byte
}

// cardTitles are a card's titles and whose they are, as its manager said of the occurrence of the card created at.
type cardTitles struct {
	proto.CardTitles
	session, task string
	at            time.Time
}

// ToldHost is what a ToldBook asks of the hub. None of it is called with the book's lock held.
type ToldHost interface {
	// Owner is the manager of computer machine, false when the hub has no such computer now.
	Owner(machine string) (string, bool)
	// Current reports whether conn is still the connection of manager's latest handshake (nil: none to compare).
	Current(manager string, conn *byte) bool
	// Rows are machine's sessions as its manager listed them, only to be read.
	Rows(machine string) []proto.Session
	// Cards are the pending cards of every manager.
	Cards() []proto.Interaction
	// Sent are the rows of machine the apps were sent last.
	Sent(machine string) []sessioncache.SentRow
	// SendSessions sends the sockets of extensions that are not told of every to-do machine's list once more, and renews the index
	// they read.
	SendSessions(machine string)
	// EndCursors ends the cursors extensions were given into that index.
	EndCursors()
	// SendCard sends those sockets card ix once more, when it is still pending.
	SendCard(ix proto.Interaction)
}

// Of are the to-dos of machine's rows extensions may be told of by name. What a manager said of a computer that is another's by
// now says nothing.
func (b *ToldBook) Of(h ToldHost, machine string) sessioncache.Told {
	b.mu.Lock()
	said, ok := b.said[machine]
	b.mu.Unlock()
	if owner, listed := h.Owner(machine); !ok || !listed || owner != said.manager {
		return sessioncache.Told{}
	}
	return said.Told
}

// Take keeps what manager said of machine on connection conn, with a list that is about to be taken: a reader between the two is
// told less, not more. What it returns is called once the list is out. It sends the extensions the list and the cards again that
// they read otherwise now, where no changed row did.
func (b *ToldBook) Take(h ToldHost, machine, manager string, conn *byte, ids []wireids.TodoID) (taken func()) {
	now := toldBy{Told: sessioncache.ToldOf(ids), manager: manager, conn: conn}
	b.mu.Lock()
	was := b.said[machine]
	if b.said == nil {
		b.said = map[string]toldBy{}
	}
	b.said[machine] = now
	b.mu.Unlock()
	if !h.Current(manager, conn) { // replaced or ended while its list was on the way: what it said was forgotten before it was kept
		b.mu.Lock()
		if b.said[machine].conn == conn {
			delete(b.said, machine)
		}
		b.mu.Unlock()
		b.gone(h, machine, was.Told) // which it may have taken back
		return func() {}
	}
	if was.Same(now.Told) {
		return func() {}
	}
	sent := h.Sent(machine)
	return func() {
		after := h.Sent(machine)
		since := len(after) != len(sent) || len(after) > 0 && &after[0] != &sent[0] // a list went out
		if !since && !was.Alike(now.Told, h.Rows(machine)) {
			h.SendSessions(machine)
		}
		if !now.Has(was.Told) { // once the index is without it: a page still to come of the one before may name it, an archived row's too
			h.EndCursors()
		}
		b.sendCards(h, machine, was.Told, now.Told)
	}
}

// Drop forgets what was said of machine: another manager's from now on, who says it with its list. What it returns is called once the
// list is out as that manager's.
func (b *ToldBook) Drop(h ToldHost, machine string) (dropped func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.said, machine)
	return h.EndCursors
}

// Untell forgets what was said of machine, after a message that could not be read or applied: it may have taken a to-do back.
func (b *ToldBook) Untell(h ToldHost, machine string) {
	b.forget(h, func(of string, _ toldBy) bool { return of == machine })
}

// Forget forgets what manager said on connection conn, which ended: a manager that is gone cannot take it back. What a newer
// connection of it said already stays.
func (b *ToldBook) Forget(h ToldHost, manager string, conn *byte) {
	b.forget(h, func(_ string, said toldBy) bool { return said.manager == manager && said.conn == conn })
}

// ForgetOlder forgets what manager said before its handshake on connection conn: it says it anew with its lists.
func (b *ToldBook) ForgetOlder(h ToldHost, manager string, conn *byte) {
	b.forget(h, func(_ string, said toldBy) bool { return said.manager == manager && said.conn != conn })
}

func (b *ToldBook) forget(h ToldHost, which func(machine string, said toldBy) bool) {
	gone := map[string]toldBy{}
	b.mu.Lock()
	for machine, said := range b.said {
		if which(machine, said) {
			gone[machine] = said
			delete(b.said, machine)
		}
	}
	b.mu.Unlock()
	for machine, was := range gone {
		b.gone(h, machine, was.Told)
	}
}

// gone sends the extensions what read otherwise while was was said of machine, of which nothing is said now.
func (b *ToldBook) gone(h ToldHost, machine string, was sessioncache.Told) {
	if !was.Alike(sessioncache.Told{}, h.Rows(machine)) {
		h.SendSessions(machine)
	}
	if !was.Same(sessioncache.Told{}) {
		h.EndCursors()
		b.sendCards(h, machine, was, sessioncache.Told{})
	}
}

// KeepTitles keeps what manager said of cards, which the hub is about to take, and drops it of its cards that are over. What
// comes late of an earlier occurrence of a card says nothing of the later one.
func (b *ToldBook) KeepTitles(h ToldHost, manager string, cards []proto.Interaction, said map[wireids.InteractionID]proto.CardTitles) {
	pending := map[string]bool{}
	for _, ix := range h.Cards() {
		pending[ix.ID] = pending[ix.ID] || cardManager(ix) == manager
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	maps.DeleteFunc(b.titles, func(card [2]string, _ cardTitles) bool { return card[0] == manager && !pending[card[1]] })
	if b.titles == nil {
		b.titles = map[[2]string]cardTitles{}
	}
	for _, ix := range cards {
		card := [2]string{manager, ix.ID}
		if ix.MirrorOf != "" || !ix.CreatedAt.IsZero() && ix.CreatedAt.Before(b.titles[card].at) {
			continue // a copy's are its original's
		}
		b.titles[card] = cardTitles{said[wireids.InteractionID(ix.ID)], ix.SessionTitle, ix.TaskTitle, ix.CreatedAt}
	}
}

// titlesOf says whose ix's titles are. What was said of the card with another title says nothing of the one ix has: a card is
// told again when its session is put on another to-do.
func (b *ToldBook) titlesOf(ix proto.Interaction) (titles proto.CardTitles) {
	b.mu.Lock()
	defer b.mu.Unlock()
	said := b.titles[[2]string{cardManager(ix), cmp.Or(ix.MirrorOf, ix.ID)}]
	if said.session == ix.SessionTitle {
		titles.Own, titles.SessionTodo = said.Own, said.SessionTodo
	}
	if said.task == ix.TaskTitle {
		titles.TaskTodo = said.TaskTodo
	}
	return titles
}

func cardManager(ix proto.Interaction) string { return cmp.Or(ix.Manager, assistantwire.AssistantID) }

// names reports whether manager ("" any) says of one of its computers, other than but, that extensions may be told of to-do id by
// name.
func (b *ToldBook) names(h ToldHost, manager string, id wireids.TodoID, but string) bool {
	if id == "" {
		return false
	}
	on := map[string]string{}
	b.mu.Lock()
	for machine, said := range b.said {
		if machine != but && (manager == "" || said.manager == manager) && said.Names(id.String()) {
			on[machine] = said.manager
		}
	}
	b.mu.Unlock()
	for machine, by := range on {
		if owner, listed := h.Owner(machine); listed && owner == by {
			return true
		}
	}
	return false
}

// sendCards sends the extensions the pending cards again that they read otherwise now that now is said of machine's to-dos, and
// not was: a card can come before its to-do was judged.
func (b *ToldBook) sendCards(h ToldHost, machine string, was, now sessioncache.Told) {
	manager, _ := h.Owner(machine)
	for _, ix := range h.Cards() {
		if cardManager(ix) != manager {
			continue
		}
		titles := b.titlesOf(ix)
		if slices.ContainsFunc(append(ix.InputTodos(), ix.TodoID, titles.SessionTodo, titles.TaskTodo), func(todo wireids.TodoID) bool {
			return was.Names(todo.String()) != now.Names(todo.String()) && !b.names(h, manager, todo, machine)
		}) {
			h.SendCard(ix)
		}
	}
}

// ToldView is what an extension's token reads of rows, cards and chats, about no to-do it may not be told of. A nil ToldView is
// of a reader that is told of every to-do: it gives each as it is.
type ToldView struct {
	book *ToldBook
	host ToldHost
}

// View is the ToldView of a token that is not told of every to-do.
func (b *ToldBook) View(h ToldHost) *ToldView { return &ToldView{b, h} }

// Socket is v for a socket's State.
func (v *ToldView) Socket() TodosTold {
	if v == nil {
		return nil
	}
	return v
}

// ToldRow is row of machine, and whether it is not row itself.
func (v *ToldView) ToldRow(machine string, row proto.Session) (proto.Session, bool) {
	return v.book.Of(v.host, machine).Row(row)
}

// Row is row of machine.
func (v *ToldView) Row(machine string, row proto.Session) proto.Session {
	if v != nil {
		row, _ = v.ToldRow(machine, row)
	}
	return row
}

// Info is what a computer says of one of its sessions (session.info), which has the task it was started for by id.
func (v *ToldView) Info(info json.RawMessage) json.RawMessage {
	if v == nil {
		return info
	}
	var fields map[string]json.RawMessage
	var task string
	if json.Unmarshal(info, &fields) != nil || json.Unmarshal(fields["task_id"], &task) != nil || task == "" || v.book.names(v.host, "", wireids.TodoID(task), "") {
		return info
	}
	fields["task_id"] = json.RawMessage(`""`)
	told, err := json.Marshal(fields)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return told
}

// Rows are machine's rows list.
func (v *ToldView) Rows(machine string, list []proto.Session) []proto.Session {
	if v == nil {
		return list
	}
	return v.book.Of(v.host, machine).Rows(list)
}

// ToldItems are a chat's items, and whether they are not items themselves: a task's notice goes without the id the hub put on it.
func (v *ToldView) ToldItems(items []proto.Item) ([]proto.Item, bool) {
	return sessioncache.ToldItems(items, func(id string) bool { return v.book.names(v.host, "", wireids.TodoID(id), "") })
}

// Items are a chat's items.
func (v *ToldView) Items(items []proto.Item) []proto.Item {
	if v != nil {
		items, _ = v.ToldItems(items)
	}
	return items
}

// ToldCard is card ix, and whether it is not ix itself. Its to-do's id, those its tool input names, and a title that is a to-do's, are
// each there when its manager says so of that to-do on any of its computers: a copy of a card is shown in a conversation on another one. The title
// of its session is there as well when it is the session's own.
func (v *ToldView) ToldCard(ix proto.Interaction) (proto.Interaction, bool) {
	was, titles, manager := ix, v.book.titlesOf(ix), cardManager(ix)
	if ix.TodoID != "" && !v.book.names(v.host, manager, ix.TodoID, "") {
		ix.TodoID = ""
	}
	ix, hidden := ix.WithInputTodos(func(id wireids.TodoID) bool { return v.book.names(v.host, manager, id, "") })
	if ix.TaskTitle != "" && !v.book.names(v.host, manager, titles.TaskTodo, "") {
		ix.TaskTitle = ""
	}
	if ix.SessionTitle != "" && !titles.Own && !v.book.names(v.host, manager, titles.SessionTodo, "") && ix.SessionTitle != v.ownTitle(ix) {
		ix.SessionTitle = ""
	}
	return ix, hidden || ix.TodoID != was.TodoID || ix.TaskTitle != was.TaskTitle || ix.SessionTitle != was.SessionTitle
}

// ownTitle is the title the list has of card ix's session.
func (v *ToldView) ownTitle(ix proto.Interaction) string {
	rows := v.host.Rows(ix.MachineID)
	for i := range rows {
		if rows[i].SessionID == ix.SessionID {
			return transcript.Title(rows[i].Title)
		}
	}
	return ""
}

// Cards are ixs, changed in place.
func (v *ToldView) Cards(ixs []proto.Interaction) []proto.Interaction {
	if v != nil {
		for i := range ixs {
			ixs[i], _ = v.ToldCard(ixs[i])
		}
	}
	return ixs
}
