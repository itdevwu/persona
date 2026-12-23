package meetingbook

import (
	"context"
	"encoding/json"
	"testing"
)

type recordingRoomToolCall struct{ recording, name string }

type recordingRoomToolFake struct{ calls []recordingRoomToolCall }

func (f *recordingRoomToolFake) RoomToolCall(_ context.Context, recording, name string, _ json.RawMessage) (string, bool, json.RawMessage, error) {
	f.calls = append(f.calls, recordingRoomToolCall{recording: recording, name: name})
	return name + " result", false, nil, nil
}

func TestRecordingC5dRoomToolsRouteThroughSingleRuntime(t *testing.T) {
	runtime := NewRecordingRuntime(true, WriterCandidate, nil)
	runtime.BindCandidateRun("run-1", 1)
	runtime.SetCandidateReady("run-1", 1, true)
	transport := &recordingRoomToolFake{}
	runtime.SetRoomToolTransport(transport)
	names := []string{"meeting_lines", "meeting_earlier", "meeting_photo_note", "meeting_topics_set",
		"meeting_highlights_set", "meeting_artifacts", "meeting_read_doc"}
	if len(names) != 7 {
		t.Fatalf("room tools = %v, want seven", names)
	}
	for _, name := range names {
		result, err := runtime.RoomToolCall(context.Background(), "rec-1", name, json.RawMessage(`{}`))
		if err != nil || result.IsError {
			t.Fatalf("%s: result=%+v err=%v", name, result, err)
		}
	}
	if len(transport.calls) != len(names) {
		t.Fatalf("transport calls=%d, want %d", len(transport.calls), len(names))
	}
	for i, call := range transport.calls {
		if call.recording != "rec-1" || call.name != names[i] {
			t.Fatalf("call %d = %+v", i, call)
		}
	}
	if _, err := runtime.RoomToolCall(context.Background(), "rec-1", "arbitrary_shell", nil); err == nil {
		t.Fatal("a tool outside the closed seven-name allowlist was accepted")
	}
}
