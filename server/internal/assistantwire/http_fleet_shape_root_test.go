package assistantwire_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The appended base64 body must remain the final optional request field.
func TestHTTPRequestBodyIsLast(t *testing.T) {
	typ := reflect.TypeFor[assistantwire.HTTPRequest]()
	last := typ.Field(typ.NumField() - 1)
	if last.Name != "Body" || last.Tag.Get("json") != "body,omitempty" || last.Type != reflect.TypeFor[[]byte]() {
		t.Fatalf("HTTPRequest's last field is %s %s `%s`", last.Name, last.Type, last.Tag)
	}
	if b, _ := json.Marshal(assistantwire.HTTPRequest{}); !bytes.HasPrefix(b, []byte(`{"method":"","path":""`)) {
		t.Fatalf("an empty HTTPRequest is %s", b)
	}
}

// The JSON is the Swift ContentState: field names and Unix-second times must not drift.
func TestFleetStateJSON(t *testing.T) {
	st := assistantwire.FleetState{Phase: "working", Working: 1, WorkingSince: 1761700000, Items: []assistantwire.FleetItem{{ID: "m/s", Title: "api", Kind: "working", Since: 1761700000}}}
	b, _ := json.Marshal(st)
	want := `{"phase":"working","needsYou":0,"working":1,"unread":0,"items":[{"id":"m/s","title":"api","place":"","kind":"working","detail":"","since":1761700000}],"workingSince":1761700000,"details":false}`
	if string(b) != want {
		t.Fatalf("got  %s\nwant %s", b, want)
	}
}

// A background workflow's item (#2935, #3437), as FleetStateTests.decodesABackgroundItem reads it: background, the line,
// and the bar's counts. A plain working item carries neither (TestFleetStateJSON), so older apps see the same JSON.
func TestFleetBackgroundItemJSON(t *testing.T) {
	st := assistantwire.FleetState{Phase: "working", Working: 1, WorkingSince: 1761700000, Items: []assistantwire.FleetItem{{ID: "m/s", Title: "audit", Kind: "working",
		Detail: "parity-audit · Verify · 169/185", Background: true, Progress: &assistantwire.FleetProgress{Done: 169, Started: 185}, Since: 1761700000}}}
	b, _ := json.Marshal(st)
	want := `{"phase":"working","needsYou":0,"working":1,"unread":0,"items":[{"id":"m/s","title":"audit","place":"","kind":"working","detail":"parity-audit · Verify · 169/185","background":true,"progress":{"done":169,"started":185},"since":1761700000}],"workingSince":1761700000,"details":false}`
	if string(b) != want {
		t.Fatalf("got  %s\nwant %s", b, want)
	}
}
