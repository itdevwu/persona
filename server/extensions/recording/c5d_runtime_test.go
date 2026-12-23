package recordingext

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestRecordingC5dCandidateStartsPaused(t *testing.T) {
	t.Setenv(c5dPausedStartEnv, "1")
	t.Setenv(c5dRunIDEnv, "run-test-1")
	app := &runtimeApp{}
	app.final = newFinalCoordinator(app, make(chan time.Time))
	app.maintenance = newMaintenanceLoop(app, make(chan time.Time))
	if err := app.beginC5dPausedStart(); err != nil {
		t.Fatal(err)
	}
	if !app.c5dActivationPending() || !app.gate.quiescingNow() {
		t.Fatal("candidate did not start with admission closed")
	}
	if paused, _ := app.final.status(); !paused {
		t.Fatal("final coordinator started unpaused")
	}
	if paused, _ := app.maintenance.status(); !paused {
		t.Fatal("maintenance started unpaused")
	}
	status := app.drainStatus()
	var detail c5dDrainDetail
	if err := json.Unmarshal([]byte(status.Detail), &detail); err != nil || !detail.ActivationPending {
		t.Fatalf("status detail = %q, %v", status.Detail, err)
	}

	// A generic resume without the run-bound activation reason cannot open writes.
	app.resumeAdmission()
	if !app.gate.quiescingNow() {
		t.Fatal("generic resume bypassed first activation")
	}
	if err := app.activateC5d("wrong"); err == nil {
		t.Fatal("wrong activation reason succeeded")
	}
	if err := app.activateC5d(c5dActivatePrefix + "run-test-1"); err != nil {
		t.Fatal(err)
	}
	if app.c5dActivationPending() || app.gate.quiescingNow() {
		t.Fatal("valid activation did not open admission")
	}
}

func TestRecordingC5dDrainAdmissionRejectsNewRoots(t *testing.T) {
	var gate admissionGate
	gate.beginQuiesce()
	if _, err := gate.admit(); err == nil {
		t.Fatal("new work was admitted after freeze")
	}
	gate.mu.Lock()
	release := gate.countLocked() // an already-admitted parent registers its continuation before release
	release()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := gate.drain(ctx); err != nil {
		t.Fatalf("drain tracked continuation: %v", err)
	}
}
