package turnread

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestBotStep(t *testing.T) {
	if s := BotStep("", proto.Item{Kind: proto.KindToolUse, ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"go test ./...\nmore"}`)}); s != "运行 `go test ./...`" {
		t.Fatalf("bash step %q", s)
	}
	if s := BotStep("", proto.Item{Kind: proto.KindText}); s != "" {
		t.Fatalf("text step %q", s)
	}
}
