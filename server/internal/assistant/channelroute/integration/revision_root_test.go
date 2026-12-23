//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/channel"
)

func assertChannelUpdateStatus(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var out struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); rec.Code != status || err != nil || out.Code != code {
		t.Fatalf("PUT = %d %s (decode: %v), want %d %s", rec.Code, rec.Body, err, status, code)
	}
}

// changeWhileReading runs once when the request body is first read, so a concurrent edit commits before this one
// finishes decoding.
type changeWhileReading struct {
	once func()
	io.Reader
}

func (r *changeWhileReading) Read(p []byte) (int, error) {
	if r.once != nil {
		r.once()
		r.once = nil
	}
	return r.Reader.Read(p)
}

func revisionOf(t *testing.T, recBody []byte) string {
	t.Helper()
	var body struct {
		Revision string `json:"revision"`
	}
	if err := json.Unmarshal(recBody, &body); err != nil || body.Revision == "" {
		t.Fatalf("expected a channel revision: body=%s, decode error=%v", recBody, err)
	}
	return body.Revision
}

func TestChannelRoutingRevisionRoundTrip(t *testing.T) {
	hub := pluginChannelHub(true)
	s := newChannelService(t, hub)
	const path = "/api/v1/channels/examplechat"
	before := channelRequest(t, s, http.MethodGet, path, "full", "")
	if before.Code != http.StatusOK {
		t.Fatalf("GET = %d %s", before.Code, before.Body.String())
	}
	base := revisionOf(t, before.Body.Bytes())
	saved := channelRequest(t, s, http.MethodPut, path, "full",
		fmt.Sprintf(`{"expected_revision":%q,"thread_idle_hours":12}`, base))
	if saved.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s", saved.Code, saved.Body.String())
	}
	if saved.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s", saved.Code, saved.Body.String())
	}
	if next := revisionOf(t, saved.Body.Bytes()); next == base {
		t.Fatalf("the revision did not change after saving thread_idle_hours: %q", next)
	}
	stale := channelRequest(t, s, http.MethodPut, path, "full",
		fmt.Sprintf(`{"expected_revision":%q,"thread_idle_hours":24}`, base))
	if stale.Code != http.StatusConflict {
		t.Fatalf("stale PUT = %d %s, want 409", stale.Code, stale.Body.String())
	}
	assertChannelUpdateStatus(t, stale, http.StatusConflict, "settings_moved")
}

func TestChannelRevisionStableAcrossLocaleAndStorageOrder(t *testing.T) {
	hub := &channelHub{}
	hub.channelViews(channel.View{
		ID: "examplechat", Kind: channel.KindIM, Source: channel.SourcePlugin, Installed: true,
		Enabled: true, Capabilities: channel.Capabilities{Asks: channel.AsksText, Push: true, Threads: true},
	})
	get := func(service *assistant.Service, path, lang string, out any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept-Language", lang)
		rec := httptest.NewRecorder()
		service.ServeHTTP(rec, req)
		if err := json.Unmarshal(rec.Body.Bytes(), out); rec.Code != http.StatusOK || err != nil {
			t.Fatalf("GET %s (%s) = %d %s, decode error=%v", path, lang, rec.Code, rec.Body, err)
		}
	}
	store := &platformtest.MemStore{}
	store.SetRaw(channelsSettingKey, []byte(`{"examplechat":{"target":{"kind":"main"},"features":{"asks":false,"pushes":true}}}`))
	s := newChannelServiceWithStore(t, hub, store)
	var english channel.Detail
	get(s, "/api/v1/channels/examplechat", "en", &english)
	if english.Revision == "" || english.ThreadMode != channel.ThreadModePerTopic || len(english.Features) == 0 {
		t.Fatalf("English detail = %+v", english)
	}

	// Reload the same saved routing with the features in a different order and different display data.
	store.SetRaw(channelsSettingKey, []byte(`{"examplechat":{"features":{"pushes":true,"asks":false},"target":{"title":"New title","kind":"main"},"recent":[{"machine_id":"machine","session_id":"conversation"}]}}`))
	reloaded := newChannelServiceWithStore(t, hub, store)
	var japanese channel.Detail
	get(reloaded, "/api/v1/channels/examplechat", "ja", &japanese)
	var list struct {
		Channels []channel.View `json:"channels"`
	}
	get(reloaded, "/api/v1/channels", "zh-Hans", &list)
	if japanese.Revision != english.Revision || len(list.Channels) != 1 || list.Channels[0].Revision != english.Revision {
		t.Fatalf("revision differed across list/detail, language or reload: en=%q ja=%q list=%+v", english.Revision, japanese.Revision, list.Channels)
	}
	if japanese.ThreadMode != channel.ThreadModePerTopic || len(japanese.Features) == 0 ||
		japanese.Features[0].Title == english.Features[0].Title || len(japanese.Conversations) != 1 {
		t.Fatalf("reload changed the routing suggestion or missed localized labels or recent conversations: %+v", japanese)
	}
}

func TestChannelExpectedRevisionValidationAndLegacySave(t *testing.T) {
	hub := pluginChannelHub(true)
	hub.onApp = func(call assistant.AppCall) (json.RawMessage, bool, error) {
		if call.AppID == assistant.AppChannels && call.Method == assistant.ChannelsEnable {
			t.Error("a rejected revision reached the transport switch")
			return json.RawMessage(`{}`), true, nil
		}
		return nil, false, nil
	}
	s := newChannelService(t, hub)
	const path = "/api/v1/channels/examplechat"
	before := getChannelDetail(t, s, "examplechat")
	for _, tc := range []struct {
		input  string
		status int
		code   string
	}{
		{`"stale"`, http.StatusConflict, "settings_moved"},
		{`""`, http.StatusConflict, "settings_moved"},
		{`null`, http.StatusConflict, "settings_moved"},
		{`17`, http.StatusBadRequest, "bad_request"},
		{`true`, http.StatusBadRequest, "bad_request"},
		{`[]`, http.StatusBadRequest, "bad_request"},
		{`{}`, http.StatusBadRequest, "bad_request"},
	} {
		rec := channelRequest(t, s, http.MethodPut, path, "full",
			fmt.Sprintf(`{"expected_revision":%s,"enabled":true,"thread_idle_hours":12}`, tc.input))
		assertChannelUpdateStatus(t, rec, tc.status, tc.code)
	}
	if _, exists := currentStore(hub).Raw(channelsSettingKey); exists {
		t.Fatal("a rejected revision wrote preferences")
	}
	if after := getChannelDetail(t, s, "examplechat"); after.Revision != before.Revision {
		t.Fatalf("a rejected revision changed the current revision: %q -> %q", before.Revision, after.Revision)
	}
	rec := channelRequest(t, s, http.MethodPut, path, "full", `{"thread_idle_hours":12}`)
	saved := channelUpdateDetail(t, rec)
	if saved.ThreadIdleHours != 12 || saved.Revision == before.Revision {
		t.Fatalf("legacy PUT did not commit its change: %+v", saved)
	}
}

func TestLegacyChannelPutChecksItsReadSnapshot(t *testing.T) {
	hub := pluginChannelHub(true)
	s := newChannelService(t, hub)
	const path = "/api/v1/channels/examplechat"
	legacy := httptest.NewRequest(http.MethodPut, path, &changeWhileReading{
		Reader: strings.NewReader(`{"thread_idle_hours":24}`),
		once: func() {
			// The legacy request has read the channel. Commit a different edit before it finishes decoding.
			channelUpdateDetail(t, channelRequest(t, s, http.MethodPut, path, "full", `{"thread_idle_hours":12}`))
		},
	})
	legacy.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, legacy)
	assertChannelUpdateStatus(t, rec, http.StatusConflict, "settings_moved")
	if after := getChannelDetail(t, s, "examplechat"); after.ThreadIdleHours != 12 {
		t.Fatalf("the legacy request overwrote the winning update: %+v", after)
	}
}

func TestConcurrentChannelPutsUseOneRevision(t *testing.T) {
	for _, tc := range []struct {
		name      string
		edits     [2]string
		transport bool
	}{
		{name: "different updates", edits: [2]string{`,"thread_idle_hours":12`, `,"thread_idle_hours":24`}},
		{name: "no-op updates"},
		{name: "transport and routing updates", transport: true,
			edits: [2]string{`,"enabled":true,"thread_idle_hours":12`, `,"enabled":true,"thread_idle_hours":24`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := pluginChannelHub(true)
			enabled := false
			if tc.transport {
				hub.mu.Lock()
				hub.channels = func() map[string]any {
					return map[string]any{"channels": []channel.View{{
						ID: "examplechat", Kind: channel.KindIM, Source: channel.SourcePlugin, Installed: true,
						Enabled: enabled, State: channel.StateConnected,
						Capabilities: channel.Capabilities{Threads: true},
					}}}
				}
				hub.mu.Unlock()
				hub.onApp = func(call assistant.AppCall) (json.RawMessage, bool, error) {
					if call.AppID == assistant.AppChannels && call.Method == assistant.ChannelsEnable {
						var in struct {
							On bool `json:"on"`
						}
						if err := json.Unmarshal(call.Params, &in); err != nil {
							return nil, true, err
						}
						enabled = in.On
						return json.RawMessage(`{}`), true, nil
					}
					return nil, false, nil
				}
			}
			s := newChannelService(t, hub)
			before := getChannelDetail(t, s, "examplechat")
			decoding := make(chan struct{}, len(tc.edits))
			commit := make(chan struct{})
			var responses [2]*httptest.ResponseRecorder
			var saves sync.WaitGroup
			for i, edit := range tc.edits {
				saves.Go(func() {
					body := fmt.Sprintf(`{"expected_revision":%q%s}`, before.Revision, edit)
					req := httptest.NewRequest(http.MethodPut, "/api/v1/channels/examplechat", &changeWhileReading{
						Reader: strings.NewReader(body),
						once: func() {
							decoding <- struct{}{}
							<-commit
						},
					})
					req.Header.Set(assistant.RoleHeader, "full")
					responses[i] = httptest.NewRecorder()
					s.ServeHTTP(responses[i], req)
				})
			}
			timer := time.NewTimer(5 * time.Second)
			defer timer.Stop()
			for range tc.edits {
				select {
				case <-decoding:
				case <-timer.C:
					close(commit)
					saves.Wait()
					t.Fatal("both PUTs did not reach the request body")
				}
			}
			close(commit)
			saves.Wait()

			var winner channel.Detail
			successes, conflicts := 0, 0
			for _, rec := range responses {
				if rec.Code == http.StatusOK {
					successes++
					winner = channelUpdateDetail(t, rec)
				} else {
					conflicts++
					assertChannelUpdateStatus(t, rec, http.StatusConflict, "settings_moved")
				}
			}
			if successes != 1 || conflicts != 1 || winner.Revision == before.Revision {
				t.Fatalf("successes=%d conflicts=%d, revision %q -> %q", successes, conflicts, before.Revision, winner.Revision)
			}
			if tc.transport && (!winner.Enabled || hub.callsOf(assistant.AppChannels, assistant.ChannelsEnable) != 1) {
				t.Fatalf("switch calls=%d, winning enabled=%t, want one call and enabled",
					hub.callsOf(assistant.AppChannels, assistant.ChannelsEnable), winner.Enabled)
			}
			reloaded := getChannelDetail(t, newChannelServiceWithStore(t, hub, currentStore(hub)), "examplechat")
			if after := reloaded; after.Revision != winner.Revision || after.ThreadIdleHours != winner.ThreadIdleHours {
				t.Fatalf("the winning detail differs from saved state: winner=%+v after=%+v", winner, after)
			}
		})
	}
}

func currentStore(hub *channelHub) *platformtest.MemStore {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	return hub.store
}

type failingPutStore struct {
	*platformtest.MemStore
	putSetting func(context.Context, string, any) error
}

func (s *failingPutStore) PutSetting(ctx context.Context, key string, value any) error {
	if s.putSetting != nil {
		return s.putSetting(ctx, key, value)
	}
	return s.MemStore.PutSetting(ctx, key, value)
}

func TestChannelRevisionReloadsAfterLostCommitReply(t *testing.T) {
	base := &platformtest.MemStore{}
	var loseReply sync.Once
	store := &failingPutStore{MemStore: base}
	store.putSetting = func(ctx context.Context, key string, value any) error {
		err := base.PutSetting(ctx, key, value)
		if err == nil && key == channelsSettingKey {
			loseReply.Do(func() { err = errors.New("lost commit reply") })
		}
		return err
	}
	hub := pluginChannelHub(true)
	s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
	t.Cleanup(s.Close)
	before := getChannelDetail(t, s, "examplechat")
	const path = "/api/v1/channels/examplechat"
	draft := fmt.Sprintf(`{"expected_revision":%q,"thread_idle_hours":12}`, before.Revision)
	assertChannelUpdateStatus(t, channelRequest(t, s, http.MethodPut, path, "full", draft),
		http.StatusServiceUnavailable, "internal")
	assertChannelUpdateStatus(t, channelRequest(t, s, http.MethodPut, path, "full", draft),
		http.StatusConflict, "settings_moved")
	if after := getChannelDetail(t, s, "examplechat"); after.Revision == before.Revision || after.ThreadIdleHours != 12 {
		t.Fatalf("the read missed the committed settings: before=%+v after=%+v", before, after)
	}
}

func TestChannelRevisionSeparatesSavedAndEffectiveRouting(t *testing.T) {
	hub := pluginChannelHub(true)
	store := &platformtest.MemStore{}
	// The retained Labs boolean only exists for a downgrade; the original suite seeded it explicitly.
	store.SetRaw("assistant", []byte(`{"integrations_v2":false}`))
	s := newChannelServiceWithStore(t, hub, store)
	// The transport has no override. The saved mode can still split messages with topic coordinates.
	hub.setChannels(map[string]any{
		"channels": []channel.View{{
			ID: "examplechat", Kind: channel.KindIM, Source: channel.SourcePlugin, Installed: true,
			Enabled: true, Capabilities: channel.Capabilities{Threads: true},
		}},
		"target_overrides": map[string]*channel.TargetOverride{},
	})
	const path = "/api/v1/channels/examplechat"
	before := getChannelDetail(t, s, "examplechat")
	saved := channelUpdateDetail(t, channelRequest(t, s, http.MethodPut, path, "full",
		fmt.Sprintf(`{"expected_revision":%q,"target":{"kind":"new"},"thread_mode":"per_group_and_topic","thread_idle_hours":12}`, before.Revision)))
	assertSaved := func(d channel.Detail) {
		t.Helper()
		if d.Target == nil || d.Target.Kind != channel.TargetNew || d.ThreadMode != channel.ThreadModePerGroupAndTopic ||
			d.ThreadIdleHours != 12 || d.Revision != saved.Revision {
			t.Fatalf("saved selection and revision = %+v", d)
		}
	}
	assertSaved(saved)
	if saved.TargetOverride == nil || saved.TargetOverride.Mode != channel.TargetOverrideGroupsAndTopics {
		t.Fatalf("PUT effective route = %+v, want groups_and_topics", saved.TargetOverride)
	}
	current := getChannelDetail(t, s, "examplechat")
	assertSaved(current)
	if current.TargetOverride == nil || current.TargetOverride.Mode != saved.TargetOverride.Mode {
		t.Fatalf("GET effective route = %+v, PUT effective route = %+v", current.TargetOverride, saved.TargetOverride)
	}
}
