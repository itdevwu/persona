package db

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const owedTestHandoff = `{"recent":[{"role":"user","text":"what \"summary_due\" means"}],"partial":true,"summary_due":{"input":{"history":[{"role":"user","text":"a made-up question"}]}}}`

// owedSwitch is an activated switch whose handoff still owes its summary.
func owedSwitch(t *testing.T) *DB {
	t.Helper()
	d, _ := historyDB(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(d.AdoptConversation(ctx, "m", "chat", "first", "claude", "source-one"))
	must(d.BeginConversationSwitch(ctx, "m", "chat", ConversationSwitch{OperationID: "one", ExpectedEpoch: 1, SourceSegment: "first", Request: json.RawMessage(`{}`)}))
	must(d.PutConversationHandoff(ctx, "m", "chat", "one", json.RawMessage(owedTestHandoff)))
	must(d.PrepareConversationSegment(ctx, "m", "chat", "one", switchTestTarget("second", "target-chat", "source-two"), SegmentRoute{}, 10))
	must(d.ActivateConversationSegment(ctx, "m", "chat", "one", 1))
	return d
}

// send takes the conversation's next message through its delivery to outcome, and gives the handoff it carried.
func (d *DB) sendOwedTest(t *testing.T, id, operation, outcome string) string {
	t.Helper()
	ctx := t.Context()
	if err := d.EnqueueConversationInput(ctx, "m", "chat", id, 2, json.RawMessage(`{"text":"continue"}`)); err != nil {
		t.Fatal(err)
	}
	input, err := d.ClaimConversationInput(ctx, "m", "chat", 2)
	if err != nil || input == nil {
		t.Fatalf("claim: %+v %v", input, err)
	}
	carried, err := d.ConversationPendingHandoff(ctx, "m", "chat", "second")
	if operation != "" {
		carried, _, err = d.ConversationPreparation(ctx, "m", "chat", operation)
	}
	if err != nil {
		t.Fatal(err)
	}
	owed, err := d.OwedSummaries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if settled, err := d.SettleOwedSummary(ctx, "m", "chat", "one", func(json.RawMessage) (json.RawMessage, error) {
		t.Error("the handoff was changed while a message was on its way")
		return nil, nil
	}); err != nil || settled != (len(owed) == 0) {
		t.Fatalf("%s on its way: settled=%v with %d owed, %v", id, settled, len(owed), err)
	}
	if err := d.ResolveClaimedConversationDelivery(ctx, "m", "chat", 2, *input, operation, outcome); err != nil {
		t.Fatal(err)
	}
	return string(carried)
}

func writeOwed(t *testing.T, d *DB, summary string) (settled bool, was string) {
	t.Helper()
	settled, err := d.SettleOwedSummary(t.Context(), "m", "chat", "one", func(raw json.RawMessage) (json.RawMessage, error) {
		was = string(raw)
		if summary == "" {
			return nil, nil
		}
		return json.RawMessage(`{"late":true,"summary":"` + summary + `"}`), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return settled, was
}

func pendingOwed(t *testing.T, d *DB) string {
	t.Helper()
	rows, err := d.OwedSummaries(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if owed, err := d.SummaryOwed(t.Context(), "m", "chat", "one"); err != nil || owed != (len(rows) > 0) {
		t.Fatalf("owed=%v with %d listed, %v", owed, len(rows), err)
	}
	raw, err := d.ConversationPendingHandoff(t.Context(), "m", "chat", "second")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestALateSummaryGoesWithOneMessage(t *testing.T) {
	d := owedSwitch(t)
	if got := d.sendOwedTest(t, "first-message", "one", "accepted"); got != owedTestHandoff {
		t.Fatalf("the first message carried %s", got)
	}
	if got := pendingOwed(t, d); got != "" {
		t.Fatalf("with the summary still to be written the next message would carry %s", got)
	}
	if got := d.sendOwedTest(t, "waiting", "", "accepted"); got != "" {
		t.Fatalf("a message before the summary carried %s", got)
	}
	owed, err := d.OwedSummaries(t.Context())
	if err != nil || len(owed) != 1 || owed[0].OperationID != "one" || owed[0].CreatedAt.IsZero() || !strings.Contains(string(owed[0].Handoff), "a made-up question") || strings.Contains(string(owed[0].Handoff), "recent") {
		t.Fatalf("still to be written: %+v %v", owed, err)
	}
	if settled, was := writeOwed(t, d, "what was agreed"); !settled || !strings.Contains(was, `"late":true`) {
		t.Fatalf("settled=%v from %s", settled, was)
	}
	if got := d.sendOwedTest(t, "refused", "", "rejected"); !strings.Contains(got, "what was agreed") {
		t.Fatalf("the next message carried %q", got)
	}
	if got := d.sendOwedTest(t, "next", "", "accepted"); !strings.Contains(got, "what was agreed") {
		t.Fatalf("after a refusal the next message carried %q", got)
	}
	if got := pendingOwed(t, d); got != "" {
		t.Fatalf("a second copy waits: %s", got)
	}
	if settled, was := writeOwed(t, d, "again"); !settled || was != "" {
		t.Fatalf("nothing was owed: settled=%v from %s", settled, was)
	}
}

func TestASummaryThatFailedLeavesNothing(t *testing.T) {
	d := owedSwitch(t)
	d.sendOwedTest(t, "first-message", "one", "accepted")
	if settled, _ := writeOwed(t, d, ""); !settled || pendingOwed(t, d) != "" {
		t.Fatal("a failed summary left something for the next message")
	}
	if owed, err := d.OwedSummaries(t.Context()); err != nil || len(owed) != 0 {
		t.Fatalf("still to be written: %+v %v", owed, err)
	}
}

// An idle acceptance keeps the whole handoff: the first message still has all of it to carry.
func TestAnIdleAcceptanceKeepsWhatIsOwed(t *testing.T) {
	d := owedSwitch(t)
	if ok, err := d.AcceptIdleConversationSwitch(t.Context(), "m", "chat", "one", 1); err != nil || !ok {
		t.Fatalf("accept idle: %v %v", ok, err)
	}
	if got := d.sendOwedTest(t, "first-message", "", "accepted"); got != owedTestHandoff {
		t.Fatalf("the first message carried %s", got)
	}
	if settled, was := writeOwed(t, d, "what was agreed"); !settled || !strings.Contains(was, `"late":true`) || !strings.Contains(pendingOwed(t, d), "what was agreed") {
		t.Fatalf("settled=%v from %s", settled, was)
	}
}

func TestASummaryIsDroppedWithItsSwitch(t *testing.T) {
	t.Run("the switch is rejected", func(t *testing.T) {
		d := owedSwitch(t)
		d.sendOwedTest(t, "first-message", "one", "rejected")
		if settled, was := writeOwed(t, d, "late"); !settled || was != "" {
			t.Fatalf("settled=%v from %s", settled, was)
		}
	})
	t.Run("a later switch is accepted", func(t *testing.T) {
		d := owedSwitch(t)
		ctx := t.Context()
		d.sendOwedTest(t, "first-message", "one", "accepted")
		next := func(op string, epoch int64) {
			t.Helper()
			if err := errors.Join(
				d.BeginConversationSwitch(ctx, "m", "chat", ConversationSwitch{OperationID: op, ExpectedEpoch: epoch, SourceSegment: "second", Request: json.RawMessage(`{}`)}),
				d.PutConversationHandoff(ctx, "m", "chat", op, json.RawMessage(`{"summary":"of everything"}`)),
				d.PrepareConversationSegment(ctx, "m", "chat", op, switchTestTarget("third-"+op, "chat-"+op, "source-"+op), SegmentRoute{}, 20)); err != nil {
				t.Fatal(err)
			}
		}
		// One that is given up before it took over leaves the first switch's summary to come.
		next("two", 2)
		if ok, err := d.CancelConversationSwitch(ctx, "m", "chat", "two", 2, "made-up"); err != nil || !ok {
			t.Fatalf("cancel: %v %v", ok, err)
		}
		if owed, err := d.OwedSummaries(ctx); err != nil || len(owed) != 1 {
			t.Fatalf("after a cancelled switch: %+v %v", owed, err)
		}
		next("three", 2)
		if err := errors.Join(d.ActivateConversationSegment(ctx, "m", "chat", "three", 2), d.ResolveConversationSwitch(ctx, "m", "chat", "three", "accepted", "")); err != nil {
			t.Fatal(err)
		}
		if settled, was := writeOwed(t, d, "late"); !settled || was != "" {
			t.Fatalf("settled=%v from %s", settled, was)
		}
		if owed, err := d.OwedSummaries(ctx); err != nil || len(owed) != 0 {
			t.Fatalf("still to be written: %+v %v", owed, err)
		}
	})
}

// However a delivery in doubt is settled, its acceptance leaves what the summary still needs, and nothing is stored
// before that.
func TestASettledDoubtLeavesWhatIsOwed(t *testing.T) {
	for _, by := range []string{"a receipt", "a person"} {
		t.Run(by, func(t *testing.T) {
			d := owedSwitch(t)
			ctx := t.Context()
			d.sendOwedTest(t, "first-message", "one", "in_doubt")
			if settled, was := writeOwed(t, d, "too early"); settled || was != "" {
				t.Fatalf("stored while the first message is in doubt: settled=%v from %s", settled, was)
			}
			input, err := d.ConversationUnresolvedInput(ctx, "m", "chat")
			if err != nil || input == nil {
				t.Fatalf("unresolved: %+v %v", input, err)
			}
			if by == "a receipt" {
				err = d.ResolveConversationDelivery(ctx, "m", "chat", "first-message", 2, "one", "accepted")
			} else {
				err = d.ResolveConversationInputManually(ctx, "m", "chat", "human", ConversationInputResolution{RequestID: "r", ExpectedEpoch: 2, Input: *input, Action: "accepted", Reason: "made-up"})
			}
			if err != nil {
				t.Fatal(err)
			}
			if settled, was := writeOwed(t, d, "what was agreed"); !settled || !strings.Contains(was, `"late":true`) || !strings.Contains(pendingOwed(t, d), "what was agreed") {
				t.Fatalf("settled=%v from %s", settled, was)
			}
		})
	}
}

// A message of an earlier engine, settled after the conversation moved on, spends only the handoff it carried.
func TestAHistoricalReceiptSpendsOnlyItsOwnHandoff(t *testing.T) {
	d, _, input := historicalDeliveryFixture(t)
	ctx := t.Context()
	if _, err := d.pool.Exec(ctx, `UPDATE conversation_switches SET handoff=$1 WHERE operation_id IN ('op3','op4')`, []byte(owedTestHandoff)); err != nil {
		t.Fatal(err)
	}
	if err := d.ResolveHistoricalConversationDelivery(ctx, "root", "chat", 4, input, "accepted"); err != nil {
		t.Fatal(err)
	}
	for operation, late := range map[string]bool{"op3": true, "op4": false} {
		handoff, _, err := d.ConversationPreparation(ctx, "root", "chat", operation)
		if err != nil || !strings.Contains(string(handoff), `"summary_due"`) || strings.Contains(string(handoff), `"late"`) != late || strings.Contains(string(handoff), "recent") == late {
			t.Errorf("%s: %s %v", operation, handoff, err)
		}
	}
}

// A late summary says where to look a detail up, as the first message's handoff did.
func TestALateSummaryKeepsThePreviousSession(t *testing.T) {
	left := string(owedHandoff([]byte(`{"from_engine":"claude","native_session_id":"n1","transcript_path":"/example/t","from_model":"x","summary_due":{"input":{}}}`)))
	if !strings.Contains(left, `"native_session_id":"n1"`) || !strings.Contains(left, "/example/t") || !strings.Contains(left, `"from_engine":"claude"`) || strings.Contains(left, "from_model") {
		t.Fatal(left)
	}
}
