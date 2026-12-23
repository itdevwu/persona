package archiveread

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestClosedTaskArchiveOverlayPreservesCurrentProvenance(t *testing.T) {
	for _, pane := range []string{"", "w1:p1"} {
		for _, cause := range []proto.StopCause{
			proto.StopTaskCompleted, proto.StopIdle, proto.StopRestart, proto.StopUser, proto.StopUnknown, "future-cause", "missing-capabilities",
		} {
			t.Run(pane+"/"+cause.String(), func(t *testing.T) {
				now := time.Now()
				c := proto.Session{MachineID: "box", SessionID: "closed-codex", Agent: "codex", PaneID: pane,
					Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: now.Add(-time.Hour)}
				c.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopTaskCompleted}
				rec := Record{Session: Snapshot(c), Archived: true, ClosedAt: now, ChangedAt: now}
				rec.Session.ReadOnlyReason = "The linked to-do was closed."
				c.Capabilities = &proto.SessionCapabilities{Read: true, Send: true, Terminal: true, StopCause: cause,
					Modes: proto.CanModes(true), Model: proto.CanModes(true)}
				want := &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: cause}
				if cause == "missing-capabilities" {
					c.Capabilities = nil
					want = &proto.SessionCapabilities{Read: true, Terminal: pane != ""}
				}
				rows := []proto.Session{c}
				MarkSessions("box", rows,
					map[string]Record{RuntimeListID("box", c.SessionID): rec}, nil, 0)
				if len(rows) != 1 {
					t.Fatalf("closed-task overlay returned %d rows", len(rows))
				}
				if !rows[0].Archived || rows[0].ReadOnlyReason != rec.Session.ReadOnlyReason ||
					!reflect.DeepEqual(rows[0].Capabilities, want) {
					t.Fatalf("closed-task overlay lost current provenance or retained live controls: %+v, want %+v", rows[0].Capabilities, want)
				}
			})
		}
	}
}
