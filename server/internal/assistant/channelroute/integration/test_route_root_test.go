//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/pushrefuse"
	"github.com/nwverse/persona/server/internal/rpc"
)

func testRouteView(id, name string) channel.View {
	return channel.View{
		ID: id, Name: name, Kind: channel.KindIM, Source: channel.SourcePlugin,
		Installed: true, Enabled: true, State: channel.StateConnected,
		Capabilities: channel.Capabilities{Format: channel.FormatPlain, Push: true},
	}
}

func postTestRoute(t *testing.T, s *assistant.Service, id, lang string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/channels/"+id+"/test", nil)
	req.Header.Set("Accept-Language", lang)
	s.ServeHTTP(rec, req)
	return rec
}

func TestChannelTestRouteCannotSendMapsTo409(t *testing.T) {
	t.Run("preserves channel explanation", func(t *testing.T) {
		hub := &channelHub{}
		hub.channelViews(testRouteView("examplechat", "Example Chat"))
		const reason = "This channel only replies to incoming triggers."
		hub.onApp = func(call assistant.AppCall) (json.RawMessage, bool, error) {
			if call.AppID == assistant.AppChannels && call.Method == assistant.ChannelsSend {
				return nil, true, &rpc.Error{Code: assistant.CodeCannotSend, Message: reason}
			}
			return nil, false, nil
		}
		s := newChannelService(t, hub)
		rec := postTestRoute(t, s, "examplechat", "en")

		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d, want 409; body=%s", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body["code"] != channel.CodeCannotSend {
			t.Fatalf("code = %v, want %q", body["code"], channel.CodeCannotSend)
		}
		if body["error"] != reason {
			t.Fatalf("error = %v, want %q", body["error"], reason)
		}
	})

	t.Run("uses localized fallback when explanation is generic", func(t *testing.T) {
		hub := &channelHub{}
		hub.channelViews(testRouteView("examplechat", "Example Chat"))
		hub.onApp = func(call assistant.AppCall) (json.RawMessage, bool, error) {
			if call.AppID == assistant.AppChannels && call.Method == assistant.ChannelsSend {
				return nil, true, &rpc.Error{Code: assistant.CodeCannotSend, Message: pushrefuse.ErrCannotSend.Error()}
			}
			return nil, false, nil
		}
		s := newChannelService(t, hub)

		for _, tc := range []struct {
			lang string
			want string
		}{
			{lang: "en", want: "Example Chat can't send a standalone test message"},
			{lang: "zh-Hans", want: "Example Chat 暂时无法主动发送测试消息"},
			{lang: "ja", want: "Example Chatは現在テストメッセージを単独で送信できません"},
		} {
			rec := postTestRoute(t, s, "examplechat", tc.lang)
			if rec.Code != http.StatusConflict {
				t.Fatalf("lang=%s status=%d want 409; body=%s", tc.lang, rec.Code, rec.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body["code"] != channel.CodeCannotSend {
				t.Fatalf("lang=%s code=%v want %q", tc.lang, body["code"], channel.CodeCannotSend)
			}
			if msg, _ := body["error"].(string); !strings.Contains(msg, tc.want) {
				t.Fatalf("lang=%s error=%q want substring %q", tc.lang, msg, tc.want)
			}
		}
	})
}

func TestChannelTestRouteReplyOnlyConnectivityCheck(t *testing.T) {
	t.Run("healthy reply-only channel succeeds without proactive send", func(t *testing.T) {
		hub := &channelHub{}
		hub.channelViews(channel.View{
			ID: "replychat", Name: "Reply Chat", Kind: channel.KindMention, Source: channel.SourcePlugin,
			Installed: true, Enabled: true, State: channel.StateConnected,
			Capabilities: channel.Capabilities{Format: channel.FormatPlain, ReplyOnly: true},
		})
		sendCalls := 0
		hub.onApp = func(call assistant.AppCall) (json.RawMessage, bool, error) {
			if call.AppID == assistant.AppChannels && call.Method == assistant.ChannelsSend {
				sendCalls++
				return nil, true, errors.New("channel.send must not be called for reply_only channels")
			}
			return nil, false, nil
		}
		s := newChannelService(t, hub)

		for _, tc := range []struct {
			lang string
			want string
		}{
			{lang: "en", want: "Reply Chat is connected and ready"},
			{lang: "zh-Hans", want: "Reply Chat 已连接并就绪"},
			{lang: "ja", want: "Reply Chatは接続済みで準備ができています"},
		} {
			rec := postTestRoute(t, s, "replychat", tc.lang)
			if rec.Code != http.StatusOK {
				t.Fatalf("lang=%s status=%d want 200; body=%s", tc.lang, rec.Code, rec.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body["ok"] != true || body["reply_only"] != true {
				t.Fatalf("lang=%s body=%v", tc.lang, body)
			}
			if note, _ := body["note"].(string); !strings.Contains(note, tc.want) {
				t.Fatalf("lang=%s note=%q want substring %q", tc.lang, note, tc.want)
			}
		}
		if sendCalls != 0 {
			t.Fatalf("channels.send called %d times, want 0", sendCalls)
		}
	})

	t.Run("offline or error reply-only channel fails cleanly with 409", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			view     channel.View
			wantText string
		}{
			{
				name: "not_connected",
				view: channel.View{
					ID: "replychat", Name: "Reply Chat", Kind: channel.KindMention, Source: channel.SourcePlugin,
					Installed: true, Enabled: true, State: channel.StateNotConnected,
					Capabilities: channel.Capabilities{ReplyOnly: true},
				},
				wantText: "Reply Chat isn't connected yet",
			},
			{
				name: "disabled",
				view: channel.View{
					ID: "replychat", Name: "Reply Chat", Kind: channel.KindMention, Source: channel.SourcePlugin,
					Installed: true, Enabled: false, State: channel.StateDisabled,
					Capabilities: channel.Capabilities{ReplyOnly: true},
				},
				wantText: "Reply Chat isn't connected yet",
			},
			{
				name: "error_with_reason",
				view: channel.View{
					ID: "replychat", Name: "Reply Chat", Kind: channel.KindMention, Source: channel.SourcePlugin,
					Installed: true, Enabled: true, State: channel.StateError, Error: "extension process stopped",
					Capabilities: channel.Capabilities{ReplyOnly: true},
				},
				wantText: "extension process stopped",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				hub := &channelHub{}
				hub.channelViews(tc.view)
				sendCalls := 0
				hub.onApp = func(call assistant.AppCall) (json.RawMessage, bool, error) {
					if call.AppID == assistant.AppChannels && call.Method == assistant.ChannelsSend {
						sendCalls++
						return json.RawMessage(`{}`), true, nil
					}
					return nil, false, nil
				}
				s := newChannelService(t, hub)
				rec := postTestRoute(t, s, "replychat", "en")

				if rec.Code != http.StatusConflict {
					t.Fatalf("status=%d want 409; body=%s", rec.Code, rec.Body.String())
				}
				var body map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if body["code"] != "not_connected" {
					t.Fatalf("code=%v want not_connected", body["code"])
				}
				if msg, _ := body["error"].(string); !strings.Contains(msg, tc.wantText) {
					t.Fatalf("error=%q want %q", msg, tc.wantText)
				}
				if sendCalls != 0 {
					t.Fatalf("channels.send called %d times, want 0", sendCalls)
				}
			})
		}
	})
}

func TestChannelTestRouteProactiveChannelUnchanged(t *testing.T) {
	t.Run("sends proactive test message and returns plain ok", func(t *testing.T) {
		hub := &channelHub{}
		hub.channelViews(testRouteView("examplechat", "Example Chat"))
		var sent map[string]any
		hub.onApp = func(call assistant.AppCall) (json.RawMessage, bool, error) {
			if call.AppID == assistant.AppChannels && call.Method == assistant.ChannelsSend {
				_ = json.Unmarshal(call.Params, &sent)
				return json.RawMessage(`{}`), true, nil
			}
			return nil, false, nil
		}
		s := newChannelService(t, hub)
		rec := postTestRoute(t, s, "examplechat", "en")

		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d want 200; body=%s", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body["ok"] != true {
			t.Fatalf("body=%v", body)
		}
		if _, hasReplyOnly := body["reply_only"]; hasReplyOnly {
			t.Fatalf("unexpected reply_only in proactive test body: %v", body)
		}
		if _, hasNote := body["note"]; hasNote {
			t.Fatalf("unexpected note in proactive test body: %v", body)
		}
		if sent["channel"] != "examplechat" || sent["kind"] != channel.OutNote {
			t.Fatalf("sent=%v", sent)
		}
	})

	t.Run("transport error remains HTTP 502", func(t *testing.T) {
		hub := &channelHub{}
		hub.channelViews(testRouteView("examplechat", "Example Chat"))
		hub.onApp = func(call assistant.AppCall) (json.RawMessage, bool, error) {
			if call.AppID == assistant.AppChannels && call.Method == assistant.ChannelsSend {
				return nil, true, errors.New("upstream gateway unreachable")
			}
			return nil, false, nil
		}
		s := newChannelService(t, hub)
		rec := postTestRoute(t, s, "examplechat", "")

		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status=%d want 502; body=%s", rec.Code, rec.Body.String())
		}
	})
}
