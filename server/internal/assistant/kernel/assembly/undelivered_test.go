package assembly_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The Health-disabled gate is an optional Host interface in undelivered, so the compiler does not require it. This
// drives KeepUndelivered through the real assembly Host: the port must reach that assertion and refuse the keep before
// any conversation, settings or store question.
func TestUndeliveredConversationDisabledPort(t *testing.T) {
	base := platformtest.NewBase(t)
	var gotMachine, gotSession string
	component := assembly.NewUndelivered(base, base, nil, assembly.UndeliveredPorts{
		ConversationDisabled: func(_ context.Context, machine, session string) bool {
			gotMachine, gotSession = machine, session
			return true
		},
	})
	_, err := component.KeepUndelivered(t.Context(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"client_msg_id": "msg-1", "text": "hello"},
	})
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != assistantwire.CodeBadRequest || rpcErr.Message != "health module is disabled" {
		t.Fatalf("KeepUndelivered error = %v, want bad_request health module is disabled", err)
	}
	if gotMachine != "server" || gotSession != "conv1" {
		t.Fatalf("ConversationDisabled saw %q/%q, want server/conv1", gotMachine, gotSession)
	}
}
