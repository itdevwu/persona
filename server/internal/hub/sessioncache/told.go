package sessioncache

import (
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Told are the to-dos extensions may be told of by name, as the manager that lists the rows says. The zero Told names none,
// as for a manager that does not say, one that is gone and a hub that has just started.
type Told struct{ ids map[string]bool }

// ToldOf is the Told of ids.
func ToldOf(ids []wireids.TodoID) Told {
	if len(ids) == 0 {
		return Told{}
	}
	t := Told{ids: make(map[string]bool, len(ids))}
	for _, id := range ids {
		t.ids[id.String()] = true
	}
	return t
}

// Names reports whether extensions may be told of to-do id by name.
func (t Told) Names(id string) bool { return t.ids[id] }

// Same reports whether t and other name the same to-dos.
func (t Told) Same(other Told) bool {
	if len(t.ids) != len(other.ids) {
		return false
	}
	for id := range t.ids {
		if !other.ids[id] {
			return false
		}
	}
	return true
}

// Has reports whether t names every to-do was does.
func (t Told) Has(was Told) bool {
	for id := range was.ids {
		if !t.ids[id] {
			return false
		}
	}
	return true
}

// Row is row as an extension reads it: on no to-do when it is on one that is not named. row itself is not changed.
func (t Told) Row(row proto.Session) (proto.Session, bool) { return row.WithTodos(t.Names) }

// Alike reports whether list reads the same by t as by other.
func (t Told) Alike(other Told, list []proto.Session) bool {
	return t.Same(other) || !slices.ContainsFunc(list, func(row proto.Session) bool {
		return slices.ContainsFunc(row.TodoIDs(), func(id string) bool { return t.Names(id) != other.Names(id) })
	})
}

// Rows are list as an extension reads it: list itself when every to-do it names may be named.
func (t Told) Rows(list []proto.Session) []proto.Session {
	out := list
	for i := range list {
		row, changed := t.Row(list[i])
		if !changed {
			continue
		}
		if &out[0] == &list[0] {
			out = slices.Clone(list)
		}
		out[i] = row
	}
	return out
}

// pass is in for the index extensions read, false when it holds the same rows as in.
func (t Told) pass(in IndexPass) (IndexPass, bool) {
	list := t.Rows(in.List)
	if len(list) == 0 || &list[0] == &in.List[0] {
		return in, false
	}
	at := make(map[string]int, len(in.Encoded))
	for i, row := range in.Encoded {
		at[row.ID] = i
	}
	encoded := slices.Clone(in.Encoded)
	for i := range list {
		if list[i].Todo == in.List[i].Todo && list[i].Hierarchy == in.List[i].Hierarchy {
			continue
		}
		again := EncodeSessions(list[i : i+1])
		if in.Stamp {
			again = EncodeStamped(list[i:i+1], in.Manager)
		}
		if k, ok := at[list[i].SessionID]; ok && len(again) == 1 {
			encoded[k] = again[0]
		}
	}
	in.List, in.Encoded = list, encoded
	return in, true
}

// EnableTold starts the index extensions read, and reports whether it was off. Caller holds sessionsMu.
func (s *IndexState) EnableTold() bool {
	was := s.toldOn
	s.toldOn = true
	return !was
}

// ToldIndex is the index extensions read: the same rows, on no to-do they are not told of. Filters, counts, search, totals and
// what changed since a revision come out as for a list without those to-dos.
func (s *IndexState) ToldIndex() *sessionlist.Index { return &s.told }

// IndexTold replaces mid's rows of the index extensions read, once one read it: planned is the pass of the whole index and
// what came of it. Caller holds sessionsMu.
func (s *IndexState) IndexTold(in IndexPass, planned IndexPassResult, told Told) {
	if !s.toldOn {
		return
	}
	if next, changed := told.pass(in); changed {
		next.ReuseItems = func(ids []string) []sessionlist.Item { return s.told.Items(ids) }
		planned = PlanIndexPass(next)
	}
	s.told.ReplaceOwned(in.Mid, planned.Manager, planned.Items)
}

// ToldItems are items as an extension reads them: a task's notice names its to-do by id only when named says it may. items
// itself is not changed.
func ToldItems(items []proto.Item, named func(id string) bool) (_ []proto.Item, changed bool) {
	out := items
	for i := range items {
		in := items[i].Injected
		if in == nil || in.TodoID == "" || named(in.TodoID) {
			continue
		}
		if !changed {
			out, changed = slices.Clone(items), true
		}
		without := *in
		without.TodoID = ""
		out[i].Injected = &without
	}
	return out, changed
}
