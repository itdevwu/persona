package channelpace_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/channel"
)

func TestReceiveMessageValidatesPurposeAndTargetOverride(t *testing.T) {
	good := `{"id":"m1","owner":true,"text":"hi","purpose":"lark.agent","model_override":{"model":" opus ","effort":" high "},"target_override":{"kind":"main"}}`
	m, err := channelpace.ReceiveMessage(json.RawMessage(good))
	if err != nil {
		t.Fatalf("valid payload rejected: %v", err)
	}
	if m.Purpose != "lark.agent" || m.ModelOverride == nil || m.ModelOverride.Model != "opus" || m.ModelOverride.Effort != "high" || m.TargetOverride == nil || m.TargetOverride.Kind != channel.TargetMain {
		t.Fatalf("unexpected normalized message: %#v", m)
	}
	for _, raw := range []string{
		`{"id":"m2","owner":true,"text":"hi","purpose":"invalid.purpose"}`,
		`{"id":"m3","owner":true,"text":"hi","target_override":{"kind":"agent"}}`,
		`{"id":"m4","owner":true,"text":"hi","target_override":{"kind":"conversation"}}`,
	} {
		if _, err := channelpace.ReceiveMessage(json.RawMessage(raw)); err == nil {
			t.Errorf("expected error for %s", raw)
		}
	}
}
