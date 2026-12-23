//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func seedIntegrationsV2Preference(t *testing.T, s *Service, on bool) {
	t.Helper()
	setSettings(t, s, func(v *Settings) {
		b := on
		v.IntegrationsV2 = &b
	})
}

func TestChannelRoutingModes(t *testing.T) {
	t.Run("channel_default routes all chat kinds to channel target", func(t *testing.T) {
		s, f, _ := threadsChannelService(t, true)

		ctx := context.Background()

		rec := channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full", `{"thread_mode":"channel_default"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT channel_default: %d %s", rec.Code, rec.Body.String())
		}
		for _, msg := range []channel.Message{
			{ID: "d1", Text: "direct", ChatID: "oc_dm", ChatKind: channel.ChatKindDirect},
			{ID: "g1", Text: "group", ChatID: "oc_g1", ChatKind: channel.ChatKindGroup},
			{ID: "t1", Text: "topic", ChatID: "oc_g1", ChatKind: channel.ChatKindTopic, TopicID: "omt_1"},
			{ID: "l1", Text: "legacy", Thread: "legacy:t1"},
		} {
			if err := s.channelForward(ctx, "examplechat", msg); err != nil {
				t.Fatalf("%s: %v", msg.ID, err)
			}
			if f.sent() != 0 || lastSendOnceSession(f) != "m1" {
				t.Fatalf("msg=%s: starts=%d session=%q, want 0 starts and m1", msg.ID, f.sent(), lastSendOnceSession(f))
			}
		}
	})

	t.Run("per_group_and_topic splits topics, merges regular groups, defaults directs, and falls back to legacy Thread", func(t *testing.T) {
		s, f, sent := threadsChannelService(t, false) // works even without legacy capabilities.threads

		ctx := context.Background()

		rec := channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full", `{"thread_mode":"per_group_and_topic"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT per_group_and_topic: %d %s", rec.Code, rec.Body.String())
		}

		topicA, topicB := channelroute.TopicKey("oc_gA", "omt_1"), channelroute.TopicKey("oc_gB", "omt_1")
		groupA, groupB := channelroute.GroupKey("oc_gA"), channelroute.GroupKey("oc_gB")
		legacy := "legacy_chat:root_1"
		sessions := map[string]string{"": "m1"}
		used := map[string]bool{"m1": true}
		for _, turn := range []struct {
			msg   channel.Message
			route string
		}{
			{channel.Message{ID: "t1", ChatID: "oc_gA", ChatKind: channel.ChatKindTopic, TopicID: "omt_1"}, topicA},
			{channel.Message{ID: "t2", ChatID: "oc_gA", ChatKind: channel.ChatKindGroup, TopicID: "omt_1"}, topicA},
			{channel.Message{ID: "t3", ChatID: "oc_gB", ChatKind: channel.ChatKindTopic, TopicID: "omt_1"}, topicB},
			{channel.Message{ID: "g1", ChatID: "oc_gA", ChatKind: channel.ChatKindGroup, Thread: "oc_gA:g1"}, groupA},
			{channel.Message{ID: "g2", ChatID: "oc_gA", ChatKind: channel.ChatKindGroup, Thread: "oc_gA:g2"}, groupA},
			{channel.Message{ID: "g3", ChatID: "oc_gB", ChatKind: channel.ChatKindGroup}, groupB},
			{channel.Message{ID: "dm", ChatID: "oc_dm", ChatKind: channel.ChatKindDirect, Thread: "oc_dm:legacy"}, ""},
			{channel.Message{ID: "l1", Thread: legacy}, legacy},
			{channel.Message{ID: "l2", Thread: legacy}, legacy},
		} {
			turn.msg.Text = "route this message"
			if err := s.channelForward(ctx, "examplechat", turn.msg); err != nil {
				t.Fatalf("%s: %v", turn.msg.ID, err)
			}
			if want := sessions[turn.route]; want != "" {
				if f.sent() != len(sessions)-1 || lastSendOnceSession(f) != want {
					t.Fatalf("%s: %d starts, sent to %q, want %q", turn.msg.ID, f.sent(), lastSendOnceSession(f), want)
				}
				continue
			}
			id := boundThread(s, turn.route)
			if id == "" || used[id] || f.sent() != len(sessions) {
				t.Fatalf("%s: route %q bound to %q after %d starts", turn.msg.ID, turn.route, id, f.sent())
			}
			sessions[turn.route], used[id] = id, true
			registerAssistantSession(f, id)
		}

		// 5. /new inside regular group resets only that group's binding, leaving channel default target intact.
		*sent = nil
		s.channelReceive("examplechat", channel.Message{
			ID: "m_gA_new", Text: "/new", ChatID: "oc_gA", ChatKind: channel.ChatKindGroup,
		}, "")
		if boundThread(s, channelroute.GroupKey("oc_gA")) != "" {
			t.Fatal("/new in group did not unbind group conversation")
		}
		if rt, err := s.channelTarget(ctx, "examplechat"); err != nil || !rt.main {
			t.Fatalf("/new in group moved channel target: %+v %v", rt, err)
		}
		wantNote := i18n.T(s.botLang(ctx), "assistant-channels_plugin.thread_next_is_new")
		if len(*sent) == 0 || !strings.Contains((*sent)[0]["text"].(string), wantNote) {
			t.Fatalf("/new note = %+v, want %q", *sent, wantNote)
		}
	})

	t.Run("per_topic isolates only topics and sends regular groups and directs to default target", func(t *testing.T) {
		s, f, _ := threadsChannelService(t, true)

		ctx := context.Background()

		rec := channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full", `{"thread_mode":"per_topic"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT per_topic: %d %s", rec.Code, rec.Body.String())
		}

		// Regular group message (even with legacy m.Thread populated) goes to channel default target m1.
		if err := s.channelForward(ctx, "examplechat", channel.Message{
			ID: "pt_g1", Text: "regular group", ChatID: "oc_g1", ChatKind: channel.ChatKindGroup, Thread: "oc_g1:pt_g1",
		}); err != nil {
			t.Fatal(err)
		}
		if f.sent() != 0 || lastSendOnceSession(f) != "m1" {
			t.Fatalf("per_topic regular group: starts=%d session=%q want m1", f.sent(), lastSendOnceSession(f))
		}

		// Direct message goes to m1.
		if err := s.channelForward(ctx, "examplechat", channel.Message{
			ID: "pt_dm", Text: "direct", ChatID: "oc_dm", ChatKind: channel.ChatKindDirect,
		}); err != nil {
			t.Fatal(err)
		}
		if f.sent() != 0 || lastSendOnceSession(f) != "m1" {
			t.Fatalf("per_topic direct: starts=%d session=%q want m1", f.sent(), lastSendOnceSession(f))
		}

		// Topic message gets its own conversation.
		if err := s.channelForward(ctx, "examplechat", channel.Message{
			ID: "pt_t1", Text: "topic 1", ChatID: "oc_g1", ChatKind: channel.ChatKindTopic, TopicID: "omt_1",
		}); err != nil {
			t.Fatal(err)
		}
		topicSess := boundThread(s, channelroute.TopicKey("oc_g1", "omt_1"))
		if f.sent() != 1 || topicSess == "" {
			t.Fatalf("per_topic topic: starts=%d sess=%q", f.sent(), topicSess)
		}

		// Legacy plugin message (only m.Thread, no structured fields) falls back smoothly to per-thread routing.
		if err := s.channelForward(ctx, "examplechat", channel.Message{
			ID: "pt_leg", Text: "legacy thread", Thread: "legacy:root_1",
		}); err != nil {
			t.Fatal(err)
		}
		legacySess := boundThread(s, "legacy:root_1")
		if f.sent() != 2 || legacySess == "" || legacySess == topicSess {
			t.Fatalf("per_topic legacy fallback: starts=%d sess=%q", f.sent(), legacySess)
		}
	})
}

func TestChannelThreadIdleHoursRotationAndPruning(t *testing.T) {
	s, f, _ := threadsChannelService(t, true)

	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)}
	s.setChannelTestClock(clock.Now)

	rec := channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full",
		`{"thread_mode":"per_group_and_topic","thread_idle_hours":2}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body.String())
	}

	groupMsg := func(id string) channel.Message {
		return channel.Message{ID: id, Text: id, ChatID: "oc_g1", ChatKind: channel.ChatKindGroup}
	}
	groupKey := channelroute.GroupKey("oc_g1")

	// t=0: starts s1.
	if err := s.channelForward(ctx, "examplechat", groupMsg("m1")); err != nil {
		t.Fatal(err)
	}
	s1 := boundThread(s, groupKey)
	if f.sent() != 1 || s1 == "" {
		t.Fatalf("m1: starts=%d s1=%q", f.sent(), s1)
	}
	f.setSessions("server",
		proto.Session{SessionID: "m1", MachineID: "server", Assistant: true},
		proto.Session{SessionID: s1, MachineID: "server", Assistant: true},
	)

	// t=1h: within 2h -> continues s1 and refreshes At to t=1h.
	clock.advance(time.Hour)
	if err := s.channelForward(ctx, "examplechat", groupMsg("m2")); err != nil {
		t.Fatal(err)
	}
	if f.sent() != 1 || lastSendOnceSession(f) != s1 {
		t.Fatalf("m2 at +1h: starts=%d session=%q want %q", f.sent(), lastSendOnceSession(f), s1)
	}

	// t=2h30m: 1h30m since m2 -> still within 2h, continues s1 and refreshes At to t=2h30m.
	clock.advance(90 * time.Minute)
	if err := s.channelForward(ctx, "examplechat", groupMsg("m3")); err != nil {
		t.Fatal(err)
	}
	if f.sent() != 1 || lastSendOnceSession(f) != s1 {
		t.Fatalf("m3 at +2h30m: starts=%d session=%q want %q", f.sent(), lastSendOnceSession(f), s1)
	}

	// t=4h31m: 2h01m since m3 -> exceeds 2h idle timeout, rotates to a new conversation s2.
	clock.advance(2*time.Hour + time.Minute)
	if err := s.channelForward(ctx, "examplechat", groupMsg("m4")); err != nil {
		t.Fatal(err)
	}
	s2 := boundThread(s, groupKey)
	if f.sent() != 2 || s2 == "" || s2 == s1 {
		t.Fatalf("m4 after 2h01m idle: starts=%d s2=%q s1=%q", f.sent(), s2, s1)
	}
	f.setSessions("server",
		proto.Session{SessionID: "m1", MachineID: "server", Assistant: true},
		proto.Session{SessionID: s1, MachineID: "server", Assistant: true},
		proto.Session{SessionID: s2, MachineID: "server", Assistant: true},
	)

	// Resetting thread_idle_hours to 0 restores the 30-day default timeout.
	rec = channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full", `{"thread_idle_hours":0}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT 0: %d %s", rec.Code, rec.Body.String())
	}
	clock.advance(10 * 24 * time.Hour)
	if err := s.channelForward(ctx, "examplechat", groupMsg("m5")); err != nil {
		t.Fatal(err)
	}
	if f.sent() != 2 || lastSendOnceSession(f) != s2 {
		t.Fatalf("m5 at +10d with idle=0: starts=%d session=%q want %q", f.sent(), lastSendOnceSession(f), s2)
	}
	clock.advance(channelThreadsKeepFor + time.Minute)
	if err := s.channelForward(ctx, "examplechat", groupMsg("m6")); err != nil {
		t.Fatal(err)
	}
	s3 := boundThread(s, groupKey)
	if f.sent() != 3 || s3 == "" || s3 == s2 {
		t.Fatalf("m6 past 30d with idle=0: starts=%d s3=%q s2=%q", f.sent(), s3, s2)
	}

	// Custom idle timeout longer than 30 days (e.g. 1000 hours) is not prematurely pruned when another route binds.
	rec = channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full", `{"thread_idle_hours":1000}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT 1000: %d %s", rec.Code, rec.Body.String())
	}
	clock.advance(35 * 24 * time.Hour) // 840h: > 30d (720h), < 1000h
	s.seedThreadBinding("examplechat", channelroute.GroupKey("oc_other"), "server", "s_other")
	if got := boundThread(s, groupKey); got != s3 {
		t.Fatalf("binding with 1000h timeout was pruned at 35d: got %q want %q", got, s3)
	}
}

func TestChannelReceiveConcurrentGroupMessagesSerialize(t *testing.T) {
	s, f, h := admissionChannelService(t, false, nil)

	rec := channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full", `{"thread_mode":"per_group_and_topic"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body.String())
	}
	var release sync.Once
	defer release.Do(func() { close(h.release) })

	sendGroup := func(id string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{
			"id":        id,
			"text":      "group message " + id,
			"chat_id":   "oc_concurrent_group",
			"chat_kind": string(channel.ChatKindGroup),
		})
		if err := s.ChannelReceive(context.Background(), ChannelReceive{Channel: "examplechat", Message: raw}); err != nil {
			t.Fatal(err)
		}
	}

	sendGroup("g_first")
	select {
	case <-h.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first group request never started")
	}
	sendGroup("g_second")
	select {
	case <-h.second:
	case <-time.After(200 * time.Millisecond):
	}
	release.Do(func() { close(h.release) })
	waitUntil(t, func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.sends)+len(f.sentOnce) >= 2 })
	waitAdmissionDrained(t, s)
	if got := h.starts.Load(); got != 1 {
		t.Fatalf("concurrent regular group messages started %d conversations, want 1", got)
	}
}
