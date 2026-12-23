package codexapptest

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/proto"
)

// RemoteSettings binds a scenario to the real node entry points and the
// connected app-server fixture. Only the wire peer is synthetic.
type RemoteSettings struct {
	ThreadID, OtherID, Home string
	JoinPane                func(*testing.T)
	WriteRollout            func(*testing.T)
	Row                     func(*testing.T, string) proto.Session
	Rows                    func(map[string]bool) []proto.Session
	Register                func(string) string
	Reconnect               func(*testing.T) RemoteSettings
	SessionInfo             func(context.Context, string) (map[string]any, error)
	SetModes                func(context.Context, string, string, string) error
	SetModel                func(context.Context, string, string, string, string) error
	Request                 func(*testing.T, string, map[string]any) (map[string]any, error)
	Send                    func(context.Context, string, string) error
	SendCodex               func(context.Context, string, string, []proto.Image) error
	Pending                 func(string) string
	PendingOn               func(string, string) string
	Code                    func(error) string
	Wait                    func(*testing.T, string, func() bool)
	Thread                  func(string) ThreadState
	Join                    func(context.Context, string, bool) error
	HasControl              func(string) bool
	AwaitApproval           func()
	HasAsk                  func(string) bool
	Guard                   func(string)
	EndTurn                 func(*testing.T)
	Refresh                 func() error
	LoadModels              func()
	Close                   func()
	Server                  SettingsServer
}

type ThreadState struct {
	Model, Effort, Turn string
	Permissions         codex.ThreadPermissions
}

// SettingsServer changes fixture behavior under its own lock. Nil fields in
// a configuration update are not needed: each operation names its effect.
type SettingsServer struct {
	Count       func(string) int
	Push        func(any)
	Sent        func(string) []map[string]any
	ReplyCount  func() int
	Reject      func(string, int)
	Drop        func(string)
	Hangup      func(string)
	Threads     func([]string)
	Catalog     func(any, string, string)
	SetEffort   func(string)
	SwitchModel func(string)
	Respond     func(func(string, map[string]any) (any, bool))
}

func workspacePolicy(home string) map[string]any {
	return map[string]any{"type": "workspaceWrite", "networkAccess": false, "writableRoots": []string{home}, "excludeSlashTmp": true, "excludeTmpdirEnvVar": true}
}

// A herdr pane: on the terminal route it is refused as before; joined on its app-server only its effort changes, through
// thread/settings/update, among Codex's levels (model/list names no model here), and the row says so.
func CheckEffortOnAJoinedPane(t *testing.T, h RemoteSettings) {
	f := h.Server
	ctx := context.Background()
	h.WriteRollout(t)
	if s := h.Row(t, h.ThreadID); len(s.Efforts) != 0 || s.Effort != "" {
		t.Fatalf("a pane on the terminal route offers efforts: %v %q", s.Efforts, s.Effort)
	}
	if err := h.SetModes(ctx, h.ThreadID, "", "high"); err == nil || !strings.Contains(err.Error(), "Codex / TRAE CLI 的会话不支持") {
		t.Fatalf("terminal route: %v", err)
	}
	h.JoinPane(t)
	s := h.Row(t, h.ThreadID)
	if !slices.Equal(s.Efforts, codex.EffortLevels) || s.PermissionMode != "" {
		t.Fatalf("joined: efforts %v mode %q", s.Efforts, s.PermissionMode)
	}
	if err := h.SetModes(ctx, h.ThreadID, "plan", ""); h.Code(err) != proto.CodeModesUnsupported {
		t.Fatalf("a permission mode: %v", err)
	}
	if err := h.SetModes(ctx, h.ThreadID, "plan", "high"); err == nil {
		t.Fatal("a permission mode with an effort went through")
	}
	if err := h.SetModes(ctx, h.ThreadID, "", "turbo"); err == nil || !strings.Contains(err.Error(), "minimal / low") {
		t.Fatalf("an unknown level: %v", err)
	}
	if f.Count("thread/settings/update") != 0 {
		t.Fatal("refused changes reached the app-server")
	}
	if err := h.SetModes(ctx, h.ThreadID, "", "ultra"); err != nil { // Codex's level, not one of Claude's
		t.Fatal(err)
	}
	up := f.Sent("thread/settings/update")
	if len(up) != 1 || up[0]["threadId"] != h.ThreadID || up[0]["effort"] != "ultra" || len(up[0]) != 2 {
		t.Fatalf("thread/settings/update %v", up)
	}
	if s := h.Row(t, h.ThreadID); s.Effort != "ultra" {
		t.Fatalf("row effort %q", s.Effort)
	}
	// The app-server reads it back on its own refresh.
	if err := h.Refresh(); err != nil || h.Thread(h.ThreadID).Effort != "ultra" {
		t.Fatalf("refresh: %v %q", err, h.Thread(h.ThreadID).Effort)
	}
	// Taken at once: the phone's next turn does not carry it again, nor does a turn started on the computer need it.
	if err := h.Send(ctx, h.ThreadID, "go on"); err != nil {
		t.Fatal(err)
	}
	if starts := f.Sent("turn/start"); len(starts) != 1 || starts[0]["effort"] != nil {
		t.Fatalf("turn/start %v", starts)
	}
	if info, err := h.SessionInfo(ctx, h.ThreadID); err != nil || info["effort"] != "ultra" {
		t.Fatalf("session.info %v %v", info["effort"], err)
	}
}

// An app-server without thread/settings/update (-32601): the choice waits for the phone's next turn/start (a steer
// takes none), is shown as the effort meanwhile, and goes once.
func CheckEffortPendingGoesWithTheNextTurn(t *testing.T, h RemoteSettings) {
	f := h.Server
	ctx := context.Background()
	h.JoinPane(t)
	f.Reject("thread/settings/update", -32601)
	f.Push(map[string]any{"method": "turn/started", "params": map[string]any{"threadId": h.ThreadID, "turn": map[string]any{"id": "turn-0"}}})
	h.Wait(t, "a turn runs", func() bool { return h.Thread(h.ThreadID).Turn == "turn-0" })
	if err := h.SetModes(ctx, h.ThreadID, "", "low"); err != nil {
		t.Fatal(err)
	}
	if f.Count("thread/settings/update") != 1 || h.Pending(h.ThreadID) != "low" {
		t.Fatalf("not pending: %d %q", f.Count("thread/settings/update"), h.Pending(h.ThreadID))
	}
	if s := h.Row(t, h.ThreadID); s.Effort == "low" || s.PendingEffort == nil || *s.PendingEffort != "low" {
		t.Fatalf("row effort %q pending %v", s.Effort, s.PendingEffort)
	}
	if err := h.Send(ctx, h.ThreadID, "while it works"); err != nil {
		t.Fatal(err)
	}
	if steers := f.Sent("turn/steer"); len(steers) != 1 || steers[0]["effort"] != nil || h.Pending(h.ThreadID) != "low" {
		t.Fatalf("turn/steer %v, pending %q", steers, h.Pending(h.ThreadID))
	}
	f.Push(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": h.ThreadID, "turn": map[string]any{"id": "turn-0"}}})
	h.Wait(t, "the turn ends", func() bool { return h.Thread(h.ThreadID).Turn == "" })
	if err := h.Send(ctx, h.ThreadID, "next"); err != nil {
		t.Fatal(err)
	}
	if starts := f.Sent("turn/start"); len(starts) != 1 || starts[0]["effort"] != "low" {
		t.Fatalf("turn/start %v", starts)
	}
	if h.Pending(h.ThreadID) != "" || h.Thread(h.ThreadID).Effort != "low" {
		t.Fatalf("still pending %q, thread %q", h.Pending(h.ThreadID), h.Thread(h.ThreadID).Effort)
	}
	f.Push(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": h.ThreadID, "turn": map[string]any{"id": "turn-1"}}})
	h.Wait(t, "the turn ends", func() bool { return h.Thread(h.ThreadID).Turn == "" })
	if err := h.Send(ctx, h.ThreadID, "after"); err != nil {
		t.Fatal(err)
	}
	if starts := f.Sent("turn/start"); len(starts) != 2 || starts[1]["effort"] != nil {
		t.Fatalf("turn/start %v", starts)
	}
	if s := h.Row(t, h.ThreadID); s.Effort != "low" {
		t.Fatalf("row effort %q", s.Effort)
	}
}

// Every failure but -32601 is the phone's error and keeps nothing for a later turn: Codex answering with another code
// (a thread it no longer has, a level it refuses), no answer in time, the connection dropping mid-call. A choice already
// waiting goes too, and so does one a turn/start carrying it is refused for (else every message after would fail).
func CheckEffortFailuresKeepNothing(t *testing.T, h RemoteSettings) {
	f := h.Server
	ctx := context.Background()
	h.JoinPane(t)
	set := func(reject string, code int, effort string) error {
		t.Helper()
		f.Reject(reject, code)
		return h.SetModes(ctx, h.ThreadID, "", effort)
	}
	pend := func() {
		t.Helper()
		if err := set("thread/settings/update", -32601, "low"); err != nil || h.Pending(h.ThreadID) != "low" {
			t.Fatalf("not pending: %v %q", err, h.Pending(h.ThreadID))
		}
	}
	unchanged := func(what string, err error, says string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), says) {
			t.Fatalf("%s: %v", what, err)
		}
		if h.Pending(h.ThreadID) != "" {
			t.Fatalf("%s: still pending %q", what, h.Pending(h.ThreadID))
		}
		if s := h.Row(t, h.ThreadID); s.Effort != "" { // the thread's own, which neither call changed
			t.Fatalf("%s: row effort %q", what, s.Effort)
		}
	}
	pend()
	err := set("thread/settings/update", -32000, "high") // e.g. a thread it no longer has
	if h.Code(err) != "codex_refused" {
		t.Fatalf("another code: %v", err)
	}
	unchanged("another code", err, "思考强度没有改成：Codex 回复「rejected」")
	f.Reject("", 0)
	if err := h.Send(ctx, h.ThreadID, "next"); err != nil {
		t.Fatal(err)
	}
	if starts := f.Sent("turn/start"); len(starts) != 1 || starts[0]["effort"] != nil {
		t.Fatalf("turn/start after a failure %v", starts)
	}
	h.EndTurn(t)

	pend()
	err = set("thread/settings/update", -32602, "high")
	if h.Code(err) != "codex_refused" {
		t.Fatalf("-32602: %v", err)
	}
	unchanged("-32602", err, "Codex 没有接受这个思考强度")

	pend()
	f.Drop("thread/settings/update")
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	err = h.SetModes(short, h.ThreadID, "", "high")
	cancel()
	unchanged("no answer", err, "没有及时回应")

	// A turn/start Codex refuses with the waiting choice drops it: the next message goes without.
	pend()
	f.Reject("turn/start", -32602)
	if err := h.Send(ctx, h.ThreadID, "refused"); err == nil {
		t.Fatal("a refused turn/start went through")
	}
	if starts := f.Sent("turn/start"); starts[len(starts)-1]["effort"] != "low" || h.Pending(h.ThreadID) != "" {
		t.Fatalf("refused turn/start %v, pending %q", starts[len(starts)-1], h.Pending(h.ThreadID))
	}
	f.Reject("", 0)
	if err := h.Send(ctx, h.ThreadID, "again"); err != nil {
		t.Fatal(err)
	}
	if starts := f.Sent("turn/start"); starts[len(starts)-1]["effort"] != nil {
		t.Fatalf("turn/start after the refusal %v", starts[len(starts)-1])
	}
	h.EndTurn(t)

	// The connection drops before the answer.
	pend()
	f.Hangup("thread/settings/update")
	err = h.SetModes(ctx, h.ThreadID, "", "high")
	if err == nil || !strings.Contains(err.Error(), "断开了") || h.Pending(h.ThreadID) != "" {
		t.Fatalf("hang-up: %v, pending %q", err, h.Pending(h.ThreadID))
	}
	if f.Count("thread/settings/update") != 9 {
		t.Fatalf("thread/settings/update calls: %d", f.Count("thread/settings/update"))
	}
}

// A kept choice holds for the connection and thread it was made on: not after its app-server unloads the thread (the
// session ended there), not on a new connection (a reconnect, maybe to an app-server that takes the setting).
func CheckEffortPendingStaysWithItsConnection(t *testing.T, h RemoteSettings) {
	f := h.Server
	id := h.Register(h.ThreadID)
	ctx := context.Background()
	f.Reject("thread/settings/update", -32601)
	if err := h.SetModes(ctx, id, "", "low"); err != nil || h.Pending(id) != "low" {
		t.Fatalf("not pending: %v %q", err, h.Pending(id))
	}
	f.Threads(nil)
	if err := h.Refresh(); err != nil || h.Pending(id) != "" {
		t.Fatalf("unloaded: %v, pending %q", err, h.Pending(id))
	}
	f.Threads([]string{h.ThreadID})
	if err := h.Refresh(); err != nil {
		t.Fatal(err)
	}
	if err := h.SetModes(ctx, id, "", "low"); err != nil || h.Pending(id) != "low" {
		t.Fatalf("not pending again: %v %q", err, h.Pending(id))
	}
	// Asked for another thread of the same connection: nothing, and the stale choice goes.
	if e := h.PendingOn(id, h.OtherID); e != "" || h.Pending(id) != "" {
		t.Fatalf("another thread: %q, pending %q", e, h.Pending(id))
	}
	if err := h.SetModes(ctx, id, "", "low"); err != nil || h.Pending(id) != "low" {
		t.Fatalf("not pending a third time: %v %q", err, h.Pending(id))
	}
	h.Close()
	h = h.Reconnect(t)
	f2 := h.Server
	var row proto.Session
	for _, s := range h.Rows(map[string]bool{}) {
		if s.SessionID == id {
			row = s
		}
	}
	if row.SessionID == "" || len(row.Efforts) == 0 || row.Effort != "" || h.Pending(id) != "" {
		t.Fatalf("after the reconnect: row %v %q, pending %q", row.Efforts, row.Effort, h.Pending(id))
	}
	if err := h.SendCodex(ctx, id, "next", nil); err != nil {
		t.Fatal(err)
	}
	if starts := f2.Sent("turn/start"); len(starts) != 1 || starts[0]["effort"] != nil {
		t.Fatalf("turn/start on the new connection %v", starts)
	}
}

// The levels are the thread's model's (model/list), checked on the way in, and the effort is what the app-server says
// the thread is configured with. A session an app-server lists (not a pane) goes the same way, through the node's
// external branch; a level Codex itself refuses is said and not kept; a model without any offers and takes none.
func CheckEffortFollowsTheModel(t *testing.T, h RemoteSettings) {
	f := h.Server
	f.Catalog(map[string]any{"data": []any{
		map[string]any{"id": "gpt-test", "model": "gpt-test", "defaultReasoningEffort": "low", "supportedReasoningEfforts": []any{
			map[string]any{"reasoningEffort": "low", "description": "快"}, map[string]any{"reasoningEffort": "high", "description": "慢"}}},
		map[string]any{"id": "plain", "model": "plain", "supportedReasoningEfforts": []any{}},
	}}, "gpt-test", "")
	h.LoadModels()
	if err := h.Refresh(); err != nil {
		t.Fatal(err)
	}
	if lists := f.Sent("model/list"); len(lists) == 0 || lists[len(lists)-1]["includeHidden"] != true {
		t.Fatalf("model/list %v", lists)
	}
	id := h.Register(h.ThreadID)
	row := func() proto.Session {
		t.Helper()
		for _, s := range h.Rows(map[string]bool{}) {
			if s.SessionID == id {
				return s
			}
		}
		t.Fatal("no row")
		return proto.Session{}
	}
	// A thread that sets no effort (reasoningEffort null) runs with its model's default.
	if s := row(); s.Effort != "low" {
		t.Fatalf("unset effort shows %q", s.Effort)
	}
	f.SetEffort("high")
	if err := h.Refresh(); err != nil {
		t.Fatal(err)
	}
	if s := row(); s.SourceKind != "codex_app_server" || !slices.Equal(s.Efforts, []string{"low", "high"}) || s.Effort != "high" {
		t.Fatalf("row %s %v %q", s.SourceKind, s.Efforts, s.Effort)
	}
	modes := func(effort string) error {
		_, err := h.Request(t, "session.modes", map[string]any{"session_id": id, "effort": effort})
		return err
	}
	if err := modes("xhigh"); err == nil || !strings.Contains(err.Error(), "low / high") {
		t.Fatalf("a level the model does not take: %v", err)
	}
	if err := modes("low"); err != nil {
		t.Fatal(err)
	}
	if up := f.Sent("thread/settings/update"); len(up) != 1 || up[0]["effort"] != "low" {
		t.Fatalf("thread/settings/update %v", up)
	}
	if s := row(); s.Effort != "low" {
		t.Fatalf("row effort %q", s.Effort)
	}
	f.Reject("thread/settings/update", -32602)
	if err := modes("high"); h.Code(err) != "codex_refused" || h.Pending(id) != "" {
		t.Fatalf("refused by Codex: %v, pending %q", err, h.Pending(id))
	}
	f.SwitchModel("plain")
	if err := h.Refresh(); err != nil {
		t.Fatal(err)
	}
	if s := row(); len(s.Efforts) != 0 || s.Effort != "" {
		t.Fatalf("a model without efforts: %v %q", s.Efforts, s.Effort)
	}
	if err := modes("low"); err == nil || !strings.Contains(err.Error(), "不支持设置思考强度") {
		t.Fatalf("a model without efforts took one: %v", err)
	}
	if f.Count("thread/settings/update") != 2 {
		t.Fatalf("thread/settings/update calls: %d", f.Count("thread/settings/update"))
	}
	// Its settings changed on the computer: thread/settings/updated says so at once.
	f.Push(map[string]any{"method": "thread/settings/updated", "params": map[string]any{"threadId": h.ThreadID,
		"threadSettings": map[string]any{"model": "gpt-test", "effort": "low"}}})
	h.Wait(t, "the new settings", func() bool { t := h.Thread(h.ThreadID); return t.Model == "gpt-test" && t.Effort == "low" })
}

func CheckAppServerModelSwitchAndPendingFallback(t *testing.T, h RemoteSettings) {
	f := h.Server
	ctx := context.Background()
	f.Catalog(map[string]any{"data": []any{
		map[string]any{"id": "acme/gpt-5-pro", "model": "acme/gpt-5-pro", "defaultReasoningEffort": "medium", "supportedReasoningEfforts": []any{
			map[string]any{"reasoningEffort": "low"}, map[string]any{"reasoningEffort": "medium"}}},
		map[string]any{"id": "beta/gpt-5-pro", "model": "beta/gpt-5-pro", "defaultReasoningEffort": "high", "supportedReasoningEfforts": []any{
			map[string]any{"reasoningEffort": "low"}, map[string]any{"reasoningEffort": "high"}, map[string]any{"reasoningEffort": "xhigh"}}},
	}}, "beta/gpt-5-pro", "xhigh")
	h.LoadModels()
	if err := h.Refresh(); err != nil {
		t.Fatal(err)
	}
	h.JoinPane(t)
	s := h.Row(t, h.ThreadID)
	if s.Capabilities.Model == nil || !*s.Capabilities.Model || s.Model != "beta/gpt-5-pro" || s.Effort != "xhigh" {
		t.Fatalf("joined row: model=%q effort=%q caps=%+v", s.Model, s.Effort, s.Capabilities)
	}

	// Switching to acme/gpt-5-pro reconciles xhigh -> medium.
	if err := h.SetModel(ctx, h.ThreadID, "acme/gpt-5-pro", "", ""); err != nil {
		t.Fatal(err)
	}
	up := f.Sent("thread/settings/update")
	if len(up) != 1 || up[0]["model"] != "acme/gpt-5-pro" || up[0]["effort"] != "medium" {
		t.Fatalf("thread/settings/update = %v", up)
	}
	if s := h.Row(t, h.ThreadID); s.Model != "acme/gpt-5-pro" || s.Effort != "medium" {
		t.Fatalf("after switch: model=%q effort=%q", s.Model, s.Effort)
	}

	// Older app-server (-32601): sequential {model} then {effort} merges into pending and goes with next turn/start.
	f.Reject("thread/settings/update", -32601)
	if err := h.SetModel(ctx, h.ThreadID, "beta/gpt-5-pro", "", ""); err != nil {
		t.Fatal(err)
	}
	if reply, err := h.Request(t, "session.modes", map[string]any{"session_id": h.ThreadID, "effort": "xhigh"}); err != nil || reply["applied"] != "queued" || reply["pending_effort"] != "xhigh" {
		t.Fatalf("pending receipt: %v %v", reply, err)
	}
	if s := h.Row(t, h.ThreadID); s.Model != "acme/gpt-5-pro" || s.Effort != "medium" || s.PendingModelValue() == nil || s.PendingModelValue().Model != "beta/gpt-5-pro" || s.PendingEffort == nil || *s.PendingEffort != "xhigh" {
		t.Fatalf("pending row: model=%q effort=%q pending=%+v", s.Model, s.Effort, s.PendingModelValue())
	}
	if err := h.Send(ctx, h.ThreadID, "run next turn"); err != nil {
		t.Fatal(err)
	}
	starts := f.Sent("turn/start")
	if len(starts) != 1 || starts[0]["model"] != "beta/gpt-5-pro" || starts[0]["effort"] != "xhigh" {
		t.Fatalf("turn/start = %v", starts)
	}
}

func CheckAppServerPendingNoEffortModelClearsThreadEffort(t *testing.T, h RemoteSettings) {
	f := h.Server
	ctx := context.Background()
	f.Catalog(map[string]any{"data": []any{
		map[string]any{"id": "beta/gpt-5-pro", "model": "beta/gpt-5-pro", "defaultReasoningEffort": "high", "supportedReasoningEfforts": []any{
			map[string]any{"reasoningEffort": "low"}, map[string]any{"reasoningEffort": "high"}}},
		map[string]any{"id": "no-effort-model", "model": "no-effort-model", "supportedReasoningEfforts": []any{}},
		map[string]any{"id": "gamma/o4", "model": "gamma/o4", "defaultReasoningEffort": "medium", "supportedReasoningEfforts": []any{
			map[string]any{"reasoningEffort": "low"}, map[string]any{"reasoningEffort": "medium"}, map[string]any{"reasoningEffort": "high"}}},
	}}, "beta/gpt-5-pro", "high")
	f.Reject("thread/settings/update", -32601)
	h.LoadModels()
	if err := h.Refresh(); err != nil {
		t.Fatal(err)
	}
	h.JoinPane(t)

	if err := h.SetModel(ctx, h.ThreadID, "no-effort-model", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := h.Send(ctx, h.ThreadID, "run on no-effort"); err != nil {
		t.Fatal(err)
	}
	starts := f.Sent("turn/start")
	if len(starts) != 1 || starts[0]["model"] != "no-effort-model" || starts[0]["effort"] != nil {
		t.Fatalf("turn/start = %v", starts)
	}
	if got := h.Thread(h.ThreadID); got.Model != "no-effort-model" || got.Effort != "" {
		t.Fatalf("thread settings after no-effort turn/start = model %q effort %q, want no-effort-model / empty", got.Model, got.Effort)
	}
	if err := h.SetModel(ctx, h.ThreadID, "gamma/o4", "", ""); err != nil {
		t.Fatal(err)
	}
	if s := h.Row(t, h.ThreadID); s.Model != "no-effort-model" || s.Effort != "" || s.PendingModelValue() == nil || s.PendingModelValue().Model != "gamma/o4" {
		t.Fatalf("queued gamma/o4 replaced active model=%q effort=%q", s.Model, s.Effort)
	}
}

func permissionPane(t *testing.T, setup func(*testing.T) RemoteSettings) RemoteSettings {
	t.Helper()
	h := setup(t)
	connectPermissionThread(t, h, h.ThreadID)
	return h
}

func connectPermissionThread(t *testing.T, h RemoteSettings, id string) {
	f := h.Server
	t.Helper()
	f.Respond(func(method string, p map[string]any) (any, bool) {
		switch method {
		case "configRequirements/read":
			return map[string]any{"requirements": nil}, true
		case "thread/resume":
			return map[string]any{"thread": map[string]any{"id": p["threadId"]}, "model": "first", "reasoningEffort": "low", "approvalPolicy": "on-request", "approvalsReviewer": "user", "sandbox": workspacePolicy(h.Home)}, true
		case "thread/settings/update":
			if len(p) == 1 {
				return map[string]any{}, true
			}
			f.Push(map[string]any{"method": "thread/settings/updated", "params": map[string]any{"threadId": p["threadId"], "threadSettings": map[string]any{"model": "second", "effort": "high", "approvalPolicy": p["approvalPolicy"], "approvalsReviewer": "user", "sandboxPolicy": p["sandboxPolicy"]}}})
		}
		return nil, false
	})
	if err := h.Join(t.Context(), id, true); err != nil {
		t.Fatal(err)
	}
	if !h.HasControl(id) {
		t.Fatal("native support not established")
	}
}

func permissionWrites(f SettingsServer) []map[string]any {
	var writes []map[string]any
	for _, params := range f.Sent("thread/settings/update") {
		if len(params) > 1 {
			writes = append(writes, params)
		}
	}
	return writes
}

func CheckAgentPermissionExternalIsolation(t *testing.T, h RemoteSettings) {
	f := h.Server
	id := h.Register(h.ThreadID)
	other := h.Register(h.OtherID)
	connectPermissionThread(t, h, id)
	connectPermissionThread(t, h, other)
	before := h.Thread(h.OtherID).Permissions
	if _, err := h.Request(t, "session.modes", map[string]any{"session_id": id, "permission_mode": proto.ModeBypass, "model": "second", "effort": "high"}); err != nil {
		t.Fatal(err)
	}
	if current := h.Thread(h.ThreadID); current.Permissions.Mode() != proto.ModeBypass || current.Model != "second" || current.Effort != "high" {
		t.Fatal("native settings not confirmed on selected thread")
	}
	if _, err := h.Request(t, "session.modes", map[string]any{"session_id": id, "permission_mode": proto.ModeDefault}); err != nil {
		t.Fatal(err)
	}
	if got := h.Thread(h.OtherID).Permissions; !got.SamePolicy(before) || got.Revision() != before.Revision() || got.Mode() != proto.ModeDefault {
		t.Fatal("other thread was affected")
	}
	if calls := permissionWrites(f); len(calls) != 2 || calls[0]["threadId"] != h.ThreadID || calls[1]["threadId"] != h.ThreadID {
		t.Fatalf("updates=%v", calls)
	}

}

func CheckAgentPermissionRoundTrip(t *testing.T, setup func(*testing.T) RemoteSettings) {
	h := permissionPane(t, setup)
	f := h.Server
	before := h.Thread(h.ThreadID).Permissions
	workspace := workspacePolicy(h.Home)
	workspace["writableRoots"] = []any{h.Home}
	if row := h.Row(t, h.ThreadID); row.PermissionMode != proto.ModeDefault || row.Capabilities.PermissionModes != proto.PermissionModeSetOf(proto.ModeDefault, proto.ModeBypass) {
		t.Fatalf("missing native permission choices: %+v mode=%q", row.Capabilities, row.PermissionMode)
	}
	h.AwaitApproval()
	_, err := h.Request(t, "session.modes", map[string]any{"session_id": h.ThreadID, "permission_mode": proto.ModeBypass, "model": "second", "effort": "high"})
	if err != nil {
		t.Fatal(err)
	}
	if row := h.Row(t, h.ThreadID); row.PermissionMode != proto.ModeBypass || row.Model != "second" || row.Effort != "high" {
		t.Fatalf("confirmed settings missing: %s %s %s", row.PermissionMode, row.Model, row.Effort)
	}
	if err := h.SetModes(t.Context(), h.ThreadID, proto.ModeDefault, ""); err != nil {
		t.Fatal(err)
	}
	calls := permissionWrites(f)
	if len(calls) != 2 || calls[0]["threadId"] != h.ThreadID || calls[0]["model"] != "second" || calls[0]["effort"] != "high" || calls[0]["approvalPolicy"] != "never" || !reflect.DeepEqual(calls[0]["sandboxPolicy"], map[string]any{"type": "dangerFullAccess"}) {
		t.Fatalf("upgrade: %v", calls)
	}
	if len(calls[1]) != 3 || calls[1]["approvalPolicy"] != "on-request" || !reflect.DeepEqual(calls[1]["sandboxPolicy"], workspace) || !h.Thread(h.ThreadID).Permissions.SamePolicy(before) {
		t.Fatalf("failed to restore exact sandbox: %v", calls[1])
	}
	if !h.HasAsk(h.ThreadID) || h.Thread(h.ThreadID).Turn != "existing" || f.Count("turn/start")+f.Count("turn/steer")+f.Count("turn/interrupt")+f.Count("turn/settings/update") != 0 {
		t.Fatal("changing settings interfered with approval or current turn")
	}
	if f.ReplyCount() != 0 {
		t.Fatal("answered an approval")
	}
}

func CheckAgentPermissionUnconfirmed(t *testing.T, setup func(*testing.T) RemoteSettings) {
	h := permissionPane(t, setup)
	f := h.Server
	f.Respond(func(method string, p map[string]any) (any, bool) {
		return map[string]any{"requirements": nil}, method == "configRequirements/read"
	})
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := h.SetModes(ctx, h.ThreadID, proto.ModeBypass, ""); h.Code(err) != proto.CodeModesCodexUnconfirmed {
		t.Fatalf("empty response was not proof: %v", err)
	}
	if !h.Thread(h.ThreadID).Permissions.Uncertain() || h.SendCodex(t.Context(), h.ThreadID, "next", nil) == nil || f.Count("turn/start") != 0 {
		t.Fatal("unverified permissions allowed a turn")
	}
}

func CheckAgentPermissionGuards(t *testing.T, setup func(*testing.T) RemoteSettings) {
	for _, name := range []string{"managed", "readonly", "subagent", "missing", "sandbox", "profile", "unsupported"} {
		t.Run(name, func(t *testing.T) {
			h := permissionPane(t, setup)
			f := h.Server
			switch name {
			case "managed":
				f.Respond(func(method string, p map[string]any) (any, bool) {
					return map[string]any{"requirements": map[string]any{"allowedSandboxModes": []string{"workspace-write"}}}, method == "configRequirements/read"
				})
			case "readonly":
				h.Guard(name)
			case "unsupported":
				f.Reject("thread/settings/update", -32601)
			default:
				h.Guard(name)
			}
			err := h.SetModel(t.Context(), h.ThreadID, "second", proto.ModeBypass, "high")
			if err == nil || h.Pending(h.ThreadID) != "" || name != "unsupported" && len(permissionWrites(f)) != 0 {
				t.Fatalf("unsafe request: %v, %v", err, permissionWrites(f))
			}
			if row := h.Row(t, h.ThreadID); row.Capabilities != nil && row.Capabilities.PermissionModes != 0 {
				t.Fatalf("unsafe capabilities: %+v", row.Capabilities)
			}
		})
	}
}

func CheckSettingsReadbackMismatch(t *testing.T, setup func(*testing.T) RemoteSettings) {
	h := permissionPane(t, setup)
	f := h.Server
	f.Respond(func(method string, p map[string]any) (any, bool) {
		return map[string]any{"thread": map[string]any{"id": h.ThreadID, "model": "first", "reasoningEffort": "low"}}, method == "thread/read"
	})
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := h.SetModel(ctx, h.ThreadID, "second", "", "high"); h.Code(err) != proto.CodeModesCodexUnconfirmed {
		t.Fatalf("ack without application: %v", err)
	}
}
