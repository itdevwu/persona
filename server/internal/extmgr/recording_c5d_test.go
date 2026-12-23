package extmgr

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/extension/host"
)

func TestRecordingC5dCandidateSelectionKeepsDefaultSeal(t *testing.T) {
	if recordingRuntimeEnabled(recordingExtensionID, true) {
		t.Fatal("default legacy selection must keep the candidate sealed")
	}
	if !recordingRuntimeEnabledFor(recordingExtensionID, true, true) {
		t.Fatal("explicit candidate selection must allow the stored enabled row")
	}
	if recordingRuntimeEnabledFor(recordingExtensionID, false, true) {
		t.Fatal("candidate selection must not override an owner-disabled extension")
	}
	if !recordingRuntimeEnabledFor("mail", true, false) {
		t.Fatal("the recording seal changed another extension")
	}
}

func TestRecordingC5dCandidateOfflineNoFallback(t *testing.T) {
	runtime := meetingbook.NewRecordingRuntime(true, meetingbook.WriterCandidate, nil)
	h := &Manager{opts: Options{RecordingRuntime: runtime}}
	if run, ok := h.recordingRequestRun(nil); ok || run.runID != "" {
		t.Fatalf("offline candidate admitted run %+v", run)
	}
	nativeCalled := false
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { nativeCalled = true })
	handler := h.extensionAPIs(next, http.NewServeMux())
	req := httptest.NewRequest(http.MethodPut, "/api/v1/recordings/11111111-1111-4111-8111-111111111111", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || nativeCalled {
		t.Fatalf("offline candidate: status=%d nativeCalled=%t, want 503 and no native fallback", rec.Code, nativeCalled)
	}
}

func TestRecordingC5dOldExitCannotRevokeNewRun(t *testing.T) {
	bridge := newSessionBridgeHarness(t).bridge
	h := &Manager{sessionBridge: bridge}
	spec := host.Spec{}
	h.bindSessionBridge(recordingExtensionID, &spec)
	observer, ok := spec.Observe.(*bridgeRunObserver)
	if !ok {
		t.Fatalf("observer = %T", spec.Observe)
	}

	// Generation 1 starts and then exits normally: its own current grant is revoked.
	_, firstToken := bridge.issue(recordingExtensionID)
	observer.RunGeneration(host.RunStart, "first run started", 1)
	observer.RunGeneration(host.RunExit, "first run exited", 1)
	if _, ok := bridge.authenticate("Bearer " + firstToken); ok {
		t.Fatal("the exiting run's grant remained valid")
	}

	// Generation 2 has already started and rotated the grant when the delayed generation-1 exit arrives. That old
	// callback must not revoke the new grant.
	_, secondToken := bridge.issue(recordingExtensionID)
	observer.RunGeneration(host.RunStart, "second run started", 2)
	observer.RunGeneration(host.RunExit, "late first-run exit", 1)
	if _, ok := bridge.authenticate("Bearer " + secondToken); !ok {
		t.Fatal("a late old exit revoked the new run's grant")
	}
	observer.RunGeneration(host.RunExit, "current run exited", 2)
	if _, ok := bridge.authenticate("Bearer " + secondToken); ok {
		t.Fatal("the actual current exit did not revoke its grant")
	}
}

func TestRecordingC5dTrialCLIRequiresExplicitManagerAndRecording(t *testing.T) {
	if _, err := checkExtensionArgs([]string{"drain", "--recording-writer", "candidate", "--id", "recording", "--manager", "m1"}); err != nil {
		t.Fatalf("valid trial arguments: %v", err)
	}
	if _, err := checkExtensionArgs([]string{"drain", "--recording-writer", "candidate", "--id", "recording"}); err == nil {
		t.Fatal("trial without an explicit Manager was accepted")
	}
	if _, err := checkExtensionArgs([]string{"drain", "--recording-writer", "candidate", "--id", "mail", "--manager", "m1"}); err == nil {
		t.Fatal("trial for a non-recording extension was accepted")
	}
}
