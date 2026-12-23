package pushburst

import (
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/webpush"
)

// WebMessage is what the service worker is given for a notify event (web lib/sw-push.ts reads it): the words the hub
// writes for a phone, what the notification is about, and whether it comes without a sound.
func WebMessage(kind string, notify map[string]any, quiet bool) map[string]any {
	msg := map[string]any{"v": 1, "kind": kind}
	for _, k := range []string{"title", "subtitle", "body", "machine_id", "session_id", "interaction_id", "id", "recording_id", "link"} {
		if v, ok := notify[k]; ok && v != nil && v != "" {
			msg[k] = v
		}
	}
	if todo := TodoID(notify["todo"]); todo != "" {
		msg["todo_id"] = todo
	}
	if quiet {
		msg["quiet"] = true
	}
	return msg
}

// TodoID is the id of a decision's to-do as notifyMessage carries it ("" without one).
func TodoID(v any) string {
	b, err := json.Marshal(v)
	if err != nil || v == nil {
		return ""
	}
	var t struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(b, &t)
	return t.ID
}

// WebTag is the tag the service worker shows msg under, the one the page gives the same event (web
// lib/attention-signals.ts notify): `<machine>/<session>#needs` or `#finished`, `card:<id>#needs` for a card no session
// has, `todo:<id>`, `call:<id>` for an urgent call's ring (urgent_call_web.go), `alert:<id>`; "" for one that replaces
// nothing. The Topic is made from it, so pushes waiting at the push service replace each other the way the
// notifications do; one with no tag goes without a Topic (TopicFor).
func WebTag(msg map[string]any) string {
	str := func(k string) string { s, _ := msg[k].(string); return s }
	mid, sid, ix := str("machine_id"), str("session_id"), str("interaction_id")
	switch str("kind") {
	case "interaction", "reply":
		if sid != "" {
			return mid + "/" + sid + "#needs"
		}
		if ix != "" {
			return "card:" + ix + "#needs"
		}
	case "done":
		if sid != "" {
			return mid + "/" + sid + "#finished"
		}
	case "assistant":
		if t := str("todo_id"); t != "" {
			return "todo:" + t
		}
	case "call":
		if id := str("id"); id != "" {
			return "call:" + id
		}
	}
	if id := str("id"); id != "" {
		return "alert:" + id
	}
	return ""
}

// FitWebMessage is msg as JSON of at most webpush.MaxPlaintext bytes: its words shortened (1000 characters, then half
// that…) until it fits; the full text is in the app.
func FitWebMessage(msg map[string]any) ([]byte, error) {
	b, err := json.Marshal(msg)
	for limit := 1000; err == nil && len(b) > webpush.MaxPlaintext; limit /= 2 {
		if limit < 20 {
			return nil, fmt.Errorf("message of %d bytes does not fit", len(b))
		}
		for _, k := range []string{"title", "subtitle", "body"} {
			if s, ok := msg[k].(string); ok {
				msg[k] = textfmt.Clip(s, limit)
			}
		}
		b, err = json.Marshal(msg)
	}
	return b, err
}
