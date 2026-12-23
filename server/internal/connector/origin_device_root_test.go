package connector_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
)

func sanitizeOriginDeviceID(raw string) string { return connector.SanitizeOriginDeviceID(raw) }

func TestSanitizeOriginDeviceID(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"dev_0123456789ab", "dev_0123456789ab"},
		{"  dev_trimmed  ", "dev_trimmed"},
		{"", ""},
		{"   ", ""},
		{"dev with space", ""},
		{"dev\nnewline", ""},
		{"dev\x00nul", ""},
		{strings.Repeat("a", 129), ""},
		{strings.Repeat("a", 128), strings.Repeat("a", 128)},
	}
	for _, tc := range cases {
		if got := sanitizeOriginDeviceID(tc.in); got != tc.want {
			t.Errorf("sanitizeOriginDeviceID(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
