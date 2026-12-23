//go:build !persona_without_recording && !persona_core_only && !windows

package all

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/kbport"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	c5dRTOrdinary  = "6f1c2a3b-0000-4000-8000-000000005d10"
	c5dRTMeeting   = "6f1c2a3b-0000-4000-8000-000000005d11"
	c5dRTDeleted   = "6f1c2a3b-0000-4000-8000-000000005d12"
	c5dRTAudio     = "6f1c2a3b-0000-4000-8000-000000005d13"
	c5dRTActive    = "6f1c2a3b-0000-4000-8000-000000005d14"
	c5dRTCandidate = "6f1c2a3b-0000-4000-8000-000000005d15"
	c5dRTDay       = "6f1c2a3b-0000-4000-8000-000000005d16"
	c5dRTSpace     = "6f1c2a3b-0000-4000-8000-000000005d17"
)

type c5dRTKnowledge struct {
	dir    string
	spaces *db.DB

	sessionOnce sync.Once
	sessions    *meetingsessionapp.Service

	mu     sync.RWMutex
	engine *kb.Engine
}

type c5dRTUploadAuthority struct{ *meetingbook.Ports }

func (k *c5dRTKnowledge) Get(context.Context) (*kb.Engine, error) {
	k.mu.RLock()
	e := k.engine
	k.mu.RUnlock()
	if e == nil {
		return nil, errors.New("C5d round-trip KB is not open")
	}
	return e, nil
}

func (k *c5dRTKnowledge) Dir() string { return k.dir }

func (k *c5dRTKnowledge) set(e *kb.Engine) {
	k.mu.Lock()
	k.engine = e
	k.mu.Unlock()
}

type c5dRTTranscribers struct{}

func (c5dRTTranscribers) TranscriptionInstall(ref string) string {
	if ref == "" {
		return ""
	}
	return "c5d-test-install"
}

func c5dRTPorts(knowledge *c5dRTKnowledge) *meetingbook.Ports {
	knowledge.sessionOnce.Do(func() {
		knowledge.sessions = meetingsessionapp.NewService(nil)
	})
	ports := meetingbook.NewRecordingBridgeProvider(
		func() *meetingsessionapp.Service { return knowledge.sessions },
		knowledge,
		func() context.Context { return context.Background() },
		func() []string { return nil },
		func(context.Context) (string, string, error) {
			return "transcribe.c5d-roundtrip", "c5d-test-install", nil
		},
		c5dRTTranscribers{},
	)
	if knowledge.spaces != nil {
		ports.WithSpaceOwnership(func(ctx context.Context, rawID string) (bool, error) {
			id, ok := kb.RecordingID(rawID)
			if !ok {
				return false, kb.ErrBadRecording
			}
			_, found, err := knowledge.spaces.SpaceRecording(ctx, string(id))
			return found, err
		})
	}
	return ports.WithC5c2Assistant(c5dRTUploadAuthority{ports})
}

func c5dRTOpenEngine(t *testing.T, dir string) *kb.Engine {
	t.Helper()
	st, err := kb.NewStore(dir)
	if err != nil {
		t.Fatalf("open fixed KB %s: %v", dir, err)
	}
	return &kb.Engine{
		Store:              st,
		Owner:              "C5d Test Owner",
		Logf:               func(string, ...any) {},
		TranscriptionReady: func() bool { return false },
	}
}

type c5dRTLegacy struct {
	module *recordingModule
	cancel context.CancelFunc
}

func c5dRTNewLegacy(t *testing.T, dir string, constructions *atomic.Int32) *c5dRTLegacy {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	m := &recordingModule{
		t: t, ctx: ctx, dir: dir, mux: http.NewServeMux(), reply: "{}",
	}
	constructions.Add(1)
	layer, ok := recordinghost.New(moduleswitch.Set{}, m, recordingModuleKnobs(m))
	if !ok {
		cancel()
		t.Fatal("recordinghost.New did not construct the real legacy Layer")
	}
	m.layer = layer
	m.reopen(false)
	layer.Routes(func(http.ResponseWriter, *http.Request) recordingwire.SyncStore { return m.engine() })
	out := &c5dRTLegacy{module: m, cancel: cancel}
	t.Cleanup(func() {
		cancel()
		waitCtx, waitCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer waitCancel()
		if err := layer.Wait(waitCtx); err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("legacy Layer cleanup: %v", err)
		}
	})
	return out
}

type c5dRTStartRecord struct {
	pid    int
	socket string
	runID  string
	paused bool
	token  string
}

type c5dRTStarts struct {
	dir        string
	executable string
}

func c5dRTBuildPersonad(t *testing.T, root string) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	serverRoot, err := filepath.Abs(filepath.Join(wd, "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "personad")
	cmd := exec.Command("go", "build", "-o", binary, "./cmd/personad")
	cmd.Dir = serverRoot
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build personad: %v\n%s", err, out)
	}
	return binary
}

func c5dRTinstallStartWrapper(t *testing.T, root, personad string) *c5dRTStarts {
	t.Helper()
	state := filepath.Join(root, "candidate-starts")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(root, "personad-c5d-wrapper.sh")
	script := fmt.Sprintf(`#!/bin/sh
umask 077
if [ "$PERSONA_PLUGIN_ID" = "recording" ]; then
  pid="$$"
  printf '%%s\t%%s\t%%s\t%%s\n' "$pid" "$PERSONA_PLUGIN_SOCKET" "$PERSONA_RECORDING_C5D_RUN_ID" "$PERSONA_RECORDING_C5D_PAUSED_START" >> %s
  if [ -n "$PERSONA_SESSION_BRIDGE_TOKEN" ]; then
    printf '%%s' "$PERSONA_SESSION_BRIDGE_TOKEN" > %s/session-$pid.token
  fi
fi
exec %s "$@"
`, c5dRTShellQuote(filepath.Join(state, "starts.tsv")), c5dRTShellQuote(state), c5dRTShellQuote(personad))
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return &c5dRTStarts{dir: state, executable: wrapper}
}

func c5dRTShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (s *c5dRTStarts) records(t *testing.T) []c5dRTStartRecord {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(s.dir, "starts.tsv"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []c5dRTStartRecord
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 1 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			t.Fatalf("bad candidate PID record: %v", err)
		}
		rec := c5dRTStartRecord{pid: pid}
		if len(fields) > 1 {
			rec.socket = fields[1]
		}
		if len(fields) > 2 {
			rec.runID = fields[2]
		}
		if len(fields) > 3 {
			rec.paused = fields[3] == "1"
		}
		token, err := os.ReadFile(filepath.Join(s.dir, "session-"+strconv.Itoa(pid)+".token"))
		if err == nil {
			rec.token = string(token)
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		out = append(out, rec)
	}
	return out
}

func (s *c5dRTStarts) count(t *testing.T) int { return len(s.records(t)) }

func (s *c5dRTStarts) latest(t *testing.T) c5dRTStartRecord {
	t.Helper()
	records := s.records(t)
	if len(records) == 0 {
		t.Fatal("no recording candidate process start was recorded")
	}
	return records[len(records)-1]
}

func c5dRTWait(t *testing.T, what string, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if condition() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		select {
		case <-ticker.C:
		case <-t.Context().Done():
			t.Fatalf("context canceled waiting for %s", what)
		}
	}
}

type c5dRTLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *c5dRTLog) logf(format string, args ...any) {
	l.mu.Lock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
	if len(l.lines) > 400 {
		l.lines = l.lines[len(l.lines)-400:]
	}
	l.mu.Unlock()
}

func (l *c5dRTLog) dump(t *testing.T) {
	t.Helper()
	if !t.Failed() {
		return
	}
	l.mu.Lock()
	lines := append([]string(nil), l.lines...)
	l.mu.Unlock()
	for _, line := range lines {
		t.Logf("manager: %s", line)
	}
}

type c5dRTGeneration struct {
	t       *testing.T
	manager *extmgr.Manager
	runtime *meetingbook.RecordingRuntime
	cancel  context.CancelFunc
	done    chan struct{}
	restart chan struct{}
	log     *c5dRTLog
	server  *httptest.Server
	client  *http.Client
}

func c5dRTStartGeneration(t *testing.T, root string, database *db.DB, runtime *meetingbook.RecordingRuntime,
	bridge func() any, executable string, modules ...moduleswitch.Set) *c5dRTGeneration {
	t.Helper()
	runCtx, cancel := context.WithCancel(context.Background())
	restart := make(chan struct{}, 1)
	log := &c5dRTLog{}
	opts := extmgr.Options{
		Dir:               root,
		Config:            &extmgr.Config{},
		Store:             database,
		Logf:              log.logf,
		RecordingRuntime:  runtime,
		RecordingCapture:  runtime.Capture,
		RecordingBridge:   bridge,
		BuiltinExecutable: executable,
		RestartManager: func() {
			select {
			case restart <- struct{}{}:
			default:
			}
			cancel()
		},
	}
	if len(modules) > 0 {
		opts.Modules = modules[0]
	}
	manager := extmgr.New(opts)
	g := &c5dRTGeneration{
		t: t, manager: manager, runtime: runtime, cancel: cancel,
		done: make(chan struct{}), restart: restart, log: log,
	}
	go func() {
		defer close(g.done)
		if err := manager.Run(runCtx); err != nil && !errors.Is(err, context.Canceled) {
			log.logf("Run returned %v", err)
		}
	}()
	select {
	case <-manager.Started():
	case <-manager.Stopped():
		log.dump(t)
		cancel()
		t.Fatal("Manager stopped before Started")
	case <-time.After(90 * time.Second):
		log.dump(t)
		cancel()
		t.Fatal("Manager did not start within 90s")
	}
	g.server = httptest.NewServer(manager)
	g.client = g.server.Client()
	t.Cleanup(func() { g.stop() })
	return g
}

func (g *c5dRTGeneration) stop() {
	if g == nil {
		return
	}
	if g.server != nil {
		g.server.Close()
		g.server = nil
	}
	g.cancel()
	select {
	case <-g.done:
	case <-time.After(30 * time.Second):
		g.log.dump(g.t)
		g.t.Errorf("Manager did not stop within 30s")
	}
	g.log.dump(g.t)
}

func (g *c5dRTGeneration) waitStopped() {
	g.t.Helper()
	select {
	case <-g.done:
	case <-time.After(45 * time.Second):
		g.log.dump(g.t)
		g.t.Fatal("Manager did not finish its cold restart")
	}
}

func (g *c5dRTGeneration) request(method, path string, body any) (int, []byte) {
	g.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			g.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, g.server.URL+path, reader)
	if err != nil {
		g.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(extwire.HeaderRole, "full")
	req.Header.Set(extwire.HeaderOwner, "1")
	req.Header.Set(extwire.HeaderAdmin, "1")
	resp, err := g.client.Do(req)
	if err != nil {
		return 0, []byte(err.Error())
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, raw
}

func (g *c5dRTGeneration) mustStatus(method, path string, body any, want int) []byte {
	g.t.Helper()
	status, response := g.request(method, path, body)
	if status != want {
		g.log.dump(g.t)
		g.t.Fatalf("%s %s status %d, want %d; response=%s", method, path, status, want, response)
	}
	return response
}

func (g *c5dRTGeneration) enableRecording() {
	g.t.Helper()
	g.mustStatus(http.MethodPut, "/api/v1/admin/extensions/recording/enabled",
		map[string]any{"enabled": true, "cascade": false}, http.StatusOK)
}

func (g *c5dRTGeneration) disableRecording() {
	g.t.Helper()
	g.mustStatus(http.MethodPut, "/api/v1/admin/extensions/recording/enabled",
		map[string]any{"enabled": false, "cascade": false}, http.StatusOK)
}

func (g *c5dRTGeneration) drain(target meetingbook.WriterMode) extmgr.ExtensionDrainReport {
	g.t.Helper()
	return g.manager.DrainExtensions(g.t.Context(), extmgr.ExtensionDrainRequest{
		ExtensionIDs:    []wireids.ExtensionID{wireids.ExtensionID("recording")},
		RecordingWriter: string(target),
		Reason:          "c5d-same-directory-round-trip",
		TimeoutMS:       30000,
	})
}

func (g *c5dRTGeneration) requireTrial(report extmgr.ExtensionDrainReport, target meetingbook.WriterMode) {
	g.t.Helper()
	if !report.AllSafe || !report.Drained || report.RecordingTrial == nil {
		g.log.dump(g.t)
		g.t.Fatalf("writer trial to %s failed: all_safe=%v drained=%v trial=%+v items=%+v",
			target, report.AllSafe, report.Drained, report.RecordingTrial, report.Extensions)
	}
	trial := report.RecordingTrial
	if trial.Mode != string(target) || !trial.RestartRequired || trial.Directory == "" {
		g.t.Fatalf("invalid trial result: %+v", trial)
	}
	raw, err := json.Marshal(trial.Receipt)
	if err != nil {
		g.t.Fatal(err)
	}
	var receipt meetingbook.DrainReceipt
	if err := json.Unmarshal(raw, &receipt); err != nil {
		g.t.Fatal(err)
	}
	if !receipt.ValidForCutover() || receipt.Mode == target || string(receipt.DirectoryID) != trial.Directory {
		g.t.Fatalf("invalid cutover receipt: %+v", receipt)
	}
}

func c5dRTWaitReady(t *testing.T, runtime *meetingbook.RecordingRuntime) (string, uint64) {
	t.Helper()
	c5dRTWait(t, "candidate readiness and route verification", 90*time.Second, runtime.Ready)
	runID, generation := runtime.RunIdentity()
	if runID == "" || generation == 0 {
		t.Fatalf("ready candidate has run identity %q/%d", runID, generation)
	}
	return runID, generation
}

func c5dRTUpload(kind recordingwire.RecordingKind, now time.Time, text string) recordingwire.RecordingUpload {
	u := recordingwire.RecordingUpload{
		Revision: 1, StartedAt: now.Add(-time.Hour), Duration: 60, Language: "en-US",
		Device: "phone", Title: "C5d synthetic " + string(kind), Complete: true, Kind: kind,
		Segments: []kbwireSegment{{Start: 0, End: 10, Text: text}},
	}
	return u
}

// kbwireSegment aliases the wire segment without making the fixture signatures
// harder to read. It is defined as a type alias in the second test file.
type kbwireSegment = kbwire.RecordingSegment

func c5dRTSeed(t *testing.T, legacy *c5dRTLegacy, now time.Time) {
	t.Helper()
	w := legacy.module.writers()
	ctx := t.Context()
	ordinary := c5dRTUpload(recordingwire.RecordingNote, now, "ordinary recording survives the writer round trip")
	if put, err := w.PutRecording(c5dRTOrdinary, ordinary, now); err != nil || put.Status != recordingwire.RecordingStored {
		t.Fatalf("seed ordinary recording: put=%+v err=%v", put, err)
	}

	meeting := c5dRTUpload(recordingwire.RecordingMeeting, now, "Ada and Grace review durable speaker turns")
	meeting.Attendance = recordingwire.AttendanceParticipant
	meeting.AttendingSession = &recordingwire.SessionRef{MachineID: "c5d-machine", SessionID: "c5d-session"}
	meeting.Private = boolPtr(false)
	meeting.SetTranscription(recordingwire.TranscriptionHub, nil)
	if put, err := w.PutRecording(c5dRTMeeting, meeting, now); err != nil || put.Status != recordingwire.RecordingStored {
		t.Fatalf("seed meeting: put=%+v err=%v", put, err)
	}
	segments := []kbwireSegment{{Start: 0, End: 35, Text: "Ada opened the review."}, {Start: 36, End: 72, Text: "Grace described durable offsets."}}
	if _, err := w.HubTranscriptPutWithTiming(c5dRTMeeting, recordingwire.HubPassFinal, recordingwire.TimingTurn, segments); err != nil {
		t.Fatalf("seed final transcript: %v", err)
	}
	if changed, err := w.ImportSpeakerTurns(c5dRTMeeting, recordingwire.SpeakerTurnsImportRequest{
		Run: "c5d-seed-run", Engine: "c5d-test-transcriber", Source: recordingwire.SpeakerSourceHub,
		Covered: []recordingwire.SpeakerSpan{{0, 72}},
		Turns:   []recordingwire.RawSpeakerTurn{{Start: 0, End: 35, Cluster: "c1"}, {Start: 36, End: 72, Cluster: "c2"}},
	}, now); err != nil || !changed {
		t.Fatalf("seed speaker turns: changed=%v err=%v", changed, err)
	}

	day := c5dRTUpload(recordingwire.RecordingDay, now, "all-day segment for recap ownership")
	day.Day = "2026-12-23"
	day.TZ = "UTC"
	day.Part = 1
	day.Coverage = &recordingwire.RecordingCoverage{To: 3600}
	if put, err := w.PutRecording(c5dRTDay, day, now); err != nil || put.Status != recordingwire.RecordingStored {
		t.Fatalf("seed day recording: put=%+v err=%v", put, err)
	}
	// Keep a real pending silent regeneration target durable across both writer
	// generations. Its future At prevents the background model lane from
	// consuming this fixture while the test is running.
	dayRecording, ok := legacy.module.engine().Store.Recording(c5dRTDay)
	if !ok {
		t.Fatal("day recording disappeared before pending recap update")
	}
	dayRecording.RecapState = recordingwire.MinutesPending
	dayRecording.RecapAsks++
	dayRecording.RecapDue = &recordingwire.RecapTarget{
		N: 1, Reason: recordingwire.RecapDueAsked, Base: dayRecording.Revision, Revision: dayRecording.Revision,
		To: 3600, At: now.Add(24 * time.Hour), Silent: true,
	}
	if err := legacy.module.engine().RecordingCore().PutMeta(dayRecording); err != nil {
		t.Fatalf("seed pending silent recap: %v", err)
	}

	deleted := c5dRTUpload(recordingwire.RecordingNote, now, "deleted recording must stay deleted")
	if _, err := w.PutRecording(c5dRTDeleted, deleted, now); err != nil {
		t.Fatalf("seed deleted recording: %v", err)
	}
	if ok, err := legacy.module.engine().DeleteRecording(c5dRTDeleted, now); err != nil || !ok {
		t.Fatalf("delete seed recording: ok=%v err=%v", ok, err)
	}

	audio := c5dRTUpload(recordingwire.RecordingMeeting, now, "PCM range with a deliberate hole")
	audio.Complete = false
	audio.SetTranscription(recordingwire.TranscriptionHub, nil)
	if put, err := w.PutRecording(c5dRTAudio, audio, now); err != nil || put.Status != recordingwire.RecordingStored {
		t.Fatalf("seed audio meeting: put=%+v err=%v", put, err)
	}
	aw, err := w.AudioOpen(c5dRTAudio)
	if err != nil {
		t.Fatalf("open audio writer: %v", err)
	}
	if err := aw.Write(0, c5dRTPCM(0, recordingwire.AtSample(1))); err != nil {
		t.Fatalf("write first PCM range: %v", err)
	}
	if _, err := aw.Sync(); err != nil {
		t.Fatalf("confirm first PCM range: %v", err)
	}
	if err := aw.Write(3, c5dRTPCM(recordingwire.AtSample(3), recordingwire.AtSample(1))); err != nil {
		t.Fatalf("write second PCM range after hole: %v", err)
	}
	if _, err := aw.Sync(); err != nil {
		t.Fatalf("confirm second PCM range: %v", err)
	}
	if err := aw.Close(); err != nil {
		t.Fatalf("close audio writer: %v", err)
	}
	if _, err := legacy.module.layer.Capture().Stop(ctx, c5dRTAudio); err != nil {
		t.Fatalf("stop audio capture before cutover: %v", err)
	}
}

func boolPtr(v bool) *bool { return &v }

func c5dRTPCM(from, samples int64) []byte {
	out := make([]byte, 2*samples)
	for i := range samples {
		value := uint16((from+i)*7 + 1)
		out[2*i] = byte(value)
		out[2*i+1] = byte(value >> 8)
	}
	return out
}

func c5dRTAudioEvidence(t *testing.T, st *kb.Store, label string) (kb.AudioRangeState, []byte, []byte) {
	t.Helper()
	state, err := st.AudioState(c5dRTAudio)
	if err != nil {
		t.Fatalf("%s audio state: %v", label, err)
	}
	first, err := st.AudioReadRange(c5dRTAudio, 0, 2*recordingwire.AtSample(1))
	if err != nil {
		t.Fatalf("%s read first PCM range: %v", label, err)
	}
	secondFrom := recordingwire.AtSample(3)
	second, err := st.AudioReadRange(c5dRTAudio, secondFrom, 2*recordingwire.AtSample(1))
	if err != nil {
		t.Fatalf("%s read second PCM range: %v", label, err)
	}
	return state, first.PCM(), second.PCM()
}

type c5dRTFileState map[string]string

func c5dRTSnapshotKB(t *testing.T, dir string) c5dRTFileState {
	t.Helper()
	out := c5dRTFileState{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if entry.IsDir() && entry.Name() == ".search" {
			return filepath.SkipDir
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			out[rel+"/"] = fmt.Sprintf("dir:%d", info.ModTime().UnixNano())
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		out[rel] = fmt.Sprintf("file:%d:%d:%s", info.Size(), info.ModTime().UnixNano(), hex.EncodeToString(sum[:]))
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot KB: %v", err)
	}
	return out
}

func c5dRTChangedFiles(before, after c5dRTFileState) []string {
	var changed []string
	for path, value := range after {
		if before[path] != value {
			changed = append(changed, path)
		}
	}
	for path := range before {
		if _, ok := after[path]; !ok {
			changed = append(changed, "-"+path)
		}
	}
	sort.Strings(changed)
	return changed
}

func c5dRTOldGrantRejected(t *testing.T, socket, token string) error {
	t.Helper()
	conn, err := net.DialTimeout("unix", socket, 2*time.Second)
	if err != nil {
		return err
	}
	_ = conn.Close()
	client, err := kbport.NewClient(socket, token)
	if err != nil {
		return err
	}
	defer client.Close()
	_, err = client.ReadSnapshot(t.Context(), kbdoc.DomainID(c5dRTMeeting), kbdoc.DocMeta)
	return err
}
