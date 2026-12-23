//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The free text a snapshot carries is cut where it is taken, so one long line cannot crowd the rest out (clip adds
// its ellipsis after the limit).
func TestSnapshotSourcesClipFreeText(t *testing.T) {
	long := strings.Repeat("一段很长的话\n", 100)
	if p := snapshotPlan(proto.Session{Plan: &proto.PlanInfo{Done: 1, Total: 3, Current: long}}); runes(p.Current) > 61 || strings.Contains(p.Current, "\n") {
		t.Errorf("plan step kept %d characters: %q", runes(p.Current), p.Current)
	}
	var task prompts.SnapshotTask
	reported(&task, &TaskProgress{Kind: "progress", Text: long, At: fitNow}, proto.Session{}, fitNow.Location())
	if runes(task.Reported.Text) > 161 || strings.Contains(task.Reported.Text, "\n") {
		t.Errorf("report kept %d characters: %q", runes(task.Reported.Text), task.Reported.Text)
	}
	got := snapshotTask(Todo{ID: "todo_1", Title: long}, "working", []proto.Session{{SessionID: "s1", State: proto.StateWorking, Activity: long}}, fitNow)
	if runes(got.Title) > 61 || runes(got.Doing) > 81 {
		t.Errorf("task kept a %d-character title and a %d-character step", runes(got.Title), runes(got.Doing))
	}
}
