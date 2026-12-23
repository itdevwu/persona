//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/channel"
)

func TestFeishuChannelRevisionIncludesBotSettings(t *testing.T) {
	needsLarkLayer(t)
	hub := &channelHub{}
	mem := &platformtest.MemStore{}
	enabled, cards := false, false
	hub.mu.Lock()
	hub.channels = func() map[string]any {
		return map[string]any{
			"channels": []channel.View{{
				ID: channel.Feishu, Kind: channel.KindIM, Source: channel.SourceBuiltin, Installed: true,
				Enabled: enabled, Features: []channel.Feature{{ID: "cards", On: cards}},
			}},
			"target_overrides": map[string]*channel.TargetOverride{channel.Feishu: {Mode: channel.TargetOverrideTopics}},
		}
	}
	hub.mu.Unlock()
	configureCalls := 0
	hub.onApp = func(call assistant.AppCall) (json.RawMessage, bool, error) {
		if call.AppID == assistant.AppFeishu && call.Method == assistant.FeishuConfigure {
			var in struct {
				Enabled  bool            `json:"enabled"`
				Features map[string]bool `json:"features"`
			}
			if err := json.Unmarshal(call.Params, &in); err != nil {
				return nil, true, err
			}
			configureCalls++
			enabled, cards = in.Enabled, in.Features["cards"]
			return json.RawMessage(`{}`), true, nil
		}
		return nil, false, nil
	}
	s := newChannelServiceWithStore(t, hub, mem)
	before := getChannelDetail(t, s, channel.Feishu)
	saved := channelUpdateDetail(t, channelRequest(t, s, http.MethodPut, "/api/v1/channels/feishu", "full",
		fmt.Sprintf(`{"expected_revision":%q,"enabled":true,"target":{"kind":"new"},"features":{"cards":true}}`, before.Revision)))
	if saved.Revision == before.Revision || !saved.Enabled || !channelpace.FeatureOn(saved.View, "cards") ||
		saved.Target == nil || saved.Target.Kind != channel.TargetNew ||
		saved.TargetOverride == nil || saved.TargetOverride.Mode != channel.TargetOverrideTopics {
		t.Fatalf("Feishu PUT detail = %+v", saved)
	}
	rec := channelRequest(t, s, http.MethodPut, "/api/v1/channels/feishu", "full",
		fmt.Sprintf(`{"expected_revision":%q,"enabled":false,"target":{"kind":"main"}}`, before.Revision))
	assertChannelUpdateStatus(t, rec, http.StatusConflict, "settings_moved")
	restarted := newChannelServiceWithStore(t, hub, mem)
	if current := getChannelDetail(t, restarted, channel.Feishu); configureCalls != 1 || current.Revision != saved.Revision {
		t.Fatalf("configure calls=%d, saved revision=%q, current=%+v", configureCalls, saved.Revision, current)
	}
}
