package notifygate

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// typedAndAnswered is a gate whose conversation "chat" holds one typed request and one answered card.
func typedAndAnswered(t *testing.T) *fakeHost {
	h, d := cardGate(t)
	at := time.Now()
	h.HandleCalls(func(context.Context, string, string, any) (any, error) {
		return map[string]any{"items": []proto.Item{{Seq: 1, Role: "user", Kind: proto.KindText, Text: testTyped, TS: at}}}, nil
	})
	endedCard(t, d, "chat", "ask_user", "resolved", db.EndedByDevice, proto.Resolution{Answers: map[string]string{testCardQuestion: testCardPicked}},
		&db.CardAnswerer{Kind: db.AnsweredOnDevice, Owner: true})
	return h
}

const testTyped = "tell me when staging is ready"

func quoted(g *Component, phone bool, quote string) Decision {
	if phone {
		_, _, d := g.EvaluatePhoneNotify(context.Background(), "box", "chat", "", "", quote, time.Now())
		return d
	}
	return g.Classify(context.Background(), "box", "chat", "", quote, "notify_user", time.Now())
}

// Of any number of calls quoting one request at the same time, through either tool, exactly one may ring.
func TestOneOfManyCallsHoldsTheRequest(t *testing.T) {
	h := typedAndAnswered(t)
	for _, quote := range []string{testTyped, testCardPicked} {
		var ring, used atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range 24 {
			wg.Go(func() {
				<-start
				switch d := quoted(h.gate().Reserving(), i%2 == 0, quote); {
				case d.Quote != nil:
					ring.Add(1)
				case d.HeldReason == assistantwire.PushHeldDecisionGateQuoteUsed:
					used.Add(1)
				}
			})
		}
		close(start)
		wg.Wait()
		if ring.Load() != 1 || used.Load() != 23 {
			t.Errorf("%q: %d calls may ring and %d were told it is used, want 1 and 23", quote, ring.Load(), used.Load())
		}
	}
}

// A request comes back when its notice did not go out, however the call ended, and stays used once it did, also past a
// restart and when the call was cancelled meanwhile.
func TestReservationEndsWithItsCall(t *testing.T) {
	h := typedAndAnswered(t)
	for _, quote := range []string{testTyped, testCardPicked} {
		func() { // a push that failed or was held
			d := quoted(h.gate().Reserving(), false, quote)
			defer d.Quote.Release()
			if got := quoted(h.gate().Reserving(), true, quote); got.Quote != nil || got.HeldReason != assistantwire.PushHeldDecisionGateQuoteUsed {
				t.Errorf("%q while a notice is on its way: %+v", quote, got)
			}
		}()
		func() { // a call that panicked
			defer func() { _ = recover() }()
			d := quoted(h.gate().Reserving(), true, quote)
			defer d.Quote.Release()
			panic("the call broke")
		}()
		d := quoted(h.gate().Reserving(), false, quote)
		if d.Quote == nil {
			t.Fatalf("%q was not given back: %+v", quote, d)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		d.Quote.Use(ctx)
		d.Quote.Release()   // deferred by the caller, after the notice went out
		h.quotes = Quotes{} // a restart: only what the store kept
		if got := quoted(h.gate().Reserving(), false, quote); got.HeldReason != assistantwire.PushHeldDecisionGateQuoteUsed {
			t.Errorf("%q after it rang and a restart: %+v", quote, got)
		}
	}
	var none *Reservation // a decision that rings on no request
	none.Use(context.Background())
	none.Release()
}
