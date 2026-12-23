package nodekit

import (
	"context"
	"maps"
	"sync"
	"time"
)

type newIDKey struct{}

// WithNewID asks ctx's assistant.send for a new conversation to start it under id (new_session_id); NewIDFrom is that id.
func WithNewID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, newIDKey{}, id)
}

func NewIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(newIDKey{}).(string)
	return id
}

type visitorStartKey struct{}

// VisitorStarts are the visitors' starts under way on this node, and the owner's on a runtime: what one makes asks for
// its tools before the node knows its session, or marks it.
type VisitorStarts struct {
	mu    sync.Mutex
	under map[*VisitorStart]struct{}
}

// VisitorStart is a start under way in scope: the runtime that makes its session, "" one not known to (an app's, or a
// terminal's, whose Agent may be a runtime too). given is the id the hub gave it. before are the sessions known before a
// visitor's (nil: an owner's, held for its runtime alone). open: what it makes may run commands, so a process may be its
// that is told apart by nothing else; false for a runtime that isolates visitors.
type VisitorStart struct {
	all          *VisitorStarts
	scope, given string
	before       map[string]bool
	open         bool
	pane         string    // the terminal it opened, whose Agent may run on after the start failed
	lost         time.Time // its answer was lost then: its session may come still, on its runtime
}

// lostStartFor is how long a start whose answer was lost is held under way on its runtime: as long as the hub holds one.
const lostStartFor = 21 * time.Minute

// Begin holds a start under way until End.
func (v *VisitorStarts) Begin(scope, given string, before map[string]bool, open bool) *VisitorStart {
	s := &VisitorStart{all: v, scope: scope, given: given, before: before, open: open}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.under == nil {
		v.under = map[*VisitorStart]struct{}{}
	}
	v.under[s] = struct{}{}
	return s
}

// With is ctx of the visitor's start s; StartOf is it (nil: no visitor's start).
func (s *VisitorStart) With(ctx context.Context) context.Context {
	return context.WithValue(ctx, visitorStartKey{}, s)
}

func StartOf(ctx context.Context) *VisitorStart {
	s, _ := ctx.Value(visitorStartKey{}).(*VisitorStart)
	return s
}

// End is s answered, or failed. One that failed with a terminal open stays under way until that goes or another start
// takes it (Opened), as its Agent may run there; a visitor's on a runtime whose answer was lost, for lostStartFor.
func (s *VisitorStart) End(failed, lost bool) {
	if s == nil {
		return
	}
	s.all.mu.Lock()
	defer s.all.mu.Unlock()
	switch {
	case failed && s.pane != "":
	case lost && s.scope != "" && s.before != nil:
		s.lost = time.Now()
	default:
		delete(s.all.under, s)
	}
}

// Opened notes pane as one ctx's start runs in: a visitor's, else no visitor's any more.
func (v *VisitorStarts) Opened(ctx context.Context, pane string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	maps.DeleteFunc(v.under, func(s *VisitorStart, _ struct{}) bool { return pane != "" && s.pane == pane })
	if s := StartOf(ctx); s != nil && pane != "" {
		s.pane = pane
		v.under[s] = struct{}{}
	}
}

// Keep ends the starts held for a terminal no longer live.
func (v *VisitorStarts) Keep(live func(pane string) bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	maps.DeleteFunc(v.under, func(s *VisitorStart, _ struct{}) bool { return s.pane != "" && !live(s.pane) })
}

// Answered ends the starts given id, whose session is known and marked now.
func (v *VisitorStarts) Answered(id string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	maps.DeleteFunc(v.under, func(s *VisitorStart, _ struct{}) bool { return s.given == id })
}

// Any says whether any start is held, an owner's on a runtime included.
func (v *VisitorStarts) Any() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.under) > 0
}

// Of is the id the hub gave the visitor's start under way in pane ("" none); Has says whether id is that of one in a pane.
func (v *VisitorStarts) Of(pane string) string {
	return v.find(func(s *VisitorStart) bool { return pane != "" && s.pane == pane })
}

func (v *VisitorStarts) Has(id string) bool {
	return id != "" && v.find(func(s *VisitorStart) bool { return s.pane != "" && s.given == id }) != ""
}

func (v *VisitorStarts) find(which func(*VisitorStart) bool) string {
	v.mu.Lock()
	defer v.mu.Unlock()
	for s := range v.under {
		if which(s) {
			return s.given
		}
	}
	return ""
}

// Gave says whether id is the one the hub gave a start under way on runtime scope, and whether a visitor's: what the
// runtime names a session it is making by.
func (v *VisitorStarts) Gave(scope, id string) (visitor, gave bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for s := range v.under {
		if id != "" && s.given == id && s.scope == scope {
			visitor, gave = visitor || s.before != nil, true
		}
	}
	return visitor, gave
}

// Asks says whether session ("" unnamed), of which the node keeps no visitor's mark, may be the one a visitor's start
// under way makes, on runtime scope or, asking through none (""), on any: not when the node knew it before every such
// start. given is the id the hub gave that start when it is the only one there, an owner's counted, and session is named.
func (v *VisitorStarts) Asks(scope, session string) (given string, may bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	n := 0
	for s := range v.under {
		if !s.lost.IsZero() && time.Since(s.lost) > lostStartFor {
			delete(v.under, s)
			continue
		}
		if scope != "" && s.scope != "" && s.scope != scope || (scope == "" || s.scope == "") && !s.open {
			continue
		}
		if n++; s.before != nil && !s.before[session] {
			given, may = s.given, true
		}
	}
	if n != 1 || session == "" {
		given = ""
	}
	return given, may
}
