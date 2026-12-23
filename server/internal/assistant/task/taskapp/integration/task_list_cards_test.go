package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// cardsNode lists the chat the tasks came from, so an extension can be told that they are of no hidden space.
type cardsNode struct{ inboxHub }

func (cardsNode) DeviceCall(_ context.Context, call w.DeviceCall) (json.RawMessage, error) {
	if call.Method != w.DeviceSessionsList {
		return json.RawMessage(`{}`), nil
	}
	return json.Marshal(map[string]any{"sessions": []proto.Session{{SessionID: "dir_example", Title: "Chat", Assistant: true, State: proto.StateIdle}}})
}

// cardsHub is a manager with waiting tasks waiting on the owner's decision and working others at work.
func cardsHub(t testing.TB, waiting, working int) func(method, target, body, role string) *httptest.ResponseRecorder {
	t.Helper()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	database, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	store := repositorystore.New(database)
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	type review struct {
		At      time.Time `json:"at"`
		Verdict string    `json:"verdict"`
		Note    string    `json:"note"`
	}
	for i := range waiting + working {
		id := fmt.Sprintf("todo_%03d", i)
		if err := store.CreateTodo(ctx, db.TodoRow{ID: id, Title: "Example task " + id, Notes: strings.Repeat("A line of notes. ", 60),
			ItemType: db.ItemTypeTask, Origin: "dir_example", CreatedAt: at, UpdatedAt: at.Add(time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
		state, reviews := "", []review{}
		if i < waiting {
			state = "needs_user"
			for n := range 8 { // seven rounds the card leaves out, and the one that waits
				reviews = append(reviews, review{At: at.Add(time.Duration(n-8) * time.Minute), Verdict: "rework", Note: strings.Repeat("What to change next. ", 40)})
			}
			reviews[7].Verdict = state
		}
		raw, err := json.Marshal(reviews)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: id, Supervisor: "dir_example",
			DoneWhen: []string{"The example works"}, State: state, Reviews: raw, UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.PutSetting(ctx, "assistant", map[string]any{"tasks_kernel": true, "machine_id": "server"}); err != nil {
		t.Fatal(err)
	}
	// the last waiting task's review also left a question with options, as most decisions do
	if err := store.PutSetting(ctx, "assistant.acceptance", map[string]any{fmt.Sprintf("todo_%03d", waiting-1): map[string]any{
		"asked_at": at, "no_card": true, "conclusion": true, "outcome": "decide", "headline": "Which example?", "reason": "Pick one.",
		"recommend": "Option A", "options": []map[string]string{{"label": "Option A"}, {"label": "Option B"}},
	}}); err != nil {
		t.Fatal(err)
	}
	quiet := func(string, ...any) {} // not t.Logf: what a write starts can end after the test
	svc := assistant.New(assistant.Options{ID: "assistant", Hub: cardsNode{}, Store: func() assistant.Store { return store }, Logf: quiet})
	return func(method, target, body, role string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set(w.RoleHeader, role)
		res := httptest.NewRecorder()
		svc.ServeHTTP(res, req)
		return res
	}
}

const cardsList = "/api/v1/tasks?filter=active&limit=200&include=owner_rows"

func readCards(t testing.TB, do func(method, target, body, role string) *httptest.ResponseRecorder, target string) (w.WaitingCardList, *httptest.ResponseRecorder) {
	t.Helper()
	res := do(http.MethodGet, target, "", "full")
	var list w.WaitingCardList
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil || res.Code != http.StatusOK {
		t.Fatalf("%s: %d %s (%v)", target, res.Code, res.Body, err)
	}
	return list, res
}

func cardOf(t testing.TB, list w.WaitingCardList, id w.TaskID) w.WaitingCard {
	t.Helper()
	i := slices.IndexFunc(list.Cards, func(c w.WaitingCard) bool { return c.ID == id })
	if i < 0 {
		t.Fatalf("no card of %s in %d cards", id, len(list.Cards))
	}
	return list.Cards[i]
}

// The cards are there for a reader of the owner's that asks, for the page's waiting tasks alone, with the long parts cut.
func TestTaskListCardsAreForWaitingTasksAlone(t *testing.T) {
	do := cardsHub(t, 2, 3)
	list, res := readCards(t, do, cardsList+"&cards=waiting")
	if len(list.Tasks) != 5 || len(list.Cards) != 2 {
		t.Fatalf("%d tasks, %d cards: %s", len(list.Tasks), len(list.Cards), res.Body)
	}
	for _, task := range list.Tasks {
		if has := slices.ContainsFunc(list.Cards, func(c w.WaitingCard) bool { return c.ID == task.ID }); has != task.WaitsOnOwner() {
			t.Errorf("%s in %s: card %v", task.ID, task.Phase, has)
		}
	}
	var row struct {
		w.TaskSummary
		Origin       string
		Notes        *string
		NotesPreview string `json:"notes_preview"`
		Supervision  struct {
			Supervisor, State string
			Reviews           []struct {
				Verdict, Note string
			}
		}
		DecisionReview *struct {
			ReviewAt time.Time `json:"review_at"`
		} `json:"decision_review"`
	}
	card := cardOf(t, list, "todo_000")
	if err := json.Unmarshal(card.Task, &row); err != nil {
		t.Fatal(err)
	}
	if row.ID != "todo_000" || row.Phase != w.CoreTaskPhaseNeedsYou || row.Origin != "dir_example" || row.Supervision.State != "needs_user" ||
		len(row.Supervision.Reviews) != 1 || row.DecisionReview == nil || card.Version == "" || card.Manager != list.Tasks[0].Manager {
		t.Errorf("the card lacks what it shows: %s", card.Task)
	}
	if row.Notes != nil || row.NotesPreview == "" || len(row.Supervision.Reviews[0].Note) > 200 {
		t.Errorf("the card is not cut: %s", card.Task)
	}

	if _, plain := readCards(t, do, cardsList); strings.Contains(plain.Body.String(), `"cards"`) {
		t.Error("a reader that does not ask is given cards")
	}
	// a page carries its own tasks' cards only
	first, _ := readCards(t, do, "/api/v1/tasks?filter=needs_you&limit=1&cards=waiting")
	second, _ := readCards(t, do, "/api/v1/tasks?filter=needs_you&limit=1&cards=waiting&cursor="+url.QueryEscape(first.NextCursor.String()))
	if len(first.Cards) != 1 || len(second.Cards) != 1 || first.Cards[0].ID != first.Tasks[0].ID || second.Cards[0].ID != second.Tasks[0].ID || first.Cards[0].ID == second.Cards[0].ID {
		t.Errorf("pages: %+v and %+v", first, second)
	}
}

// The owner's answer is kept for the next read; nobody else who asks the same is given it, or any card.
func TestOwnersCardsAreKeptForTheOwnerAlone(t *testing.T) {
	do := cardsHub(t, 2, 3)
	const asked = cardsList + "&cards=waiting"
	for range 2 {
		if list, _ := readCards(t, do, asked); len(list.Cards) != 2 {
			t.Fatalf("the owner has %d cards", len(list.Cards))
		}
	}
	for _, role := range []string{"extension", "readonly", "answer", "scoped"} {
		res := do(http.MethodGet, asked, "", role)
		var list w.TaskList
		if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil || res.Code != http.StatusOK || len(list.Tasks) != 5 {
			t.Errorf("%s does not read the list: %d %s (%v)", role, res.Code, res.Body, err)
		}
		if body := res.Body.String(); strings.Contains(body, `"cards"`) || strings.Contains(body, "What to change next") {
			t.Errorf("%s is given the owner's cards: %s", role, body)
		}
	}
	if list, _ := readCards(t, do, asked); len(list.Cards) != 2 {
		t.Errorf("the owner has %d cards after the others read", len(list.Cards))
	}
}

// Another task's change leaves a card's version as it was, so nobody reads its detail again; its own moves it.
func TestTaskCardVersionFollowsItsOwnTask(t *testing.T) {
	do := cardsHub(t, 2, 1)
	rename := func(id, title string) {
		t.Helper()
		if res := do(http.MethodPatch, "/api/v1/tasks/"+id, fmt.Sprintf(`{"title":%q}`, title), "full"); res.Code != http.StatusOK {
			t.Fatalf("rename: %d %s", res.Code, res.Body)
		}
	}
	before, _ := readCards(t, do, cardsList+"&cards=waiting")
	rename("todo_002", "Another title")
	other, _ := readCards(t, do, cardsList+"&cards=waiting")
	rename("todo_000", "Its own title")
	own, _ := readCards(t, do, cardsList+"&cards=waiting")
	for _, id := range []w.TaskID{"todo_000", "todo_001"} {
		if cardOf(t, before, id).Version != cardOf(t, other, id).Version {
			t.Errorf("%s: another task's change moved its version", id)
		}
		if moved := cardOf(t, own, id).Version != cardOf(t, other, id).Version; moved != (id == "todo_000") {
			t.Errorf("%s after todo_000's rename: version moved %v", id, moved)
		}
	}
}

// Later pressed on another device moves the list's revision, so the pages read the list, and what they read says it: a
// task with a question keeps its card, with the time it was put off to; one without waits on the owner no more.
func TestLaterOnAnotherDeviceReachesTheList(t *testing.T) {
	do := cardsHub(t, 2, 1)
	list, res := readCards(t, do, cardsList+"&cards=waiting")
	for _, id := range []w.TaskID{"todo_000", "todo_001"} {
		var row struct {
			Ask *struct {
				AskedAt time.Time `json:"asked_at"`
			}
			DecisionReview struct {
				ReviewAt time.Time `json:"review_at"`
			} `json:"decision_review"`
		}
		card := cardOf(t, list, id)
		if err := json.Unmarshal(card.Task, &row); err != nil {
			t.Fatal(err)
		}
		round := row.DecisionReview.ReviewAt
		if asks := id == "todo_001"; (row.Ask != nil) != asks {
			t.Fatalf("%s: a question on the card: %v, want %v: %s", id, row.Ask != nil, asks, card.Task)
		} else if asks {
			round = row.Ask.AskedAt
		}
		if put := do(http.MethodPut, "/api/v1/tasks/"+id.String()+"/decision-later", fmt.Sprintf(`{"round_at":%q}`, round.Format(time.RFC3339Nano)), "full"); put.Code != http.StatusOK {
			t.Fatalf("later: %d %s", put.Code, put.Body)
		}
		after, later := readCards(t, do, cardsList+"&cards=waiting")
		if later.Header().Get(w.TaskRevisionHeader) == res.Header().Get(w.TaskRevisionHeader) {
			t.Errorf("%s: Later did not move the list's revision: the pages would keep the old list", id)
		}
		i := slices.IndexFunc(after.Tasks, func(task w.TaskSummary) bool { return task.ID == id })
		if after.Tasks[i].Phase == w.CoreTaskPhaseNeedsYou {
			t.Errorf("%s still needs the owner after Later", id)
		}
		if row.Ask != nil {
			if now := cardOf(t, after, id); now.Version == card.Version || !strings.Contains(string(now.Task), `"later_until"`) {
				t.Errorf("Later is not on the card: %s", now.Task)
			}
		} else if slices.ContainsFunc(after.Cards, func(c w.WaitingCard) bool { return c.ID == id }) {
			t.Errorf("%s keeps a card though it waits on nobody", id)
		}
		list, res = after, later
	}
}

// BenchmarkTaskListCards reads a list of 200 tasks, 60 of them waiting on the owner, as built anew each time.
func BenchmarkTaskListCards(b *testing.B) {
	do := cardsHub(b, 60, 140)
	for name, target := range map[string]string{"plain": cardsList, "cards": cardsList + "&cards=waiting"} {
		b.Run(name, func(b *testing.B) {
			var size int
			for i := range b.N {
				b.StopTimer()
				if res := do(http.MethodPatch, "/api/v1/tasks/todo_199", fmt.Sprintf(`{"title":"Title %d"}`, i), "full"); res.Code != http.StatusOK {
					b.Fatal(res.Code)
				}
				b.StartTimer()
				size = do(http.MethodGet, target, "", "full").Body.Len()
			}
			b.ReportMetric(float64(size), "bytes")
		})
	}
	b.Run("60 details", func(b *testing.B) {
		size := 0
		for range b.N {
			size = 0
			for i := range 60 {
				size += do(http.MethodGet, fmt.Sprintf("/api/v1/tasks/todo_%03d", i), "", "full").Body.Len()
			}
		}
		b.ReportMetric(float64(size), "bytes")
	})
}
