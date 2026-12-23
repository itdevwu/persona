package recordingext

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync/atomic"
)

// The Manager injects both variables only for an explicitly selected candidate run. They are process-start
// configuration, not a second persisted writer choice.
const (
	c5dPausedStartEnv = "PERSONA_RECORDING_C5D_PAUSED_START"
	c5dRunIDEnv       = "PERSONA_RECORDING_C5D_RUN_ID"
	c5dActivatePrefix = "c5d-activate:"
)

type c5dRuntimeState struct {
	runID             string
	activationPending atomic.Bool
}

type c5dDrainDetail struct {
	ActivationPending bool     `json:"activation_pending"`
	ActiveCaptures    int      `json:"active_captures"`
	PhoneStreams      int      `json:"phone_streams"`
	OpenFeeds         int      `json:"open_feeds"`
	InFlight          int      `json:"in_flight"`
	Deliveries        int      `json:"deliveries"`
	PhoneIDs          []string `json:"phone_ids,omitempty"`
	CaptureIDs        []string `json:"capture_ids,omitempty"`
}

var errC5dActivation = errors.New("recording candidate activation is not valid for this run")

// beginC5dPausedStart closes every write root before the gateway publishes the app. No loop has started yet, so
// setting its existing paused flags cannot race a background write. Ordinary standalone and legacy test programs do
// not set the private environment marker and keep their existing lifecycle.
func (a *runtimeApp) beginC5dPausedStart() error {
	if os.Getenv(c5dPausedStartEnv) != "1" {
		return nil
	}
	runID := strings.TrimSpace(os.Getenv(c5dRunIDEnv))
	if runID == "" || len(runID) > 128 {
		return errors.New("recording candidate paused start has no run identity")
	}
	a.c5d.runID = runID
	a.c5d.activationPending.Store(true)
	if a.capture != nil {
		a.capture.BeginQuiesce()
	}
	a.gate.beginQuiesce()
	ctx := context.Background()
	if a.background != nil {
		_ = a.background.drain(ctx)
	}
	_ = a.final.drain(ctx)
	_ = a.maintenance.drain(ctx)
	return nil
}

func (a *runtimeApp) c5dActivationPending() bool {
	return a.c5d.activationPending.Load()
}

// activateC5d consumes the one first-resume credential for this process. The non-secret run id is bound into the
// process environment by the Manager; a generic drain resume does not carry it and therefore cannot bypass the
// Manager's pre-activation verification.
func (a *runtimeApp) activateC5d(reason string) error {
	if !a.c5dActivationPending() || reason != c5dActivatePrefix+a.c5d.runID {
		return errC5dActivation
	}
	a.c5d.activationPending.Store(false)
	a.resumeAdmission()
	return nil
}
