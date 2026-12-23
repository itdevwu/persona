package notifygate

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	testCardQuestion = "Install the update tonight?"
	testCardPicked   = "Yes, and remind me when it is installed"
	testCardUnpicked = "No, but remind me about it next week"
)

// cardGate is the gate on a store with the real history of cards.
func cardGate(t *testing.T) (*fakeHost, *db.DB) {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	dsn, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	if dsn == base {
		t.Skip("the shared test database is not this test's to write")
	}
	d, err := db.Open(t.Context(), dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	h := newFakeHost(t)
	h.SetStore(repositorystore.New(d))
	return h, d
}

// endedCard is a card of session's put in the history and ended as the manager records it: status and r by who (by),
// then who answered (via), when it learned that.
func endedCard(t *testing.T, d *db.DB, session, tool, status, by string, r proto.Resolution, via *db.CardAnswerer) {
	t.Helper()
	ctx, now := t.Context(), time.Now().UTC()
	ix := proto.Interaction{ID: "ix_" + session, MachineID: "box", SessionID: session, Kind: proto.IxQuestion, ToolName: tool,
		Questions: []proto.Question{{Question: testCardQuestion, Options: []proto.QuestionOption{{Label: testCardPicked}, {Label: testCardUnpicked}}}},
		CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
	if err := d.InsertInteraction(ctx, ix); err != nil {
		t.Fatal(err)
	}
	if err := d.FinishInteraction(db.WithEndedBy(ctx, by), ix.ID, status, &r); err != nil {
		t.Fatal(err)
	}
	if via != nil {
		if err := d.RecordInteractionAnswerer(ctx, ix.ID, &ix.CreatedAt, *via); err != nil {
			t.Fatal(err)
		}
	}
}

// Only an answer the owner gave on an ask_user card, and only while a typed message would still count, verifies: each
// other end of a card holds the same words here and does not.
func TestClassifyVerifiesOnlyTheOwnersCardAnswer(t *testing.T) {
	h, d := cardGate(t)
	picked := map[string]string{testCardQuestion: testCardPicked}
	answered := proto.Resolution{Answers: picked}
	phone := &db.CardAnswerer{Kind: db.AnsweredOnDevice, DeviceID: "dev_phone", Role: "full", Owner: true}
	by := func(who string) proto.Resolution { return proto.Resolution{Answers: picked, AnsweredBy: who} }
	const ask = "ask_user"
	for _, tc := range []struct {
		session, tool, status, endedBy string
		r                              proto.Resolution
		via                            *db.CardAnswerer
		later                          time.Duration
		rings                          bool
	}{
		{"phone", ask, "resolved", db.EndedByDevice, answered, phone, 0, true},
		{"chat-channel", ask, "resolved", "", answered, &db.CardAnswerer{Kind: db.AnsweredInChannel, Channel: "telegram"}, 0, true},
		{"just-inside-window", ask, "resolved", db.EndedByDevice, answered, phone, urgentcall.QuoteWindow - time.Minute, true},
		{"too-old", ask, "resolved", db.EndedByDevice, answered, phone, urgentcall.QuoteWindow + time.Minute, false},
		{"supervisor", ask, "resolved", db.EndedByAssistant, by(proto.AnsweredByAssistant), phone, 0, false},
		{"question-timeout", ask, "resolved", db.EndedByTimeout, by(proto.AnsweredByTimeout), phone, 0, false},
		{"deadline-default", ask, "resolved", db.EndedByDefault, by(proto.AnsweredByDefault), phone, 0, false},
		{"scoped-credential", ask, "resolved", db.EndedByDevice, answered, &db.CardAnswerer{Kind: db.AnsweredOnDevice, Role: "scoped"}, 0, false},
		{"extension", ask, "resolved", db.EndedByExtension, answered, &db.CardAnswerer{Kind: db.AnsweredByExtension}, 0, false},
		{"hub-token", ask, "resolved", db.EndedByDevice, answered, &db.CardAnswerer{Kind: db.AnsweredWithToken, Role: "full"}, 0, false},
		{"answerer-unknown", ask, "resolved", db.EndedByDevice, answered, nil, 0, false},
		{"dismissed", ask, "dismissed", db.EndedByDevice, proto.Resolution{Answers: picked, Dismiss: true}, phone, 0, false},
		{"withdrawn", ask, "cancelled", db.EndedByWithdrawn, proto.Resolution{Answers: picked, Cancel: true}, phone, 0, false},
		{"another-tool", "AskUserQuestion", "resolved", db.EndedByDevice, answered, phone, 0, false},
	} {
		t.Run(tc.session, func(t *testing.T) {
			endedCard(t, d, tc.session, tc.tool, tc.status, tc.endedBy, tc.r, tc.via)
			got := h.gate().Classify(t.Context(), "box", tc.session, "", testCardPicked, "notify_user", time.Now().Add(tc.later))
			if tc.rings && (got.CardSource != testOwnerAskedCard || got.ConsumeQuoteKey == "" || got.HeldReason != "") {
				t.Fatalf("Classify = %+v, want it to ring as asked by the owner", got)
			}
			if !tc.rings && (got.HeldReason != assistantwire.PushHeldDecisionGateQuoteUnverified || got.ConsumeQuoteKey != "") {
				t.Fatalf("Classify = %+v, want held as unverified", got)
			}
		})
	}
	// A card that expired first, with its recommendation then taken at the deadline or the owner's answer given late.
	for session, who := range map[string]string{"expired-default": proto.AnsweredByDefault, "expired-late": ""} {
		endedCard(t, d, session, ask, "expired", db.EndedByExpired, proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired}, nil)
		if ok, err := d.LateAnswer(t.Context(), "ix_"+session, picked, who, ""); err != nil || !ok {
			t.Fatalf("late answer of %s: %v %v", session, ok, err)
		}
		if got := h.gate().Classify(t.Context(), "box", session, "", testCardPicked, "notify_user", time.Now()); got.ConsumeQuoteKey != "" {
			t.Errorf("%s: Classify = %+v, want held", session, got)
		}
	}
}

// Of an answered card only the answer's own words count, in the conversation that asked, and all of them are one
// request: phone_notify and notify_user share it, so one used it for both.
func TestCardAnswerIsOneRequestInItsOwnWords(t *testing.T) {
	h, d := cardGate(t)
	endedCard(t, d, "chat", "ask_user", "resolved", db.EndedByDevice, proto.Resolution{Answers: map[string]string{testCardQuestion: "Yes,  and remind me\nwhen it is installed"}},
		&db.CardAnswerer{Kind: db.AnsweredOnDevice, Owner: true})
	g, now := h.gate(), time.Now()
	for name, c := range map[string]struct{ machine, session, quote string }{
		"the question":         {"box", "chat", testCardQuestion},
		"an unselected option": {"box", "chat", testCardUnpicked},
		"too short":            {"box", "chat", "Yes"},
		"another conversation": {"box", "other", testCardPicked},
		"another machine":      {"laptop", "chat", testCardPicked},
	} {
		if got := g.Classify(context.Background(), c.machine, c.session, "", c.quote, "notify_user", now); got.HeldReason != assistantwire.PushHeldDecisionGateQuoteUnverified {
			t.Errorf("%s: Classify = %+v, want held as unverified", name, got)
		}
	}
	allow, held, first := g.EvaluatePhoneNotify(t.Context(), "box", "chat", "", "", testCardPicked, now)
	if !allow || held != "" || first.ConsumeQuoteKey == "" {
		t.Fatalf("phone_notify: allow=%v held=%q %+v, want it to ring", allow, held, first)
	}
	if other := g.Classify(t.Context(), "box", "chat", "", "remind me when it is installed", "notify_user", now); other.ConsumeQuoteKey != first.ConsumeQuoteKey {
		t.Fatalf("another part of the answer is another request: %q and %q", first.ConsumeQuoteKey, other.ConsumeQuoteKey)
	}
	h.consume(first.ConsumeQuoteKey)
	if got := g.Classify(t.Context(), "box", "chat", "", "remind me when it is installed", "notify_user", now); got.HeldReason != assistantwire.PushHeldDecisionGateQuoteUsed {
		t.Fatalf("used answer: Classify = %+v, want held as used", got)
	}
}
