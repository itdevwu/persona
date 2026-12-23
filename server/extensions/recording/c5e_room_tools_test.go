package recordingext

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/extensions/recording/sessionport"
)

type c5eRoomDataFake struct {
	calls []string
}

func (f *c5eRoomDataFake) RoomEarlier(_ context.Context, _ string, _ json.RawMessage) (sessionport.RoomToolResult, error) {
	f.calls = append(f.calls, "meeting_earlier")
	return sessionport.RoomToolResult{Text: `{"earlier_meetings":[]}`, Sources: json.RawMessage(`[]`)}, nil
}

func (f *c5eRoomDataFake) RoomArtifacts(_ context.Context, _ string, _ json.RawMessage) (sessionport.RoomToolResult, error) {
	f.calls = append(f.calls, "meeting_artifacts")
	return sessionport.RoomToolResult{Text: "artifact list"}, nil
}

func (f *c5eRoomDataFake) RoomReadDoc(_ context.Context, _ string, _ json.RawMessage) (sessionport.RoomToolResult, error) {
	f.calls = append(f.calls, "meeting_read_doc")
	return sessionport.RoomToolResult{Text: "document"}, nil
}

func TestC5eCandidateRoutesTheThreeReadToolsToTheHost(t *testing.T) {
	host := &c5eRoomDataFake{}
	app := &runtimeApp{roomData: host}
	for _, name := range []string{"meeting_earlier", "meeting_artifacts", "meeting_read_doc"} {
		out := app.runC5dRoomTool(context.Background(), "rec-1", name, json.RawMessage(`{}`))
		if out.Failed || out.Text == "" {
			t.Fatalf("%s = %+v", name, out)
		}
	}
	if len(host.calls) != 3 {
		t.Fatalf("host calls=%v", host.calls)
	}
	earlier := app.runC5dRoomTool(context.Background(), "rec-1", "meeting_earlier", json.RawMessage(`{}`))
	if string(earlier.Sources) != `[]` {
		t.Fatalf("sources=%s", earlier.Sources)
	}

	unavailable := (&runtimeApp{}).runC5dRoomTool(context.Background(), "rec-1", "meeting_read_doc", json.RawMessage(`{}`))
	if !unavailable.Failed {
		t.Fatal("missing host data port did not fail closed")
	}
}
