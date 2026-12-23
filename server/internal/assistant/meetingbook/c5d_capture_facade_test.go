package meetingbook

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/meetingsessionwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

type recoveryKnowledge struct{ engine *kb.Engine }

func (k recoveryKnowledge) Get(context.Context) (*kb.Engine, error) { return k.engine, nil }

type recoveryCaptureBridge struct {
	recordingwire.Capture
	active []recordingwire.ActiveCapture
	err    error
}

func (b *recoveryCaptureBridge) ActiveCaptures(context.Context, recordingwire.CaptureKind) ([]recordingwire.ActiveCapture, error) {
	return b.active, b.err
}
func (b *recoveryCaptureBridge) DispatchMinutes(context.Context, recordingwire.CaptureKind, recordingwire.Recording, recordingwire.Minutes) bool {
	return false
}
func (b *recoveryCaptureBridge) ReadCaptureDoc(context.Context, recordingwire.CaptureKind, recordingwire.CaptureDocRead) (recordingwire.CaptureDoc, bool, error) {
	return recordingwire.CaptureDoc{}, false, nil
}

func seedActiveCaptureRecording(t *testing.T, store *kb.Store, id string, now time.Time) {
	t.Helper()
	dir := filepath.Join(store.Dir, kb.KindRecording, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	meta := recordingwire.Recording{
		ID: recordingwire.ID(id), Kind: kb.RecordingMeeting, StartedAt: now.Add(-time.Minute), Updated: now,
	}
	meeting := recordingwire.Meeting{Capture: &recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark, MeetingID: "external-meeting"}}
	for name, value := range map[string]any{"meta.json": meta, "meeting.json": meeting} {
		raw, _ := json.Marshal(value)
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRecordingC5dCaptureProjectionRecovery(t *testing.T) {
	store, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const id = "11111111-1111-4111-8111-111111111111"
	now := time.Now().UTC()
	seedActiveCaptureRecording(t, store, id, now)
	sessions := meetingsessionapp.NewService(nil)
	ports := &Ports{
		knowledge: recoveryKnowledge{engine: &kb.Engine{Store: store}},
		sessions:  func() *meetingsessionapp.Service { return sessions },
	}
	runtime := NewRecordingRuntime(true, WriterCandidate, ports)
	runtime.BindCandidateRun("run-1", 1)
	bridge := &recoveryCaptureBridge{}
	if err := runtime.BindCandidateCapture("run-1", 1, bridge); err != nil {
		t.Fatal(err)
	}

	// The candidate cold start has no in-memory active set. Durable KB state must restore the projection instead of
	// treating that empty answer as authoritative termination.
	if err := runtime.RecoverCaptureProjection(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertOneActiveProjection(t, sessions, id)

	// A later successful empty candidate read must not clear it either: the facade always merges durable facts.
	active, err := runtime.Capture().ActiveCaptures(context.Background(), recordingwire.CaptureKindLark)
	if err != nil || len(active) != 1 || string(active[0].ID) != id {
		t.Fatalf("merged active = %+v, err=%v", active, err)
	}
	if err := runtime.RecoverCaptureProjection(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertOneActiveProjection(t, sessions, id)

	// A live read failure preserves the last projection and blocks readiness by returning an error to activation.
	bridge.err = errors.New("candidate unavailable")
	if err := runtime.RecoverCaptureProjection(context.Background()); err == nil {
		t.Fatal("recovery succeeded while the candidate active read failed")
	}
	assertOneActiveProjection(t, sessions, id)
}

func assertOneActiveProjection(t *testing.T, sessions *meetingsessionapp.Service, id string) {
	t.Helper()
	active := sessions.ActiveCaptures(meetingsessionwire.CaptureSource(recordingwire.CaptureKindLark))
	if len(active) != 1 || string(active[0].DomainID) != id {
		t.Fatalf("projection = %+v, want %s", active, id)
	}
}
