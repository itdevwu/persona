package devices

import (
	"context"
	"errors"
	"testing"
)

func TestQuickTellIsReceivedOnlyAndOwnedByDevice(t *testing.T) {
	env := newTestEnv(t, nil)
	caller := testCaller(t)
	ctx := context.Background()
	req := TellRequest{ClientID: "operation-tell-0001", Text: "remember my knee pain"}

	received, err := env.devices.TellInbox().ReceiveQuick(ctx, caller, "watch-a", req)
	if err != nil {
		t.Fatal(err)
	}
	if received.Tell.State != TellReceived || received.Duplicate {
		t.Fatalf("tell receipt state=%s duplicate=%v", received.Tell.State, received.Duplicate)
	}
	replay, err := env.devices.TellInbox().ReceiveQuick(ctx, caller, "watch-a", req)
	if err != nil || !replay.Duplicate || replay.Tell.ID != received.Tell.ID {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	conflicting := req
	conflicting.Text = "different text"
	if _, err := env.devices.TellInbox().ReceiveQuick(ctx, caller, "watch-a", conflicting); !errors.Is(err, ErrConflict) {
		t.Fatalf("different text error=%v, want conflict", err)
	}
	if _, err := env.devices.TellInbox().QuickReceipt(ctx, caller, "watch-b", req.ClientID); !errors.Is(err, ErrUnverifiedCaller) {
		t.Fatalf("other device receipt error=%v", err)
	}
	got, err := env.devices.TellInbox().QuickReceipt(ctx, caller, "watch-a", req.ClientID)
	if err != nil || got.State != TellReceived {
		t.Fatalf("own receipt=%+v err=%v", got, err)
	}
}
