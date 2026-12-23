package settings_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings"
)

func directionPromptEdit(before string, raw json.RawMessage) (string, error) {
	return settings.ApplyDirectionPromptEdit(before, raw, func(notes string) string { return notes })
}

func TestDirectionPromptEditRejectsNullAndOverlappingFragments(t *testing.T) {
	for _, tc := range []struct{ name, before, value string }{
		{"null new", "alpha", `{"old":"alpha","new":null}`},
		{"overlapping old", "ababa", `{"old":"aba","new":"x"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if after, err := directionPromptEdit(tc.before, json.RawMessage(tc.value)); err == nil {
				t.Fatalf("edit = %q, nil error; want rejection before any card", after)
			}
		})
	}
}
