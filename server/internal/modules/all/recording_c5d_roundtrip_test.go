//go:build !persona_without_recording && !persona_core_only && !windows

package all

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/kbport"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// TestRecordingC5dSameDirectoryRoundTrip exercises the production quiesce,
// durable selection, candidate process, grant and restart paths against one
// PostgreSQL database and one immutable KB directory. It never substitutes a
// fake selector, drain receipt, KB commit or grant validator.
func TestRecordingC5dSameDirectoryRoundTrip(t *testing.T) {
	baseURL := os.Getenv(dbtest.Env)
	if baseURL == "" {
		t.Skip(dbtest.Env + " not set; the required CI server_test_env invocation provides PostgreSQL")
	}
	ctx := t.Context()
	root, err := os.MkdirTemp("", "pc5d-roundtrip-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	kbDir := filepath.Join(root, "knowledge")
	if err := os.MkdirAll(kbDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Own a database even when the package TestMain already supplied one, so
	// this test is isolated under both the shared and per-run DB conventions.
	runCtx, cancelDB := context.WithTimeout(context.Background(), 2*time.Minute)
	url, dropDB, err := dbtest.Own(runCtx, baseURL)
	cancelDB()
	if err != nil {
		t.Fatalf("own PostgreSQL database: %v", err)
	}
	t.Cleanup(dropDB)
	database, err := db.Open(ctx, url, db.ManagerSet, db.WithLogf(t.Logf))
	if err != nil {
		t.Fatalf("open PostgreSQL ManagerSet: %v", err)
	}
	t.Cleanup(database.Close)

	personad := c5dRTBuildPersonad(t, root)
	starts := c5dRTinstallStartWrapper(t, root, personad)
	knowledge := &c5dRTKnowledge{dir: kbDir, spaces: database}
	var legacyConstructions atomic.Int32

	newRuntime := func(enabled bool) *meetingbook.RecordingRuntime {
		t.Helper()
		runtime, err := meetingbook.NewConfiguredRecordingRuntime(ctx, enabled, database, c5dRTPorts(knowledge))
		if err != nil {
			t.Fatalf("configure recording writer selection: %v", err)
		}
		return runtime
	}
	newEngine := func() *kb.Engine {
		e := c5dRTOpenEngine(t, kbDir)
		knowledge.set(e)
		return e
	}
	waitCandidateStarts := func(want int) {
		t.Helper()
		c5dRTWait(t, "real recording candidate process start", 60*time.Second, func() bool {
			return starts.count(t) >= want
		})
	}

	// A: default legacy startup, with no candidate production process.
	firstLegacy := c5dRTNewLegacy(t, kbDir, &legacyConstructions)
	firstEngine := firstLegacy.module.engine()
	knowledge.set(firstEngine)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	c5dRTSeed(t, firstLegacy, now)
	if _, err := database.PutSpaceRecording(ctx, db.SpaceRecording{
		ID: c5dRTSpace, Slug: "c5d-space", FileName: "c5d-space.m4a", Revision: 1,
		StartedAt: now.Add(-time.Hour), Complete: true, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("seed real Space ownership row: %v", err)
	}
	ports := c5dRTPorts(knowledge)
	if owner, err := ports.ClassifyUpload(ctx, c5dRTSpace, []byte(`{}`)); err != nil || owner != meetingbook.UploadSpace {
		t.Fatalf("Space upload classification = %d, %v; want UploadSpace", owner, err)
	}
	if owner, err := ports.ClassifyUpload(ctx, c5dRTOrdinary, []byte(`{}`)); err != nil || owner != meetingbook.UploadKB {
		t.Fatalf("ordinary upload classification = %d, %v; want UploadKB", owner, err)
	}
	runtimeLegacy := newRuntime(true)
	runtimeLegacy.BindLegacy(firstLegacy.module.layer)
	if !runtimeLegacy.Ready() || runtimeLegacy.Selected() != meetingbook.WriterLegacy {
		t.Fatalf("legacy runtime not ready: selected=%s ready=%v err=%v",
			runtimeLegacy.Selected(), runtimeLegacy.Ready(), runtimeLegacy.SelectionError())
	}
	genA := c5dRTStartGeneration(t, root, database, runtimeLegacy,
		func() any { return c5dRTPorts(knowledge) }, startsPath(starts))
	if got := legacyConstructions.Load(); got != 1 {
		t.Fatalf("legacy constructions at A = %d, want 1", got)
	}
	if got := starts.count(t); got != 0 {
		t.Fatalf("candidate starts in legacy mode = %d, want 0", got)
	}

	// C: a real incomplete capture and an admitted writer call both refuse the
	// trial before the freeze. The original capture remains usable afterwards.
	active := c5dRTUpload(recordingwire.RecordingMeeting, now, "active capture must block cutover")
	active.Complete = false
	active.Kind = recordingwire.RecordingMeeting
	active.Device = recordingwire.DeviceLark
	active.Capture = &recordingwire.MeetingCapture{
		Kind: recordingwire.CaptureKindLark, MeetingID: "c5d-synthetic-meeting", MeetingNo: "c5d-meeting",
		JoinedAt: now.Add(-time.Hour),
	}
	if put, err := firstLegacy.module.layer.Capture().Put(ctx, c5dRTActive, active); err != nil {
		t.Fatalf("open real active capture: %v", err)
	} else if put.Status != recordingwire.RecordingStored {
		t.Fatalf("active capture put = %+v", put)
	}
	activeList, err := firstLegacy.module.layer.Capture().ActiveCaptures(ctx, "")
	if err != nil {
		t.Fatalf("read active captures: %v", err)
	}
	if len(activeList) == 0 {
		t.Fatal("real active capture was not visible to the drain authority")
	}
	release, err := runtimeLegacy.Enter(ctx)
	if err != nil {
		t.Fatalf("enter admitted legacy writer call: %v", err)
	}
	refused := genA.drain(meetingbook.WriterCandidate)
	release()
	if refused.AllSafe || refused.Drained || refused.RecordingTrial != nil || len(refused.Extensions) == 0 ||
		refused.Extensions[0].Error == "" {
		t.Fatalf("active-capture trial was not refused: %+v", refused)
	}
	if !runtimeLegacy.Ready() {
		t.Fatalf("refused trial did not restore the original writer: %+v", refused)
	}
	releaseAfterRefusal, err := runtimeLegacy.Enter(ctx)
	if err != nil {
		t.Fatalf("original writer did not admit work after refused trial: %v", err)
	}
	releaseAfterRefusal()
	if stillActive, err := firstLegacy.module.layer.Capture().ActiveCaptures(ctx, ""); err != nil || len(stillActive) != 1 {
		t.Fatalf("original capture was interrupted by refused trial: active=%d err=%v", len(stillActive), err)
	}
	if _, err := firstLegacy.module.layer.Capture().Stop(ctx, c5dRTActive); err != nil {
		t.Fatalf("stop active capture after refused trial: %v", err)
	}
	c5dRTWait(t, "active capture to reach zero", 30*time.Second, func() bool {
		active, err := firstLegacy.module.layer.Capture().ActiveCaptures(context.Background(), "")
		return err == nil && len(active) == 0
	})

	// D/E: real freeze, authoritative legacy drain receipt, stop, revoke and
	// CAS selection. The Manager then performs its supervised restart callback.
	trial := genA.drain(meetingbook.WriterCandidate)
	genA.requireTrial(trial, meetingbook.WriterCandidate)
	select {
	case <-genA.restart:
	case <-time.After(5 * time.Second):
		t.Fatal("committed trial did not request the supervised Manager restart")
	}
	genA.waitStopped()
	firstLegacy.cancel()
	if _, err := runtimeLegacy.Enter(ctx); !errors.Is(err, meetingbook.ErrRecordingWriterFrozen) {
		t.Fatalf("writer admission after freeze = %v, want ErrRecordingWriterFrozen", err)
	}
	setting, err := meetingbook.LoadWriterSetting(ctx, database)
	if err != nil || setting.Mode != meetingbook.WriterCandidate || setting.DirectoryID == "" {
		t.Fatalf("durable selection = %+v, err=%v", setting, err)
	}
	audioBefore, pcmFirstBefore, pcmSecondBefore := c5dRTAudioEvidence(t, firstEngine.Store, "after legacy drain")

	// F/G: the rowless built-in is enabled by the committed trial and may start
	// during Run. Disable that first run on the live Manager, then re-enable it
	// under KB monitoring. Selection startup has already completed, so this is
	// an ordinary owner switch, not the explicit-disabled startup refusal. Until
	// the host binds the new run identity (immediately before resume), no real KB
	// file may change.
	engineG := newEngine()
	runtimeG := newRuntime(true)
	if runtimeG.Selected() != meetingbook.WriterCandidate || runtimeG.SelectionError() != nil {
		t.Fatalf("candidate restart selection failed: err=%v", runtimeG.SelectionError())
	}
	if _, err := runtimeG.Enter(ctx); err == nil {
		t.Fatal("candidate admitted a write before its run was bound and verified")
	}
	genG := c5dRTStartGeneration(t, root, database, runtimeG,
		func() any { return c5dRTPorts(knowledge) }, startsPath(starts))
	genG.disableRecording()
	oldRunG, oldGenerationG := runtimeG.RunIdentity()
	beforePaused := c5dRTSnapshotKB(t, kbDir)
	startsBeforeResume := starts.count(t)
	genG.enableRecording()
	waitCandidateStarts(startsBeforeResume + 1)
	if start := starts.latest(t); !start.paused {
		t.Fatal("candidate process did not receive the C5d paused-start marker")
	}
	c5dRTWait(t, "a new candidate run binding", 90*time.Second, func() bool {
		// Snapshot before reading run identity: this observation belongs to
		// the interval before the host may issue its resume.
		if changed := c5dRTChangedFiles(beforePaused, c5dRTSnapshotKB(t, kbDir)); len(changed) != 0 {
			t.Fatalf("paused candidate changed KB files before activation: %v", changed)
		}
		runID, generation := runtimeG.RunIdentity()
		return runID != oldRunG || generation != oldGenerationG
	})
	runG, generationG := c5dRTWaitReady(t, runtimeG)
	if len(assistantMigratableRoutes()) != 22 {
		t.Fatalf("migratable route count = %d, want 22", len(assistantMigratableRoutes()))
	}

	// H: candidate reads and modifies old data, creates a new recording through
	// the Manager proxy, and cannot resurrect the real tombstone.
	genG.mustStatus(http.MethodPut, "/api/v1/recordings/"+c5dRTMeeting+"/private",
		map[string]any{"private": true}, http.StatusOK)
	genG.mustStatus(http.MethodPut, "/api/v1/recordings/"+c5dRTMeeting+"/title",
		map[string]any{"title": "C5d candidate renamed the meeting"}, http.StatusOK)
	genG.mustStatus(http.MethodGet, "/api/v1/recordings/"+c5dRTMeeting+"/live", nil, http.StatusOK)
	candidateUpload := c5dRTUpload(recordingwire.RecordingNote, now.Add(time.Hour), "created only by the candidate")
	genG.mustStatus(http.MethodPut, "/api/v1/recordings/"+c5dRTCandidate, candidateUpload, http.StatusOK)
	deletedUpload := c5dRTUpload(recordingwire.RecordingNote, now.Add(time.Hour), "must not resurrect a tombstone")
	deletedUpload.Revision = 2
	genG.mustStatus(http.MethodPut, "/api/v1/recordings/"+c5dRTDeleted, deletedUpload, http.StatusGone)
	if _, ok := engineG.Store.Recording(c5dRTCandidate); !ok {
		t.Fatal("candidate upload did not reach the real KB")
	}
	if _, ok := engineG.Store.Recording(c5dRTDeleted); ok {
		t.Fatal("candidate upload resurrected the deleted recording")
	}
	if !engineG.RecordingCore().Tombstoned(recordingwire.ID(c5dRTDeleted)) {
		t.Fatal("deleted recording tombstone disappeared after candidate writes")
	}
	audioAfterCandidate, pcmFirstCandidate, pcmSecondCandidate := c5dRTAudioEvidence(t, engineG.Store, "candidate")
	c5dRTAudioEqual(t, audioBefore, audioAfterCandidate, pcmFirstBefore, pcmFirstCandidate,
		pcmSecondBefore, pcmSecondCandidate)

	// I: kill the actual child. Admission must fail closed and no legacy Layer
	// may be constructed as a fallback.
	oldGrant := starts.latest(t).token
	if oldGrant == "" {
		t.Fatal("candidate session-bridge grant was not recorded by the process wrapper")
	}
	if err := syscall.Kill(starts.latest(t).pid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill candidate PID: %v", err)
	}
	c5dRTWait(t, "candidate readiness to fail after SIGKILL", 30*time.Second, func() bool {
		return !runtimeG.Ready()
	})
	status, response := genG.request(http.MethodGet, "/api/v1/recordings/"+c5dRTMeeting+"/live", nil)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("request after candidate kill = %d %s, want 503", status, response)
	}
	if got := legacyConstructions.Load(); got != 1 {
		t.Fatalf("legacy constructions after candidate kill = %d, want 1", got)
	}
	genG.stop()

	// J: a fresh Manager in candidate mode gets a new run/generation and grant;
	// the previous generation's bearer credential is rejected by the real UDS.
	engineJ := newEngine()
	runtimeJ := newRuntime(true)
	genJ := c5dRTStartGeneration(t, root, database, runtimeJ,
		func() any { return c5dRTPorts(knowledge) }, startsPath(starts))
	runJ, generationJ := c5dRTWaitReady(t, runtimeJ)
	if _, ok := engineJ.Store.Recording(c5dRTCandidate); !ok {
		t.Fatal("candidate restart lost the candidate-created recording")
	}
	if day, ok := engineJ.Store.Recording(c5dRTDay); !ok || day.Day != "2026-12-23" {
		t.Fatalf("candidate restart lost the day recording: day=%+v present=%v", day, ok)
	} else if day.RecapState != recordingwire.MinutesPending || day.RecapDue == nil || !day.RecapDue.Silent {
		t.Fatalf("candidate restart lost pending/silent recap state: %+v", day)
	}
	if runJ == runG || generationJ == 0 {
		t.Fatalf("candidate restart reused run %s or lost generation %d (previous generation %d)",
			runJ, generationJ, generationG)
	}
	oldSocket := filepath.Join(root, "session-bridge.sock")
	c5dRTWait(t, "old grant rejection on the restarted session bridge", 30*time.Second, func() bool {
		err := c5dRTOldGrantRejected(t, oldSocket, oldGrant)
		if err == nil {
			t.Fatal("old candidate grant succeeded after the next generation")
		}
		ae := kbport.AsError(err)
		return ae != nil && ae.Status() == http.StatusUnauthorized
	})

	// K/L: explicit candidate drain/stop/revoke and rollback to a new real
	// legacy Layer on exactly the same directory.
	rollback := genJ.drain(meetingbook.WriterLegacy)
	genJ.requireTrial(rollback, meetingbook.WriterLegacy)
	select {
	case <-genJ.restart:
	case <-time.After(5 * time.Second):
		t.Fatal("committed rollback did not request the supervised Manager restart")
	}
	genJ.waitStopped()
	candidateStartsBeforeLegacy := starts.count(t)

	secondLegacy := c5dRTNewLegacy(t, kbDir, &legacyConstructions)
	secondEngine := secondLegacy.module.engine()
	knowledge.set(secondEngine)
	runtimeLegacy2 := newRuntime(true)
	runtimeLegacy2.BindLegacy(secondLegacy.module.layer)
	genL := c5dRTStartGeneration(t, root, database, runtimeLegacy2,
		func() any { return c5dRTPorts(knowledge) }, startsPath(starts))
	if !runtimeLegacy2.Ready() {
		t.Fatalf("rollback legacy runtime not ready: %v", runtimeLegacy2.SelectionError())
	}
	if got := legacyConstructions.Load(); got != 2 {
		t.Fatalf("legacy constructions after rollback = %d, want 2", got)
	}
	if got := starts.count(t); got != candidateStartsBeforeLegacy {
		t.Fatalf("candidate started during legacy rollback: before=%d after=%d", candidateStartsBeforeLegacy, got)
	}
	if _, ok := secondEngine.Store.Recording(c5dRTCandidate); !ok {
		t.Fatal("legacy writer cannot see the candidate-created recording")
	}
	if day, ok := secondEngine.Store.Recording(c5dRTDay); !ok || day.Day != "2026-12-23" {
		t.Fatalf("legacy rollback lost the day recording: day=%+v present=%v", day, ok)
	} else if day.RecapState != recordingwire.MinutesPending || day.RecapDue == nil || !day.RecapDue.Silent {
		t.Fatalf("legacy rollback lost pending/silent recap state: %+v", day)
	}
	if _, err := secondLegacy.module.writers().RenameRecording(c5dRTCandidate,
		"Legacy modified the candidate recording", now.Add(2*time.Hour)); err != nil {
		t.Fatalf("legacy rename of candidate recording: %v", err)
	}
	if _, err := secondLegacy.module.writers().SetPrivate(c5dRTMeeting, false); err != nil {
		t.Fatalf("legacy modify of candidate private state: %v", err)
	}
	meeting, recording, err := secondLegacy.module.writers().MeetingRead(c5dRTMeeting)
	if err != nil {
		t.Fatalf("legacy read meeting after candidate writes: %v", err)
	}
	if recording.Renamed != "C5d candidate renamed the meeting" {
		t.Fatalf("candidate rename did not survive rollback: renamed=%q title=%q", recording.Renamed, recording.Title)
	}
	if recording.Attendance != recordingwire.AttendanceParticipant || recording.AttendingSession == nil ||
		recording.AttendingSession.SessionID != "c5d-session" {
		t.Fatalf("attending-session metadata did not survive rollback: %+v", recording)
	}
	if meeting.Private == nil || *meeting.Private {
		t.Fatalf("legacy private=false modification was not persisted: %+v", meeting.Private)
	}
	if detail, err := secondEngine.SpeakerDetail(c5dRTMeeting); err != nil || detail == nil || len(detail.People) == 0 {
		t.Fatalf("legacy read of candidate-era speaker turns: detail=%+v err=%v", detail, err)
	}
	audioAfterLegacy, pcmFirstLegacy, pcmSecondLegacy := c5dRTAudioEvidence(t, secondEngine.Store, "legacy rollback")
	c5dRTAudioEqual(t, audioBefore, audioAfterLegacy, pcmFirstBefore, pcmFirstLegacy,
		pcmSecondBefore, pcmSecondLegacy)
	if _, ok := secondEngine.Store.Recording(c5dRTDeleted); ok {
		t.Fatal("deleted recording became visible after legacy rollback")
	}

	// M: with the recording module switched off, open the same KB read-only and
	// retain core history/tombstone access without constructing a writer.
	genL.stop()
	secondLegacy.cancel()
	readOnlyStore, err := kb.OpenReadOnly(kbDir)
	if err != nil {
		t.Fatalf("open history read-only with module off: %v", err)
	}
	readOnlyEngine := &kb.Engine{Store: readOnlyStore}
	if _, ok := readOnlyStore.Recording(c5dRTOrdinary); !ok {
		t.Fatal("ordinary history unavailable with recording module off")
	}
	if _, ok := readOnlyStore.Recording(c5dRTCandidate); !ok {
		t.Fatal("candidate-era history unavailable with recording module off")
	}
	if _, ok := readOnlyStore.Recording(c5dRTDay); !ok {
		t.Fatal("day-recording history unavailable with recording module off")
	}
	if !readOnlyEngine.RecordingCore().Tombstoned(recordingwire.ID(c5dRTDeleted)) {
		t.Fatal("tombstone unavailable with recording module off")
	}
	offRuntime := meetingbook.NewRecordingRuntime(false, meetingbook.WriterLegacy, c5dRTPorts(knowledge))
	genM := c5dRTStartGeneration(t, root, database, offRuntime, nil, startsPath(starts),
		moduleswitch.Off(recordinghost.ModuleID))
	if got := starts.count(t); got != candidateStartsBeforeLegacy {
		t.Fatalf("module-off Manager started recording: before=%d after=%d", candidateStartsBeforeLegacy, got)
	}
	genM.stop()

	stateJSON, _ := json.Marshal(audioBefore)
	t.Logf("C5d evidence: max simultaneously writable instances=1; legacy constructions=%d; candidate starts=%d; routes verified=%d; frozen-root admissions accepted=0; stale grants accepted=0; audio samples lost=0; additional audio gaps=0; deleted resurrections=0; confirmed_audio=%s",
		legacyConstructions.Load(), starts.count(t), len(assistantMigratableRoutes()), stateJSON)
}

// These small helpers keep the production route/audio assertions explicit at
// call sites without exposing any credentials in logs.
func startsPath(starts *c5dRTStarts) string { return starts.executable }

func assistantMigratableRoutes() []string {
	return assistantwire.MigratableRecordingRoutes
}

func c5dRTAudioEqual(t *testing.T, before kb.AudioRangeState, after kb.AudioRangeState,
	firstBefore, firstAfter, secondBefore, secondAfter []byte) {
	t.Helper()
	if !slices.Equal(before.Spans(), after.Spans()) || !slices.Equal(before.Gaps(), after.Gaps()) ||
		before.ConfirmedTo() != after.ConfirmedTo() {
		t.Fatalf("audio range state changed across writers: before=%+v/%d/%+v after=%+v/%d/%+v",
			before.Spans(), before.ConfirmedTo(), before.Gaps(), after.Spans(), after.ConfirmedTo(), after.Gaps())
	}
	if before.Final() && !after.Final() {
		t.Fatal("finalized audio became unfinalized across writer generations")
	}
	if !bytes.Equal(firstBefore, firstAfter) || !bytes.Equal(secondBefore, secondAfter) {
		t.Fatal("PCM content changed across writer generations")
	}
}
