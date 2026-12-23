//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/channel"
)

func TestChannelThreadModeAndIdleHoursAPIRoundTripAndValidation(t *testing.T) {
	store := &platformtest.MemStore{}
	hub := &channelHub{}
	hub.channelViews(
		channel.View{
			ID: "examplechat", Name: "Example Chat", Kind: channel.KindIM, Source: channel.SourcePlugin,
			Installed: true, Enabled: true, State: channel.StateConnected,
			Capabilities: channel.Capabilities{MaxText: 4000, Threads: true, Push: true, Asks: channel.AsksText},
		},
		channel.View{
			ID: channel.Feishu, Name: "Lark bot", Kind: channel.KindIM, Source: channel.SourceBuiltin,
			Installed: true, Enabled: true, State: channel.StateConnected,
			Capabilities: channel.Capabilities{Threads: true},
		},
	)
	s := newChannelServiceWithStore(t, hub, store)

	// Settings suggests per-topic routing for a thread-capable plugin with no saved choice.
	rec := channelRequest(t, s, http.MethodGet, "/api/v1/channels/examplechat", "full", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET detail: %d %s", rec.Code, rec.Body.String())
	}
	var detail channel.Detail
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.ThreadMode != channel.ThreadModePerTopic || detail.ThreadIdleHours != 0 {
		t.Fatalf("default detail: thread_mode=%q thread_idle_hours=%d", detail.ThreadMode, detail.ThreadIdleHours)
	}

	// Read-only device cannot update channel settings.
	rec = channelRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "read", `{"thread_mode":"per_topic"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("read-only PUT: %d, want 403", rec.Code)
	}

	// Update thread_mode and thread_idle_hours.
	rec = channelRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full",
		`{"thread_mode":"per_group_and_topic","thread_idle_hours":12}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT valid: %d %s", rec.Code, rec.Body.String())
	}
	detail = channel.Detail{}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.ThreadMode != channel.ThreadModePerGroupAndTopic || detail.ThreadIdleHours != 12 {
		t.Fatalf("after PUT: thread_mode=%q thread_idle_hours=%d", detail.ThreadMode, detail.ThreadIdleHours)
	}

	// Legacy partial PUT (without thread_mode/thread_idle_hours) preserves saved values losslessly.
	rec = channelRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full", `{"features":{"sync":true}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy partial PUT: %d %s", rec.Code, rec.Body.String())
	}
	detail = channel.Detail{}
	_ = json.Unmarshal(rec.Body.Bytes(), &detail)
	if detail.ThreadMode != channel.ThreadModePerGroupAndTopic || detail.ThreadIdleHours != 12 {
		t.Fatalf("legacy PUT clobbered thread config: thread_mode=%q thread_idle_hours=%d", detail.ThreadMode, detail.ThreadIdleHours)
	}

	// Invalid thread_mode and negative / overflow thread_idle_hours return 400 invalid without mutating saved state.
	for _, badBody := range []string{
		`{"thread_mode":""}`,
		`{"thread_mode":"invalid_mode"}`,
		`{"thread_idle_hours":-1}`,
		`{"thread_idle_hours":99999999}`,
	} {
		rec = channelRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full", badBody)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("PUT %s: got %d, want 400; body=%s", badBody, rec.Code, rec.Body.String())
		}
		var errResp struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &errResp)
		if errResp.Code != "invalid" || errResp.Error == "" {
			t.Fatalf("PUT %s: unexpected error payload %s", badBody, rec.Body.String())
		}
	}

	// Built-in Feishu rejects plugin thread_mode / thread_idle_hours.
	rec = channelRequest(t, s, http.MethodPut, "/api/v1/channels/feishu", "full", `{"thread_mode":"per_topic"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT feishu thread_mode: got %d, want 400", rec.Code)
	}

	// Reload from store preserves persisted values and GET /api/v1/channels lists them.
	reloaded := newChannelServiceWithStore(t, hub, store)
	rec = channelRequest(t, reloaded, http.MethodGet, "/api/v1/channels", "full", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET list after reload: %d %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Channels []channel.View `json:"channels"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &listResp)
	index := slices.IndexFunc(listResp.Channels, func(view channel.View) bool { return view.ID == "examplechat" })
	if index < 0 || listResp.Channels[index].ThreadMode != channel.ThreadModePerGroupAndTopic || listResp.Channels[index].ThreadIdleHours != 12 {
		t.Fatalf("reloaded list views = %+v", listResp.Channels)
	}

	// Resetting thread_idle_hours back to 0 and thread_mode to per_topic works cleanly.
	rec = channelRequest(t, reloaded, http.MethodPut, "/api/v1/channels/examplechat", "full",
		`{"thread_mode":"per_topic","thread_idle_hours":0}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT reset: %d %s", rec.Code, rec.Body.String())
	}
	detail = channel.Detail{}
	_ = json.Unmarshal(rec.Body.Bytes(), &detail)
	if detail.ThreadMode != channel.ThreadModePerTopic || detail.ThreadIdleHours != 0 {
		t.Fatalf("after reset: thread_mode=%q thread_idle_hours=%d", detail.ThreadMode, detail.ThreadIdleHours)
	}
}

func TestChannelRoutingPUTRequiresReadablePrefs(t *testing.T) {
	store := &platformtest.MemStore{}
	hub := pluginChannelHub(true)
	store.SetRaw(channelsSettingKey, []byte(`{"examplechat":{"thread_mode":"per_topic"}}`))
	store.FailKey(channelsSettingKey, errors.New("temporarily unavailable"))
	s := newChannelServiceWithStore(t, hub, store)
	put := func() int {
		return channelRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full", `{"thread_idle_hours":8}`).Code
	}
	if got := put(); got != http.StatusServiceUnavailable {
		t.Fatalf("PUT with unreadable prefs: %d", got)
	}
	store.FailKey(channelsSettingKey, nil)
	if got := put(); got != http.StatusOK {
		t.Fatalf("retry: %d", got)
	}
	if d := getChannelDetail(t, newChannelServiceWithStore(t, hub, store), "examplechat"); d.ThreadIdleHours != 8 || d.ThreadMode != channel.ThreadModePerTopic {
		t.Fatalf("reloaded: %+v", d.View)
	}
}
