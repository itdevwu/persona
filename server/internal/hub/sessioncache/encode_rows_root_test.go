package sessioncache

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Migrated from hub/sessions_push_bench_test.go. It encodes a busy machine's 150 sessions as rows, stamped with their
// manager, as every list and push the hub sends does.
func BenchmarkHubEncodeSessionRows(b *testing.B) {
	list := make([]proto.Session, 150)
	for i := range list {
		at := time.Unix(1700000000+int64(i), 0)
		list[i] = proto.Session{MachineID: "box", SessionID: fmt.Sprintf("s%03d", i), Title: "Run the tests", Cwd: "/Users/me/projects/app",
			Status: proto.StatusIdle, State: proto.StateIdle, Agent: "claude", Model: "claude-test", SpaceKind: "herdr", SpaceID: "w1",
			UpdatedAt: at, ActivityAt: &at, LastText: strings.Repeat("x", 600), StartedByPersona: i%2 == 0}
	}
	b.ReportAllocs()
	for b.Loop() {
		if len(EncodeStamped(list, "assistant")) != len(list) {
			b.Fatal("a session was left out")
		}
	}
}
