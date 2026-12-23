package nodekit

import (
	"testing"
	"testing/synctest"
	"time"
)

// While a visitor's start is under way, a session its node did not know before it may be the one it makes, and one it
// knew is not; on the start's own runtime alone, or anywhere for a request no runtime makes. The id the hub gave it is
// told while no other start, an owner's included, is under way there. One whose answer was lost stays a while on its
// runtime.
func TestVisitorStartsAsks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var v VisitorStarts
		asks := func(when, scope, session, given string, may bool) {
			t.Helper()
			if g, m := v.Asks(scope, session); g != given || m != may {
				t.Errorf("%s: Asks(%q, %q) = %q, %v; want %q, %v", when, scope, session, g, m, given, may)
			}
		}
		asks("no start", "", "", "", false)
		owners := v.Begin("rt", "owner-given", nil)
		asks("an owner's start alone", "rt", "new", "", false)
		owners(true)
		end := v.Begin("rt", "given", map[string]bool{"old": true})
		asks("a visitor's start", "rt", "new", "given", true)
		asks("a visitor's start, unnamed", "rt", "", "", true)
		asks("a visitor's start, known before", "rt", "old", "", false)
		asks("another runtime", "other", "new", "", false)
		asks("no runtime's request", "", "new", "given", true)
		owners = v.Begin("rt", "owner-given", nil)
		asks("an owner's start there too", "rt", "new", "", true)
		owners(false)
		later := v.Begin("rt", "given-2", map[string]bool{"old": true, "new": true})
		asks("made by one of two visitors' starts", "rt", "new", "", true)
		later(false)
		end(true)
		asks("its answer lost", "rt", "late", "given", true)
		asks("its answer lost, no runtime's request", "", "late", "", false)
		<-time.After(lostStartFor + time.Second)
		asks("its answer lost long ago", "rt", "late", "", false)
		ctx, _ := v.BeginIn(t.Context(), "given", map[string]bool{})
		asks("a start on no known runtime", "rt", "new", "given", true)
		EndOuter(ctx)
		asks("a start on no runtime ended", "", "new", "", false)
	})
}
