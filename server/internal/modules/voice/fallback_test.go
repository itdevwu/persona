package voice

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/prompts"
)

// What the fast layer could not do itself (#38335): one more look or one handover to the bound conversation, then what
// came of it. Synthetic data only; the model is a script, so these hold what the extension does and says, not what a
// real model makes of it.

// tellCall has the service tell of a function call on delegation id, once per form: bare, or as the finished item (the
// live dialect takes either).
func tellCall(u *fakeUpstream, c *websocket.Conn, id, callID, tool, args string, forms ...string) {
	u.send(c, map[string]any{"type": "session.delegation.created", "delegation": map[string]string{"id": id, "target": "client"}})
	for _, form := range forms {
		call := map[string]any{"type": "function_call", "call_id": callID, "name": tool, "arguments": args}
		if form == "item" {
			call = map[string]any{"type": "response.output_item.done", "item": call}
		}
		u.send(c, map[string]any{"type": "response.event", "delegation_id": id, "event": call})
	}
}

// scriptedUpstream is a live-dialect service that runs step on every line the user types and on every answer that comes
// back on a delegation (from: its id, "" for a typed line).
func scriptedUpstream(t *testing.T, step func(u *fakeUpstream, c *websocket.Conn, from, text string)) *fakeUpstream {
	return newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
		switch f["type"] {
		case "session.start":
			u.send(c, map[string]any{"type": "session.started", "session": map[string]any{}})
		case "session.commentary.append":
			id, _ := f["delegation_id"].(string)
			if id != "" || f["event_id"] == nil {
				step(u, c, id, content(f))
			}
		}
	})
}

func toolProvider(up *fakeUpstream) Config {
	return Config{Providers: []Provider{{ID: "rt", URL: up.url(), Models: []string{"m1"}, Tools: new(true)}}}
}

// emptySearch is hub's server whose knowledge base has nothing; searches counts what it was asked.
func emptySearch(t *testing.T, hub *fakeHub, searches *atomic.Int32) *httptest.Server {
	base := hub.server(t).Config.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/kb-search" {
			searches.Add(1)
			fmt.Fprint(w, `{"results":[]}`)
			return
		}
		base.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// An empty search is not the end of the request: the model is told it may look once more or hand it over once. A second
// empty one says not to look again, a third is not asked of the hub at all, and the handover's real answer comes back.
// The user's next words are a new request, with its own looks.
func TestEmptySearchLooksOnceMoreThenHandsOver(t *testing.T) {
	hub := agentHub(t)
	hub.reply = func(string) string { return "找到了：最近的咖啡店在街角。" }
	var searches atomic.Int32
	up := scriptedUpstream(t, func(u *fakeUpstream, c *websocket.Conn, from, text string) {
		search := func(id string) { tellCall(u, c, id, "call-"+id, "search_knowledge", `{"query":"coffee"}`, "bare") }
		switch {
		case from == "" && strings.HasPrefix(text, "再"):
			search("s4")
		case from == "":
			search("s1")
		case from == "s1":
			search("s2")
		case from == "s2":
			search("s3")
		case from == "s3":
			tellCall(u, c, "d1", "call-d1", "delegate_task", `{"task":"查附近的咖啡店"}`, "bare")
		}
	})
	a := dialApp(t, testPlugin(t, toolProvider(up), emptySearch(t, hub, &searches)), boundStart("a1", nil))
	a.until(ofType("ready"))
	a.send(map[string]any{"type": "text", "text": "附近有咖啡店吗"})
	first := content(up.nextMatch(on("s1")))
	for _, want := range []string{"Nothing found", "once more", "hand it over once"} {
		if !strings.Contains(first, want) {
			t.Errorf("the first miss lacks %q: %s", want, first)
		}
	}
	if got := content(up.nextMatch(on("s2"))); !strings.Contains(got, "Nothing found again. Do not search again") {
		t.Errorf("the second miss: %s", got)
	}
	if got := content(up.nextMatch(on("s3"))); !strings.HasPrefix(got, "Not searched") || strings.Contains(got, "知识库里没有找到") {
		t.Errorf("a search not made: %s", got)
	}
	if n := searches.Load(); n != 2 {
		t.Errorf("the hub was searched %d times for one request, want 2", n)
	}
	if got := content(up.nextMatch(on("d1"))); !strings.Contains(got, "最近的咖啡店在街角") {
		t.Fatalf("the handover's answer: %s", got)
	}
	if msgs := hub.messages(); len(msgs) != 1 {
		t.Fatalf("handed over %d times: %+v", len(msgs), msgs)
	}
	a.send(map[string]any{"type": "text", "text": "再查一下茶馆"})
	if got := content(up.nextMatch(on("s4"))); !strings.Contains(got, "once more") || searches.Load() != 3 {
		t.Fatalf("a new request has no look of its own (%d searches): %s", searches.Load(), got)
	}
}

// The service may tell of one call twice (bare and as the finished item): it is handed over, and answered, once. Two
// calls on one delegation are two calls, and so is a call id used again on a later delegation.
func TestCallToldTwiceIsHandedOverOnce(t *testing.T) {
	hub := agentHub(t)
	up := scriptedUpstream(t, func(u *fakeUpstream, c *websocket.Conn, from, text string) {
		switch {
		case from == "" && strings.HasPrefix(text, "两件"):
			tellCall(u, c, "d2", "call-2", "delegate_task", `{"task":"第一件"}`, "bare")
			u.send(c, map[string]any{"type": "response.event", "delegation_id": "d2", "event": map[string]any{
				"type": "function_call", "call_id": "call-3", "name": "delegate_task", "arguments": `{"task":"第二件"}`}})
		case from == "" && strings.HasPrefix(text, "同号"):
			tellCall(u, c, "call_0", "call_0", "delegate_task", `{"task":"`+text+`"}`, "bare")
		case from == "":
			tellCall(u, c, "d1", "call-1", "delegate_task", `{"task":"加一条提醒"}`, "bare", "item")
		}
	})
	a := dialApp(t, testPlugin(t, toolProvider(up), hub.server(t)), boundStart("a1", nil))
	a.until(ofType("ready"))
	a.send(map[string]any{"type": "text", "text": "加一条提醒"})
	up.nextMatch(on("d1"))
	a.send(map[string]any{"type": "text", "text": "两件事一起做"})
	hub.waitSent(3)
	a.send(map[string]any{"type": "text", "text": "同号第一次"})
	hub.waitSent(4)
	up.nextMatch(on("call_0"))
	a.send(map[string]any{"type": "text", "text": "同号第二次"})
	hub.waitSent(5)
	told := 0
	for _, m := range hub.messages() {
		if strings.HasPrefix(m.Text, "加一条提醒") {
			told++
		}
	}
	if told != 1 {
		t.Fatalf("one call sent %d messages", told)
	}
}

// A send that may or may not have got there is never made again by the model: only the user's new words send it.
func TestUnconfirmedHandoverIsNotRetried(t *testing.T) {
	setVar(t, &gateWait, 200*time.Millisecond)
	hub := agentHub(t)
	hub.cut = true // it gets there, and the answer is lost
	up := scriptedUpstream(t, func(u *fakeUpstream, c *websocket.Conn, from, text string) {
		again := func(id string) {
			tellCall(u, c, id, "call-"+id, "delegate_task", `{"task":"加一条明天的日程"}`, "bare")
		}
		switch {
		case from == "" && strings.HasPrefix(text, "再"):
			again("d3")
		case from == "":
			again("d1")
		case from == "d1":
			again("d2")
		}
	})
	a := dialApp(t, testPlugin(t, toolProvider(up), hub.server(t)), boundStart("a1", nil))
	a.until(ofType("ready"))
	a.send(map[string]any{"type": "text", "text": "加一条明天的日程"})
	a.until(runIn(runUnknown))
	if got := content(up.nextMatch(on("d1"))); !strings.Contains(got, "不确定有没有发到") {
		t.Fatalf("told: %s", got)
	}
	if f := a.until(func(f map[string]any) bool {
		return f["type"] == "run" && (f["state"] == runRefused || f["state"] == runUnknown)
	}); f["code"] != "unprompted" {
		t.Errorf("the model's own retry: %v", f)
	}
	if msgs := hub.messages(); len(msgs) != 1 {
		t.Fatalf("an unconfirmed handover was sent %d times", len(msgs))
	}
	a.send(map[string]any{"type": "text", "text": "再发一次"})
	hub.waitSent(2)
}

// The service holds the caption of a request until after the result of the call it made (#5672): that caption is not the
// user asking again, so an unconfirmed handover stays unrepeated. Their own voice after it is.
func TestLateCaptionDoesNotRepeatAnUnconfirmedHandover(t *testing.T) {
	setVar(t, &gateWait, 200*time.Millisecond)
	hub := agentHub(t)
	hub.cut = true
	conns := make(chan *websocket.Conn, 1)
	handOver := func(u *fakeUpstream, c *websocket.Conn, id string) {
		tellCall(u, c, id, "call-"+id, "delegate_task", `{"task":"加一条明天的日程"}`, "bare")
	}
	up := scriptedUpstream(t, func(u *fakeUpstream, c *websocket.Conn, from, text string) {
		switch from {
		case "":
			conns <- c
		case "d1":
			u.send(c, map[string]any{"type": "session.input_transcript.delta", "delta": "加一条明天的日程"})
			handOver(u, c, "d2")
		}
	})
	a := dialApp(t, testPlugin(t, toolProvider(up), hub.server(t)), boundStart("a1", nil))
	a.until(ofType("ready"))
	a.send(map[string]any{"type": "text", "text": "在吗"})
	c := <-conns
	a.speak(400*time.Millisecond, true)
	waitFor(t, "the request heard", func() bool { return len(up.upAudio()) >= 20 })
	handOver(up, c, "d1")
	a.until(runIn(runUnknown))
	if f := a.until(func(f map[string]any) bool {
		return f["type"] == "run" && (f["state"] == runRefused || f["state"] == runUnknown)
	}); f["code"] != "unprompted" {
		t.Errorf("the model's own retry: %v", f)
	}
	if n := len(hub.messages()); n != 1 {
		t.Fatalf("an unconfirmed handover was sent %d times", n)
	}
	a.speak(400*time.Millisecond, true)
	waitFor(t, "the user asking again", func() bool { return len(up.upAudio()) >= 40 })
	handOver(up, c, "d3")
	hub.waitSent(2)
}

// A new request said aloud has looks of its own though its caption has not come: its search is made, never answered
// from the last request's misses.
func TestSpokenRequestSearchesBeforeItsCaption(t *testing.T) {
	hub := agentHub(t)
	var searches atomic.Int32
	conns := make(chan *websocket.Conn, 1)
	search := func(u *fakeUpstream, c *websocket.Conn, id string) {
		tellCall(u, c, id, "call-"+id, "search_knowledge", `{"query":"coffee"}`, "bare")
	}
	up := scriptedUpstream(t, func(u *fakeUpstream, c *websocket.Conn, from, text string) {
		switch from {
		case "":
			conns <- c
			search(u, c, "s1")
		case "s1":
			search(u, c, "s2")
		}
	})
	a := dialApp(t, testPlugin(t, toolProvider(up), emptySearch(t, hub, &searches)), boundStart("a1", nil))
	a.until(ofType("ready"))
	a.send(map[string]any{"type": "text", "text": "附近有咖啡店吗"})
	c := <-conns
	up.nextMatch(on("s2"))
	a.speak(400*time.Millisecond, true)
	waitFor(t, "the new request heard", func() bool { return len(up.upAudio()) >= 20 })
	search(up, c, "s3")
	if got := content(up.nextMatch(on("s3"))); searches.Load() != 3 || !strings.Contains(got, "once more") {
		t.Fatalf("the new request's search was not made as its first (%d searches): %s", searches.Load(), got)
	}
}

// While the handover is worked on, the user cuts the voice off and the service's connection drops: the work goes on,
// is not sent again, nothing says it is done before it is, and its answer is said once in the new session.
func TestHandoverOutlivesInterruptAndReconnect(t *testing.T) {
	const answer = "明天下午三点有会"
	hub := agentHub(t)
	hub.manual = true
	up := scriptedUpstream(t, func(u *fakeUpstream, c *websocket.Conn, from, text string) {
		switch {
		case from == "" && text == "掉线":
			_ = c.CloseNow()
		case from == "" && text == "知道了":
		case from == "":
			tellCall(u, c, "d1", "call-1", "delegate_task", `{"task":"查明天的日程"}`, "bare")
		}
	})
	a := dialApp(t, testPlugin(t, toolProvider(up), hub.server(t)), boundStart("a1", nil))
	a.until(ofType("ready"))
	up.next("session.start")
	a.send(map[string]any{"type": "text", "text": "查明天的日程"})
	m := hub.waitSent(1)
	hub.status("a1", "working")
	a.until(runIn(runWorking))
	a.send(map[string]any{"type": "interrupt"})
	a.send(map[string]any{"type": "text", "text": "掉线"})
	start := up.next("session.start")["session"].(map[string]any)
	if got := start["instructions"].(string); !strings.Contains(got, "「查明天的日程」还没有结果") {
		t.Fatalf("the new session is not told what is awaited: %s", got)
	}
	told := func(f map[string]any) bool { return strings.Contains(content(f), answer) }
	if n := up.count(told); n != 0 {
		t.Fatalf("an answer was told %d times before there was one", n)
	}
	hub.answer(m)
	up.nextMatch("the answer, said", func(f map[string]any) bool { return said(f) && told(f) })
	a.until(runIn(runDone))
	a.send(map[string]any{"type": "text", "text": "知道了"}) // after whatever was said of the answer
	up.nextMatch("the next line", func(f map[string]any) bool { return content(f) == "知道了" })
	if n := up.count(told); n != 1 {
		t.Errorf("the answer was told %d times", n)
	}
	if msgs := hub.messages(); len(msgs) != 1 {
		t.Errorf("sent %d times: %+v", len(msgs), msgs)
	}
}

// A direct action there is no tool for is answered at once, not left in silence: hand it over once. Nothing goes to the
// hub but the one handover, whose blocker is what comes back; the calls take no look from the request's searches.
func TestUnsupportedActionIsHandedOverOnce(t *testing.T) {
	hub := agentHub(t)
	hub.reply = func(string) string { return "没有建日程：手机没有允许访问日历。" }
	up := scriptedUpstream(t, func(u *fakeUpstream, c *websocket.Conn, from, text string) {
		switch from {
		case "":
			tellCall(u, c, "p1", "call-p1", "phone_calendar_create_event", `{"title":"x"}`, "bare")
		case "p1":
			tellCall(u, c, "p2", "call-p2", "phone_calendar_create_event", `{"title":"x"}`, "bare")
		case "p2":
			tellCall(u, c, "s1", "call-s1", "search_knowledge", `{"query":"x"}`, "bare")
		case "s1":
			tellCall(u, c, "d1", "call-d1", "delegate_task", `{"task":"加一条明天的日程"}`, "bare")
		}
	})
	a := dialApp(t, testPlugin(t, toolProvider(up), hub.server(t)), boundStart("a1", nil))
	a.until(ofType("ready"))
	a.send(map[string]any{"type": "text", "text": "加一条明天的日程"})
	if got := content(up.nextMatch(on("p1"))); !strings.Contains(got, "nothing was done") || !strings.Contains(got, "hand it over once with delegate_task") {
		t.Fatalf("told: %s", got)
	}
	if got := content(up.nextMatch(on("p2"))); !strings.Contains(got, "if you have, wait for its result") {
		t.Fatalf("told again: %s", got)
	}
	if got := content(up.nextMatch(on("s1"))); !strings.Contains(got, "x likes") {
		t.Fatalf("the request's first search was not made: %s", got)
	}
	if got := content(up.nextMatch(on("d1"))); !strings.Contains(got, "手机没有允许访问日历") {
		t.Fatalf("the blocker: %s", got)
	}
	if msgs := hub.messages(); len(msgs) != 1 {
		t.Fatalf("handed over %d times: %+v", len(msgs), msgs)
	}
}

// What the model is told to do next (voice/missed), whole.
func TestMissedPrompt(t *testing.T) {
	for name, d := range map[string]prompts.VoiceMissed{
		"first":       {Hand: "delegate_task"},
		"last":        {Hand: "delegate_task", Last: true},
		"skipped":     {Hand: "delegate_task", Skipped: true},
		"unsupported": {Hand: "ask_persona", Unsupported: "phone_music_play"},
	} {
		golden(t, "missed."+name, prompts.RenderVoiceMissed(d))
	}
}
