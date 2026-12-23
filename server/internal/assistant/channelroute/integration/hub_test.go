//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	_ "github.com/nwverse/persona/server/internal/modules/all" // link the built-in channel and task modules
)

// channelHub answers only what the channel settings and routing reads ask of the hub. Tests install the channel
// list each scenario returns; everything else is an empty successful answer.
type channelHub struct {
	mu       sync.Mutex
	channels func() map[string]any
	onApp    func(assistant.AppCall) (json.RawMessage, bool, error)
	apps     []assistant.AppCall
	store    *platformtest.MemStore
}

func (h *channelHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Owner: "owner", Locale: "en", Assistant: assistant.Placement{MachineID: "server"}}, nil
}

func (h *channelHub) DeviceCall(context.Context, assistant.DeviceCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (*channelHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }

func (h *channelHub) AppCall(_ context.Context, call assistant.AppCall) (json.RawMessage, error) {
	h.mu.Lock()
	h.apps = append(h.apps, call)
	channels := h.channels
	onApp := h.onApp
	h.mu.Unlock()
	if onApp != nil {
		if raw, handled, err := onApp(call); handled {
			return raw, err
		}
	}
	if call.AppID == assistant.AppChannels && call.Method == assistant.ChannelsList && channels != nil {
		return json.Marshal(channels())
	}
	return json.RawMessage(`{}`), nil
}

func (*channelHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}

func (*channelHub) Broadcast(context.Context, assistant.Broadcast)           {}
func (*channelHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*channelHub) Tell(string, any) error                                   { return nil }

func (h *channelHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

func (h *channelHub) setChannels(payload map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.channels = func() map[string]any { return payload }
}

func (h *channelHub) channelViews(views ...any) {
	h.setChannels(map[string]any{"channels": views})
}

func (h *channelHub) callsOf(app, method string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, call := range h.apps {
		if call.AppID == app && call.Method == method {
			n++
		}
	}
	return n
}

// pluginChannelHub is the text/thread plugin "examplechat" the channel suites use.
func pluginChannelHub(threads bool) *channelHub {
	h := &channelHub{}
	h.channelViews(channel.View{
		ID: "examplechat", Name: "Example Chat", Kind: channel.KindIM, Source: channel.SourcePlugin,
		Installed: true, State: channel.StateConnected,
		Capabilities: channel.Capabilities{MaxText: 4000, Threads: threads, Asks: channel.AsksNone},
	})
	return h
}
