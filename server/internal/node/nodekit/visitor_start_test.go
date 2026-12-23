package nodekit

import (
	"testing"
	"testing/synctest"
	"time"
)

// While a visitor's start is under way, a session its node did not know before it may be the one it makes, and one it
// knew is not; on the start's own runtime alone, or anywhere for a request no runtime makes, unless its runtime isolates
// visitors. The id the hub gave it is told while no other start, an owner's included, is under way there. One whose
// answer was lost stays a while.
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
		owners := v.Begin("rt", "owner-given", nil, false)
		asks("an owner's start alone", "rt", "new", "", false)
		if visitor, gave := v.Gave("rt", "owner-given"); visitor || !gave {
			t.Errorf("the owner's start's own id: visitor %v, gave %v; want the owner's", visitor, gave)
		}
		owners.End(false, true)
		started := v.Begin("rt", "given", map[string]bool{"old": true}, true)
		asks("a visitor's start", "rt", "new", "given", true)
		asks("a visitor's start, unnamed", "rt", "", "", true)
		asks("a visitor's start, known before", "rt", "old", "", false)
		asks("another runtime", "other", "new", "", false)
		asks("no runtime's request", "", "new", "given", true)
		if visitor, gave := v.Gave("rt", "given"); !visitor || !gave {
			t.Errorf("the visitor's start's own id: visitor %v, gave %v; want theirs", visitor, gave)
		}
		if _, gave := v.Gave("other", "given"); gave {
			t.Error("the id given on another runtime was taken as this one's")
		}
		owners = v.Begin("rt", "owner-given", nil, false)
		asks("an owner's start there too", "rt", "new", "", true)
		owners.End(false, false)
		later := v.Begin("rt", "given-2", map[string]bool{"old": true, "new": true}, true)
		asks("made by one of two visitors' starts", "rt", "new", "", true)
		later.End(false, false)
		started.End(false, true)
		asks("its answer lost", "rt", "late", "given", true)
		asks("its answer lost, no runtime's request", "", "late", "given", true)
		<-time.After(lostStartFor + time.Second)
		asks("its answer lost long ago", "rt", "late", "", false)
		apart := v.Begin("rt", "given", map[string]bool{}, false)
		asks("on a runtime that isolates visitors", "rt", "new", "given", true)
		asks("on a runtime that isolates visitors, no runtime's request", "", "new", "", false)
		apart.End(false, false)
		outer := v.Begin("", "given", map[string]bool{}, true)
		asks("a start on no known runtime", "rt", "new", "given", true)
		StartOf(outer.With(t.Context())).End(false, false)
		asks("a start on no runtime ended", "", "new", "", false)
	})
}

// A visitor's start in a terminal is known by that terminal until it is answered; one that failed with the terminal open
// stays until the terminal goes, or another start takes it.
func TestVisitorStartsInATerminal(t *testing.T) {
	var v VisitorStarts
	started := v.Begin("", "given", map[string]bool{}, true)
	ctx := started.With(t.Context())
	v.Opened(ctx, "w1:p2")
	if v.Of("w1:p2") != "given" || !v.Has("given") || v.Of("w1:p1") != "" {
		t.Fatal("a start is not known by its terminal")
	}
	started.End(true, false)
	if _, may := v.Asks("", "new"); v.Of("w1:p2") != "given" || !may {
		t.Fatal("a failed start whose terminal is open is no longer under way")
	}
	v.Keep(func(string) bool { return true })
	if v.Of("w1:p2") != "given" {
		t.Fatal("a start in a live terminal ended")
	}
	v.Opened(t.Context(), "w1:p2")
	if v.Of("w1:p2") != "" {
		t.Fatal("a terminal another start took is still the visitor's")
	}
	again := v.Begin("", "given", map[string]bool{}, true)
	v.Opened(again.With(t.Context()), "w1:p3")
	again.End(true, false)
	v.Keep(func(string) bool { return false })
	if _, may := v.Asks("", "new"); may || v.Has("given") {
		t.Fatal("a start whose terminal is gone is still under way")
	}
}
