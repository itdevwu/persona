package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// scopeEnv is a real Hub and Manager whose conversations' turn was started by input.
func scopeEnv(t *testing.T, input proto.Item, seed func(*db.DB)) *cardAnswerEnv {
	t.Helper()
	node := grouptest.Inventory("m1", "conv-main", "conv-side")
	input.ID, input.Role, input.Kind, input.Text = "input", "user", proto.KindText, "Plan the launch"
	node.Items = []proto.Item{input}
	return newCardAnswerEnvOn(t, node, seed)
}

func turnBy(kind string) proto.Item { return proto.Item{Source: &proto.MessageSource{Kind: kind}} }

var typedByOwner = proto.Item{ClientMsgID: "phone-1"}

// dispatched records conv-side as started by conv-main.
func dispatched(t *testing.T) func(*db.DB) {
	return func(d *db.DB) {
		if err := d.PutCustody(context.Background(), db.CustodyRow{ChildMachine: "m1", ChildSession: "conv-side", ParentKind: db.CustodyParentConversation,
			ParentMachine: "m1", ParentSession: "conv-main", Origin: "todo", TodoID: "todo_custody"}); err != nil {
			t.Fatal(err)
		}
	}
}

// rung is how many notices the connected app got.
func (e *cardAnswerEnv) rung() (n int) {
	e.app.mu.Lock()
	defer e.app.mu.Unlock()
	for _, c := range e.app.notify {
		n += c
	}
	return n
}

// quiet fails when anything rings the app, or is counted as rung, for a while.
func (e *cardAnswerEnv) quiet() {
	e.t.Helper()
	for until := time.Now().Add(700 * time.Millisecond); time.Now().Before(until); time.Sleep(20 * time.Millisecond) { // sleep-ok: the window in which a push would come
		if rows := realLedgerRows(e.t, e.store); e.rung() != 0 || len(rows) != 0 {
			e.t.Fatalf("the app rang %d times, ledger %+v", e.rung(), rows)
		}
	}
}

// ringsOnce waits for one notice, counted under source alone.
func (e *cardAnswerEnv) ringsOnce(source string) {
	e.t.Helper()
	waitForConditionTimeout(e.t, "the owner's app to ring", 10*time.Second, func() bool { return e.rung() == 1 && len(realLedgerRows(e.t, e.store)) != 0 })
	if rows := realLedgerRows(e.t, e.store); len(rows) != 1 || rows[source].N != 1 {
		e.t.Fatalf("ledger %+v, want one %s", rows, source)
	}
}

// A question asked without saying whose decision it is, in a turn the owner started in their own chat, is theirs: the
// app rings once, counted as an owner decision, whether or not the call waits for the answer.
func TestUnclassifiedAskInTheOwnersTurnRings(t *testing.T) {
	for _, session := range []string{"conv-main", "conv-side"} {
		t.Run(session, func(t *testing.T) {
			e := scopeEnv(t, typedByOwner, nil)
			id := e.ask(session, nil)
			e.ringsOnce("decision_owner_knows")
			e.resolve(cardOwnerDeviceToken, id, `{"answers":{"`+cardQuestion+`":"`+cardPicked+`"}}`)
		})
	}
	t.Run("a waiting call", func(t *testing.T) {
		e := scopeEnv(t, typedByOwner, nil)
		got := make(chan string, 1)
		go func() {
			res := e.svc.Tool(context.Background(), assistant.ToolCall{Name: "ask_user", MachineID: "m1", SessionID: "conv-side",
				Arguments: json.RawMessage(`{"questions":[{"question":"` + cardQuestion + `","options":[{"label":"Yes"},{"label":"No"}]}]}`)})
			got <- fmt.Sprintf("%+v", res)
		}()
		e.ringsOnce("decision_owner_knows")
		recs, err := e.db.Interactions(context.Background(), "m1", "conv-side", 1)
		if err != nil || len(recs) != 1 {
			t.Fatalf("history: %v %v", recs, err)
		}
		e.resolve(cardOwnerDeviceToken, recs[0].Interaction.ID, `{"answers":{"`+cardQuestion+`":"Yes"}}`)
		select {
		case text := <-got:
			if !strings.Contains(text, "The user answered:") {
				t.Fatalf("got %s", text)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the call did not return with the answer")
		}
	})
}

// Anywhere else the same call stays internal and rings nothing, also when what started a dispatched conversation looks
// typed. The caller is told how it was read, and asking as it is told to reaches the owner.
func TestUnclassifiedAskElsewhereStaysQuietAndSaysSo(t *testing.T) {
	for _, tc := range []struct {
		name, session string
		input         proto.Item
		seed          func(*db.DB)
	}{
		{"supervision wake", "conv-main", turnBy(proto.SourceSupervision), nil},
		{"scheduled run", "conv-side", turnBy(proto.SourcePatrol), nil},
		{"another conversation", "conv-side", turnBy(proto.SourceConversation), nil},
		{"dispatched", "conv-side", typedByOwner, dispatched(t)},
		{"unknown sender", "conv-side", proto.Item{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := scopeEnv(t, tc.input, tc.seed)
			ask := map[string]any{"wait": false, "questions": []any{map[string]any{"question": cardQuestion, "options": []any{map[string]any{"label": "Yes"}, map[string]any{"label": "No"}}}}}
			text := e.tool(tc.session, "ask_user", ask)
			e.quiet()
			if !strings.Contains(text, "did not say whose decision") || !strings.Contains(text, "why_owner") {
				t.Fatalf("the caller was not told how its question was read: %s", text)
			}
			recs, err := e.db.Interactions(context.Background(), "m1", tc.session, 1)
			if err != nil || len(recs) != 1 {
				t.Fatalf("history: %v %v", recs, err)
			}
			if input := string(recs[0].Interaction.ToolInput); !strings.Contains(strings.ReplaceAll(input, " ", ""), `"decision_scope":"internal"`) {
				t.Fatalf("the card lost its internal scope: %s", input)
			}
			e.tool(tc.session, "ask_user_withdraw", map[string]any{"interaction_id": recs[0].Interaction.ID, "reason": "The owner decides"})
			ask["why_owner"] = "only_owner_knows"
			e.tool(tc.session, "ask_user", ask)
			e.ringsOnce("decision_owner_knows")
		})
	}
}

// A question marked internal stays internal in the owner's own turn too.
func TestInternalAskInTheOwnersTurnStaysQuiet(t *testing.T) {
	e := scopeEnv(t, typedByOwner, nil)
	e.ask("conv-side", map[string]any{"decision_scope": "internal"})
	e.quiet()
}

// A sign-in link is the owner's to open, so an internal question with one rings under that decision on every route, also
// from a dispatched conversation while Agents' cards come straight to the owner.
func TestSignInLinkQuestionCountsAsInPerson(t *testing.T) {
	for _, scope := range []string{"off", "all"} {
		t.Run(scope, func(t *testing.T) {
			e := scopeEnv(t, turnBy(proto.SourceConversation), func(d *db.DB) {
				dispatched(t)(d)
				if err := d.PutSetting(context.Background(), "assistant", map[string]any{"machine_id": "m1", "main": "conv-main", "timezone": "UTC", "agent_card_supervision": scope}); err != nil {
					t.Fatal(err)
				}
			})
			e.tool("conv-side", "ask_user", map[string]any{"decision_scope": "internal", "wait": false, "questions": []any{map[string]any{
				"question": "Open https://login.example.com/oauth/authorize?client=x and sign in", "options": []any{map[string]any{"label": "Done"}, map[string]any{"label": "Skip"}}}}})
			e.ringsOnce("owner_in_person")
		})
	}
}
