//go:build !assistant_shard || assistant_conversation

package aside_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/aside"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

func asideSourceContext(ctx context.Context, side, parent, name string, args json.RawMessage) context.Context {
	return aside.BindSourcePermission(ctx, side, parent, name, args)
}

func TestAsidePermissionProofStaysBoundToCall(t *testing.T) {
	args := json.RawMessage(`{"title":"test"}`)
	proof := proto.SourcePermission{At: time.Now(), Session: "side", Generation: "proc-1", Class: "bypass", Digest: proto.SourceCallDigest("todo_create", args)}
	ctx := devicewire.WithSourcePermission(t.Context(), proof)
	got := devicewire.SourcePermissionFrom(asideSourceContext(ctx, "side", "main", "todo_create", args))
	if !got.Matches("main", "todo_create", args) || got.Class != "bypass" {
		t.Fatalf("exact call lost permission proof: %+v", got)
	}
	for _, bad := range []struct{ side, tool string }{{"another", "todo_create"}, {"side", "agent_start"}} {
		got = devicewire.SourcePermissionFrom(asideSourceContext(ctx, bad.side, "main", bad.tool, args))
		if got.Valid() {
			t.Fatal("unrelated call acquired permission proof")
		}
	}
}
