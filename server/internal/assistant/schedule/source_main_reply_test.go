package schedule_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// sourceReportWait is how long the root waits for a source's reply before it reports (todo_source.go).
const sourceReportWait = 3 * time.Minute

func TestSourceMainReplyMatchesWakeForAHeldRun(t *testing.T) {
	items := []proto.Item{
		{Seq: 2, Kind: proto.KindToolUse, ToolUseID: "background_call"},
		{Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "Still running."},
		{ID: "interim", Seq: 4, Kind: schedule.TurnDurationKind},
	}
	if reply, wait := schedule.SourceMainReplyItems(items, 4, false, sourceReportWait); len(reply) != 0 || wait != channel.HeldMost {
		t.Fatalf("the held turn must wait for background work, got %v with wait %s", reply, wait)
	}
	items = append(items,
		proto.Item{Seq: 5, Kind: proto.KindNotice, Wake: true, Task: &proto.TaskNote{ToolUseID: "background_call", Status: "completed"}},
		proto.Item{Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Work finished."},
		proto.Item{ID: "final", Seq: 7, Kind: schedule.TurnDurationKind},
	)
	for _, heldThrough := range []int{4, -1} {
		if reply, wait := schedule.SourceMainReplyItems(items, heldThrough, false, sourceReportWait); len(reply) != 1 || reply[0].Text != "Work finished." || wait != 0 {
			t.Fatalf("the matching wake supplies the final reply with heldThrough %d, got %v with wait %s", heldThrough, reply, wait)
		}
	}
}

func TestSourceMainReplyWaitsForAllItsBackgroundWork(t *testing.T) {
	items := []proto.Item{
		{Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call_a"},
		{Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call_a", Text: "Command running in background with ID: a1."},
		{Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call_b"},
		{Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call_b", Text: "Command running in background with ID: b1."},
		{Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Both are running."},
		{ID: "first_end", Seq: 7, Kind: schedule.TurnDurationKind},
		{Seq: 8, Kind: proto.KindNotice, Wake: true, Task: &proto.TaskNote{ToolUseID: "call_a", Status: "completed"}},
		{Seq: 9, Role: "assistant", Kind: proto.KindText, Text: "A passed; B is still running."},
		{ID: "a_end", Seq: 10, Kind: schedule.TurnDurationKind},
	}
	if reply, wait := schedule.SourceMainReplyItems(items, -1, false, sourceReportWait); len(reply) != 0 || wait != channel.HeldMost {
		t.Fatalf("one of two tasks reported: got %v with wait %s", reply, wait)
	}
	items = append(items,
		proto.Item{Seq: 11, Kind: proto.KindNotice, Wake: true, Task: &proto.TaskNote{ToolUseID: "call_b", Status: "completed"}},
		proto.Item{Seq: 12, Role: "assistant", Kind: proto.KindText, Text: "Both passed."},
		proto.Item{ID: "b_end", Seq: 13, Kind: schedule.TurnDurationKind},
	)
	if reply, wait := schedule.SourceMainReplyItems(items, -1, false, sourceReportWait); len(reply) != 1 || reply[0].Text != "Both passed." || wait != 0 {
		t.Fatalf("both tasks reported: got %v with wait %s", reply, wait)
	}
}
