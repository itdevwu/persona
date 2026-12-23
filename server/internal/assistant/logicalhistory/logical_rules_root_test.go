//go:build !assistant_shard || assistant_fleet

package logicalhistory_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func logicalNodeOperation(c *db.LogicalConversation, operation string) string {
	return logicalhistory.LogicalNodeOperation(c, operation)
}

func logicalHandoffExecution(row proto.Session, c *db.LogicalConversation, items []proto.Item) (string, string) {
	return logicalhistory.HandoffExecution(row, c, items)
}

func logicalNotTaken(err error) bool { return logicalhistory.LogicalNotTaken(err) }

func TestLogicalOperationReceiptIsScopedToConversation(t *testing.T) {
	first := &db.LogicalConversation{MachineID: "m", SessionID: "first"}
	second := &db.LogicalConversation{MachineID: "m", SessionID: "second"}
	if logicalNodeOperation(first, "same-id") == logicalNodeOperation(second, "same-id") {
		t.Fatal("two conversations shared a physical start receipt")
	}
	if logicalNodeOperation(first, "same-id") != logicalNodeOperation(first, "same-id") {
		t.Fatal("receipt changed after restart")
	}
}

func TestLogicalHandoffExecution(t *testing.T) {
	items := []proto.Item{{Role: "assistant", Kind: proto.KindText, Model: "model-alpha"}}
	c := &db.LogicalConversation{MachineID: "server", SessionID: "side-chat", Epoch: 1}
	launcher, model := logicalHandoffExecution(proto.Session{MachineID: "server", SessionID: "side-chat", Launcher: "primary-launcher"}, c, items)
	if launcher != "primary-launcher" || model != "model-alpha" {
		t.Fatalf("execution = (%q, %q), want (primary-launcher, model-alpha)", launcher, model)
	}
}

func TestLogicalPhysicalDeliveryRequiresPositiveRefusalEvidence(t *testing.T) {
	for _, tc := range []struct {
		err     error
		refused bool
	}{
		{errors.New("connection lost after physical dispatch"), false},
		{&rpc.Error{Message: "the process is gone after physical dispatch"}, false},
		{context.DeadlineExceeded, false},
		{rpc.ErrClosed, false},
		{apierr.ErrOffline, true},
		{rpc.ErrNotSent, true},
		{&rpc.Error{Code: "assistant_supervision_runtime", Message: "policy refused", Data: json.RawMessage(`{"delivered":"none"}`)}, true},
	} {
		if got := logicalNotTaken(tc.err); got != tc.refused {
			t.Fatalf("%v: refused=%v want=%v", tc.err, got, tc.refused)
		}
	}
}
