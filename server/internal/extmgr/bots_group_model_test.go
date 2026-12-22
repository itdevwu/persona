package extmgr

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A group's own launcher, model and effort (bots_group_access.go), asked and answered as JSON.

func overrideOf(t *testing.T, body map[string]any, chat string) string {
	t.Helper()
	chats, _ := policyOf(body)["allowed_chats"].([]any)
	for _, c := range chats {
		if m, _ := c.(map[string]any); m["chat_id"] == chat {
			raw, _ := json.Marshal(m["model_override"])
			return string(raw)
		}
	}
	t.Fatalf("%s is not allowed: %v", chat, body)
	return ""
}

// guestTurnJSON is the last guest turn the assistant was handed, as sent.
func (w *botWorld) guestTurnJSON(t *testing.T) map[string]any {
	t.Helper()
	got := w.a.got(assistantwire.MethodFeishuGuest)
	var turn map[string]any
	if err := json.Unmarshal(got[len(got)-1], &turn); err != nil {
		t.Fatal(err)
	}
	return turn
}

func TestGroupModelOverrideIsKeptAndHandedOver(t *testing.T) {
	needsLarkModule(t)
	w := newBotWorld(t)
	w.pair(t)
	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", `{"handoff":{"launcher":"codex"}}`); code != 200 {
		t.Fatalf("the proxy replies' launcher: %d %v", code, out)
	}
	code, out := w.groupPut(t, `{"revision":0,"policy":{"mode":"everyone_in_allowed_chats","allowed_chats":[{"chat_id":"oc_topic","model_override":{"launcher":"launcher.cc-group","model":" claude-haiku-4-5 ","effort":"low"}},{"chat_id":"oc_plain"}]}}`)
	if code != 200 {
		t.Fatalf("put: %d %v", code, out)
	}
	const own = `{"effort":"low","launcher":"cc-group","model":"claude-haiku-4-5"}`
	if got := overrideOf(t, out, topicChat); got != own {
		t.Fatalf("the group's override: %s", got)
	}
	if got := overrideOf(t, out, "oc_plain"); got != "null" {
		t.Fatalf("a group without one: %s", got)
	}
	w.takeGuest(t, "om_m1", "ou_s", "which model", topicChat, "omt_1")
	turn := w.guestTurnJSON(t)
	if turn["launcher"] != "cc-group" || turn["model"] != "claude-haiku-4-5" || turn["effort"] != "low" || turn["legacy_launcher"] != "codex" {
		t.Fatalf("handed over: %v", turn)
	}

	// A client that does not know the field keeps it; an empty one clears it.
	code, out = w.groupPut(t, `{"revision":1,"policy":{"mode":"everyone_in_allowed_chats","allowed_chats":[{"chat_id":"oc_topic","name":"Project"}]}}`)
	if code != 200 || overrideOf(t, out, topicChat) != own {
		t.Fatalf("without the field: %d %v", code, out)
	}
	code, out = w.groupPut(t, `{"revision":2,"policy":{"mode":"everyone_in_allowed_chats","allowed_chats":[{"chat_id":"oc_topic","name":"Project","model_override":{}}]}}`)
	if code != 200 || out["revision"].(float64) != 3 || overrideOf(t, out, topicChat) != "null" {
		t.Fatalf("cleared: %d %v", code, out)
	}
	w.takeGuest(t, "om_m2", "ou_s", "and now", topicChat, "omt_2")
	if turn := w.guestTurnJSON(t); turn["launcher"] != nil || turn["model"] != nil || turn["effort"] != nil || turn["legacy_launcher"] != "codex" {
		t.Fatalf("handed over after clearing: %v", turn)
	}
	for _, bad := range []string{`{"launcher":"two words"}`, `{"model":"not a model"}`, `{"effort":"--high"}`} {
		code, out := w.groupPut(t, `{"revision":3,"policy":{"mode":"everyone_in_allowed_chats","allowed_chats":[{"chat_id":"oc_topic","model_override":`+bad+`}]}}`)
		if code != 400 || out["code"] != "invalid_group_access" {
			t.Errorf("%s: %d %v", bad, code, out)
		}
	}
}

// A guest that could not run is one fixed sentence under the question: no launcher, model or computer.
func TestGuestUnavailableTellsTheGroupNothingElse(t *testing.T) {
	needsLarkModule(t)
	w := newBotWorld(t)
	w.pair(t)
	w.allowEveryone(t, 0, topicChat, 20)
	turn := w.takeGuest(t, "om_u1", "ou_s", "hello there", topicChat, "omt_1")
	before := w.api.total()
	for range 2 { // the second ends nothing
		if err := w.sendErr(assistantwire.FeishuGuestEnd, map[string]any{"guest": string(turn.ID), "outcome": "unavailable"}); err != nil {
			t.Fatal(err)
		}
	}
	posted := w.api.since(before)
	if n := strings.Count(posted, "/messages/om_u1/reply"); n != 1 || w.api.total() != before+1 {
		t.Fatalf("posted %d replies: %s", n, posted)
	}
	if !strings.Contains(posted, "请稍后再试") && !strings.Contains(posted, "try again later") {
		t.Fatalf("posted %s", posted)
	}
	if set := w.settings(); set.GuestSources[0].Ended != "unavailable" {
		t.Fatalf("source: %+v", set.GuestSources)
	}
}
