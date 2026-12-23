//go:build !persona_without_recording && !persona_core_only

package all_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// TestRecordingC5dCommitRecovery repeats a committed upload as a lost response would, then replays a stale revision
// and a post-delete commit against the same durable KB. No step may duplicate segments or resurrect the tombstone.
func TestRecordingC5dCommitRecovery(t *testing.T) {
	e, _ := hubEngine(t, nil)
	now := time.Date(2026, 12, 23, 13, 0, 0, 0, goldenZone)
	const id = "6f1c2a3b-0000-4000-8000-000000005e01"
	upload := meetingUpload(2, now.Add(-time.Minute), "committed once")
	putRecording(t, e, id, upload, now)
	first, ok := e.Store.Recording(id)
	if !ok {
		t.Fatal("first commit missing")
	}
	segmentsBefore := e.Store.RecordingSegments(id)

	// The response was lost after the commit. Replaying the same revision must reuse the existing state.
	if _, err := e.PutRecording(id, upload, now); err != nil {
		t.Fatalf("replayed committed upload: %v", err)
	}
	second, ok := e.Store.Recording(id)
	if !ok || second.Revision != first.Revision || len(e.Store.RecordingSegments(id)) != len(segmentsBefore) {
		t.Fatalf("replay changed committed state: rev %d -> %d, segments %d -> %d",
			first.Revision, second.Revision, len(segmentsBefore), len(e.Store.RecordingSegments(id)))
	}

	// A stale commit cannot move the record backwards or append another transcript.
	stale := meetingUpload(1, now.Add(-2*time.Minute), "stale text")
	if _, err := e.PutRecording(id, stale, now); err != nil {
		t.Fatalf("stale upload: %v", err)
	}
	afterStale, _ := e.Store.Recording(id)
	if afterStale.Revision != first.Revision || len(e.Store.RecordingSegments(id)) != len(segmentsBefore) {
		t.Fatal("stale commit changed the recording")
	}

	if deleted, err := e.DeleteRecording(id, now); !deleted || err != nil {
		t.Fatalf("delete = %v, %v", deleted, err)
	}
	if _, err := e.PutRecording(id, meetingUpload(2, now, "must not resurrect"), now); !errors.Is(err, kb.ErrRecordingDeleted) {
		t.Fatalf("post-delete commit error = %v, want kb.ErrRecordingDeleted", err)
	}
	if !e.Engine.RecordingCore().Tombstoned(recordingwire.ID(id)) {
		t.Fatal("post-delete commit removed the tombstone")
	}
	if _, ok := e.Store.Recording(id); ok {
		t.Fatal("post-delete commit resurrected the recording")
	}
}
