package pushburst_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/webpush"
)

// Migrated from hub/webpush_test.go. The payload words, tag and size rule need no Hub, subscription store or push
// service; the root keeps thin delegates to these functions.
func TestWebPushMessageFitsAndIsTaggedAsThePageTagsIt(t *testing.T) {
	msg := pushburst.WebMessage("done", map[string]any{"type": "notify", "title": strings.Repeat("t", 3000), "body": strings.Repeat("b", 6000), "machine_id": "m", "session_id": "s"}, false)
	plain, err := pushburst.FitWebMessage(msg)
	if err != nil || len(plain) > webpush.MaxPlaintext {
		t.Fatalf("%d bytes, %v", len(plain), err)
	}
	for _, tc := range []struct {
		msg  map[string]any
		want string
	}{
		{map[string]any{"kind": "interaction", "machine_id": "m", "session_id": "s", "interaction_id": "i"}, "m/s#needs"},
		{map[string]any{"kind": "reply", "machine_id": "m", "session_id": "s"}, "m/s#needs"},
		{map[string]any{"kind": "interaction", "interaction_id": "i"}, "card:i#needs"},
		{map[string]any{"kind": "done", "machine_id": "m", "session_id": "s"}, "m/s#finished"},
		{map[string]any{"kind": "assistant", "todo_id": "td"}, "todo:td"},
		{map[string]any{"kind": "alert", "id": "a1"}, "alert:a1"},
		{map[string]any{"kind": "alert"}, ""},
	} {
		if got := pushburst.WebTag(tc.msg); got != tc.want {
			t.Errorf("%v: %q, want %q", tc.msg, got, tc.want)
		}
	}
	if m := pushburst.WebMessage("assistant", map[string]any{"todo": assistantwire.NotifyTodo{ID: "td1"}}, true); m["todo_id"] != "td1" || m["quiet"] != true {
		t.Fatalf("decision %v", m)
	}
}
