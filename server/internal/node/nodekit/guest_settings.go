package nodekit

// KeepGuestSettings copies from into s keys (node/sessionexec/assistant.GuestSettingsKeys), the environment merged by name as Claude Code
// ranks a settings file's env under another's. One list, one meaning: what a process that carries none of the user's
// setup — a guest conversation, the usage probe in a config directory — keeps of a settings file to sign in the way a
// start there does, since flag settings load whatever --setting-sources says (#3862, #25907).
func KeepGuestSettings(s, from map[string]any, keys []string) {
	for _, k := range keys {
		v, ok := from[k]
		if !ok {
			continue
		}
		if env, isEnv := v.(map[string]any); isEnv && k == "env" {
			merged, _ := s["env"].(map[string]any)
			if merged == nil {
				merged = map[string]any{}
			}
			for name, value := range env {
				merged[name] = value
			}
			v = merged
		}
		s[k] = v
	}
}
