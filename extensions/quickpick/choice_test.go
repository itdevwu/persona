package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func choiceApp(t *testing.T, dir string) *app {
	t.Helper()
	st := receiptStore(t, dir, DefaultConfig(), time.Now)
	a := &app{store: st, executor: NewExecutor(st, nil, nil), now: time.Now}
	t.Cleanup(a.close)
	return a
}

func press(t *testing.T, a *app, locale, action string) *wire.ActionResult {
	t.Helper()
	res, err := a.actPage(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, Action: action}})
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	if res.View == nil {
		t.Fatalf("%s: no refreshed view", action)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	return res
}

func current(t *testing.T, st *Store, id ProposalID) Proposal {
	t.Helper()
	p, err := st.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRepeatedPressIsOneDecision(t *testing.T) {
	a := choiceApp(t, t.TempDir())
	p := receiptProposal(t, a.store)
	button := actApprove + choiceRef(p)
	first := press(t, a, "en", button)
	saved := current(t, a.store, p.ID)
	second := press(t, a, "en", button)
	if first.Toast != second.Toast || first.Toast == tr("en", txToastStale) {
		t.Fatalf("toasts: %q %q", first.Toast, second.Toast)
	}
	again := current(t, a.store, p.ID)
	if again.Status != StatusUndoWait || !again.UndoUntil.Equal(*saved.UndoUntil) || again.NextDecisionID != "" {
		t.Fatalf("repeat changed the card: %+v", again)
	}
	if _, stats, _, err := a.store.Deck(); err != nil || stats.ApprovedCount != 1 {
		t.Fatalf("stats: %+v %v", stats, err)
	}
}

// The second click of a double click lands on the card that took the first one's place.
func TestDoubleClickDoesNotChooseTheNextCard(t *testing.T) {
	for _, prefix := range []string{actApprove, actReject, actDefer} {
		for _, locale := range []string{"en", "zh-Hans", "ja"} {
			t.Run(prefix+locale, func(t *testing.T) {
				clock := newFakeClock(time.Now())
				st := receiptStore(t, t.TempDir(), DefaultConfig(), clock.Now)
				a := &app{store: st, executor: NewExecutor(st, nil, nil), now: clock.Now}
				t.Cleanup(a.close)
				var cards []Proposal
				for _, category := range []Category{CategoryFocus, CategoryCleanup} {
					p, err := st.AddProposal(sampleInput(category, "Card "+string(category), 90, nil))
					if err != nil {
						t.Fatal(err)
					}
					cards = append(cards, p)
				}
				first, next := cards[0], cards[1]

				press(t, a, locale, prefix+choiceRef(first))
				saved := current(t, st, first.ID)
				clock.Advance(extraTapWindow - time.Millisecond)
				if res := press(t, a, locale, prefix+choiceRef(next)); res.Toast != tr(langOf(locale), txToastExtraTap) {
					t.Fatalf("toast: %q", res.Toast)
				}
				if got := current(t, st, next.ID); got.Status != StatusPending || got.NextDecisionID != next.NextDecisionID {
					t.Fatalf("the extra click changed the next card: %+v", got)
				}
				if got := current(t, st, first.ID); got.Status != saved.Status || got.DecisionID != saved.DecisionID {
					t.Fatalf("the extra click changed the first card: %+v", got)
				}

				clock.Advance(time.Millisecond)
				if res := press(t, a, locale, prefix+choiceRef(next)); res.Toast == tr(langOf(locale), txToastExtraTap) {
					t.Fatal("a later choice was ignored")
				}
				if got := current(t, st, next.ID); got.Status == StatusPending {
					t.Fatalf("a later choice was not saved: %+v", got)
				}
			})
		}
	}
}

func TestOutdatedPressChangesNothing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *app, Proposal)
		want  ProposalStatus
	}{
		{"other device rejected", func(t *testing.T, a *app, p Proposal) { press(t, a, "en", actReject+choiceRef(p)) }, StatusRejected},
		{"other device deferred", func(t *testing.T, a *app, p Proposal) { press(t, a, "en", actDefer+choiceRef(p)) }, StatusDeferred},
		{"approved then undone", func(t *testing.T, a *app, p Proposal) {
			press(t, a, "en", actApprove+choiceRef(p))
			press(t, a, "en", actUndo+p.ID.String())
		}, StatusPending},
		{"rejected then requeued", func(t *testing.T, a *app, p Proposal) {
			press(t, a, "en", actReject+choiceRef(p))
			press(t, a, "en", actRequeue+p.ID.String())
		}, StatusPending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := choiceApp(t, t.TempDir())
			p := receiptProposal(t, a.store)
			tc.setup(t, a, p)
			before := current(t, a.store, p.ID)
			for _, locale := range []string{"en", "zh-Hans", "ja"} {
				res := press(t, a, locale, actApprove+choiceRef(p))
				if res.Toast != tr(langOf(locale), txToastStale) {
					t.Fatalf("%s toast: %q", locale, res.Toast)
				}
			}
			after := current(t, a.store, p.ID)
			if after.Status != tc.want || after.NextDecisionID != before.NextDecisionID || !after.UpdatedAt.Equal(before.UpdatedAt) {
				t.Fatalf("outdated press changed the card: %+v", after)
			}
		})
	}
}

// The outdated page never pressed its button, so its key was never used.
func TestReopenedCardAcceptsOnlyTheNewChoice(t *testing.T) {
	for name, reopen := range map[string]string{"undo": actUndo, "requeue": actRequeue} {
		t.Run(name, func(t *testing.T) {
			a := choiceApp(t, t.TempDir())
			p := receiptProposal(t, a.store)
			if _, err := a.executor.Decide(p.ID, DecisionReject, "own-key", ""); err != nil {
				t.Fatal(err)
			}
			press(t, a, "en", reopen+p.ID.String())
			if res := press(t, a, "en", actApprove+choiceRef(p)); res.Toast != tr("en", txToastStale) {
				t.Fatalf("outdated toast: %q", res.Toast)
			}
			open := current(t, a.store, p.ID)
			if open.Status != StatusPending {
				t.Fatalf("outdated press decided the card: %+v", open)
			}
			press(t, a, "en", actApprove+choiceRef(open))
			if got := current(t, a.store, p.ID); got.Status != StatusUndoWait {
				t.Fatalf("new choice: %+v", got)
			}
		})
	}
}

func TestRepeatAfterExpiryIsNotReportedAsSaved(t *testing.T) {
	clock := newFakeClock(time.Now())
	st := receiptStore(t, t.TempDir(), DefaultConfig(), clock.Now)
	a := &app{store: st, executor: NewExecutor(st, nil, nil), now: clock.Now}
	t.Cleanup(a.close)
	expires := clock.Now().Add(2 * time.Second)
	p, err := st.AddProposal(sampleInput(CategoryFocus, "Focus time", 90, &expires))
	if err != nil {
		t.Fatal(err)
	}
	button := actApprove + choiceRef(p)
	press(t, a, "en", button)
	clock.Advance(3 * time.Second)
	if res := press(t, a, "en", button); res.Toast != tr("en", txToastStale) {
		t.Fatalf("toast: %q", res.Toast)
	}
	if got := current(t, st, p.ID); got.Status != StatusExpired {
		t.Fatalf("card: %+v", got)
	}
}

func TestDeferredCardGetsNewChoice(t *testing.T) {
	a := choiceApp(t, t.TempDir())
	p := receiptProposal(t, a.store)
	if _, err := a.executor.Decide(p.ID, DecisionDefer, p.NextDecisionID, "after lunch"); err != nil {
		t.Fatal(err)
	}
	deferred := current(t, a.store, p.ID)
	if !deferred.NextDecisionID.issued() || deferred.NextDecisionID == p.NextDecisionID {
		t.Fatalf("deferred key: %q", deferred.NextDecisionID)
	}
	button := actApproveDefer + choiceRef(deferred)
	press(t, a, "en", button)
	if res := press(t, a, "en", button); res.Toast == tr("en", txToastStale) {
		t.Fatal("repeat must return the saved result")
	}
	if got := current(t, a.store, p.ID); got.Status != StatusUndoWait || got.Note != "after lunch" {
		t.Fatalf("approval: %+v", got)
	}
}

func TestButtonFromOlderVersionChangesNothing(t *testing.T) {
	a := choiceApp(t, t.TempDir())
	p := receiptProposal(t, a.store)
	for _, action := range []string{actApprove + p.ID.String(), actReject + p.ID.String() + ":own-key"} {
		if res := press(t, a, "en", action); res.Toast != tr("en", txToastStale) {
			t.Fatalf("toast: %q", res.Toast)
		}
	}
	if got := current(t, a.store, p.ID); got.Status != StatusPending || got.NextDecisionID != p.NextDecisionID {
		t.Fatalf("card changed: %+v", got)
	}
}

func TestIssuedChoiceSurvivesRestartAndUpgrade(t *testing.T) {
	dir := t.TempDir()
	st := receiptStore(t, dir, DefaultConfig(), time.Now)
	p := receiptProposal(t, st)
	if got := current(t, receiptStore(t, dir, DefaultConfig(), time.Now), p.ID); got.NextDecisionID != p.NextDecisionID {
		t.Fatalf("restart replaced the key: %q -> %q", p.NextDecisionID, got.NextDecisionID)
	}

	// An older version saves the card without the field.
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	removed := false
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		old := strings.Replace(string(raw), p.NextDecisionID.String(), "", 1)
		removed = removed || old != string(raw)
		if err := os.WriteFile(f, []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if !removed {
		t.Fatal("the key was not saved")
	}
	upgraded := current(t, receiptStore(t, dir, DefaultConfig(), time.Now), p.ID)
	if !upgraded.NextDecisionID.issued() {
		t.Fatal("upgrade did not issue a key")
	}
	if got := current(t, receiptStore(t, dir, DefaultConfig(), time.Now), p.ID); got.NextDecisionID != upgraded.NextDecisionID {
		t.Fatal("upgrade did not save the key")
	}
}

func TestFailedSaveKeepsTheOfferedChoice(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	st := receiptStore(t, dir, DefaultConfig(), time.Now)
	p := receiptProposal(t, st)
	moved := dir + ".moved"
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ApplyDecision(p.ID, DecisionDefer, p.NextDecisionID, ""); err == nil {
		t.Fatal("expected a save error")
	}
	if err := os.Rename(moved, dir); err != nil {
		t.Fatal(err)
	}
	if got := current(t, st, p.ID); got.Status != StatusPending || got.NextDecisionID != p.NextDecisionID {
		t.Fatalf("failed save changed the card: %+v", got)
	}
	if _, err := st.ApplyDecision(p.ID, DecisionDefer, p.NextDecisionID, ""); err != nil {
		t.Fatalf("retry: %v", err)
	}
}

func TestHTTPRefusesOutdatedChoice(t *testing.T) {
	a := choiceApp(t, t.TempDir())
	p := receiptProposal(t, a.store)
	decide := func(decision Decision, key DecisionID) *httptest.ResponseRecorder {
		body, err := json.Marshal(map[string]string{"decision": string(decision), "decision_id": key.String()})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/quickpick/proposals/"+p.ID.String()+"/decide", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		a.routes().ServeHTTP(w, req)
		return w
	}
	if w := decide(DecisionDefer, p.NextDecisionID); w.Code != http.StatusOK {
		t.Fatalf("defer: %d %s", w.Code, w.Body)
	}
	if w := decide(DecisionApprove, issueDecisionID()); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"stale_choice"`) {
		t.Fatalf("outdated: %d %s", w.Code, w.Body)
	}
	if w := decide(DecisionApprove, current(t, a.store, p.ID).NextDecisionID); w.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", w.Code, w.Body)
	}
	if code := mapErrorCode(ErrStaleChoice); code != "conflict" {
		t.Fatalf("connector code: %s", code)
	}
	if _, err := a.store.ApplyDecision(p.ID, DecisionReject, issueDecisionID(), ""); !errors.Is(err, ErrStaleChoice) {
		t.Fatalf("closed card: %v", err)
	}
}
