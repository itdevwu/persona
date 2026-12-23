package nodekit

import (
	"cmp"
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

type startEndKey struct{}

// BeginIn is Begin of a visitor's start whose runtime is not known yet, and ctx marked as it (WithVisitorStart). A runtime
// that takes the start over holds it itself and ends this one (EndOuter): no other makes its session.
func (v *VisitorStarts) BeginIn(ctx context.Context, given string, before map[string]bool) (context.Context, func(lost bool)) {
	end := v.Begin("", given, before)
	return context.WithValue(WithVisitorStart(ctx, cmp.Or(given, "visitor-start")), startEndKey{}, end), end
}

func EndOuter(ctx context.Context) {
	if end, ok := ctx.Value(startEndKey{}).(func(lost bool)); ok {
		end(false)
	}
}

// WithVisitorStart marks ctx as a visitor's start, to which the hub gave session id.
func WithVisitorStart(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, visitorStartKey{}, id)
}

// VisitorStartOf is the id WithVisitorStart gave ("" for any other start).
func VisitorStartOf(ctx context.Context) string {
	id, _ := ctx.Value(visitorStartKey{}).(string)
	return id
}

// VisitorStarts are the visitors' starts under way on this node: what one makes asks for its tools before the node knows
// its session, or marks it. What runs in a terminal such a start opened (panes) is the visitor's by the id the hub gave
// the start; elsewhere a session the node did not know before the start (before) may be the one it makes (Asks).
type VisitorStarts struct {
	mu    sync.Mutex
	panes map[string]string // the id the hub gave, by pane
	under map[*visitorStart]struct{}
}

// visitorStart is a start under way in scope: the runtime that makes its session, "" one not known to (an app's, or a
// terminal's, whose Agent may be a runtime too). An owner's (before nil) is held for its runtime alone, so a new session
// there is not taken for a visitor's conversation (Asks).
type visitorStart struct {
	scope, given string
	before       map[string]bool
	lost         time.Time // its answer was lost then: its session may come still, on its runtime
}

// lostStartFor is how long a start whose answer was lost is held under way on its runtime: as long as the hub holds one.
const lostStartFor = 21 * time.Minute

// Begin holds a start in scope under way until end: a visitor's, with the sessions known before it, or an owner's
// (before nil). lost: its answer never came, so a visitor's on a runtime stays a while.
func (v *VisitorStarts) Begin(scope, given string, before map[string]bool) (end func(lost bool)) {
	s := &visitorStart{scope: scope, given: given, before: before}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.under == nil {
		v.under = map[*visitorStart]struct{}{}
	}
	v.under[s] = struct{}{}
	return func(lost bool) {
		v.mu.Lock()
		defer v.mu.Unlock()
		if lost && scope != "" && before != nil {
			s.lost = time.Now()
			return
		}
		delete(v.under, s)
	}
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
		if scope != "" && s.scope != "" && s.scope != scope || scope == "" && !s.lost.IsZero() {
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

// Opened notes pane as one ctx's start runs in: a visitor's, else no visitor's any more.
func (v *VisitorStarts) Opened(ctx context.Context, pane string) {
	id := VisitorStartOf(ctx)
	v.mu.Lock()
	defer v.mu.Unlock()
	if delete(v.panes, pane); id != "" && pane != "" {
		if v.panes == nil {
			v.panes = map[string]string{}
		}
		v.panes[pane] = id
	}
}

// Of is the id of the visitor's start under way in pane ("" none).
func (v *VisitorStarts) Of(pane string) string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.panes[pane]
}

// Has says whether id is that of a visitor's start under way in a terminal.
func (v *VisitorStarts) Has(id string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, given := range v.panes {
		if given == id {
			return true
		}
	}
	return false
}

// Answered drops the panes of the start given id, whose session is known and marked now; Keep drops
// those of terminals no longer live.
func (v *VisitorStarts) Answered(id string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	maps.DeleteFunc(v.panes, func(_, given string) bool { return given == id })
}

func (v *VisitorStarts) Keep(live func(pane string) bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	maps.DeleteFunc(v.panes, func(pane, _ string) bool { return !live(pane) })
}
