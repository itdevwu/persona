package nodekit

import (
	"context"
	"maps"
	"sync"
)

type visitorStartKey struct{}

// WithVisitorStart marks ctx as a visitor's start of a terminal Agent, to which the hub gave session id.
func WithVisitorStart(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, visitorStartKey{}, id)
}

// VisitorStartOf is the id WithVisitorStart gave ("" for any other start).
func VisitorStartOf(ctx context.Context) string {
	id, _ := ctx.Value(visitorStartKey{}).(string)
	return id
}

// VisitorPanes are the terminals visitors' starts opened that have not answered with a session: what runs there asks
// for its tools before the node knows its session, or marks it, and is the visitor's by the id the hub gave its start.
// One whose start failed stays until its terminal goes or another start takes it: its Agent may run there still.
type VisitorPanes struct {
	mu    sync.Mutex
	panes map[string]string // the id the hub gave, by pane
}

// Opened notes pane as one ctx's start runs in: a visitor's, else no visitor's any more.
func (v *VisitorPanes) Opened(ctx context.Context, pane string) {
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
func (v *VisitorPanes) Of(pane string) string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.panes[pane]
}

// Has says whether id is that of a visitor's start under way in a terminal.
func (v *VisitorPanes) Has(id string) bool {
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
func (v *VisitorPanes) Answered(id string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	maps.DeleteFunc(v.panes, func(_, given string) bool { return given == id })
}

func (v *VisitorPanes) Keep(live func(pane string) bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	maps.DeleteFunc(v.panes, func(pane, _ string) bool { return !live(pane) })
}
