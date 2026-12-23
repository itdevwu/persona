package db

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestReplaceIdleSwitchKeepsFirstTurnFences(t *testing.T) {
	const machine, session = "root-machine", "root-chat"
	for _, reason := range []string{"queued", "sending", "dispatched", "lease", "other operation", "stale epoch", "no replacement requested"} {
		t.Run(reason, func(t *testing.T) {
			d, _ := historyDB(t)
			ctx := t.Context()
			first := prepareLogicalSwitch(t, d)
			if err := d.ActivateConversationSegment(ctx, machine, session, first.OperationID, 1); err != nil {
				t.Fatal(err)
			}
			next := ConversationSwitch{OperationID: "next", ExpectedEpoch: 2, SourceSegment: "second", Request: first.Request, ReplaceIdleOperation: first.OperationID}
			want := ErrConversationSwitchBusy
			switch reason {
			case "queued", "sending":
				if err := d.EnqueueConversationInput(ctx, machine, session, "message", 2, json.RawMessage(`{"text":"continue"}`)); err != nil {
					t.Fatal(err)
				}
				if reason == "sending" {
					if input, err := d.ClaimConversationInput(ctx, machine, session, 2); err != nil || input == nil {
						t.Fatalf("claim: %+v %v", input, err)
					}
				}
			case "dispatched":
				if err := d.MarkConversationSegmentDispatched(ctx, machine, session, "second"); err != nil {
					t.Fatal(err)
				}
			case "lease":
				if _, _, err := d.AcquireConversationLease(ctx, ConversationLeaseRequest{Machine: machine, Session: session, Epoch: 2, Kind: LeaseControl, Holder: "test"}); err != nil {
					t.Fatal(err)
				}
			case "other operation":
				next.ReplaceIdleOperation = "other"
			case "stale epoch":
				next.ExpectedEpoch = 1
				want = ErrConversationEpoch
			case "no replacement requested":
				next.ReplaceIdleOperation = ""
			}
			if err := d.BeginConversationSwitch(ctx, machine, session, next); !errors.Is(err, want) {
				t.Fatalf("expected %v, got %v", want, err)
			}
			c, err := d.LogicalConversation(ctx, machine, session)
			if err != nil || c == nil || c.Switch == nil || c.Switch.OperationID != first.OperationID || c.Switch.Phase != "active" {
				t.Fatalf("first switch changed: %+v %v", c, err)
			}
		})
	}
}

func TestAcceptIdleConversationSwitchFencesRealInput(t *testing.T) {
	t.Run("idle accepts", func(t *testing.T) {
		d, _ := historyDB(t)
		op := prepareLogicalSwitch(t, d)
		ctx := t.Context()
		if err := d.ActivateConversationSegment(ctx, "root-machine", "root-chat", op.OperationID, 1); err != nil {
			t.Fatal(err)
		}
		accepted, err := d.AcceptIdleConversationSwitch(ctx, "root-machine", "root-chat", op.OperationID, 1)
		if err != nil || !accepted {
			t.Fatalf("idle acceptance: %v %v", accepted, err)
		}
		got, err := d.ConversationSwitch(ctx, "root-machine", "root-chat", op.OperationID)
		if err != nil || got == nil || got.Phase != "accepted" {
			t.Fatalf("outcome: %+v %v", got, err)
		}
		// Replaying the same stored batch item after a manager restart is harmless.
		accepted, err = d.AcceptIdleConversationSwitch(ctx, "root-machine", "root-chat", op.OperationID, 1)
		if err != nil || !accepted {
			t.Fatalf("accepted replay: %v %v", accepted, err)
		}
	})

	t.Run("pending input retains first-turn protocol", func(t *testing.T) {
		d, _ := historyDB(t)
		op := prepareLogicalSwitch(t, d)
		ctx := t.Context()
		if err := d.EnqueueConversationInput(ctx, "root-machine", "root-chat", "real-user-input", 1, json.RawMessage(`{"text":"continue"}`)); err != nil {
			t.Fatal(err)
		}
		if err := d.ActivateConversationSegment(ctx, "root-machine", "root-chat", op.OperationID, 1); err != nil {
			t.Fatal(err)
		}
		accepted, err := d.AcceptIdleConversationSwitch(ctx, "root-machine", "root-chat", op.OperationID, 1)
		if err != nil || accepted {
			t.Fatalf("pending input was bypassed: %v %v", accepted, err)
		}
		got, err := d.ConversationSwitch(ctx, "root-machine", "root-chat", op.OperationID)
		if err != nil || got == nil || got.Phase != "active" {
			t.Fatalf("pending outcome: %+v %v", got, err)
		}
	})

	t.Run("epoch is fenced", func(t *testing.T) {
		d, _ := historyDB(t)
		op := prepareLogicalSwitch(t, d)
		ctx := t.Context()
		if err := d.ActivateConversationSegment(ctx, "root-machine", "root-chat", op.OperationID, 1); err != nil {
			t.Fatal(err)
		}
		accepted, err := d.AcceptIdleConversationSwitch(ctx, "root-machine", "root-chat", op.OperationID, 2)
		if accepted || !errors.Is(err, ErrConversationEpoch) {
			t.Fatalf("stale epoch: %v %v", accepted, err)
		}
	})

	t.Run("activated operation cannot return to in doubt", func(t *testing.T) {
		d, _ := historyDB(t)
		op := prepareLogicalSwitch(t, d)
		ctx := t.Context()
		if err := d.ActivateConversationSegment(ctx, "root-machine", "root-chat", op.OperationID, 1); err != nil {
			t.Fatal(err)
		}
		err := d.ResolveConversationSwitch(ctx, "root-machine", "root-chat", op.OperationID, "in_doubt", "late preparation failure")
		if !errors.Is(err, ErrConversationEpoch) {
			t.Fatalf("late in-doubt resolution was not fenced: %v", err)
		}
		got, err := d.ConversationSwitch(ctx, "root-machine", "root-chat", op.OperationID)
		if err != nil || got == nil || got.Phase != "active" {
			t.Fatalf("activated operation regressed: %+v %v", got, err)
		}
	})
}
