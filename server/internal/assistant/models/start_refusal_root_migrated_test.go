package models_test

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Transport and runtime-availability failures are not the request's pre-run refusal, so they count against launcher
// health. The session-start deadline text alone is not enough to call the start refused.
func TestStartRefusedDoesNotCountTransportAndRuntimeFailures(t *testing.T) {
	for _, err := range []error{
		&rpc.Error{Message: "wait for claude session: context deadline exceeded"},
		&rpc.Error{Code: "engine_missing", Message: "herdr is not running"},
		&rpc.Error{Code: "runtime_away", Message: "runtime not connected"},
		errors.New("session.start: context deadline exceeded"),
	} {
		if models.StartRefused(err) {
			t.Fatalf("%v read as a refused request", err)
		}
	}
}

// The engine's own refusal of a launcher it has no provider of the kind of is the request's, not a broken launcher.
func TestStartRefusedCountsLauncherKindMissing(t *testing.T) {
	refused := &rpc.Error{Code: proto.CodeLauncherKindMissing, Message: "Paseo has no provider traex"}
	if !models.StartRefused(refused) {
		t.Fatal("a launcher_kind_missing refusal would count against the launcher's health")
	}
}

func TestCodedStartRefusalIgnoresAPlainError(t *testing.T) {
	code, args := models.CodedStartRefusal(errors.New("boom"))
	if code != "" || args != nil {
		t.Errorf("a plain error: %q %v", code, args)
	}
}
