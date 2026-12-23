package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	cardOwnerDeviceToken  = "jb_card_answer_owner_device_token_01"
	cardScopedDeviceToken = "jb_card_answer_scoped_device_token_1"
	cardQuestion          = "Install the update tonight?"
	cardPicked            = "Yes, and remind me when it is installed"
	cardPickedDetail      = "Tell you about every later failure as well"
	cardUnpicked          = "No, but remind me about it next week"
)

// cardAnswerEnv is a real Hub with the owner's paired device, and a real Manager on Postgres.
type cardAnswerEnv struct {
	t     *testing.T
	hub   *realHubProc
	app   *realApp
	svc   *assistant.Service
	db    *db.DB
	store assistant.Store
}

func newCardAnswerEnv(t *testing.T, conversations ...string) *cardAnswerEnv {
	t.Helper()
	return newCardAnswerEnvOn(t, grouptest.Inventory("m1", conversations...), nil)
}

// newCardAnswerEnvOn is newCardAnswerEnv with the computer node, and what seed writes before the Manager starts.
func newCardAnswerEnvOn(t *testing.T, node *grouptest.Node, seed func(*db.DB)) *cardAnswerEnv {
	t.Helper()
	baseDSN := requireRealPostgres(t)
	hubProc := newRealHubProc(t, baseDSN, []map[string]any{{"id": "m1", "name": "m1", "kind": "link"}}, func(ctx context.Context, d *db.DB) {
		seedRealBusIdentity(ctx, d, realManagerID, realManagerToken)
		for _, dev := range []struct {
			token string
			row   db.DeviceToken
		}{
			{cardOwnerDeviceToken, db.DeviceToken{ID: "dev_owner_phone", Name: "Phone", Kind: "ios", Role: "full"}},
			{cardScopedDeviceToken, db.DeviceToken{ID: "dev_integration", Name: "Integration", Kind: "integration", Role: "scoped", Scopes: []string{"agents.read", "agents.control"}}},
		} {
			dev.row.CreatedAt = time.Now()
			if err := d.CreateDeviceToken(ctx, dev.row, hashRealToken(dev.token)); err != nil {
				panic(err)
			}
		}
	})
	managerDB, err := db.Open(context.Background(), ownRealDatabase(t, baseDSN), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(managerDB.Close)
	realManagerSettings(t, managerDB)
	if seed != nil {
		seed(managerDB)
	}
	store := repositorystore.New(managerDB)
	hubProc.start()
	app := dialRealApp(t, hubProc.url, realOwnerToken)
	// The Manager has its computers, as in production: cards are recorded, routed and answered by its fleet.
	fleet, logs := node.Fleet(), &capturedLog{}
	bh := assistant.NewBusHub(assistant.BusOptions{ID: realManagerID, Hub: hubProc.url, Token: realManagerToken, Logf: logs.Logf,
		Backoff: 20 * time.Millisecond, Outbox: store, Devices: fleet})
	svc := assistant.New(assistant.Options{ID: realManagerID, Hub: bh, Store: func() assistant.Store { return store }, Logf: logs.Logf, Devices: fleet})
	runCtx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = bh.Serve(runCtx, svc) }()
	t.Cleanup(func() { stop(); <-done })
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := bh.WaitConnected(ctx); err != nil {
		t.Fatalf("manager did not connect: %v", err)
	}
	return &cardAnswerEnv{t: t, hub: hubProc, app: app, svc: svc, db: managerDB, store: store}
}

// tool calls an assistant tool as conversation session does.
func (e *cardAnswerEnv) tool(session, name string, args map[string]any) string {
	e.t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		e.t.Fatal(err)
	}
	res := e.svc.Tool(context.Background(), assistant.ToolCall{Name: name, Arguments: raw, MachineID: "m1", SessionID: session})
	text, err := json.Marshal(res)
	if err != nil || res.IsError {
		e.t.Fatalf("%s: %s %v", name, text, err)
	}
	return string(text)
}

// ask puts an ask_user card out from session without waiting, and gives its id once the apps can answer it.
func (e *cardAnswerEnv) ask(session string, rights map[string]any) string {
	e.t.Helper()
	args := map[string]any{"wait": false, "questions": []any{map[string]any{"question": cardQuestion, "options": []any{
		map[string]any{"label": cardPicked, "description": cardPickedDetail}, map[string]any{"label": cardUnpicked}}}}}
	for k, v := range rights {
		args[k] = v
	}
	e.tool(session, "ask_user", args)
	id := ""
	waitForConditionTimeout(e.t, "the card in the history", 10*time.Second, func() bool {
		recs, err := e.db.Interactions(context.Background(), "m1", session, 10)
		if err != nil || len(recs) == 0 || recs[0].Status != "pending" {
			return false
		}
		id = recs[0].Interaction.ID
		return true
	})
	return id
}

// resolve answers card id through the hub's route with token, as an app does, and waits for the record of it.
func (e *cardAnswerEnv) resolve(token, id, body string) {
	e.t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.hub.url+"/api/v1/interactions/"+id+"/resolve", strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Persona-Client-Protocol", "2")
	req.Header.Set("X-Persona-Min-Hub-Protocol", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	if text, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusOK {
		e.t.Fatalf("resolve: %d %s", resp.StatusCode, text)
	}
	e.ended(id)
}

func (e *cardAnswerEnv) ended(id string) {
	e.t.Helper()
	waitForConditionTimeout(e.t, "the card's outcome in the history", 10*time.Second, func() bool {
		rec, err := e.db.InteractionRecord(context.Background(), id)
		return err == nil && rec != nil && rec.Status != "pending"
	})
}

// notify is session's notify_user quoting quote: whether it rang the app, and what the conversation was told.
func (e *cardAnswerEnv) notify(session, title, quote string) (rang bool, answer string) {
	e.t.Helper()
	before := realLedgerRows(e.t, e.store)
	answer = e.tool(session, "notify_user", map[string]any{"title": title, "body": "It is done", "owner_quote": quote})
	after := realLedgerRows(e.t, e.store)
	if after["notify_user"].N != before["notify_user"].N {
		e.t.Fatalf("%s: a notice rang under category 0: %+v", title, after)
	}
	if after["notify_owner_asked"].N == before["notify_owner_asked"].N {
		assertRealAppNotificationStays(e.t, "held notice", e.app, title, 0, 200*time.Millisecond)
		return false, answer
	}
	waitForConditionTimeout(e.t, "the notice on the app", 10*time.Second, func() bool { return e.app.count(title) == 1 })
	return true, answer
}

func (e *cardAnswerEnv) held(session, title, quote, reason string) {
	e.t.Helper()
	rang, answer := e.notify(session, title, quote)
	if want := i18n.T(i18n.ZhHans, "assistant-notify.decision_gate_"+reason); rang || !strings.Contains(answer, want) {
		e.t.Fatalf("%s: rang=%v answer=%s, want held: %s", title, rang, answer, want)
	}
}

// What the owner picked on this conversation's ask_user card authorizes one notice, as a message they typed does; the
// asker's own words on the card, a used answer and another conversation do not.
func TestOwnerCardAnswerRingsOneNotice(t *testing.T) {
	const session = "conv-side"
	e := newCardAnswerEnv(t, "conv-main", session, "conv-other")
	id := e.ask(session, map[string]any{"why_owner": "only_owner_knows"})
	e.held(session, "Before the answer", "remind me when it is installed", "quote_unverified")
	e.resolve(cardOwnerDeviceToken, id, `{"answers":{"`+cardQuestion+`":"`+cardPicked+`"}}`)
	for title, quote := range map[string]string{
		"The question": cardQuestion, "Its description": cardPickedDetail, "The other option": cardUnpicked, "Too short": "Yes",
	} {
		e.held(session, title, quote, "quote_unverified")
	}
	e.held("conv-other", "Another conversation", cardPicked, "quote_unverified")
	if rang, answer := e.notify(session, "Installed", "remind me  when\nit is installed"); !rang {
		t.Fatalf("the owner's own answer did not ring: %s", answer)
	}
	e.held(session, "Installed again", cardPicked, "quote_used")
	if got := realLedgerRows(t, e.store)["notify_owner_asked"]; got.N != 1 || got.Category != 7 {
		t.Fatalf("ledger = %+v, want one owner-asked notice", got)
	}
}

// A card someone else answered, or nobody did, authorizes nothing, though the words are the same.
func TestCardAnswerNotTheOwnersNeverRings(t *testing.T) {
	e := newCardAnswerEnv(t, "conv-main", "conv-supervisor", "conv-scoped-credential", "conv-hub-token", "conv-dismissed", "conv-withdrawn")
	picked := `{"answers":{"` + cardQuestion + `":"` + cardPicked + `"}}`
	owner := map[string]any{"why_owner": "only_owner_knows"}
	for _, tc := range []struct {
		name   string
		rights map[string]any
		end    func(session, id string)
	}{
		{"supervisor", map[string]any{"decision_scope": "internal"}, func(session, id string) {
			e.tool("conv-main", "interaction_answer", map[string]any{"machine": "m1", "session_id": session, "interaction_id": id,
				"answers": map[string]string{cardQuestion: cardPicked}, "reason": "Fits the plan"})
		}},
		{"scoped credential", owner, func(_, id string) { e.resolve(cardScopedDeviceToken, id, picked) }},
		{"hub token", owner, func(_, id string) { e.resolve(realOwnerToken, id, picked) }},
		{"dismissed", owner, func(_, id string) { e.resolve(cardOwnerDeviceToken, id, `{"dismiss":true}`) }},
		{"withdrawn", owner, func(session, id string) {
			e.tool(session, "ask_user_withdraw", map[string]any{"interaction_id": id, "reason": "No longer needed"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e.t = t
			session := "conv-" + strings.ReplaceAll(tc.name, " ", "-")
			id := e.ask(session, tc.rights)
			tc.end(session, id)
			e.ended(id)
			e.held(session, "Ended by "+tc.name, cardPicked, "quote_unverified")
		})
	}
	if got := realLedgerRows(t, e.store)["notify_owner_asked"]; got != (assistantwire.CardLedgerCount{}) {
		t.Fatalf("ledger = %+v, want nothing rung as asked by the owner", got)
	}
}

// Parallel calls of one turn that quote the same answer ring once. Each has a title of its own: the hub drops identical
// notices sent together by itself.
func TestParallelNoticesOnOneCardAnswerRingOnce(t *testing.T) {
	const session, calls = "conv-side", 8
	e := newCardAnswerEnv(t, "conv-main", session)
	id := e.ask(session, map[string]any{"why_owner": "only_owner_knows"})
	e.resolve(cardOwnerDeviceToken, id, `{"answers":{"`+cardQuestion+`":"`+cardPicked+`"}}`)
	title := func(i int) string { return fmt.Sprintf("Installed %d", i) }
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range calls {
		wg.Go(func() {
			raw, err := json.Marshal(map[string]any{"title": title(i), "body": "It is done", "owner_quote": cardPicked})
			<-start
			if res := e.svc.Tool(context.Background(), assistant.ToolCall{Name: "notify_user", Arguments: raw, MachineID: "m1", SessionID: session}); err != nil || res.IsError {
				t.Errorf("notify_user: %v %+v", err, res)
			}
		})
	}
	close(start)
	wg.Wait()
	if got := realLedgerRows(t, e.store); got["notify_owner_asked"].N != 1 || got["notify_user"].N != 0 {
		t.Fatalf("ledger = %+v, want one owner-asked notice", got)
	}
	rang := func() (n int) {
		for i := range calls {
			n += e.app.count(title(i))
		}
		return n
	}
	waitForConditionTimeout(t, "the notice on the app", 10*time.Second, func() bool { return rang() >= 1 })
	assertRealAppNotificationStays(t, "nothing else arrives", e.app, "Installed", 0, 300*time.Millisecond) // the window for a second one
	if n := rang(); n != 1 {
		t.Fatalf("the app rang %d times, want once", n)
	}
}
