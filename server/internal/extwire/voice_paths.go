package extwire

import "strings"

// VoiceExtensionPath matches the voice extension endpoints under /api/v1/extensions/{id}/... and the legacy
// /api/v1/plugins/{id}/... that support primary-first forwarding with standby local fallback. A call's avatar video
// socket (avatar/ws?call=<ready.avatar.token>) goes with its /ws: when the member's local voice serves the call, the
// center's voice does not know that call and answers 404 (or the center is unreachable), so the video socket falls
// back to the same local voice.
func VoiceExtensionPath(path string) (extID, leaf string, ok bool) {
	var sub string
	switch {
	case strings.HasPrefix(path, "/api/v1/extensions/"):
		sub = strings.TrimPrefix(path, "/api/v1/extensions/")
	case strings.HasPrefix(path, "/api/v1/plugins/"):
		sub = strings.TrimPrefix(path, "/api/v1/plugins/")
	default:
		return "", "", false
	}
	id, rest, hasSlash := strings.Cut(sub, "/")
	if !hasSlash || id == "" || id == "-" {
		return "", "", false
	}
	switch rest {
	case "info", "models", "voices", "speak", "ws", "avatar/ws":
		return id, rest, true
	default:
		return "", "", false
	}
}
