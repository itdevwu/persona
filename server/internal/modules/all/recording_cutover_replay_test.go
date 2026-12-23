//go:build !persona_without_recording && !persona_core_only

package all_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/kbport"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbdocadapt"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/modules/recording/writers"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

const cutoverReplayID = "6f1c2a3b-0000-4000-8000-000000005e01"

func TestRecordingCutoverDefaultWriterRemainsLegacy(t *testing.T) {
	setting, err := meetingbook.LoadWriterSetting(t.Context(), nil)
	if err != nil || setting.Mode != meetingbook.WriterLegacy {
		t.Fatalf("default writer=%q err=%v, want legacy", setting.Mode, err)
	}
	runtime, err := meetingbook.NewConfiguredRecordingRuntime(t.Context(), true, nil, nil)
	if err != nil || runtime.Selected() != meetingbook.WriterLegacy {
		t.Fatalf("default runtime writer=%q err=%v, want legacy", runtime.Selected(), err)
	}
}

type cutoverKnowledge struct {
	dir string
	mu  sync.RWMutex
	e   *kb.Engine
}

func (k *cutoverKnowledge) Dir() string { return k.dir }

func (k *cutoverKnowledge) Get(context.Context) (*kb.Engine, error) {
	k.mu.RLock()
	defer k.mu.RUnlock()
	if k.e == nil {
		return nil, fmt.Errorf("knowledge base is not open")
	}
	return k.e, nil
}

func (k *cutoverKnowledge) set(e *kb.Engine) {
	k.mu.Lock()
	k.e = e
	k.mu.Unlock()
}

type cutoverMemorySettings struct {
	mu       sync.Mutex
	settings map[string]json.RawMessage
}

func (s *cutoverMemorySettings) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.settings[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (s *cutoverMemorySettings) put(ctx context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settings == nil {
		s.settings = map[string]json.RawMessage{}
	}
	s.settings[key] = raw
	return nil
}

func openCutoverEngine(tb testing.TB, dir string) *kb.Engine {
	tb.Helper()
	st, err := kb.NewStore(dir)
	if err != nil {
		tb.Fatalf("open KB %s: %v", dir, err)
	}
	return &kb.Engine{Store: st, Owner: "Cutover Test Owner", Logf: func(string, ...any) {}}
}

func newCutoverCandidate(tb testing.TB, e *kb.Engine, now time.Time) *docwriter.Service {
	tb.Helper()
	adapter := kbdocadapt.New(e)
	socket := filepath.Join(tb.TempDir(), "kb.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		tb.Fatal(err)
	}
	handler := meetingbook.NewSessionHandler(
		func(context.Context) (recordingwire.KBDocStore, error) { return adapter, nil },
		func(context.Context) (any, error) { return e.RecordingCore(), nil },
	)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer cutover-grant" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	tb.Cleanup(func() { _ = srv.Close(); _ = ln.Close() })
	client, err := kbport.NewClient(socket, "cutover-grant")
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = client.Close() })
	return docwriter.New(client, docwriter.WithClock(func() time.Time { return now }))
}

func cutoverUpload(rev int64, now time.Time, texts ...string) recordingwire.RecordingUpload {
	u := recordingwire.RecordingUpload{
		Revision: rev, StartedAt: now, Duration: float64(10 * len(texts)), Language: "en-US",
		Device: "phone", Title: "Cutover replay", Complete: false, Kind: recordingwire.RecordingMeeting,
		Attendance: recordingwire.AttendanceParticipant,
	}
	for i, text := range texts {
		u.Segments = append(u.Segments, kbSegment(i, text))
	}
	return u
}

func kbSegment(i int, text string) kbwire.RecordingSegment {
	return kbwire.RecordingSegment{Start: float64(10 * i), End: float64(10*i + 9), Text: text}
}

func candidateUpload(u recordingwire.RecordingUpload) materialalgo.Upload {
	out := materialalgo.Upload{
		Revision: u.Revision, StartedAt: u.StartedAt, Device: u.Device,
		Kind: materialalgo.UploadKind(u.Kind), Title: u.Title, Language: u.Language,
	}
	for _, segment := range u.Segments {
		out.Segments = append(out.Segments, materialalgo.Segment{
			Start: segment.Start, End: segment.End, Text: segment.Text,
		})
	}
	return out
}

func candidateArtifact(in recordingwire.ArtifactUpsert) materialalgo.ArtifactUpsert {
	return materialalgo.ArtifactUpsert{
		ID: materialalgo.ArtifactID(in.ID), Kind: materialalgo.ArtifactKind(in.Kind), Source: materialalgo.ArtifactSource(in.Source), At: in.At,
		SharedAt: in.SharedAt, EndedAt: in.EndedAt, Sharer: in.Sharer, ShareID: materialalgo.ArtifactShareID(in.ShareID),
		MessageID: materialalgo.ArtifactMessageID(in.MessageID), ResourceKey: materialalgo.ArtifactResourceKey(in.ResourceKey), Title: in.Title, URL: in.URL,
		Content: in.Content, Caption: in.Caption, Note: in.Note, UnreadableReason: in.UnreadableReason,
		UsedOwnerToken: in.UsedOwnerToken, OwnerShared: in.OwnerShared,
	}
}

type cutoverProjection struct {
	Segments  []string
	Live      []string
	Artifacts []string
}

func readCutoverProjection(tb testing.TB, e *kb.Engine, id string) cutoverProjection {
	tb.Helper()
	if _, ok := e.Store.Recording(id); !ok {
		tb.Fatalf("recording %s is missing", id)
	}
	out := cutoverProjection{}
	for _, segment := range e.Store.RecordingSegments(id) {
		out.Segments = append(out.Segments, fmt.Sprintf("%.0f:%.0f:%s", segment.Start, segment.End, segment.Text))
	}
	w := writers.New(e.RecordingCore(), nil)
	live, _, err := w.LiveRead(id)
	if err != nil {
		tb.Fatalf("LiveRead: %v", err)
	}
	for _, segment := range live.Segments {
		out.Live = append(out.Live, fmt.Sprintf("%.0f:%s", segment.Start, segment.Text))
	}
	arts, _, err := e.ArtifactsRead(id)
	if err != nil {
		tb.Fatalf("ArtifactsRead: %v", err)
	}
	queued := map[int]int{}
	for _, art := range w.ArtifactsForRoom(id) {
		queued[art.N] = art.Version
	}
	for _, art := range arts {
		out.Artifacts = append(out.Artifacts, fmt.Sprintf("%d:v%d:%s:%s:%s", art.N, queued[art.N], art.Title, art.URL, art.Content))
	}
	sort.Strings(out.Artifacts)
	return out
}

func putLegacyReplay(tb testing.TB, w *writers.Writers, u recordingwire.RecordingUpload, now time.Time) {
	tb.Helper()
	out, err := w.PutRecording(cutoverReplayID, u, now)
	if err != nil || out.Status != recordingwire.RecordingStored {
		tb.Fatalf("legacy PutRecording status=%q err=%v", out.Status, err)
	}
}

func putCandidateReplay(tb testing.TB, svc *docwriter.Service, u recordingwire.RecordingUpload) {
	tb.Helper()
	out, err := svc.PutRecording(context.Background(), docwriter.PutRecordingRequest{
		ID: cutoverReplayID, Upload: candidateUpload(u), Duration: u.Duration, Complete: u.Complete,
		Attendance: u.Attendance,
	})
	if err != nil || out.Status != docwriter.StatusStored {
		tb.Fatalf("candidate PutRecording status=%q err=%v", out.Status, err)
	}
}

func seedCutoverArtifact(tb testing.TB, ctx context.Context, w *writers.Writers, svc *docwriter.Service, title, url, content string) recordingwire.ArtifactUpsert {
	tb.Helper()
	in := recordingwire.ArtifactUpsert{
		ID: recordingwire.ArtifactID("share:" + url), Kind: recordingwire.ArtifactDoc, Source: recordingwire.ArtifactSourceMagicShare,
		At: 20, SharedAt: time.Date(2026, 12, 23, 12, 5, 0, 0, time.UTC), Sharer: "Alex",
		ShareID: recordingwire.ArtifactShareID("doc-" + title), Title: title, URL: url, Content: content,
	}
	if w != nil {
		if _, _, err := w.ArtifactUpsert(cutoverReplayID, in); err != nil {
			tb.Fatalf("legacy ArtifactUpsert: %v", err)
		}
	}
	if svc != nil {
		if _, err := svc.AddArtifact(ctx, cutoverReplayID, candidateArtifact(in)); err != nil {
			tb.Fatalf("candidate AddArtifact: %v", err)
		}
	}
	return in
}

// TestRecordingCutoverDifferentialReplay runs the same deterministic upload, live-line and artifact replay in two
// independent directories through the legacy and candidate writers, then compares durable read projections. Repeated
// positions and identical artifact updates must not add segments or bump the room-delivery version.
func TestRecordingCutoverDifferentialReplay(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	root := t.TempDir()
	legacyDir := filepath.Join(root, "legacy")
	candidateDir := filepath.Join(root, "candidate")
	for _, dir := range []string{legacyDir, candidateDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	legacyEngine := openCutoverEngine(t, legacyDir)
	candidateEngine := openCutoverEngine(t, candidateDir)
	legacy := writers.New(legacyEngine.RecordingCore(), nil)
	candidate := newCutoverCandidate(t, candidateEngine, now)

	upload := cutoverUpload(1, now, "Ada opened the replay.", "Grace checked the continuation.")
	putLegacyReplay(t, legacy, upload, now)
	putCandidateReplay(t, candidate, upload)
	for _, w := range []*writers.Writers{legacy, writers.New(candidateEngine.RecordingCore(), nil)} {
		if _, _, err := w.LiveAppend(cutoverReplayID, 0, []recordingwire.LiveSegment{{Start: 0, End: 2, Text: "first live line"}}); err != nil {
			t.Fatalf("LiveAppend: %v", err)
		}
	}
	if _, err := candidate.LiveAppend(ctx, cutoverReplayID, 0, []docwriter.LiveSegment{{Start: 0, End: 2, Text: "first live line"}}); err != nil {
		t.Fatalf("candidate LiveAppend: %v", err)
	}
	seedCutoverArtifact(t, ctx, legacy, nil, "Runbook", "https://docs.example.com/doc/runbook", "first artifact body")
	seedCutoverArtifact(t, ctx, nil, candidate, "Runbook", "https://docs.example.com/doc/runbook", "first artifact body")

	// Identical retries: no new transcript/live positions and no new artifact version.
	putLegacyReplay(t, legacy, upload, now)
	putCandidateReplay(t, candidate, upload)
	if _, _, err := legacy.LiveAppend(cutoverReplayID, 0, []recordingwire.LiveSegment{{Start: 0, End: 2, Text: "first live line"}}); err != nil {
		t.Fatalf("legacy LiveAppend replay: %v", err)
	}
	if _, err := candidate.LiveAppend(ctx, cutoverReplayID, 0, []docwriter.LiveSegment{{Start: 0, End: 2, Text: "first live line"}}); err != nil {
		t.Fatalf("candidate LiveAppend replay: %v", err)
	}
	seedCutoverArtifact(t, ctx, legacy, nil, "Runbook", "https://docs.example.com/doc/runbook", "first artifact body")
	seedCutoverArtifact(t, ctx, nil, candidate, "Runbook", "https://docs.example.com/doc/runbook", "first artifact body")

	gotLegacy := readCutoverProjection(t, legacyEngine, cutoverReplayID)
	gotCandidate := readCutoverProjection(t, candidateEngine, cutoverReplayID)
	if !reflect.DeepEqual(gotLegacy, gotCandidate) {
		t.Fatalf("differential replay mismatch:\nlegacy=%+v\ncandidate=%+v", gotLegacy, gotCandidate)
	}
	if len(gotLegacy.Segments) != 2 || len(gotLegacy.Live) != 1 || len(gotLegacy.Artifacts) != 1 {
		t.Fatalf("retry duplicated replay data: %+v", gotLegacy)
	}
	if !strings.Contains(gotLegacy.Artifacts[0], ":v1:") {
		t.Fatalf("identical artifact retry changed its delivery version: %+v", gotLegacy.Artifacts)
	}
}

// TestRecordingCutoverSameDirectoryContinuation sequences real legacy -> candidate -> legacy writes on one KB. The
// writer selection and expected directory are read through the same Manager setting used by the cutover command; with
// PERSONA_TEST_DATABASE_URL set this owns and migrates an isolated PostgreSQL database.
func TestRecordingCutoverSameDirectoryContinuation(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	knowledge := &cutoverKnowledge{dir: dir}
	ports := meetingbook.NewRecordingBridgeProvider(nil, knowledge, nil, nil, nil, nil)
	directoryID, err := ports.DirectoryID(ctx)
	if err != nil {
		t.Fatalf("directory identity: %v", err)
	}

	var settingStore meetingbook.WriterSettingReader
	mem := &cutoverMemorySettings{}
	settingStore = mem
	var database *db.DB
	if base := os.Getenv(dbtest.Env); base != "" {
		runCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		url, drop, err := dbtest.Own(runCtx, base)
		cancel()
		if err != nil {
			t.Fatalf("own isolated PostgreSQL database: %v", err)
		}
		t.Cleanup(drop)
		database, err = db.Open(ctx, url, db.ManagerSet, db.WithLogf(t.Logf))
		if err != nil {
			t.Fatalf("open isolated PostgreSQL ManagerSet: %v", err)
		}
		t.Cleanup(database.Close)
		settingStore = database
		t.Logf("writer selection uses an isolated PostgreSQL database")
	} else {
		t.Logf("writer selection uses the in-memory revisioned-setting double; %s was not set", dbtest.Env)
	}

	selectWriter := func(mode meetingbook.WriterMode) {
		t.Helper()
		setting := meetingbook.WriterSetting{Mode: mode, DirectoryID: extwire.RecordingDirectoryID(directoryID)}
		if database != nil {
			if err := database.PutSetting(ctx, meetingbook.WriterSettingKey, setting); err != nil {
				t.Fatalf("persist writer %s: %v", mode, err)
			}
		} else if err := mem.put(ctx, meetingbook.WriterSettingKey, setting); err != nil {
			t.Fatalf("persist writer %s: %v", mode, err)
		}
		loaded, err := meetingbook.LoadWriterSetting(ctx, settingStore)
		if err != nil || loaded.Mode != mode || string(loaded.DirectoryID) != directoryID {
			t.Fatalf("loaded writer setting=%+v err=%v", loaded, err)
		}
		runtime, err := meetingbook.NewConfiguredRecordingRuntime(ctx, true, settingStore, ports)
		if err != nil || runtime.Selected() != mode {
			t.Fatalf("runtime writer=%q err=%v, want %s", runtime.Selected(), err, mode)
		}
	}
	open := func() *kb.Engine {
		e := openCutoverEngine(t, dir)
		knowledge.set(e)
		return e
	}

	// Legacy creates the recording, live position 0 and artifact 1.
	e := open()
	selectWriter(meetingbook.WriterLegacy)
	legacy := writers.New(e.RecordingCore(), nil)
	first := cutoverUpload(1, now, "legacy first segment", "legacy second segment")
	putLegacyReplay(t, legacy, first, now)
	if _, _, err := legacy.LiveAppend(cutoverReplayID, 0, []recordingwire.LiveSegment{{Start: 0, End: 2, Text: "legacy live"}}); err != nil {
		t.Fatal(err)
	}
	seedCutoverArtifact(t, ctx, legacy, nil, "Legacy doc", "https://docs.example.com/doc/legacy", "legacy artifact")

	// Candidate reopens the same directory, continues revision 2, appends live position 1 and artifact 2.
	e = open()
	selectWriter(meetingbook.WriterCandidate)
	candidate := newCutoverCandidate(t, e, now.Add(time.Minute))
	second := cutoverUpload(2, now, "legacy first segment", "legacy second segment", "candidate third segment")
	putCandidateReplay(t, candidate, second)
	if _, err := candidate.LiveAppend(ctx, cutoverReplayID, 1, []docwriter.LiveSegment{{Start: 2, End: 4, Text: "candidate live"}}); err != nil {
		t.Fatalf("candidate live continuation: %v", err)
	}
	seedCutoverArtifact(t, ctx, nil, candidate, "Candidate doc", "https://docs.example.com/doc/candidate", "candidate artifact")

	// Legacy rolls back on the same files, reads both writers' state and writes revision 3 on top of it.
	e = open()
	selectWriter(meetingbook.WriterLegacy)
	legacy = writers.New(e.RecordingCore(), nil)
	projection := readCutoverProjection(t, e, cutoverReplayID)
	if len(projection.Segments) != 3 || len(projection.Live) != 2 || len(projection.Artifacts) != 2 {
		t.Fatalf("rollback readback lost data: %+v", projection)
	}
	third := cutoverUpload(3, now, "legacy first segment", "legacy second segment", "candidate third segment", "legacy after rollback")
	putLegacyReplay(t, legacy, third, now.Add(2*time.Minute))
	if _, _, err := legacy.LiveAppend(cutoverReplayID, 2, []recordingwire.LiveSegment{{Start: 4, End: 6, Text: "legacy rollback live"}}); err != nil {
		t.Fatalf("legacy live after rollback: %v", err)
	}
	final := readCutoverProjection(t, e, cutoverReplayID)
	if len(final.Segments) != 4 || len(final.Live) != 3 || len(final.Artifacts) != 2 {
		t.Fatalf("legacy continuation after candidate failed: %+v", final)
	}
	if final.Segments[3] == projection.Segments[2] || !strings.Contains(final.Segments[3], "legacy after rollback") {
		t.Fatalf("new legacy segment is not continuous: %+v", final.Segments)
	}
}
