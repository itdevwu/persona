package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/larkxdm"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/meetingsessionwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func startNarrowDMTestBus(t *testing.T, hub *visitorHub, store *platformtest.MemStore, onDevice func(method string, params map[string]any) (any, bool, error)) (*assistant.Service, *rpc.Peer) {
	t.Helper()
	ready := make(chan *rpc.Peer, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(rw, r, nil)
		if err != nil {
			return
		}
		conn := bus.NewConn(r.Context(), ws)
		peer := rpc.New("hub", conn)
		peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case assistantwire.MethodHello:
				select {
				case ready <- peer:
				default:
				}
				return hub.Hello(ctx)
			case assistantwire.MethodApp:
				var c assistant.AppCall
				if err := json.Unmarshal(params, &c); err != nil {
					return nil, err
				}
				return hub.AppCall(ctx, c)
			case assistantwire.MethodDevice:
				var c assistant.DeviceCall
				if err := json.Unmarshal(params, &c); err != nil {
					return nil, err
				}
				if onDevice != nil {
					var p map[string]any
					_ = json.Unmarshal(c.Params, &p)
					if out, handled, err := onDevice(c.Method, p); handled {
						return out, err
					}
				}
				return hub.DeviceCall(ctx, c)
			}
			return map[string]any{"ok": true}, nil
		}
		_ = peer.Serve(r.Context(), conn)
	}))
	bh := assistant.NewBusHub(assistant.BusOptions{ID: "assistant", Hub: srv.URL, Token: "test-token", Logf: safeBatchLogf(t)})
	svc := assistant.New(assistant.Options{
		Hub:     bh,
		Devices: devices.New(devices.Options{}),
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeBatchLogf(t),
	})
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = bh.Serve(ctx, svc)
	}()
	t.Cleanup(func() {
		cancel()
		srv.Close()
		<-served
		svc.Close()
	})
	return svc, <-ready
}

// Isolated DM guests (fullSession=false) running on a verified guest-isolated runtime such as agy return
// a runtime-prefixed session_id with guest_runtime=true. Start must adopt that runtime session ID, enforce
// the exact GuestTools allowlist on both placeholder and runtime IDs, match KnowsSession in both directions
// (including across a hub restart), and deliver larkx_guest_reply without leaking or rejecting valid turns.
func TestLarkxDMNarrowGuestAdoptsRuntimeSessionIDAndEnforcesAllowlist(t *testing.T) {
	t.Run("readonly narrow DM guest adopts agy runtime session ID and completes full lifecycle", func(t *testing.T) {
		ctx := t.Context()
		store := &platformtest.MemStore{}
		hub := newVisitorHub(time.Now().UTC())

		const runtimeSID = "agy-dm-guest-1"
		var mu sync.Mutex
		nextRuntimeSID := runtimeSID
		placeholderID := ""
		startCalls := 0
		sendOnceCalls := 0
		var sentReplies []map[string]any

		onDevice := func(method string, p map[string]any) (any, bool, error) {
			switch method {
			case assistant.DeviceAssistantGuestPrepare:
				return map[string]any{"cwd": "/home/u/.persona/guest"}, true, nil
			case assistant.DeviceAssistantSend:
				mu.Lock()
				defer mu.Unlock()
				startCalls++
				if startCalls == 1 {
					placeholderID, _ = p["new_session_id"].(string)
				}
				return map[string]any{"session_id": nextRuntimeSID, "guest_runtime": true}, true, nil
			case assistant.DeviceSessionSendOnce:
				mu.Lock()
				defer mu.Unlock()
				sendOnceCalls++
				if sid, _ := p["session_id"].(string); sid != runtimeSID {
					t.Errorf("SendOnce session_id = %q, want %q", sid, runtimeSID)
				}
				return map[string]any{"ok": true}, true, nil
			default:
				return nil, false, nil
			}
		}
		_, peer := startNarrowDMTestBus(t, hub, store, onDevice)
		hub.app(assistant.AppChannels, assistant.ChannelsSend, func(params json.RawMessage) (any, error) {
			var m map[string]any
			if err := json.Unmarshal(params, &m); err != nil {
				return nil, err
			}
			mu.Lock()
			sentReplies = append(sentReplies, m)
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		})

		turn := assistantwire.LarkxDMGuestTurn{
			RequestID:     "req_narrow_agy_1",
			MessageID:     "req_narrow_agy_1",
			ChatID:        "chat_dm_test",
			SenderID:      "user_visitor_test",
			Question:      "What is the project milestone status?",
			Mode:          "auto",
			Review:        "rules",
			ReadOnlyTools: true,
			FullSession:   false,
			MaxAnswer:     1000,
			IdleHours:     24,
			ExpiresAt:     time.Now().Add(time.Hour),
		}
		var out map[string]any
		if err := peer.Call(ctx, assistantwire.MethodLarkxDMGuest, turn, &out); err != nil {
			t.Fatalf("larkx.guest failed: %v", err)
		}
		if startCalls != 1 {
			t.Fatalf("assistant.send calls = %d, want 1", startCalls)
		}
		if placeholderID == "" || placeholderID == runtimeSID {
			t.Fatalf("placeholderID = %q, want distinct UUID", placeholderID)
		}

		// DM session book stores the adopted runtime session ID.
		var dmBook map[string]struct {
			SessionID string `json:"session_id"`
			Started   bool   `json:"started"`
			State     string `json:"state"`
		}
		if _, err := store.Setting(ctx, "assistant.larkx_dm_sessions", &dmBook); err != nil {
			t.Fatal(err)
		}
		rec := dmBook["user_visitor_test/chat_dm_test"]
		if rec.SessionID != runtimeSID || !rec.Started || rec.State != "asked" {
			t.Fatalf("dm record = %+v, want session_id=%q started=true state=asked", rec, runtimeSID)
		}

		// Guest ledger holds both the placeholder (with RuntimeSession -> runtimeSID) and the mirrored runtime entry
		// with the exact GuestTools allowlist.
		wantTools := larkxdm.ReadOnlyToolNamesWithReply()
		var guestBook map[string]meetingsessionwire.GuestRecord
		if _, err := store.Setting(ctx, "assistant.guests", &guestBook); err != nil {
			t.Fatal(err)
		}
		phRec, phOK := guestBook[placeholderID]
		rtRec, rtOK := guestBook[runtimeSID]
		if !phOK || !rtOK {
			t.Fatalf("guest book missing entries: placeholder=%v runtime=%v", phOK, rtOK)
		}
		if phRec.RuntimeSession != runtimeSID || rtRec.RuntimeSession != "" ||
			!slices.Equal(phRec.Tools, wantTools) || !slices.Equal(rtRec.Tools, wantTools) {
			t.Fatalf("guest book mismatch: placeholder=%+v runtime=%+v", phRec, rtRec)
		}

		// Restart onto a fresh Service with the same durable store BEFORE MCP callbacks arrive, proving
		// larkxComponent binds lazily on mcp.tools/mcp.call and KnowsSession resolves runtime<-placeholder.
		svc, peer := startNarrowDMTestBus(t, hub, store, onDevice)

		// MCP tool discovery for both placeholderID (what node guestMCPSessionID sends) and runtimeSID
		// exposes strictly the GuestTools allowlist — never empty and never owner/write tools.
		for _, sid := range []string{placeholderID, runtimeSID} {
			rawTools, _ := json.Marshal(map[string]any{
				"assistant":  true,
				"session_id": sid,
				"guest":      true,
			})
			res, handled, err := svc.NodeRequest(ctx, "server", "mcp.tools", rawTools)
			if err != nil || !handled {
				t.Fatalf("mcp.tools(%q): handled=%v err=%v", sid, handled, err)
			}
			var listed struct {
				Tools []proto.Tool `json:"tools"`
			}
			b, _ := json.Marshal(res)
			if err := json.Unmarshal(b, &listed); err != nil {
				t.Fatal(err)
			}
			var gotNames []string
			for _, tool := range listed.Tools {
				gotNames = append(gotNames, tool.Name)
			}
			if !slices.Equal(gotNames, wantTools) {
				t.Fatalf("mcp.tools(%q) = %v, want %v", sid, gotNames, wantTools)
			}
			for _, forbidden := range []string{"mail_list", "todo_create", "kb_update", "agent_start", "Bash"} {
				if slices.Contains(gotNames, forbidden) {
					t.Fatalf("mcp.tools(%q) leaked forbidden tool %q: %v", sid, forbidden, gotNames)
				}
			}
		}

		// Disallowed tool calls are refused on both IDs.
		for _, sid := range []string{placeholderID, runtimeSID} {
			for _, forbidden := range []string{"mail_list", "todo_create", "agent_start"} {
				rawBad, _ := json.Marshal(map[string]any{
					"assistant":  true,
					"session_id": sid,
					"guest":      true,
					"name":       forbidden,
					"args":       map[string]any{},
				})
				resBad, handled, err := svc.NodeRequest(ctx, "server", "mcp.call", rawBad)
				if err != nil || !handled {
					t.Fatalf("mcp.call(%s, %s): handled=%v err=%v", sid, forbidden, handled, err)
				}
				if tr, _ := resBad.(proto.ToolResult); !tr.IsError {
					t.Fatalf("disallowed tool %s on %s was not refused: %+v", forbidden, sid, tr)
				}
			}
		}

		// larkx_guest_reply arriving with placeholderID (as node guestMCPSessionID sends) succeeds and delivers.
		rawReply, _ := json.Marshal(map[string]any{
			"assistant":  true,
			"session_id": placeholderID,
			"guest":      true,
			"name":       larkxdm.ReplyTool,
			"args":       map[string]any{"request_id": "req_narrow_agy_1", "text": "The milestone is on track."},
		})
		resReply, handled, err := svc.NodeRequest(ctx, "server", "mcp.call", rawReply)
		if err != nil || !handled {
			t.Fatalf("mcp.call larkx_guest_reply: handled=%v err=%v", handled, err)
		}
		if tr, _ := resReply.(proto.ToolResult); tr.IsError {
			t.Fatalf("larkx_guest_reply failed via placeholderID: %+v", tr)
		}
		mu.Lock()
		if len(sentReplies) != 1 || sentReplies[0]["text"] != "The milestone is on track." || sentReplies[0]["reply_to"] != "req_narrow_agy_1" {
			mu.Unlock()
			t.Fatalf("sentReplies = %+v, want 1 delivered answer", sentReplies)
		}
		mu.Unlock()

		// Follow-up turn reuses the adopted runtime session via SendOnce and accepts reply via runtimeSID too.
		hub.list("server", proto.Session{SessionID: runtimeSID, MachineID: "server", Status: proto.StatusIdle})
		turn2 := turn
		turn2.RequestID = "req_narrow_agy_2"
		turn2.MessageID = "req_narrow_agy_2"
		turn2.Question = "Any blockers?"
		if err := peer.Call(ctx, assistantwire.MethodLarkxDMGuest, turn2, &out); err != nil {
			t.Fatalf("follow-up larkx.guest failed: %v", err)
		}
		if startCalls != 1 || sendOnceCalls != 1 {
			t.Fatalf("follow-up turn startCalls=%d sendOnceCalls=%d, want 1 and 1", startCalls, sendOnceCalls)
		}
		rawReply2, _ := json.Marshal(map[string]any{
			"assistant":  true,
			"session_id": runtimeSID,
			"guest":      true,
			"name":       larkxdm.ReplyTool,
			"args":       map[string]any{"request_id": "req_narrow_agy_2", "text": "No blockers reported."},
		})
		resReply2, _, err := svc.NodeRequest(ctx, "server", "mcp.call", rawReply2)
		if err != nil {
			t.Fatal(err)
		}
		if tr, _ := resReply2.(proto.ToolResult); tr.IsError {
			t.Fatalf("follow-up larkx_guest_reply failed via runtimeSID: %+v", tr)
		}

		// After rotating to a fresh session (toggling ReadOnlyTools forces a fresh isolated session), the superseded
		// placeholder/runtime pair must be rejected if it attempts to answer the new request.
		const runtimeSID2 = "agy-dm-guest-2"
		mu.Lock()
		nextRuntimeSID = runtimeSID2
		mu.Unlock()
		turn3 := turn
		turn3.RequestID = "req_narrow_agy_3"
		turn3.MessageID = "req_narrow_agy_3"
		turn3.ReadOnlyTools = false
		turn3.Question = "Fresh session check?"
		if err := peer.Call(ctx, assistantwire.MethodLarkxDMGuest, turn3, &out); err != nil {
			t.Fatalf("rotated larkx.guest failed: %v", err)
		}
		if startCalls != 2 {
			t.Fatalf("rotated startCalls = %d, want 2", startCalls)
		}
		for _, staleSID := range []string{placeholderID, runtimeSID} {
			rawStale, _ := json.Marshal(map[string]any{
				"assistant":  true,
				"session_id": staleSID,
				"guest":      true,
				"name":       larkxdm.ReplyTool,
				"args":       map[string]any{"request_id": "req_narrow_agy_3", "text": "stale hijack attempt"},
			})
			resStale, _, err := svc.NodeRequest(ctx, "server", "mcp.call", rawStale)
			if err != nil {
				t.Fatal(err)
			}
			if tr, _ := resStale.(proto.ToolResult); !tr.IsError {
				t.Fatalf("superseded session %q was allowed to reply to new request: %+v", staleSID, tr)
			}
		}
		mu.Lock()
		gotSent := len(sentReplies)
		mu.Unlock()
		if gotSent != 2 {
			t.Fatalf("superseded session delivered reply: sentReplies=%d, want 2", gotSent)
		}
	})

	t.Run("narrow DM guest refuses unverified mismatched session ID and drops placeholder", func(t *testing.T) {
		ctx := t.Context()
		store := &platformtest.MemStore{}
		hub := newVisitorHub(time.Now().UTC())

		var mu sync.Mutex
		placeholderID := ""
		_, peer := startNarrowDMTestBus(t, hub, store, func(method string, p map[string]any) (any, bool, error) {
			switch method {
			case assistant.DeviceAssistantGuestPrepare:
				return map[string]any{"cwd": "/home/u/.persona/guest"}, true, nil
			case assistant.DeviceAssistantSend:
				mu.Lock()
				placeholderID, _ = p["new_session_id"].(string)
				mu.Unlock()
				return map[string]any{"session_id": "agy-unverified-1", "guest_runtime": false}, true, nil
			default:
				return nil, false, nil
			}
		})

		turn := assistantwire.LarkxDMGuestTurn{
			RequestID:     "req_unverified_1",
			MessageID:     "req_unverified_1",
			ChatID:        "chat_dm_test",
			SenderID:      "user_visitor_test",
			Question:      "Hello?",
			Mode:          "auto",
			Review:        "rules",
			ReadOnlyTools: true,
			FullSession:   false,
			MaxAnswer:     1000,
			IdleHours:     24,
			ExpiresAt:     time.Now().Add(time.Hour),
		}
		var out map[string]any
		err := peer.Call(ctx, assistantwire.MethodLarkxDMGuest, turn, &out)
		if err == nil || !strings.Contains(err.Error(), "registered session id") {
			t.Fatalf("larkx.guest err = %v, want mismatch refusal", err)
		}
		if placeholderID == "" {
			t.Fatal("expected placeholderID to be allocated")
		}
		var guestBook map[string]meetingsessionwire.GuestRecord
		if _, err := store.Setting(ctx, "assistant.guests", &guestBook); err != nil {
			t.Fatal(err)
		}
		for _, sid := range []string{placeholderID, "agy-unverified-1"} {
			if _, exists := guestBook[sid]; exists {
				t.Fatalf("failed start leaked %q in assistant.guests", sid)
			}
		}
	})
}
