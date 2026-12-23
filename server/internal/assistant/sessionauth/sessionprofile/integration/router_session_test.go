package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth/sessionprofile"
	"github.com/nwverse/persona/server/internal/assistant/startops"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/mcpserver"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type routerDevices struct {
	ports.Devices
	node        *grouptest.Node
	mu          sync.Mutex
	announced   map[string]bool
	sends       []map[string]any
	nextID      atomic.Int64
	onSend      func(params map[string]any)
	sendErr     func(params map[string]any) error
	startStatus func(params proto.StartStatusParams) (proto.StartStatus, error)
	forceSID    string
}

func (d *routerDevices) setAnnounced(capability string, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.announced == nil {
		d.announced = map[string]bool{}
	}
	d.announced[capability] = ok
}

func (d *routerDevices) NodeAnnounced(id, capability string) bool {
	if id != d.node.Machine {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.announced[capability]
}

func (d *routerDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	switch method {
	case assistantwire.DeviceAssistantPrepare:
		return json.RawMessage(`{"cwd":"/workspace/assistant"}`), nil
	case assistantwire.DeviceAssistantSend:
		var decoded map[string]any
		_ = json.Unmarshal(params, &decoded)
		if d.onSend != nil {
			d.onSend(decoded)
		}
		if d.sendErr != nil {
			if err := d.sendErr(decoded); err != nil {
				return nil, err
			}
		}
		d.mu.Lock()
		d.sends = append(d.sends, decoded)
		seq := d.nextID.Add(1)
		sid := fmt.Sprintf("sess-%d", seq)
		if existing, _ := decoded["session_id"].(string); existing != "" {
			sid = existing
		} else {
			if d.forceSID != "" {
				sid = d.forceSID
			} else if pre, _ := decoded["new_session_id"].(string); pre != "" {
				sid = pre
			}
			d.node.Rows = append(d.node.Rows, proto.Session{
				MachineID: d.node.Machine,
				SessionID: sid,
				Cwd:       "/workspace/assistant",
				Status:    proto.StatusIdle,
				Assistant: true,
			})
		}
		d.mu.Unlock()
		permMode, _ := decoded["permission_mode"].(string)
		if permMode == "" {
			permMode = proto.ModeDefault
		}
		return json.Marshal(map[string]any{"session_id": sid, "permission_mode": permMode})
	case proto.MethodStartStatus:
		if d.startStatus != nil {
			var sp proto.StartStatusParams
			_ = json.Unmarshal(params, &sp)
			st, err := d.startStatus(sp)
			if err != nil {
				return nil, err
			}
			return json.Marshal(st)
		}
		return json.RawMessage(`{"state":"not_found"}`), nil
	case assistantwire.NodeMCPVisibilityInvalidate:
		return json.RawMessage(`{}`), nil
	default:
		return d.Devices.CallNode(ctx, id, method, params)
	}
}

func (d *routerDevices) sendCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.sends)
}

func (d *routerDevices) lastSend() map[string]any {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.sends) == 0 {
		return nil
	}
	return d.sends[len(d.sends)-1]
}

type routerPeer struct {
	*grouptest.Node
	devs *routerDevices
}

func (p routerPeer) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistantwire.DeviceAssistantPrepare, assistantwire.DeviceAssistantSend, assistantwire.NodeMCPVisibilityInvalidate, proto.MethodStartStatus:
		return p.devs.CallNode(ctx, call.Device, call.Method, call.Params)
	default:
		return p.Node.DeviceCall(ctx, call)
	}
}

type startOpMemStore = startops.MemStore

type routerStore struct {
	*platformtest.MemStore
	*startOpMemStore
	mu              sync.Mutex
	failProfileKey  error
	failProfileOnce int
	skipProfileOnce int
}

func (s *routerStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == sessionprofile.SettingsKey {
		s.mu.Lock()
		if s.skipProfileOnce > 0 {
			s.skipProfileOnce--
			s.mu.Unlock()
			return s.MemStore.PutSetting(ctx, key, v)
		}
		if s.failProfileOnce > 0 {
			s.failProfileOnce--
			s.mu.Unlock()
			return errors.New("injected profile persistence failure")
		}
		err := s.failProfileKey
		s.mu.Unlock()
		if err != nil {
			return err
		}
	}
	return s.MemStore.PutSetting(ctx, key, v)
}

func newRouterHarness(t *testing.T, announceSystemPrompt bool, seedSessions ...string) (*assistant.Service, *routerDevices, *routerStore) {
	t.Helper()
	node := grouptest.Inventory("server", seedSessions...)
	announced := map[string]bool{}
	if announceSystemPrompt {
		announced[nodeproto.AssistantSystemPrompt] = true
	}
	devs := &routerDevices{
		Devices:   node.Fleet(),
		node:      node,
		announced: announced,
	}
	st := &routerStore{
		MemStore:        &platformtest.MemStore{},
		startOpMemStore: startops.NewMemStore(nil, 0),
	}
	svc := assistant.New(assistant.Options{
		Hub:     routerPeer{Node: node, devs: devs},
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
	})
	return svc, devs, st
}

func doJSON(t *testing.T, svc *assistant.Service, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec
}

func discoverTools(t *testing.T, svc *assistant.Service, machine, sessionID string) assistantwire.MCPToolsReply {
	t.Helper()
	raw, err := json.Marshal(assistantwire.MCPToolsQuery{
		SessionID:      wireids.SessionID(sessionID),
		Assistant:      true,
		WithVisibility: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, handled, err := svc.NodeRequest(t.Context(), machine, assistantwire.NodeMCPTools, raw)
	if err != nil || !handled {
		t.Fatalf("mcp.tools failed: handled=%v err=%v", handled, err)
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var reply assistantwire.MCPToolsReply
	if err := json.Unmarshal(encoded, &reply); err != nil {
		t.Fatal(err)
	}
	return reply
}

func callMCPTool(t *testing.T, svc *assistant.Service, machine, sessionID, toolName string) proto.ToolResult {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"session_id": sessionID,
		"assistant":  true,
		"name":       toolName,
		"arguments":  json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	out, handled, err := svc.NodeRequest(t.Context(), machine, "mcp.call", raw)
	if err != nil || !handled {
		t.Fatalf("mcp.call(%s) failed: handled=%v err=%v", toolName, handled, err)
	}
	res, ok := out.(proto.ToolResult)
	if !ok {
		t.Fatalf("mcp.call(%s) unexpected type %T", toolName, out)
	}
	return res
}

func TestRouterSessionCreationPromptInjectionPermissionAndDowngradeRefusal(t *testing.T) {
	svc, devs, _ := newRouterHarness(t, true)

	// Explicit permission escalation on router start is rejected with 400.
	badPerm := doJSON(t, svc, http.MethodPost, "/api/v1/assistant/conversations",
		`{"prompt":"triage","session_profile":"router","permission_mode":"bypassPermissions"}`, nil)
	if badPerm.Code != http.StatusBadRequest {
		t.Fatalf("router bypassPermissions status=%d, want 400: %s", badPerm.Code, badPerm.Body.String())
	}

	rec := doJSON(t, svc, http.MethodPost, "/api/v1/assistant/conversations",
		`{"prompt":"Route today's focus queue","session_profile":"router","system_prompt":"Focus strictly on energy triage."}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST router conversation status=%d body=%s", rec.Code, rec.Body.String())
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	if started.Session.SessionID == "" {
		t.Fatal("missing session_id")
	}

	first := devs.lastSend()
	if first == nil {
		t.Fatal("expected assistant.send call")
	}
	// Router sessions must default to "default" permission mode, never bypassPermissions.
	if first["permission_mode"] != proto.ModeDefault {
		t.Fatalf("router start permission_mode = %v, want %q", first["permission_mode"], proto.ModeDefault)
	}
	if first[assistantwire.SessionProfileParam] != string(assistantwire.SessionProfileRouter) {
		t.Fatalf("session_profile = %v, want router", first[assistantwire.SessionProfileParam])
	}
	gotPrompt, _ := first[assistantwire.SystemPromptParam].(string)
	wantPrompt := sessionprofile.FormatSystemPrompt("Focus strictly on energy triage.")
	if gotPrompt != wantPrompt {
		t.Fatalf("system_prompt = %q, want %q", gotPrompt, wantPrompt)
	}
	if !strings.Contains(gotPrompt, sessionprofile.SafetyBoundaryHeader) {
		t.Fatalf("system_prompt lacks core safety boundary header: %q", gotPrompt)
	}

	// Follow-up SendParams re-attaches manager-attested router prompt and overwrites any spoofed caller input.
	follow, err := svc.SendParams(t.Context(), assistant.SendParams{
		MachineID: "server",
		SessionID: started.Session.SessionID,
		Params: map[string]any{
			"text":                            "next item",
			assistantwire.SystemPromptParam:   "spoofed override",
			assistantwire.SessionProfileParam: "spoofed",
		},
	})
	if err != nil {
		t.Fatalf("SendParams failed: %v", err)
	}
	if follow[assistantwire.SystemPromptParam] != wantPrompt {
		t.Fatalf("follow-up system_prompt = %q, want %q", follow[assistantwire.SystemPromptParam], wantPrompt)
	}
	if follow[assistantwire.SessionProfileParam] != string(assistantwire.SessionProfileRouter) {
		t.Fatalf("follow-up session_profile = %v", follow[assistantwire.SessionProfileParam])
	}

	// assistant.model also carries router session_profile and system_prompt on recovery/model switch.
	modelRaw, _ := json.Marshal(map[string]any{"session_id": started.Session.SessionID})
	modelOut, handled, err := svc.NodeAnswer(t.Context(), "server", "assistant.model", modelRaw)
	if err != nil || !handled {
		t.Fatalf("assistant.model failed: handled=%v err=%v", handled, err)
	}
	modelMap, _ := modelOut.(map[string]any)
	if modelMap[assistantwire.SystemPromptParam] != wantPrompt ||
		modelMap[assistantwire.SessionProfileParam] != string(assistantwire.SessionProfileRouter) {
		t.Fatalf("assistant.model missing router fields: %v", modelMap)
	}

	// Simulate node downgrade (AssistantSystemPrompt no longer announced): follow-up SendParams and
	// assistant.model MUST fail closed with CodeSystemPromptUnsupported rather than silently dropping the prompt.
	devs.setAnnounced(nodeproto.AssistantSystemPrompt, false)
	_, err = svc.SendParams(t.Context(), assistant.SendParams{
		MachineID: "server",
		SessionID: started.Session.SessionID,
		Params:    map[string]any{"text": "resume after downgrade"},
	})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeSystemPromptUnsupported {
		t.Fatalf("downgraded SendParams err = %v, want code %s", err, assistantwire.CodeSystemPromptUnsupported)
	}
	_, handled, err = svc.NodeAnswer(t.Context(), "server", "assistant.model", modelRaw)
	if !handled || !errors.As(err, &re) || re.Code != assistantwire.CodeSystemPromptUnsupported {
		t.Fatalf("downgraded assistant.model handled=%v err=%v, want code %s", handled, err, assistantwire.CodeSystemPromptUnsupported)
	}
}

func TestRouterSessionDefaultClosedAndFoldedToolAllowlistEnforcement(t *testing.T) {
	svc, _, st := newRouterHarness(t, true, "main-1", "ord-1")
	if err := st.PutSetting(t.Context(), "assistant", assistant.Settings{
		MachineID:   "server",
		ToolSurface: assistantwire.ToolSurfaceCompact,
	}); err != nil {
		t.Fatal(err)
	}

	// Start an explicit router session.
	rec := doJSON(t, svc, http.MethodPost, "/api/v1/assistant/conversations",
		`{"prompt":"triage","session_profile":"router","system_prompt":"Route only."}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("create router status=%d body=%s", rec.Code, rec.Body.String())
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	routerID := started.Session.SessionID

	// Ordinary session baseline without any visibility policy still sees multiple assistant tools.
	ordBaseline := discoverTools(t, svc, "server", "ord-1")
	if len(ordBaseline.Tools) < 2 {
		t.Fatalf("expected at least 2 baseline tools for ordinary session, got %d", len(ordBaseline.Tools))
	}
	// Discover ordinary session with SOTA compact folding surface to pick two genuinely deferred
	// (folded) tools so both direct mcp.tools/mcp.call AND folded persona_tools_search /
	// persona_tool_call are exercised end-to-end.
	rawSOTA, err := json.Marshal(assistantwire.MCPToolsQuery{
		SessionID:            wireids.SessionID("ord-1"),
		Assistant:            true,
		WithVisibility:       true,
		WithSOTASurface:      true,
		WithSOTASurfaceScene: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	sotaOut, handled, err := svc.NodeRequest(t.Context(), "server", assistantwire.NodeMCPTools, rawSOTA)
	if err != nil || !handled {
		t.Fatalf("sota mcp.tools failed: handled=%v err=%v", handled, err)
	}
	sotaEnc, _ := json.Marshal(sotaOut)
	var sotaBaseline assistantwire.MCPToolsReply
	if err := json.Unmarshal(sotaEnc, &sotaBaseline); err != nil {
		t.Fatal(err)
	}
	var foldedNames []string
	for _, tool := range sotaBaseline.Tools {
		if tool.DeferLoading {
			foldedNames = append(foldedNames, tool.Name)
		}
	}
	if len(foldedNames) < 2 {
		t.Fatalf("expected at least 2 deferred folded assistant tools, got %v", foldedNames)
	}
	allowedTool := foldedNames[0]
	blockedTool := foldedNames[1]
	if slices.Contains(foldedNames, "list_followups") {
		allowedTool = "list_followups"
		if blockedTool == allowedTool {
			blockedTool = foldedNames[0]
		}
	}

	// With no tool_visibility policy configured, router sessions fail closed to zero tools (never ToolVisibilityOpen).
	unconfiguredRouter := discoverTools(t, svc, "server", routerID)
	if len(unconfiguredRouter.Tools) != 0 {
		t.Fatalf("unconfigured router exposed %d tools by default; want 0", len(unconfiguredRouter.Tools))
	}
	if res := callMCPTool(t, svc, "server", routerID, allowedTool); !res.IsError {
		t.Fatalf("unconfigured router allowed direct call to %q: %+v", allowedTool, res)
	}

	// Configure existing tool_visibility policy with role "router" allowlist + stricter session allowlist.
	policyBody, err := json.Marshal(map[string]any{
		"tool_visibility": assistantwire.ToolVisibilityPolicies{
			Roles: map[assistantwire.ToolVisibilityRole]assistantwire.ToolVisibilityRule{
				assistantwire.ToolRoleRouter: {Allowlist: []string{allowedTool, blockedTool}},
			},
			Sessions: []assistantwire.SessionToolVisibility{
				{
					AgentRef: wireids.AgentRef{
						Machine: "server",
						Session: wireids.SessionID(routerID),
					},
					ToolVisibilityRule: assistantwire.ToolVisibilityRule{
						Allowlist: []string{allowedTool},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	putRec := doJSON(t, svc, http.MethodPut, assistantwire.ToolVisibilityRoute, string(policyBody), nil)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT tool-visibility status=%d body=%s", putRec.Code, putRec.Body.String())
	}

	// Layer 1 (discovery): router session sees ONLY the intersected allowlist tool.
	routerDisc := discoverTools(t, svc, "server", routerID)
	if len(routerDisc.Tools) != 1 || routerDisc.Tools[0].Name != allowedTool {
		names := make([]string, len(routerDisc.Tools))
		for i, tool := range routerDisc.Tools {
			names[i] = tool.Name
		}
		t.Fatalf("router discovery tools = %v, want [%s]", names, allowedTool)
	}
	if routerDisc.ToolVisibility == nil || !routerDisc.ToolVisibility.Allows(allowedTool) || routerDisc.ToolVisibility.Allows(blockedTool) {
		t.Fatalf("unexpected router visibility decision: %+v", routerDisc.ToolVisibility)
	}

	// Layer 2 (direct call): router session calling a non-allowlisted tool is refused by toolVisibilityRefusal.
	blockedRes := callMCPTool(t, svc, "server", routerID, blockedTool)
	if !blockedRes.IsError {
		t.Fatalf("expected direct call to blocked tool %q to fail closed, got %+v", blockedTool, blockedRes)
	}

	// Folded meta-tools (persona_tools_search + persona_tool_call) via real mcpserver.Serve
	// enforce the exact same router tool_visibility allowlist across discovery and invocation.
	assertFoldedMCPServerEnforcement(t, svc, "server", routerID, allowedTool, blockedTool)

	// Ordinary session is unaffected by the router role rule and still discovers blockedTool.
	ordDisc := discoverTools(t, svc, "server", "ord-1")
	ordAfter := make([]string, len(ordDisc.Tools))
	for i, tool := range ordDisc.Tools {
		ordAfter[i] = tool.Name
	}
	if !slices.Contains(ordAfter, blockedTool) {
		t.Fatalf("ordinary session lost tool %q under router-only policy: %v", blockedTool, ordAfter)
	}
}

func assertFoldedMCPServerEnforcement(t *testing.T, svc *assistant.Service, machine, routerID, allowedTool, blockedTool string) {
	t.Helper()
	sockDir, err := os.MkdirTemp("", "pr-mcp-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	t.Setenv("PERSONA_HOME", sockDir)
	t.Setenv("PERSONA_ASSISTANT", "1")
	t.Setenv("PERSONA_SESSION_ID", routerID)

	sockPath := nodeclient.SocketPath()
	if filepath.Dir(sockPath) != sockDir {
		t.Fatalf("unexpected socket path %q", sockPath)
	}
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	var called []string
	var callMu sync.Mutex
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				var req nodeclient.Request
				if err := json.NewDecoder(c).Decode(&req); err != nil {
					return
				}
				enc := json.NewEncoder(c)
				switch req.Kind {
				case "mcp.tools":
					raw, _ := json.Marshal(assistantwire.MCPToolsQuery{
						SessionID:            wireids.SessionID(routerID),
						Assistant:            true,
						WithVisibility:       true,
						WithSOTASurface:      req.WithSOTASurface,
						WithSOTASurfaceScene: req.WithSOTASurfaceScene,
						SOTAClient:           req.SOTAClient,
					})
					out, _, err := svc.NodeRequest(t.Context(), machine, assistantwire.NodeMCPTools, raw)
					if err != nil {
						_ = enc.Encode(map[string]any{"error": err.Error()})
						return
					}
					encoded, _ := json.Marshal(out)
					var reply map[string]any
					_ = json.Unmarshal(encoded, &reply)
					delete(reply, "revision")
					reply["session"] = routerID
					_ = enc.Encode(reply)
				case "mcp.call":
					callMu.Lock()
					called = append(called, req.Name)
					callMu.Unlock()
					raw, _ := json.Marshal(map[string]any{
						"session_id": routerID,
						"assistant":  true,
						"name":       req.Name,
						"arguments":  req.Args,
					})
					out, _, err := svc.NodeRequest(t.Context(), machine, "mcp.call", raw)
					if err != nil {
						_ = enc.Encode(proto.TextResult(err.Error(), true))
						return
					}
					_ = enc.Encode(out)
				}
			}(conn)
		}
	}()
	defer func() { _ = ln.Close(); <-done }()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client, server := net.Pipe()
	defer client.Close()
	if err := client.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	go func() { defer server.Close(); _ = mcpserver.Serve(ctx, "test", server, server) }()

	enc, dec := json.NewEncoder(client), json.NewDecoder(client)
	reqID := 0
	callRPC := func(method string, params any) (json.RawMessage, *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}) {
		t.Helper()
		reqID++
		if err := enc.Encode(map[string]any{"jsonrpc": "2.0", "id": reqID, "method": method, "params": params}); err != nil {
			t.Fatal(err)
		}
		var resp struct {
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := dec.Decode(&resp); err != nil {
			t.Fatal(err)
		}
		return resp.Result, resp.Error
	}

	if _, rpcErr := callRPC("initialize", map[string]any{"protocolVersion": "2024-11-05"}); rpcErr != nil {
		t.Fatalf("mcp initialize failed: %+v", rpcErr)
	}
	listRaw, rpcErr := callRPC("tools/list", map[string]any{})
	if rpcErr != nil {
		t.Fatalf("mcp tools/list failed: %+v", rpcErr)
	}
	if strings.Contains(string(listRaw), `"`+blockedTool+`"`) {
		t.Fatalf("folded tools/list leaked blocked tool %q: %s", blockedTool, string(listRaw))
	}

	// persona_tools_search must NOT discover blockedTool.
	searchBlockedRaw, rpcErr := callRPC("tools/call", map[string]any{
		"name":      "persona_tools_search",
		"arguments": map[string]any{"names": []string{blockedTool}},
	})
	if rpcErr != nil {
		t.Fatalf("persona_tools_search(%s) rpc error: %+v", blockedTool, rpcErr)
	}
	if strings.Contains(string(searchBlockedRaw), `"inputSchema"`) {
		t.Fatalf("persona_tools_search leaked schema for blocked tool %q: %s", blockedTool, string(searchBlockedRaw))
	}

	// persona_tools_search for allowedTool succeeds without leaking blockedTool.
	searchAllowedRaw, rpcErr := callRPC("tools/call", map[string]any{
		"name":      "persona_tools_search",
		"arguments": map[string]any{"names": []string{allowedTool}},
	})
	if rpcErr != nil {
		t.Fatalf("persona_tools_search(%s) rpc error: %+v", allowedTool, rpcErr)
	}
	if !strings.Contains(string(searchAllowedRaw), allowedTool) {
		t.Fatalf("persona_tools_search did not return allowed tool %q: %s", allowedTool, string(searchAllowedRaw))
	}

	// persona_tool_call targeting blockedTool MUST be denied (either at mcpserver or manager tool_visibility).
	callBlockedRaw, callBlockedErr := callRPC("tools/call", map[string]any{
		"name":      "persona_tool_call",
		"arguments": map[string]any{"name": blockedTool, "arguments": map[string]any{}},
	})
	if callBlockedErr == nil {
		var toolRes struct {
			IsError bool `json:"isError"`
		}
		if err := json.Unmarshal(callBlockedRaw, &toolRes); err != nil || !toolRes.IsError {
			t.Fatalf("persona_tool_call(%s) was not blocked: %s", blockedTool, string(callBlockedRaw))
		}
	}

	// persona_tool_call targeting allowedTool is NOT refused by tool_visibility.
	callAllowedRaw, callAllowedErr := callRPC("tools/call", map[string]any{
		"name":      "persona_tool_call",
		"arguments": map[string]any{"name": allowedTool, "arguments": map[string]any{}},
	})
	if callAllowedErr != nil {
		t.Fatalf("persona_tool_call(%s) rpc error: %+v", allowedTool, callAllowedErr)
	}
	if strings.Contains(string(callAllowedRaw), "tool_visibility") {
		t.Fatalf("persona_tool_call(%s) unexpectedly hit tool_visibility refusal: %s", allowedTool, string(callAllowedRaw))
	}
	callMu.Lock()
	defer callMu.Unlock()
	if slices.Contains(called, blockedTool) {
		// If mcpserver forwarded it, manager already returned IsError above; verify blocked call never succeeded.
		t.Logf("blocked tool %q reached manager and was refused at layer 2", blockedTool)
	}
}

func TestRouterPersistenceFailureFailClosedAndRoleMutationRejection(t *testing.T) {
	// 1. Pre-start reservation store failure fails closed BEFORE invoking node.
	svcFail, devsFail, stFail := newRouterHarness(t, true)
	stFail.mu.Lock()
	stFail.failProfileKey = errors.New("profile store unavailable")
	stFail.mu.Unlock()
	failRec := doJSON(t, svcFail, http.MethodPost, "/api/v1/assistant/conversations",
		`{"prompt":"triage","session_profile":"router","system_prompt":"Strict triage."}`, nil)
	if failRec.Code == http.StatusOK {
		t.Fatalf("expected pre-start profile store error to fail closed, got 200: %s", failRec.Body.String())
	}
	if devsFail.sendCount() != 0 {
		t.Fatalf("node assistant.send must NOT be called when durable router reservation fails; count=%d", devsFail.sendCount())
	}

	// 2. Commit store failure after node assigns a distinct session ID fails closed and never swallows the error.
	svcCommitFail, devsCommitFail, stCommitFail := newRouterHarness(t, true)
	devsCommitFail.forceSID = "runtime-picked-id"
	stCommitFail.mu.Lock()
	stCommitFail.skipProfileOnce = 1 // Reserve succeeds
	stCommitFail.failProfileOnce = 1 // Commit fails
	stCommitFail.mu.Unlock()
	commitFailRec := doJSON(t, svcCommitFail, http.MethodPost, "/api/v1/assistant/conversations",
		`{"prompt":"triage","session_profile":"router","system_prompt":"Strict triage."}`, nil)
	if commitFailRec.Code == http.StatusOK {
		t.Fatalf("expected Commit failure to fail closed, got 200: %s", commitFailRec.Body.String())
	}

	// 3. Post-creation role mutations (main, direction leader) are rejected for router sessions.
	svc, _, st := newRouterHarness(t, true, "ord-1")
	rec := doJSON(t, svc, http.MethodPost, "/api/v1/assistant/conversations",
		`{"prompt":"triage","session_profile":"router","system_prompt":"Strict triage."}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("create router status=%d body=%s", rec.Code, rec.Body.String())
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	routerID := started.Session.SessionID

	// Attempt to promote router session to main conversation via PUT /api/v1/assistant -> MUST be rejected.
	putMain := doJSON(t, svc, http.MethodPut, "/api/v1/assistant",
		fmt.Sprintf(`{"main":%q,"machine_id":"server"}`, routerID), nil)
	if putMain.Code == http.StatusOK {
		t.Fatalf("promoting router session to main must be rejected, got 200: %s", putMain.Body.String())
	}

	// Attempt to promote router session to direction leader via POST /api/v1/assistant/directions/{id}/make -> MUST be rejected.
	makeDir := doJSON(t, svc, http.MethodPost, "/api/v1/assistant/directions/"+routerID+"/make", `{}`, nil)
	if makeDir.Code == http.StatusOK {
		t.Fatalf("promoting router session to direction leader must be rejected, got 200: %s", makeDir.Body.String())
	}

	// Defensive priority: even if corrupted settings set Main=routerID and Main has a broad allowlist,
	// tool_visibility still classifies the session as ToolRoleRouter and enforces router restrictions.
	if err := st.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": routerID}); err != nil {
		t.Fatal(err)
	}
	policyBody, _ := json.Marshal(map[string]any{
		"tool_visibility": assistantwire.ToolVisibilityPolicies{
			Roles: map[assistantwire.ToolVisibilityRole]assistantwire.ToolVisibilityRule{
				assistantwire.ToolRoleMain:   {Allowlist: []string{"todo_create"}},
				assistantwire.ToolRoleRouter: {Allowlist: []string{"todo_list"}},
			},
		},
	})
	if putPol := doJSON(t, svc, http.MethodPut, assistantwire.ToolVisibilityRoute, string(policyBody), nil); putPol.Code != http.StatusOK {
		t.Fatalf("PUT tool-visibility status=%d body=%s", putPol.Code, putPol.Body.String())
	}
	disc := discoverTools(t, svc, "server", routerID)
	if disc.ToolVisibility == nil || !disc.ToolVisibility.Allows("todo_list") || disc.ToolVisibility.Allows("todo_create") {
		t.Fatalf("router role must take precedence even over corrupted Main setting: %+v", disc.ToolVisibility)
	}
}

func TestOrdinaryAndMainSessionsKeepQueueDefaultAndNoRouterLeakage(t *testing.T) {
	svc, devs, _ := newRouterHarness(t, true)

	// Start main conversation with default settings.
	mainRec := doJSON(t, svc, http.MethodPost, "/api/v1/assistant/conversations",
		`{"prompt":"hello main","main":true}`, nil)
	if mainRec.Code != http.StatusOK {
		t.Fatalf("POST main status=%d body=%s", mainRec.Code, mainRec.Body.String())
	}
	var mainStarted struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(mainRec.Body.Bytes(), &mainStarted); err != nil {
		t.Fatal(err)
	}
	mainStartSend := devs.lastSend()
	if _, ok := mainStartSend[assistantwire.SystemPromptParam]; ok {
		t.Fatalf("main start leaked system_prompt: %v", mainStartSend)
	}
	if _, ok := mainStartSend[assistantwire.SessionProfileParam]; ok {
		t.Fatalf("main start leaked session_profile: %v", mainStartSend)
	}

	// Verify profile settings still default interject_background to false (queue default, NOT steer).
	profRec := doJSON(t, svc, http.MethodGet, "/api/v1/assistant", "", nil)
	if profRec.Code != http.StatusOK {
		t.Fatalf("GET profile status=%d body=%s", profRec.Code, profRec.Body.String())
	}
	var prof struct {
		InterjectBackground bool `json:"interject_background"`
	}
	if err := json.Unmarshal(profRec.Body.Bytes(), &prof); err != nil {
		t.Fatal(err)
	}
	if prof.InterjectBackground {
		t.Fatal("interject_background defaulted to true; default queue policy must stay unchanged")
	}

	// SendParams for main conversation keeps queue default (no interject_background) and strips spoofed system_prompt.
	mainParams, err := svc.SendParams(t.Context(), assistant.SendParams{
		MachineID: "server",
		SessionID: mainStarted.Session.SessionID,
		Params: map[string]any{
			"text":                            "queued follow-up",
			assistantwire.SystemPromptParam:   "spoofed main prompt",
			assistantwire.SessionProfileParam: "router",
		},
	})
	if err != nil {
		t.Fatalf("main SendParams failed: %v", err)
	}
	if v, ok := mainParams["interject_background"]; ok && v == true {
		t.Fatalf("main SendParams unexpectedly enabled steer/interject: %v", mainParams)
	}
	if _, ok := mainParams[assistantwire.SystemPromptParam]; ok {
		t.Fatalf("main SendParams kept spoofed system_prompt: %v", mainParams)
	}
	if _, ok := mainParams[assistantwire.SessionProfileParam]; ok {
		t.Fatalf("main SendParams kept spoofed session_profile: %v", mainParams)
	}
}

func TestOldNodeDegradationAndValidationBoundaries(t *testing.T) {
	// Old node does NOT announce nodeproto.AssistantSystemPrompt.
	svc, devs, _ := newRouterHarness(t, false)

	// 1. Router WITH custom system_prompt on old node fails explicitly with CodeSystemPromptUnsupported
	// without dispatching to the node.
	failRec := doJSON(t, svc, http.MethodPost, "/api/v1/assistant/conversations",
		`{"prompt":"triage","session_profile":"router","system_prompt":"Custom rules"}`, nil)
	if failRec.Code == http.StatusOK {
		t.Fatalf("expected old node to refuse custom router system_prompt, got 200: %s", failRec.Body.String())
	}
	if !strings.Contains(failRec.Body.String(), assistantwire.CodeSystemPromptUnsupported) {
		t.Fatalf("expected error code %s, got status=%d body=%s", assistantwire.CodeSystemPromptUnsupported, failRec.Code, failRec.Body.String())
	}
	if devs.lastSend() != nil {
		t.Fatalf("old node refusal must happen before node assistant.send: %v", devs.lastSend())
	}

	// 2. Router WITHOUT custom system_prompt on old node MUST ALSO fail closed with
	// CodeRouterRuntimeUnsupported (never omitting session_profile to run unisolated).
	emptyRec := doJSON(t, svc, http.MethodPost, "/api/v1/assistant/conversations",
		`{"prompt":"triage","session_profile":"router"}`, nil)
	if emptyRec.Code == http.StatusOK {
		t.Fatalf("expected old node to refuse router without custom system_prompt, got 200: %s", emptyRec.Body.String())
	}
	if !strings.Contains(emptyRec.Body.String(), assistantwire.CodeRouterRuntimeUnsupported) {
		t.Fatalf("expected error code %s, got status=%d body=%s", assistantwire.CodeRouterRuntimeUnsupported, emptyRec.Code, emptyRec.Body.String())
	}
	if devs.lastSend() != nil {
		t.Fatalf("old node router refusal must happen before node assistant.send: %v", devs.lastSend())
	}

	// 2b. Existing empty-prompt router session also fails closed when its node stops announcing AssistantSystemPrompt.
	svcUp, devsUp, _ := newRouterHarness(t, true)
	upRec := doJSON(t, svcUp, http.MethodPost, "/api/v1/assistant/conversations",
		`{"prompt":"triage","session_profile":"router"}`, nil)
	if upRec.Code != http.StatusOK {
		t.Fatalf("capable node empty-prompt router start status=%d body=%s", upRec.Code, upRec.Body.String())
	}
	var upStarted struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(upRec.Body.Bytes(), &upStarted); err != nil {
		t.Fatal(err)
	}
	devsUp.setAnnounced(nodeproto.AssistantSystemPrompt, false)
	_, err := svcUp.SendParams(t.Context(), assistant.SendParams{
		MachineID: "server",
		SessionID: upStarted.Session.SessionID,
		Params:    map[string]any{"text": "follow up after downgrade"},
	})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeRouterRuntimeUnsupported {
		t.Fatalf("downgraded empty-prompt router SendParams err = %v, want code %s", err, assistantwire.CodeRouterRuntimeUnsupported)
	}

	// 3. Extension callers cannot create router sessions or pass even whitespace system_prompt (403 Forbidden).
	for _, body := range []string{
		`{"prompt":"triage","session_profile":"router","system_prompt":"ext prompt"}`,
		`{"prompt":"triage","system_prompt":"  \n\t "}`,
	} {
		extRec := doJSON(t, svc, http.MethodPost, "/api/v1/assistant/conversations", body,
			map[string]string{
				assistantwire.RoleHeader:      "extension",
				assistantwire.ExtensionHeader: "third-party",
			})
		if extRec.Code != http.StatusForbidden {
			t.Fatalf("extension body %s status=%d, want 403: %s", body, extRec.Code, extRec.Body.String())
		}
	}

	// 4. Invalid request combinations (including whitespace-only system_prompt on ordinary session) return 400 Bad Request.
	for _, body := range []string{
		`{"prompt":"hi","system_prompt":"no router profile"}`,
		`{"prompt":"hi","system_prompt":"   \n\t "}`,
		`{"prompt":"hi","session_profile":"unknown"}`,
		`{"prompt":"hi","session_profile":"router","main":true}`,
		`{"prompt":"hi","session_profile":"router","task":true}`,
		`{"prompt":"hi","session_profile":"router","permission_mode":"bypassPermissions"}`,
	} {
		badRec := doJSON(t, svc, http.MethodPost, "/api/v1/assistant/conversations", body, nil)
		if badRec.Code != http.StatusBadRequest {
			t.Fatalf("body %s status=%d, want 400: %s", body, badRec.Code, badRec.Body.String())
		}
	}
}

func TestAmbiguousRPCErrorKeepsReservationAndDoesNotBreakOrdinarySession(t *testing.T) {
	svc, devs, st := newRouterHarness(t, true, "ord-existing")

	// Inject an outcome-unknown RPC error on assistant.send so the reservation must stay durable.
	devs.sendErr = func(map[string]any) error {
		return &rpc.Error{Code: proto.CodeStartOutcomeUnknown, Message: "node outcome unknown"}
	}
	ambRec := doJSON(t, svc, http.MethodPost, "/api/v1/assistant/conversations",
		`{"prompt":"triage","session_profile":"router","system_prompt":"Ambiguous start."}`,
		map[string]string{"X-Persona-Op-Id": "11111111-1111-4111-8111-111111111111"})
	if ambRec.Code == http.StatusOK {
		t.Fatalf("expected ambiguous start to fail, got 200: %s", ambRec.Body.String())
	}

	// Verify the pre-start reservation was NOT deleted after the ambiguous RPC error.
	var persisted struct {
		Bindings map[string]json.RawMessage `json:"bindings"`
		Pending  map[string]json.RawMessage `json:"pending"`
	}
	found, err := st.Setting(t.Context(), sessionprofile.SettingsKey, &persisted)
	if err != nil || !found || len(persisted.Bindings) == 0 || len(persisted.Pending) == 0 {
		t.Fatalf("ambiguous RPC error must keep reservation and pending op intact: found=%v err=%v bindings=%v pending=%v",
			found, err, persisted.Bindings, persisted.Pending)
	}

	// An unrelated ordinary session on the same machine must still discover and call tools normally
	// despite the residual uncommitted router pending entry.
	ordDisc := discoverTools(t, svc, "server", "ord-existing")
	if ordDisc.ToolVisibility != nil && ordDisc.ToolVisibility.Mode == assistantwire.ToolVisibilityFailClosed {
		t.Fatalf("residual pending wrongly caused fail-closed visibility for ordinary session: %+v", ordDisc.ToolVisibility)
	}
	if len(ordDisc.Tools) == 0 {
		t.Fatal("ordinary session discovered zero tools while residual router pending existed")
	}
	ordCall := callMCPTool(t, svc, "server", "ord-existing", ordDisc.Tools[0].Name)
	ordCallRaw, _ := json.Marshal(ordCall)
	if strings.Contains(string(ordCallRaw), "tool_visibility") {
		t.Fatalf("ordinary session tool call refused by tool_visibility due to residual pending: %s", string(ordCallRaw))
	}

	// When a start fails with a confirmed StartNotSent error AND ReleaseUnstarted fails to write the store,
	// the cleanup failure must not be swallowed (error combines both).
	svcRel, devsRel, stRel := newRouterHarness(t, true)
	devsRel.sendErr = func(map[string]any) error {
		stRel.mu.Lock()
		stRel.failProfileOnce = 1
		stRel.mu.Unlock()
		return rpc.ErrNotSent
	}
	_, startErr := svcRel.Start(t.Context(), assistant.StartParams{
		MachineID:      "server",
		Text:           "triage",
		SessionProfile: assistantwire.SessionProfileRouter,
		SystemPrompt:   "Release error propagation.",
	})
	if startErr == nil || !errors.Is(startErr, rpc.ErrNotSent) || !strings.Contains(startErr.Error(), "injected profile persistence failure") {
		t.Fatalf("Start error must join both StartNotSent and ReleaseUnstarted write error, got: %v", startErr)
	}
}

func TestConcurrentRouterStartsWithDistinctPromptsAreIsolated(t *testing.T) {
	svc, devs, _ := newRouterHarness(t, true)

	// Hold two concurrent router starts inside assistant.send simultaneously.
	arrived := make(chan string, 2)
	release := make(chan struct{})
	devs.onSend = func(params map[string]any) {
		pre, _ := params["new_session_id"].(string)
		arrived <- pre
		<-release
	}

	type startRes struct {
		rec *httptest.ResponseRecorder
		sid string
	}
	resCh := make(chan startRes, 2)
	launch := func(prompt string) {
		body := fmt.Sprintf(`{"prompt":"triage","session_profile":"router","system_prompt":%q}`, prompt)
		rec := doJSON(t, svc, http.MethodPost, "/api/v1/assistant/conversations", body, nil)
		var out struct {
			Session proto.Session `json:"session"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		resCh <- startRes{rec: rec, sid: out.Session.SessionID}
	}
	go launch("Router Alpha isolated prompt")
	go launch("Router Beta isolated prompt")

	pre1 := <-arrived
	pre2 := <-arrived
	if pre1 == "" || pre2 == "" || pre1 == pre2 {
		close(release)
		t.Fatalf("expected two distinct preassigned session IDs, got %q and %q", pre1, pre2)
	}

	// While both router starts are concurrently in flight, an unmatched session ID on the machine
	// must fail closed rather than borrowing either prompt.
	unmatchedDisc := discoverTools(t, svc, "server", "rt-unmatched-concurrent")
	if unmatchedDisc.ToolVisibility == nil || unmatchedDisc.ToolVisibility.Mode != assistantwire.ToolVisibilityFailClosed {
		close(release)
		t.Fatalf("unmatched concurrent router lookup must fail closed, got: %+v", unmatchedDisc.ToolVisibility)
	}
	if _, err := svc.SendParams(t.Context(), assistant.SendParams{
		MachineID: "server",
		SessionID: "rt-unmatched-concurrent",
		Params:    map[string]any{"text": "probe"},
	}); err == nil {
		close(release)
		t.Fatal("SendParams for unmatched session during concurrent router starts must fail closed")
	}

	close(release)
	r1 := <-resCh
	r2 := <-resCh
	if r1.rec.Code != http.StatusOK || r2.rec.Code != http.StatusOK {
		t.Fatalf("concurrent router starts failed: r1=%d (%s), r2=%d (%s)",
			r1.rec.Code, r1.rec.Body.String(), r2.rec.Code, r2.rec.Body.String())
	}

	// Verify each committed session carries its own exact system_prompt with zero cross-contamination.
	p1, err := svc.SendParams(t.Context(), assistant.SendParams{
		MachineID: "server", SessionID: r1.sid, Params: map[string]any{"text": "check 1"},
	})
	if err != nil {
		t.Fatalf("SendParams r1: %v", err)
	}
	p2, err := svc.SendParams(t.Context(), assistant.SendParams{
		MachineID: "server", SessionID: r2.sid, Params: map[string]any{"text": "check 2"},
	})
	if err != nil {
		t.Fatalf("SendParams r2: %v", err)
	}
	gotPrompts := []string{p1[assistantwire.SystemPromptParam].(string), p2[assistantwire.SystemPromptParam].(string)}
	slices.Sort(gotPrompts)
	wantPrompts := []string{
		sessionprofile.FormatSystemPrompt("Router Alpha isolated prompt"),
		sessionprofile.FormatSystemPrompt("Router Beta isolated prompt"),
	}
	slices.Sort(wantPrompts)
	if !slices.Equal(gotPrompts, wantPrompts) {
		t.Fatalf("concurrent router prompts crossed or lost:\n got: %q\nwant: %q", gotPrompts, wantPrompts)
	}
}

func TestRouterDeleteConversationCleansDurableBinding(t *testing.T) {
	svc, devs, st := newRouterHarness(t, true)
	const finalSID = "22222222-2222-4222-8222-222222222222"
	devs.forceSID = finalSID

	rec := doJSON(t, svc, http.MethodPost, "/api/v1/assistant/conversations",
		`{"prompt":"triage","session_profile":"router","system_prompt":"Disposable router."}`,
		map[string]string{"X-Persona-Op-Id": "33333333-3333-4333-8333-333333333333"})
	if rec.Code != http.StatusOK {
		t.Fatalf("create router status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Verify only finalSID is stored (preassigned placeholder and pending op both cleaned on commit).
	var stored struct {
		Bindings map[string]json.RawMessage `json:"bindings"`
		Pending  map[string]json.RawMessage `json:"pending"`
	}
	found, err := st.Setting(t.Context(), sessionprofile.SettingsKey, &stored)
	if err != nil || !found || len(stored.Bindings) != 1 || len(stored.Pending) != 0 {
		t.Fatalf("post-commit stored state: found=%v err=%v bindings=%v pending=%v", found, err, stored.Bindings, stored.Pending)
	}
	if _, ok := stored.Bindings[finalSID]; !ok {
		t.Fatalf("expected binding for %s, got %v", finalSID, stored.Bindings)
	}

	// Deleting the conversation cleans up its durable router binding.
	delRec := doJSON(t, svc, http.MethodDelete, "/api/v1/assistant/conversations/"+finalSID,
		`{"machine_id":"server"}`, nil)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE router conversation status=%d body=%s", delRec.Code, delRec.Body.String())
	}
	var afterDel struct {
		Bindings map[string]json.RawMessage `json:"bindings"`
		Pending  map[string]json.RawMessage `json:"pending"`
	}
	if _, err := st.Setting(t.Context(), sessionprofile.SettingsKey, &afterDel); err != nil {
		t.Fatal(err)
	}
	if len(afterDel.Bindings) != 0 || len(afterDel.Pending) != 0 {
		t.Fatalf("DELETE conversation leaked router binding: bindings=%v pending=%v", afterDel.Bindings, afterDel.Pending)
	}

	// Reconcile path via X-Persona-Op-Id retry: attempt 1 leaves an unknown receipt and pending reservation,
	// attempt 2 reconciles via start.status to reconciledSID and deletes the preassigned placeholder from pending[opID].
	const opID = "44444444-4444-4444-8444-444444444444"
	const reconciledSID = "55555555-5555-4555-8555-555555555555"
	svcRec, devsRec, stRec := newRouterHarness(t, true)
	devsRec.sendErr = func(map[string]any) error {
		return &rpc.Error{Code: proto.CodeStartOutcomeUnknown, Message: "ambiguous start"}
	}
	firstAttempt := doJSON(t, svcRec, http.MethodPost, "/api/v1/assistant/conversations",
		`{"prompt":"triage","session_profile":"router","system_prompt":"Reconciled router."}`,
		map[string]string{"X-Persona-Op-Id": opID})
	if firstAttempt.Code == http.StatusOK {
		t.Fatalf("expected attempt 1 to return non-200, got 200: %s", firstAttempt.Body.String())
	}
	devsRec.sendErr = nil
	devsRec.startStatus = func(sp proto.StartStatusParams) (proto.StartStatus, error) {
		devsRec.mu.Lock()
		devsRec.node.Rows = append(devsRec.node.Rows, proto.Session{
			MachineID: devsRec.node.Machine,
			SessionID: reconciledSID,
			Cwd:       "/workspace/assistant",
			Status:    proto.StatusIdle,
			Assistant: true,
		})
		devsRec.mu.Unlock()
		return proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID(reconciledSID)}, nil
	}
	retryAttempt := doJSON(t, svcRec, http.MethodPost, "/api/v1/assistant/conversations",
		`{"prompt":"triage","session_profile":"router","system_prompt":"Reconciled router."}`,
		map[string]string{"X-Persona-Op-Id": opID})
	if retryAttempt.Code != http.StatusOK {
		t.Fatalf("reconcile retry status=%d body=%s", retryAttempt.Code, retryAttempt.Body.String())
	}
	var afterReconcile struct {
		Bindings map[string]json.RawMessage `json:"bindings"`
		Pending  map[string]json.RawMessage `json:"pending"`
	}
	if found, err := stRec.Setting(t.Context(), sessionprofile.SettingsKey, &afterReconcile); err != nil || !found {
		t.Fatalf("read reconciled state: found=%v err=%v", found, err)
	}
	if len(afterReconcile.Pending) != 0 || len(afterReconcile.Bindings) != 1 {
		t.Fatalf("reconcile must clear pending[opID] and preassigned placeholder, leaving only reconciledSID: bindings=%v pending=%v",
			afterReconcile.Bindings, afterReconcile.Pending)
	}
	if _, ok := afterReconcile.Bindings[reconciledSID]; !ok {
		t.Fatalf("reconcile missing binding for %s: %v", reconciledSID, afterReconcile.Bindings)
	}
	delRec2 := doJSON(t, svcRec, http.MethodDelete, "/api/v1/assistant/conversations/"+reconciledSID,
		`{"machine_id":"server"}`, nil)
	if delRec2.Code != http.StatusOK {
		t.Fatalf("DELETE reconciled router status=%d body=%s", delRec2.Code, delRec2.Body.String())
	}
	var afterDel2 struct {
		Bindings map[string]json.RawMessage `json:"bindings"`
		Pending  map[string]json.RawMessage `json:"pending"`
	}
	if _, err := stRec.Setting(t.Context(), sessionprofile.SettingsKey, &afterDel2); err != nil {
		t.Fatal(err)
	}
	if len(afterDel2.Bindings) != 0 || len(afterDel2.Pending) != 0 {
		t.Fatalf("DELETE reconciled router leaked binding: bindings=%v pending=%v", afterDel2.Bindings, afterDel2.Pending)
	}
}

func TestExternalRuntimeFinalIDUnknownOutcomeRecoversAndIsolates(t *testing.T) {
	// Scenario A: External runtime creates finalID != preassignedID and assistant.send returns an
	// outcome-unknown RPC error so inflight ends without Commit. Node MCP attestation on finalID
	// recovers and durably binds finalID, enforcing empty default MCP visibility and refusing calls
	// while unrelated ordinary sessions on the same machine remain unaffected.
	const (
		opA    = "66666666-6666-4666-8666-666666666666"
		finalA = "rt-ext-final-a"
	)
	svc, devs, st := newRouterHarness(t, true, "ord-existing")

	// Capture an actual MCP tool name exposed to ordinary sessions so we assert real call refusal.
	baselineOrd := discoverTools(t, svc, "server", "ord-existing")
	if len(baselineOrd.Tools) == 0 {
		t.Fatal("expected ordinary session to discover at least one MCP tool")
	}
	probeTool := baselineOrd.Tools[0].Name

	var preassignedA string
	devs.sendErr = func(params map[string]any) error {
		preassignedA, _ = params["new_session_id"].(string)
		// External runtime created finalA != preassignedA before the RPC outcome became unknown.
		devs.mu.Lock()
		devs.node.Rows = append(devs.node.Rows, proto.Session{
			MachineID: devs.node.Machine,
			SessionID: finalA,
			Cwd:       "/workspace/assistant",
			Status:    proto.StatusIdle,
			Assistant: true,
		})
		devs.mu.Unlock()
		return &rpc.Error{Code: proto.CodeStartOutcomeUnknown, Message: "external runtime start outcome unknown"}
	}

	ambRec := doJSON(t, svc, http.MethodPost, "/api/v1/assistant/conversations",
		`{"prompt":"triage","session_profile":"router","system_prompt":"External runtime isolated triage."}`,
		map[string]string{"X-Persona-Op-Id": opA})
	if ambRec.Code == http.StatusOK {
		t.Fatalf("expected ambiguous external runtime start to fail, got 200: %s", ambRec.Body.String())
	}
	if preassignedA == "" || preassignedA == finalA {
		t.Fatalf("expected distinct preassigned session id != %q, got %q", finalA, preassignedA)
	}

	// Verify unrelated ordinary session is NOT broken by the residual router pending entry.
	ordDisc := discoverTools(t, svc, "server", "ord-existing")
	if ordDisc.ToolVisibility != nil && ordDisc.ToolVisibility.Mode == assistantwire.ToolVisibilityFailClosed {
		t.Fatalf("residual pending wrongly failed closed ordinary session: %+v", ordDisc.ToolVisibility)
	}
	if len(ordDisc.Tools) == 0 {
		t.Fatal("ordinary session lost tools while residual router pending existed")
	}
	ordCallRaw, _ := json.Marshal(callMCPTool(t, svc, "server", "ord-existing", probeTool))
	if strings.Contains(string(ordCallRaw), "tool_visibility") {
		t.Fatalf("ordinary session tool call refused by tool_visibility: %s", string(ordCallRaw))
	}

	// finalA issues mcp.tools carrying node-attested router identity + start correlation metadata.
	attDiscoverRaw, err := json.Marshal(assistantwire.MCPToolsQuery{
		SessionID:                wireids.SessionID(finalA),
		Assistant:                true,
		WithVisibility:           true,
		SessionProfile:           assistantwire.SessionProfileRouter,
		RouterStartOpID:          proto.StartOpID(opA),
		RouterPreassignedSession: wireids.SessionID(preassignedA),
	})
	if err != nil {
		t.Fatal(err)
	}
	out, handled, err := svc.NodeRequest(t.Context(), "server", assistantwire.NodeMCPTools, attDiscoverRaw)
	if err != nil || !handled {
		t.Fatalf("attested mcp.tools(finalA) failed: handled=%v err=%v", handled, err)
	}
	encoded, _ := json.Marshal(out)
	var finalADisc assistantwire.MCPToolsReply
	if err := json.Unmarshal(encoded, &finalADisc); err != nil {
		t.Fatal(err)
	}
	if finalADisc.ToolVisibility == nil || finalADisc.ToolVisibility.Mode != assistantwire.ToolVisibilityCheck {
		t.Fatalf("finalA visibility = %+v, want Mode=check (empty router allowlist), never open", finalADisc.ToolVisibility)
	}
	if len(finalADisc.Tools) != 0 {
		t.Fatalf("unconfigured recovered router finalA discovered %d tools, want 0: %+v", len(finalADisc.Tools), finalADisc.Tools)
	}

	// Verify durable recovery persisted finalA and cleaned up pending[opA] + preassignedA placeholder.
	var storedA struct {
		Bindings map[string]struct {
			Profile      assistantwire.SessionProfile `json:"profile"`
			SystemPrompt string                       `json:"system_prompt"`
			Reserved     bool                         `json:"reserved"`
		} `json:"bindings"`
		Pending map[string]json.RawMessage `json:"pending"`
	}
	if found, err := st.Setting(t.Context(), sessionprofile.SettingsKey, &storedA); err != nil || !found {
		t.Fatalf("read recovered settings: found=%v err=%v", found, err)
	}
	if len(storedA.Pending) != 0 || len(storedA.Bindings) != 1 {
		t.Fatalf("recovered bindings/pending mismatch: bindings=%+v pending=%v", storedA.Bindings, storedA.Pending)
	}
	recA, ok := storedA.Bindings[finalA]
	if !ok || !recA.Profile.IsRouter() || recA.Reserved || recA.SystemPrompt != "External runtime isolated triage." {
		t.Fatalf("recovered binding for finalA = (%+v, %v)", recA, ok)
	}

	// Plain mcp.call on finalA (and SendParams / role-change guard) now enforce router isolation durably.
	refusedCall := callMCPTool(t, svc, "server", finalA, probeTool)
	if !refusedCall.IsError {
		t.Fatalf("recovered router finalA tool call %q unexpectedly succeeded: %+v", probeTool, refusedCall)
	}
	spA, err := svc.SendParams(t.Context(), assistant.SendParams{
		MachineID: "server", SessionID: finalA, Params: map[string]any{"text": "follow up"},
	})
	if err != nil {
		t.Fatalf("SendParams(finalA) after recovery failed: %v", err)
	}
	if spA[assistantwire.SessionProfileParam] != string(assistantwire.SessionProfileRouter) ||
		spA[assistantwire.SystemPromptParam] != sessionprofile.FormatSystemPrompt("External runtime isolated triage.") {
		t.Fatalf("SendParams(finalA) = %v, want router + framed prompt", spA)
	}
	if roleRec := doJSON(t, svc, http.MethodPut, "/api/v1/assistant",
		fmt.Sprintf(`{"main":%q,"machine_id":"server"}`, finalA), nil); roleRec.Code != http.StatusConflict {
		t.Fatalf("recovered router finalA must be rejected as main conversation (409), got %d: %s", roleRec.Code, roleRec.Body.String())
	}

	// Scenario B: Even when mcp.tools / mcp.call arrive WITHOUT node attestation fields on the query,
	// start.status(opID) reconciliation recovers finalID != preassignedID after inflight ends while
	// keeping unrelated ordinary sessions unaffected.
	const (
		opB    = "77777777-7777-4777-8777-777777777777"
		finalB = "rt-ext-final-b"
	)
	svcB, devsB, stB := newRouterHarness(t, true, "ord-existing")
	devsB.sendErr = func(params map[string]any) error {
		devsB.mu.Lock()
		devsB.node.Rows = append(devsB.node.Rows, proto.Session{
			MachineID: devsB.node.Machine,
			SessionID: finalB,
			Cwd:       "/workspace/assistant",
			Status:    proto.StatusIdle,
			Assistant: true,
		})
		devsB.mu.Unlock()
		return &rpc.Error{Code: proto.CodeStartOutcomeUnknown, Message: "external runtime start outcome unknown"}
	}
	devsB.startStatus = func(sp proto.StartStatusParams) (proto.StartStatus, error) {
		if sp.OpID == proto.StartOpID(opB) {
			return proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID(finalB)}, nil
		}
		return proto.StartStatus{State: proto.StartStatusUnknown}, nil
	}
	ambRecB := doJSON(t, svcB, http.MethodPost, "/api/v1/assistant/conversations",
		`{"prompt":"triage","session_profile":"router","system_prompt":"Reconciled external runtime triage."}`,
		map[string]string{"X-Persona-Op-Id": opB})
	if ambRecB.Code == http.StatusOK {
		t.Fatalf("expected ambiguous start B to fail, got 200: %s", ambRecB.Body.String())
	}

	// Plain Lookup/discovery/call on finalB (without MCP attestation) reconciles via start.status,
	// returns empty tool list and refuses tool call.
	finalBDisc := discoverTools(t, svcB, "server", finalB)
	if finalBDisc.ToolVisibility == nil || finalBDisc.ToolVisibility.Mode != assistantwire.ToolVisibilityCheck || len(finalBDisc.Tools) != 0 {
		t.Fatalf("plain mcp.tools(finalB) after start.status reconcile = (vis=%+v tools=%d), want Mode=check tools=0",
			finalBDisc.ToolVisibility, len(finalBDisc.Tools))
	}
	refusedCallB := callMCPTool(t, svcB, "server", finalB, probeTool)
	if !refusedCallB.IsError {
		t.Fatalf("plain mcp.call(finalB) unexpectedly succeeded: %+v", refusedCallB)
	}
	// Verify store holds finalB and unrelated ordinary session remains open and functional.
	var storedB struct {
		Bindings map[string]json.RawMessage `json:"bindings"`
		Pending  map[string]json.RawMessage `json:"pending"`
	}
	if found, err := stB.Setting(t.Context(), sessionprofile.SettingsKey, &storedB); err != nil || !found || len(storedB.Pending) != 0 {
		t.Fatalf("reconciled state B: found=%v err=%v bindings=%v pending=%v", found, err, storedB.Bindings, storedB.Pending)
	}
	if _, ok := storedB.Bindings[finalB]; !ok {
		t.Fatalf("reconciled state B missing %q: %v", finalB, storedB.Bindings)
	}
	ordDiscB := discoverTools(t, svcB, "server", "ord-existing")
	if len(ordDiscB.Tools) == 0 || (ordDiscB.ToolVisibility != nil && ordDiscB.ToolVisibility.Mode == assistantwire.ToolVisibilityFailClosed) {
		t.Fatalf("ordinary session B broken after reconciliation: vis=%+v tools=%d", ordDiscB.ToolVisibility, len(ordDiscB.Tools))
	}

	// Scenario C: Plain mcp.call arrives FIRST (before mcp.tools) carrying node attestation for a
	// router started WITHOUT X-Persona-Op-Id (preassignedSession correlation only).
	const finalC = "rt-ext-final-c"
	svcC, devsC, _ := newRouterHarness(t, true, "ord-existing")
	var preassignedC string
	devsC.sendErr = func(params map[string]any) error {
		preassignedC, _ = params["new_session_id"].(string)
		devsC.mu.Lock()
		devsC.node.Rows = append(devsC.node.Rows, proto.Session{
			MachineID: devsC.node.Machine,
			SessionID: finalC,
			Cwd:       "/workspace/assistant",
			Status:    proto.StatusIdle,
			Assistant: true,
		})
		devsC.mu.Unlock()
		return &rpc.Error{Code: proto.CodeStartOutcomeUnknown, Message: "unknown without op id"}
	}
	ambRecC := doJSON(t, svcC, http.MethodPost, "/api/v1/assistant/conversations",
		`{"prompt":"triage","session_profile":"router","system_prompt":"No-opID external runtime."}`, nil)
	if ambRecC.Code == http.StatusOK {
		t.Fatalf("expected ambiguous start C to fail, got 200: %s", ambRecC.Body.String())
	}
	attCallRaw, err := json.Marshal(map[string]any{
		"session_id":                      finalC,
		"assistant":                       true,
		"name":                            probeTool,
		"arguments":                       json.RawMessage(`{}`),
		assistantwire.SessionProfileParam: assistantwire.SessionProfileRouter,
		assistantwire.RouterPreassignedSessionParam: preassignedC,
	})
	if err != nil {
		t.Fatal(err)
	}
	callOutC, handledC, errC := svcC.NodeRequest(t.Context(), "server", "mcp.call", attCallRaw)
	if errC != nil || !handledC {
		t.Fatalf("attested mcp.call(finalC) failed: handled=%v err=%v", handledC, errC)
	}
	resC, okC := callOutC.(proto.ToolResult)
	if !okC || !resC.IsError {
		t.Fatalf("attested mcp.call(finalC) must be refused, got %+v", callOutC)
	}
	// After mcp.call recovered finalC, plain mcp.tools(finalC) also returns 0 tools.
	discC := discoverTools(t, svcC, "server", finalC)
	if discC.ToolVisibility == nil || discC.ToolVisibility.Mode != assistantwire.ToolVisibilityCheck || len(discC.Tools) != 0 {
		t.Fatalf("plain mcp.tools(finalC) after mcp.call recovery = (vis=%+v tools=%d), want Mode=check tools=0",
			discC.ToolVisibility, len(discC.Tools))
	}
}

func TestCrossMachineFinalIDCollisionToolVisibilityFailsClosed(t *testing.T) {
	const (
		sharedFinal = "rt-shared-cross-machine"
		opB         = "aaaa1111-1111-4111-8111-111111111111"
	)
	svc, devs, st := newRouterHarness(t, true, "ord-existing")

	// Seed machine A ("other-box") with an existing confirmed empty-prompt router binding for sharedFinal.
	emptySpec, err := sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "", false, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	var seedBook sessionprofile.Book
	if err := seedBook.Commit(t.Context(), st, "other-box", sharedFinal, "", "", emptySpec); err != nil {
		t.Fatalf("seed other-box binding: %v", err)
	}

	baselineOrd := discoverTools(t, svc, "server", "ord-existing")
	if len(baselineOrd.Tools) == 0 {
		t.Fatal("expected ordinary session to discover at least one MCP tool")
	}
	probeTool := baselineOrd.Tools[0].Name
	devs.sendErr = func(params map[string]any) error {
		devs.mu.Lock()
		devs.node.Rows = append(devs.node.Rows, proto.Session{
			MachineID: devs.node.Machine,
			SessionID: sharedFinal,
			Cwd:       "/workspace/assistant",
			Status:    proto.StatusIdle,
			Assistant: true,
		})
		devs.mu.Unlock()
		return &rpc.Error{Code: proto.CodeStartOutcomeUnknown, Message: "ambiguous cross-machine runtime start"}
	}
	devs.startStatus = func(sp proto.StartStatusParams) (proto.StartStatus, error) {
		if sp.OpID == proto.StartOpID(opB) {
			return proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID(sharedFinal)}, nil
		}
		return proto.StartStatus{State: proto.StartStatusUnknown}, nil
	}

	rec := doJSON(t, svc, http.MethodPost, "/api/v1/assistant/conversations",
		`{"prompt":"triage","session_profile":"router"}`,
		map[string]string{"X-Persona-Op-Id": opB})
	if rec.Code == http.StatusOK {
		t.Fatalf("expected ambiguous start to fail, got 200: %s", rec.Body.String())
	}

	// Plain mcp.tools and mcp.call on "server" (machine B) without attestation MUST fail closed
	// and NEVER open tools, while preserving other-box's binding and ord-existing's open tools.
	disc := discoverTools(t, svc, "server", sharedFinal)
	if disc.ToolVisibility == nil || disc.ToolVisibility.Mode != assistantwire.ToolVisibilityFailClosed {
		t.Fatalf("cross-machine sharedFinal visibility = %+v, want fail_closed (never open)", disc.ToolVisibility)
	}
	if len(disc.Tools) != 0 {
		t.Fatalf("cross-machine sharedFinal discovered %d tools, want 0", len(disc.Tools))
	}
	callRes := callMCPTool(t, svc, "server", sharedFinal, probeTool)
	if !callRes.IsError {
		t.Fatalf("cross-machine sharedFinal tool call unexpectedly succeeded: %+v", callRes)
	}

	// Verify other-box's original binding was NOT overwritten.
	var stored struct {
		Bindings map[string]struct {
			MachineID string `json:"machine_id"`
		} `json:"bindings"`
		Conflicts map[string]map[string]json.RawMessage `json:"conflicts"`
	}
	if found, err := st.Setting(t.Context(), sessionprofile.SettingsKey, &stored); err != nil || !found {
		t.Fatalf("read stored profiles: found=%v err=%v", found, err)
	}
	if got := stored.Bindings[sharedFinal].MachineID; got != "other-box" {
		t.Fatalf("bindings[%s].machine_id = %q, want other-box", sharedFinal, got)
	}
	if _, hasConflict := stored.Conflicts[sharedFinal]["server"]; !hasConflict {
		t.Fatalf("expected durable conflict for (%s, server), got %+v", sharedFinal, stored.Conflicts)
	}

	// Unrelated ordinary session on "server" still discovers and calls tools normally.
	ordDisc := discoverTools(t, svc, "server", "ord-existing")
	if len(ordDisc.Tools) == 0 || (ordDisc.ToolVisibility != nil && ordDisc.ToolVisibility.Mode == assistantwire.ToolVisibilityFailClosed) {
		t.Fatalf("ordinary session broken by cross-machine collision: vis=%+v tools=%d", ordDisc.ToolVisibility, len(ordDisc.Tools))
	}
}

func TestOrdinarySessionHotPathNotBlockedBySlowPendingRouter(t *testing.T) {
	const opSlow = "bbbb2222-2222-4222-8222-222222222222"
	svc, devs, _ := newRouterHarness(t, true)

	// Start a normal ordinary conversation through the HTTP endpoint so Book marks it confirmed ordinary.
	ordRec := doJSON(t, svc, http.MethodPost, "/api/v1/assistant/conversations", `{"prompt":"hello ordinary"}`, nil)
	if ordRec.Code != http.StatusOK {
		t.Fatalf("ordinary conversation start failed: %d %s", ordRec.Code, ordRec.Body.String())
	}
	var ordResp struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(ordRec.Body.Bytes(), &ordResp); err != nil || ordResp.Session.SessionID == "" {
		t.Fatalf("decode ordinary start: %s err=%v", ordRec.Body.String(), err)
	}
	ordID := ordResp.Session.SessionID

	// Now create a pending outcome-unknown router on the same machine BEFORE ordID ever calls MCP,
	// so this specifically verifies PrepareStart's MarkOrdinary fast path performs 0 start.status RPCs.
	var statusCalls atomic.Int32
	devs.sendErr = func(params map[string]any) error {
		return &rpc.Error{Code: proto.CodeStartOutcomeUnknown, Message: "slow node outcome unknown"}
	}
	devs.startStatus = func(sp proto.StartStatusParams) (proto.StartStatus, error) {
		statusCalls.Add(1)
		return proto.StartStatus{State: proto.StartStatusUnknown}, nil
	}
	routerRec := doJSON(t, svc, http.MethodPost, "/api/v1/assistant/conversations",
		`{"prompt":"triage","session_profile":"router","system_prompt":"Slow node triage."}`,
		map[string]string{"X-Persona-Op-Id": opSlow})
	if routerRec.Code == http.StatusOK {
		t.Fatalf("expected outcome-unknown router start to fail, got 200: %s", routerRec.Body.String())
	}

	// Ordinary session hot paths (discovery, call, SendParams, role mutation) must perform 0 start.status RPCs.
	ordDisc := discoverTools(t, svc, "server", ordID)
	if len(ordDisc.Tools) == 0 {
		t.Fatal("ordinary session discovered 0 tools")
	}
	probeTool := ordDisc.Tools[0].Name
	ordCallRaw, _ := json.Marshal(callMCPTool(t, svc, "server", ordID, probeTool))
	if strings.Contains(string(ordCallRaw), "tool_visibility") {
		t.Fatalf("ordinary session tool call refused: %s", string(ordCallRaw))
	}
	if _, err := svc.SendParams(t.Context(), assistant.SendParams{
		MachineID: "server", SessionID: ordID, Params: map[string]any{"text": "follow up"},
	}); err != nil {
		t.Fatalf("ordinary SendParams failed: %v", err)
	}
	if setRec := doJSON(t, svc, http.MethodPut, "/api/v1/assistant",
		fmt.Sprintf(`{"main":%q,"machine_id":"server"}`, ordID), nil); setRec.Code != http.StatusOK {
		t.Fatalf("ordinary role assignment failed: %d %s", setRec.Code, setRec.Body.String())
	}
	if got := statusCalls.Load(); got != 0 {
		t.Fatalf("confirmed ordinary session hot path invoked start.status %d times, want 0", got)
	}
}
