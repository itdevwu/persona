package extwire_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
)

// Moved from hub/voice_fallback_test.go (TestIsVoiceExtensionPath) in F-6p (#34788).
func TestIsVoiceExtensionPath(t *testing.T) {
	for _, tc := range []struct {
		path, id, leaf string
		ok             bool
	}{
		{"/api/v1/extensions/voice/info", "voice", "info", true},
		{"/api/v1/extensions/voice/ws", "voice", "ws", true},
		{"/api/v1/extensions/voice/avatar/ws", "voice", "avatar/ws", true},
		{"/api/v1/plugins/voice/avatar/ws", "voice", "avatar/ws", true},
		// The poster, other avatar paths and anything below the video socket are no call's voice route.
		{"/api/v1/extensions/voice/avatar/poster", "", "", false},
		{"/api/v1/extensions/voice/avatar", "", "", false},
		{"/api/v1/extensions/voice/avatar/ws/x", "", "", false},
		{"/api/v1/extensions/voice/avatar/", "", "", false},
		{"/api/v1/extensions/-/avatar/ws", "", "", false},
		{"/api/v1/extensions//avatar/ws", "", "", false},
		{"/api/v1/sessions/voice/avatar/ws", "", "", false},
	} {
		id, leaf, ok := extwire.VoiceExtensionPath(tc.path)
		if id != tc.id || leaf != tc.leaf || ok != tc.ok {
			t.Errorf("VoiceExtensionPath(%q) = %q, %q, %v, want %q, %q, %v", tc.path, id, leaf, ok, tc.id, tc.leaf, tc.ok)
		}
	}
}
