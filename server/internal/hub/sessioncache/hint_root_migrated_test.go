package sessioncache_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/sessioncache"
)

// Moved from hub/ownership_lists_test.go (TestAppendJSONID) in F-6p (#34788): the hub merge used its own copy of
// this encoder; both implementations were byte-identical and the root now calls this one.
func TestAppendJSONID(t *testing.T) {
	for _, id := range []string{"", "assistant", "m-b", "m b~", "m<b", "a>b", "a&b", `a"b`, `a\b`, "a\nb", "a\x7fb", "a\x00b",
		"\u00e9", "\u2028", "\xff", strings.Repeat("m", 100)} {
		want, _ := json.Marshal(id)
		if got := sessioncache.AppendJSONID([]byte("x"), id); string(got) != "x"+string(want) {
			t.Errorf("AppendJSONID(%q) = %s, want x%s", id, got, want)
		}
	}
}
