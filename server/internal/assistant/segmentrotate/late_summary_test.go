package segmentrotate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// owedStore keeps one conversation's handoff as the database does.
type owedStore struct {
	mu      sync.Mutex
	owed    []db.OwedSummary
	sending bool
	busy    int   // how many more times the store answers with an error
	readErr error // OwedSummaries fails once with it
	lookErr error // SummaryOwed fails with it
	tries   int
}

func (s *owedStore) handoff() json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.owed[0].Handoff
}

func (s *owedStore) set(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
}

func (s *owedStore) SettleOwedSummary(_ context.Context, _, _, operation string, edit func(json.RawMessage) (json.RawMessage, error)) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tries++
	if s.busy > 0 {
		s.busy--
		return false, errors.New("made-up conflict")
	}
	i := slices.IndexFunc(s.owed, func(o db.OwedSummary) bool { return o.OperationID == operation })
	if i < 0 || !strings.Contains(string(s.owed[i].Handoff), `"summary_due"`) {
		return true, nil
	}
	if s.sending {
		return false, nil
	}
	next, err := edit(s.owed[i].Handoff)
	s.owed[i].Handoff = next
	return err == nil, err
}

func (s *owedStore) SummaryOwed(_ context.Context, _, _, operation string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lookErr == nil && slices.ContainsFunc(s.owed, func(o db.OwedSummary) bool {
		return o.OperationID == operation && strings.Contains(string(o.Handoff), `"summary_due"`)
	}), s.lookErr
}

func (s *owedStore) OwedSummaries(context.Context) ([]db.OwedSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.readErr
	s.readErr = nil
	return slices.Clone(s.owed), err
}

// lateRig is a switch of a long conversation whose summary the model takes some time to write.
type lateRig struct {
	store   *owedStore
	book    LateSummaries
	run     LateSummaryRun
	calls   int
	settled []string
	logged  []string
}

func newLateRig(t *testing.T, takes time.Duration, answer string, err error) *lateRig {
	t.Helper()
	draft := prompts.SegmentHandoff{FromLauncher: "old"}
	items := []proto.Item{carryText(1, "user", strings.Repeat("a long made-up question ", 2000)), carryText(2, "assistant", "a made-up answer")}
	source, due := NewHistory(items, true, false, "").Carry(&draft, 0)
	if due == nil || source != proto.HandoffSummaryNone || draft.Summary != "" || draft.Partial {
		t.Fatalf("a long conversation: %s %+v %+v", source, due, draft)
	}
	owed, missing := due.Without("one", draft.Partial)
	if !missing {
		t.Fatal("a handoff without its summary does not say so")
	}
	raw, err2 := json.Marshal(map[string]any{"summary_due": owed, "partial": missing, "recent": []prompts.HandoffTurn{{Role: "user", Text: "the last question"}}})
	if err2 != nil {
		t.Fatal(err2)
	}
	r := &lateRig{store: &owedStore{owed: []db.OwedSummary{{MachineID: "server", SessionID: "chat", OperationID: "one", CreatedAt: time.Now(), Handoff: raw}}}}
	r.run = NewLateSummaryRun(r.store, time.Minute,
		func(ctx context.Context, input string) (assistantwire.ModelCompleteResult, error) {
			r.store.set(func() { r.calls++ })
			if !strings.Contains(input, "a long made-up question") || !strings.Contains(input, `"launcher":"old"`) {
				t.Errorf("the model was asked about: %.200s", input)
			}
			select {
			case <-time.After(takes):
				return assistantwire.ModelCompleteResult{Text: answer}, err
			case <-ctx.Done():
				return assistantwire.ModelCompleteResult{}, ctx.Err()
			}
		},
		func(_ context.Context, o db.OwedSummary, summary string, source proto.HandoffSummarySource, fallback string) {
			r.store.set(func() { r.settled = append(r.settled, o.OperationID+" "+string(source)+" "+summary+fallback) })
		}, func(format string, args ...any) {
			r.store.set(func() { r.logged = append(r.logged, fmt.Sprintf(format, args...)) })
		})
	return r
}

func (r *lateRig) start(ctx context.Context) { r.book.Start(ctx, r.run, r.store.owed[0]) }

// elapse lets d of the test's own time pass and what it set off finish.
func elapse(d time.Duration) {
	<-time.After(d)
	synctest.Wait()
}

// wait is how long the first message is held back.
func (r *lateRig) wait(ctx context.Context) time.Duration {
	began := time.Now()
	if _, err := r.book.Wait(ctx, NewRef("server", "chat"), func() (json.RawMessage, error) { return r.store.handoff(), nil }); err != nil {
		panic(err)
	}
	return time.Since(began)
}

func fieldsOf(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return out
}

func TestASummaryInTimeIsPartOfTheHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLateRig(t, 3*time.Second, "what was agreed", nil)
		r.start(t.Context())
		if took := r.wait(t.Context()); took != 3*time.Second {
			t.Fatalf("the first message waited %s for a summary that took 3 s", took)
		}
		got := fieldsOf(t, r.store.handoff())
		if got["summary"] != "what was agreed" || got["summary_source"] != "model" || got["partial"] != false || got["summary_due"] != nil || got["summary_fallback"] != nil || got["recent"] == nil {
			t.Fatalf("handoff: %+v", got)
		}
		if took := r.wait(t.Context()); took != 0 || r.calls != 1 || !slices.Equal(r.settled, []string{"one model what was agreed"}) {
			t.Fatalf("a later message waited %s; %d calls; %q", took, r.calls, r.settled)
		}
	})
}

func TestTheFirstMessageDoesNotWaitForALateSummary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLateRig(t, 20*time.Second, "what was agreed", nil)
		r.store.owed[0].CreatedAt = time.Now().Add(-3 * time.Second) // the switch itself took a while
		r.start(t.Context())
		if took := r.wait(t.Context()); took != FirstMessageWait-3*time.Second {
			t.Fatalf("the first message waited %s", took)
		}
		if fieldsOf(t, r.store.handoff())["summary_due"] == nil {
			t.Fatal("what the summary is written from is gone")
		}
		if took := r.wait(t.Context()); took != 0 {
			t.Fatalf("past the limit a message still waited %s", took)
		}
		due := fieldsOf(t, r.store.handoff())["summary_due"]
		left, _ := json.Marshal(map[string]any{"summary_due": due, "late": true})
		// The message is on its way for a while when the summary is ready.
		r.store.set(func() { r.store.owed[0].Handoff, r.store.sending, r.store.busy = left, true, 2 })
		elapse(90 * time.Second)
		if fieldsOf(t, r.store.handoff())["summary"] != nil || len(r.settled) != 0 {
			t.Fatal("the summary went in while a message was on its way")
		}
		r.store.set(func() { r.store.sending = false })
		elapse(11 * time.Second)
		got := fieldsOf(t, r.store.handoff())
		if got["summary"] != "what was agreed" || got["late"] != true || got["summary_due"] != nil || got["partial"] != false {
			t.Fatalf("handoff for the next message: %+v", got)
		}
		if r.calls != 1 || len(r.settled) != 1 || r.store.tries > 20 || len(r.logged) != 1 || !strings.Contains(r.logged[0], "made-up conflict") {
			t.Fatalf("%d calls, settled %q, %d tries, logged %q", r.calls, r.settled, r.store.tries, r.logged)
		}
	})
}

func TestAFailedSummaryLeavesWhatTheHandoffHad(t *testing.T) {
	for _, late := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			r := newLateRig(t, time.Second, "", &rpc.Error{Code: assistantwire.CodeModelPaused})
			if late {
				r.store.owed[0].Handoff, _ = json.Marshal(map[string]any{"summary_due": fieldsOf(t, r.store.handoff())["summary_due"], "late": true})
			}
			r.start(t.Context())
			if took := r.wait(t.Context()); took != time.Second {
				t.Fatalf("waited %s for a model that said no after 1 s", took)
			}
			if late {
				if got := r.store.handoff(); got != nil {
					t.Fatalf("left for the next message: %s", got)
				}
				return
			}
			got := fieldsOf(t, r.store.handoff())
			if got["summary_due"] != nil || got["summary"] != nil || got["partial"] != true || got["recent"] == nil || got["summary_source"] != "none" || !strings.Contains(got["summary_fallback"].(string), "paused") {
				t.Fatalf("handoff: %+v", got)
			}
		})
	}
}

func TestARestartWritesTheSummaryAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLateRig(t, 5*time.Second, "what was agreed", nil)
		service, stop := context.WithCancel(t.Context())
		r.start(service)
		elapse(time.Second)
		stop()
		synctest.Wait()
		if fieldsOf(t, r.store.handoff())["summary_due"] == nil || len(r.settled) != 0 {
			t.Fatalf("a stopped service settled the summary: %q", r.settled)
		}
		r.book = LateSummaries{}
		r.store.readErr = errors.New("made-up database error")
		if err := r.book.Recover(t.Context(), r.run); err == nil {
			t.Fatal("a failed read was taken for nothing owed")
		}
		for range 3 { // every sweep asks
			if err := r.book.Recover(t.Context(), r.run); err != nil {
				t.Fatal(err)
			}
		}
		if took := r.wait(t.Context()); took != 5*time.Second {
			t.Fatalf("after the restart the first message waited %s", took)
		}
		if got := fieldsOf(t, r.store.handoff()); got["summary"] != "what was agreed" || r.calls != 2 {
			t.Fatalf("%d calls; handoff: %+v", r.calls, got)
		}
	})
}

// Many conversations can be switched together: their summaries are written a few at a time, and none is held longer.
func TestSummariesAreWrittenAFewAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLateRig(t, 0, "", nil)
		handoff := r.store.handoff()
		var mu sync.Mutex
		running, most := 0, 0
		r.run.write = func(context.Context, string) (assistantwire.ModelCompleteResult, error) {
			mu.Lock()
			running++
			most = max(most, running)
			mu.Unlock()
			<-time.After(20 * time.Second)
			mu.Lock()
			running--
			mu.Unlock()
			return assistantwire.ModelCompleteResult{Text: "ok"}, nil
		}
		r.store.owed = nil
		for _, id := range []string{"a", "b", "c", "d", "e", "f"} {
			r.store.owed = append(r.store.owed, db.OwedSummary{MachineID: "server", SessionID: id, OperationID: id, CreatedAt: time.Now(), Handoff: handoff})
		}
		for _, o := range r.store.owed {
			r.book.Start(t.Context(), r.run, o)
		}
		began := time.Now()
		if waited, err := r.book.Wait(t.Context(), NewRef("server", "f"), func() (json.RawMessage, error) { return handoff, nil }); err != nil || !waited {
			t.Fatalf("waited=%v %v", waited, err)
		}
		if took := time.Since(began); took != FirstMessageWait {
			t.Fatalf("the last conversation's message waited %s", took)
		}
		elapse(time.Minute)
		if most != lateSummaryCalls || len(r.settled) != 6 {
			t.Fatalf("%d at once, %d of 6 settled", most, len(r.settled))
		}
	})
}

// What is kept for the summary fits a stored handoff, with room for a lead's policy: the oldest turns are left out, one
// at a time. A handoff that is too big without any keeps its earlier summary.
func TestWhatASummaryIsWrittenFromCanBeStored(t *testing.T) {
	stored := func(previous string, turns ...prompts.HandoffTurn) (map[string]any, *SummaryDue) {
		t.Helper()
		due, missing := newSummaryDue(previous+"\x00", "", "", turns).Without("one", false)
		raw, err := json.Marshal(map[string]any{"summary": previous, "summary_due": due, "partial": missing})
		if err != nil {
			t.Fatal(err)
		}
		fit, err := FitStored(raw)
		if err != nil || len(fit) > 262144-40000 || strings.Contains(string(fit), `\u0000`) {
			t.Fatalf("%d bytes, %v", len(fit), err)
		}
		kept, _ := summaryOwed(fit)
		return fieldsOf(t, fit), kept
	}
	turn := func(n int, text string) prompts.HandoffTurn {
		return prompts.HandoffTurn{Role: "assistant", Text: fmt.Sprint(n, strings.Repeat(text, 1500))}
	}
	var turns []prompts.HandoffTurn
	for n := range 40 {
		turns = append(turns, turn(n, "\x01<"))
	}
	turns[0].Text += "\x00" // the store's JSON cannot hold it
	if _, due := stored("short", turns[:5]...); due == nil || due.partial || len(due.input.History) != 5 || due.id != "one" {
		t.Fatalf("one that fits was cut: %+v", due)
	}
	_, due := stored("short", turns...)
	if due == nil || !due.partial || len(due.input.History) < 10 || len(due.input.History) > 39 || !strings.HasPrefix(due.input.History[len(due.input.History)-1].Text, "39") {
		t.Fatalf("kept %d turns", len(due.input.History))
	}
	if size := len(turns[0].Text) * 6; (len(due.input.History)+2)*size < storedHandoffMaxBytes {
		t.Errorf("only %d turns of about %d bytes were kept", len(due.input.History), size)
	}
	big := strings.Repeat("<", SummaryMaxBytes) // it is in what the new one is written from as well
	if got, due := stored(big, turns...); due != nil || got["summary"] != big || got["summary_source"] != "previous" || got["partial"] != true || got["summary_fallback"] == nil {
		t.Fatalf("one that is too big by itself: due=%v source=%v fallback=%v", due != nil, got["summary_source"], got["summary_fallback"])
	}
}

// Whether history is missing even from the summary is told with it, wherever that was found out.
func TestASummaryOfPartOfTheHistorySaysSo(t *testing.T) {
	for name, due := range map[string]*SummaryDue{
		"known from the page":  func() *SummaryDue { d, _ := newSummaryDue("", "", "", nil).Without("one", true); return d }(),
		"left out to store it": {id: "one", partial: true},
	} {
		raw, err := json.Marshal(due)
		if err != nil {
			t.Fatal(err)
		}
		var back SummaryDue
		if err := json.Unmarshal(raw, &back); err != nil || back.id != "one" {
			t.Fatalf("%s: %+v %v", name, back, err)
		}
		var draft prompts.SegmentHandoff
		if _, _, err := back.Write(t.Context(), &draft, time.Minute, func(context.Context, string) (assistantwire.ModelCompleteResult, error) {
			return assistantwire.ModelCompleteResult{Text: "ok"}, nil
		}); err != nil || !draft.Partial || draft.Summary != "ok" {
			t.Errorf("%s: %+v %v", name, draft, err)
		}
	}
}

// A message waits only for the summary its own handoff owes: not for one of a switch that was turned down, or of a chat
// that was cleared since.
func TestAMessageWaitsOnlyForItsOwnSummary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLateRig(t, 5*time.Second, "what was agreed", nil)
		r.start(t.Context())
		ref := NewRef("server", "chat")
		for name, handoff := range map[string]string{"none": ``, "a clear": `{"clear":true}`, "another switch": `{"summary_due":{"id":"zero","input":{"history":[{"role":"user","text":"x"}]}}}`} {
			if waited, err := r.book.Wait(t.Context(), ref, func() (json.RawMessage, error) { return json.RawMessage(handoff), nil }); err != nil || waited {
				t.Errorf("%s: waited=%v %v", name, waited, err)
			}
		}
		if _, err := r.book.Wait(t.Context(), ref, func() (json.RawMessage, error) { return nil, errors.New("made-up") }); err == nil {
			t.Error("a handoff that cannot be read is taken for one that owes nothing")
		}
		if waited, err := r.book.Wait(t.Context(), NewRef("server", "other"), func() (json.RawMessage, error) { panic("read for a conversation with nothing to come") }); err != nil || waited {
			t.Errorf("another conversation: waited=%v %v", waited, err)
		}
		elapse(10 * time.Second)
	})
}

// A pass that finds the handoff again starts nothing twice, and one whose first write was in doubt still gets a summary.
func TestASummaryIsStartedOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLateRig(t, 3*time.Second, "what was agreed", nil)
		for range 3 {
			r.start(t.Context())
			elapse(time.Second)
		}
		if elapse(time.Second); r.calls != 1 || len(r.settled) != 1 {
			t.Fatalf("%d calls, settled %q", r.calls, r.settled)
		}
	})
}

// A summary nothing owes any more is given up soon, whether it is being written or waits for its place, and is not told
// as carried. One that is stored just as it stops being owed is not either.
func TestASummaryNobodyNeedsAnyMoreIsGivenUp(t *testing.T) {
	for name, tc := range map[string]struct{ takes, goes time.Duration }{
		"while it is written": {30 * time.Second, 5 * time.Second}, "as it is stored": {3500 * time.Millisecond, 3 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newLateRig(t, tc.takes, "what was agreed", nil)
				r.start(t.Context())
				elapse(tc.goes)
				r.store.set(func() { r.store.owed[0].Handoff = nil })
				elapse(owedCheckEvery)
				if !slices.Equal(r.settled, []string{"one none " + movedOn}) || len(r.book.jobs) != 0 || len(r.book.slots) != 0 {
					t.Fatalf("settled %q, %d jobs, %d slots", r.settled, len(r.book.jobs), len(r.book.slots))
				}
			})
		})
	}
	t.Run("while it waits for its place", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newLateRig(t, 10*time.Second, "what was agreed", nil)
			handoff := r.store.handoff()
			r.store.owed = nil
			for n := range lateSummaryCalls + 1 {
				id := fmt.Sprint("chat", n)
				r.store.owed = append(r.store.owed, db.OwedSummary{MachineID: "server", SessionID: id, OperationID: id, CreatedAt: time.Now(), Handoff: handoff})
			}
			for _, o := range r.store.owed {
				r.book.Start(t.Context(), r.run, o)
				synctest.Wait()
			}
			r.store.set(func() { r.store.owed[lateSummaryCalls].Handoff = nil })
			if elapse(11 * time.Second); r.calls != lateSummaryCalls || !slices.Contains(r.settled, fmt.Sprint("chat", lateSummaryCalls, " none ", movedOn)) {
				t.Fatalf("settled %q after %d calls", r.settled, r.calls)
			}
		})
	})
}

// A pass that read the handoff just before its summary went in asks for no second one.
func TestAStaleHandoffStartsNoSecondSummary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLateRig(t, time.Second, "what was agreed", nil)
		stale := r.store.owed[0]
		r.start(t.Context())
		elapse(3 * time.Second)
		r.book.Start(t.Context(), r.run, stale)
		if elapse(5 * time.Second); r.calls != 1 || !slices.Equal(r.settled, []string{"one model what was agreed", "one none " + movedOn}) {
			t.Fatalf("%d calls, settled %q", r.calls, r.settled)
		}
	})
}

// A store that does not answer for a while is no reason to give a summary up, nor to stop looking.
func TestAFailedLookupGivesNothingUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLateRig(t, 30*time.Second, "what was agreed", nil)
		r.store.lookErr = errors.New("made-up database error")
		r.start(t.Context())
		elapse(5 * time.Second)
		r.store.set(func() { r.store.lookErr, r.store.owed[0].Handoff = nil, nil })
		if elapse(owedCheckEvery); !slices.Equal(r.settled, []string{"one none " + movedOn}) {
			t.Fatalf("settled %q", r.settled)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		r := newLateRig(t, 9*time.Second, "what was agreed", nil)
		r.store.lookErr = errors.New("made-up database error")
		r.start(t.Context())
		if elapse(10 * time.Second); r.calls != 1 || !slices.Equal(r.settled, []string{"one model what was agreed"}) {
			t.Fatalf("%d calls, settled %q", r.calls, r.settled)
		}
	})
}

// The message goes as soon as the summary is stored, not after what is noted about it.
func TestTheMessageDoesNotWaitForTheNotes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLateRig(t, 3*time.Second, "what was agreed", nil)
		r.run.settled = func(context.Context, db.OwedSummary, string, proto.HandoffSummarySource, string) {
			<-time.After(4 * time.Second)
		}
		r.start(t.Context())
		if took := r.wait(t.Context()); took != 3*time.Second {
			t.Fatalf("waited %s", took)
		}
		elapse(5 * time.Second)
	})
}

// After a restart with two summaries owed, each conversation's newest is the one its message waits for.
func TestTwoOwedSummariesAreBothTakenUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLateRig(t, 3*time.Second, "what was agreed", nil)
		older := r.store.owed[0]
		older.OperationID, older.CreatedAt = "zero", older.CreatedAt.Add(-time.Hour)
		older.Handoff = json.RawMessage(strings.Replace(string(older.Handoff), `"id":"one"`, `"id":"zero"`, 1))
		r.store.owed = append(r.store.owed, older)
		if err := r.book.Recover(t.Context(), r.run); err != nil {
			t.Fatal(err)
		}
		if took := r.wait(t.Context()); took != 3*time.Second {
			t.Fatalf("waited %s", took)
		}
		if elapse(time.Second); r.calls != 2 || len(r.settled) != 2 {
			t.Fatalf("%d calls, settled %q", r.calls, r.settled)
		}
	})
}

// While summaries wait for messages on their way, others are still written.
func TestAWaitingSummaryTakesNoPlaceOfAnother(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLateRig(t, time.Second, "what was agreed", nil)
		handoff := r.store.handoff()
		r.store.owed, r.store.sending = nil, true
		for n := range lateSummaryCalls + 1 {
			id := fmt.Sprint("chat", n)
			r.store.owed = append(r.store.owed, db.OwedSummary{MachineID: "server", SessionID: id, OperationID: id, CreatedAt: time.Now(), Handoff: handoff})
		}
		for _, o := range r.store.owed {
			r.book.Start(t.Context(), r.run, o)
		}
		if elapse(3 * time.Second); r.calls != lateSummaryCalls+1 {
			t.Errorf("%d of %d summaries were asked for", r.calls, lateSummaryCalls+1)
		}
		r.store.set(func() { r.store.sending = false })
		elapse(time.Minute)
	})
}

// A switch of a conversation that has had no message yet hands on the handoff of the one before, what is owed with it.
// The message then waits for the later switch's summary, by that one's clock.
func TestAForwardedHandoffIsWaitedForByTheLaterSwitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLateRig(t, 20*time.Second, "what was agreed", nil)
		r.start(t.Context())
		elapse(6 * time.Second)
		later := r.store.owed[0]
		later.OperationID, later.CreatedAt = "two", time.Now()
		r.store.set(func() { r.store.owed = append(r.store.owed, later) })
		r.book.Start(t.Context(), r.run, later)
		if took := r.wait(t.Context()); took != FirstMessageWait {
			t.Fatalf("waited %s", took)
		}
		elapse(time.Minute)
	})
}

func TestASlashCommandGoesWithoutALateSummary(t *testing.T) {
	late, whole := json.RawMessage(`{"late":true,"summary":"x"}`), json.RawMessage(`{"summary":"x"}`)
	if !HoldsBack(late, " /compact") || HoldsBack(late, "compact /it") || HoldsBack(whole, "/compact") || HoldsBack(nil, "/compact") {
		t.Fatal("which message goes without the summary")
	}
}

func TestALateSummarySaysThatItIsLate(t *testing.T) {
	for language, note := range map[string]string{"en": "It was not ready for the first message here.", "zh-Hans": "第一条消息来的时候还没写好", "ja": "まだできていませんでした"} {
		h := prompts.SegmentHandoff{Language: language, Summary: "what was agreed", Text: "next message", Late: true}
		late := RenderSegment(h)
		h.Late = false
		if first := RenderSegment(h); !strings.Contains(late, note) || strings.Contains(first, note) {
			t.Errorf("%s: late %q, first %q", language, late, first)
		}
		if !strings.Contains(late, "\n> what was agreed\n") || !strings.HasSuffix(late, "\nnext message") || strings.Count(late, "<persona-context") != 1 {
			t.Errorf("%s: %q", language, late)
		}
	}
}
