package devices

import (
	"context"
	"errors"
	"testing"
)

func TestQuickTellBindsGenerationSeparatelyFromStableRecordRef(t *testing.T) {
	env := newTestEnv(t, nil)
	ctx := context.Background()
	generation := "storage-key@1766476800000000"
	caller, err := env.devices.QuickCaller(generation, "watch")
	if err != nil {
		t.Fatal(err)
	}
	if caller.InstallationID() != generation {
		t.Fatalf("quick caller installation = %q, want %q", caller.InstallationID(), generation)
	}
	req := TellRequest{ClientID: "operation-tell-generation-0001", Text: "remember my knee pain"}
	received, err := env.devices.TellInbox().ReceiveQuick(ctx, caller, "watch-a", req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.devices.TellInbox().QuickReceipt(ctx, caller, "watch-a", req.ClientID); err != nil {
		t.Fatalf("receipt: %v", err)
	}

	if _, err := env.devices.QuickCaller("storage-key@1766476800000001", "watch"); !errors.Is(err, ErrSpaceMismatch) {
		t.Fatalf("different quick generation error = %v, want ErrSpaceMismatch", err)
	}
	forged, err := BindCaller("storage-key@1766476800000001", HealthSpaceID, "", SourceWatch)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.devices.TellInbox().ReceiveQuick(ctx, forged, "watch-a", req); !errors.Is(err, ErrSpaceMismatch) {
		t.Fatalf("unbound caller error = %v, want ErrSpaceMismatch", err)
	}
	ordinary := testCaller(t)
	if err := env.devices.checkCaller(ordinary); err != nil {
		t.Fatalf("stable record installation should remain valid for ordinary callers: %v", err)
	}
	if received.Tell.InstallationID != generation {
		t.Fatalf("tell installation = %q, want the authenticated quick generation", received.Tell.InstallationID)
	}
}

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
