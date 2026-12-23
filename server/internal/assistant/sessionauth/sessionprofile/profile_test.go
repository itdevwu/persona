package sessionprofile_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth/sessionprofile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type memProfileStore struct {
	mu       sync.Mutex
	data     map[string]json.RawMessage
	readErr  error
	saveErr  error
	failNext int
}

func (m *memProfileStore) Setting(_ context.Context, key string, out any) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.readErr != nil {
		return false, m.readErr
	}
	raw, ok := m.data[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (m *memProfileStore) PutSetting(_ context.Context, key string, v any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failNext > 0 {
		m.failNext--
		return errors.New("injected store write failure")
	}
	if m.saveErr != nil {
		return m.saveErr
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if m.data == nil {
		m.data = map[string]json.RawMessage{}
	}
	m.data[key] = raw
	return nil
}

func TestValidateStartRules(t *testing.T) {
	// Default profile with empty prompt stays completely inactive.
	spec, err := sessionprofile.ValidateStart(assistantwire.SessionProfileDefault, "", false, false, false, "")
	if err != nil {
		t.Fatalf("default start rejected: %v", err)
	}
	if spec.Active() || spec.FormattedPrompt() != "" {
		t.Fatalf("default start unexpectedly active: %+v", spec)
	}

	// Whitespace-only prompt on default profile must be explicitly rejected (no silent ignore).
	if _, err := sessionprofile.ValidateStart(assistantwire.SessionProfileDefault, "   \n\t ", false, false, false, ""); err == nil {
		t.Fatal("expected ordinary session with whitespace-only system_prompt to be rejected")
	}
	if _, err := sessionprofile.ValidateStart(assistantwire.SessionProfileDefault, "   \n\t ", true, false, false, ""); err == nil {
		t.Fatal("expected main session with whitespace-only system_prompt to be rejected")
	}
	if !sessionprofile.RequiresOwnerRole(assistantwire.SessionProfileDefault, "   \n\t ") {
		t.Fatal("RequiresOwnerRole must treat non-empty whitespace system_prompt as privileged input")
	}

	// Router session without custom prompt (empty or whitespace-only) is valid and leaves FormattedPrompt empty.
	spec, err = sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "   ", false, false, false, "")
	if err != nil {
		t.Fatalf("router without prompt rejected: %v", err)
	}
	if !spec.IsRouter() || spec.RawPrompt() != "" || spec.FormattedPrompt() != "" {
		t.Fatalf("router without prompt: %+v", spec)
	}

	// Router session with custom prompt wraps with non-override safety boundary header.
	spec, err = sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "  Route urgent owner triage only.  ", false, false, false, "")
	if err != nil {
		t.Fatalf("router with prompt rejected: %v", err)
	}
	if !spec.IsRouter() || spec.RawPrompt() != "Route urgent owner triage only." {
		t.Fatalf("unexpected spec: %+v", spec)
	}
	if !strings.HasPrefix(spec.FormattedPrompt(), sessionprofile.SafetyBoundaryHeader+"\n\n") ||
		!strings.HasSuffix(spec.FormattedPrompt(), "Route urgent owner triage only.") {
		t.Fatalf("formatted prompt missing safety boundary framing: %q", spec.FormattedPrompt())
	}

	// Invalid combinations must fail closed.
	invalid := []struct {
		name    string
		profile assistantwire.SessionProfile
		prompt  string
		main    bool
		guest   bool
		task    bool
		space   string
	}{
		{name: "unknown profile", profile: assistantwire.SessionProfile("custom")},
		{name: "prompt without router profile", profile: assistantwire.SessionProfileDefault, prompt: "override me"},
		{name: "whitespace prompt without router profile", profile: assistantwire.SessionProfileDefault, prompt: " \t\n"},
		{name: "router with main", profile: assistantwire.SessionProfileRouter, main: true},
		{name: "router with guest", profile: assistantwire.SessionProfileRouter, guest: true},
		{name: "router with space", profile: assistantwire.SessionProfileRouter, space: "health"},
		{name: "router with managed task", profile: assistantwire.SessionProfileRouter, task: true},
		{name: "prompt with NUL byte", profile: assistantwire.SessionProfileRouter, prompt: "bad\x00prompt"},
		{name: "prompt with ESC control char", profile: assistantwire.SessionProfileRouter, prompt: "bad\x1bprompt"},
		{name: "prompt with DEL control char", profile: assistantwire.SessionProfileRouter, prompt: "bad\x7fprompt"},
		{name: "prompt with C1 control char", profile: assistantwire.SessionProfileRouter, prompt: "bad\u0085prompt"},
		{name: "prompt with invalid UTF-8", profile: assistantwire.SessionProfileRouter, prompt: string([]byte{0xff, 0xfe})},
		{name: "prompt over size cap", profile: assistantwire.SessionProfileRouter, prompt: strings.Repeat("a", assistantwire.MaxSystemPromptBytes+1)},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := sessionprofile.ValidateStart(tc.profile, tc.prompt, tc.main, tc.guest, tc.task, tc.space); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestResolveStartPermissionModeForRouter(t *testing.T) {
	spec, err := sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "", false, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	routerCtx := sessionprofile.WithStartSpec(t.Context(), spec)

	// Non-router context is untouched.
	if mode, handled, err := sessionprofile.ResolveStartPermissionMode(t.Context(), "bypassPermissions"); handled || err != nil || mode != "" {
		t.Fatalf("non-router context altered: mode=%q handled=%v err=%v", mode, handled, err)
	}
	// Router context defaults to "default" (never bypassPermissions).
	if mode, handled, err := sessionprofile.ResolveStartPermissionMode(routerCtx, ""); !handled || err != nil || mode != "default" {
		t.Fatalf("router default mode: mode=%q handled=%v err=%v", mode, handled, err)
	}
	if mode, handled, err := sessionprofile.ResolveStartPermissionMode(routerCtx, "default"); !handled || err != nil || mode != "default" {
		t.Fatalf("router explicit default mode: mode=%q handled=%v err=%v", mode, handled, err)
	}
	// Router context refuses bypassPermissions / auto / acceptEdits escalation.
	for _, bad := range []string{"bypassPermissions", "auto", "acceptEdits", "full"} {
		_, handled, err := sessionprofile.ResolveStartPermissionMode(routerCtx, bad)
		var re *rpc.Error
		if !handled || !errors.As(err, &re) || re.Code != assistantwire.CodeRouterPermissionUnsupported {
			t.Fatalf("router mode %q: handled=%v err=%v, want code %s", bad, handled, err, assistantwire.CodeRouterPermissionUnsupported)
		}
	}
}

func TestApplyStartParamsNodeCompatibility(t *testing.T) {
	withPrompt, err := sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "Classify incoming signals.", false, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	withoutPrompt, err := sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "", false, false, false, "")
	if err != nil {
		t.Fatal(err)
	}

	// Capable node gets manager-attested router profile and framed system_prompt.
	p := map[string]any{
		assistantwire.SessionProfileParam: "spoofed",
		assistantwire.SystemPromptParam:   "caller spoofed",
	}
	if err := sessionprofile.ApplyStartParams(p, withPrompt, true); err != nil {
		t.Fatalf("capable node failed: %v", err)
	}
	if p[assistantwire.SessionProfileParam] != string(assistantwire.SessionProfileRouter) {
		t.Fatalf("session_profile = %v", p[assistantwire.SessionProfileParam])
	}
	if p[assistantwire.SystemPromptParam] != withPrompt.FormattedPrompt() {
		t.Fatalf("system_prompt = %q, want %q", p[assistantwire.SystemPromptParam], withPrompt.FormattedPrompt())
	}

	// Old node with explicit custom prompt fails with coded error before touching the node.
	pOld := map[string]any{assistantwire.SystemPromptParam: "spoofed"}
	err = sessionprofile.ApplyStartParams(pOld, withPrompt, false)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeSystemPromptUnsupported {
		t.Fatalf("old node with custom prompt err = %v, want code %s", err, assistantwire.CodeSystemPromptUnsupported)
	}
	if _, ok := pOld[assistantwire.SystemPromptParam]; ok {
		t.Fatalf("spoofed system_prompt survived refusal: %v", pOld)
	}

	// Old node without custom prompt MUST ALSO fail closed so built-in tool isolation cannot be bypassed.
	pOldEmpty := map[string]any{assistantwire.SessionProfileParam: "spoofed", assistantwire.SystemPromptParam: "spoofed"}
	err = sessionprofile.ApplyStartParams(pOldEmpty, withoutPrompt, false)
	if !errors.As(err, &re) || re.Code != assistantwire.CodeRouterRuntimeUnsupported {
		t.Fatalf("old node without custom prompt err = %v, want code %s", err, assistantwire.CodeRouterRuntimeUnsupported)
	}
	if !callerror.StartNotSent(err) {
		t.Fatalf("old node refusal must mark delivered=none for StartNotSent: %v", err)
	}
	if _, ok := pOldEmpty[assistantwire.SessionProfileParam]; ok {
		t.Fatalf("refused old node should strip session_profile: %v", pOldEmpty)
	}
	if _, ok := pOldEmpty[assistantwire.SystemPromptParam]; ok {
		t.Fatalf("refused old node should strip system_prompt: %v", pOldEmpty)
	}
}

func TestBookPersistencePreStartReservationFailClosedAndSendParams(t *testing.T) {
	ctx := t.Context()
	st := &memProfileStore{}
	var book sessionprofile.Book
	same := func(a, b string) bool { return a == b }

	spec, err := sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "Triage focus mode.", false, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	emptyPromptSpec, err := sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "", false, false, false, "")
	if err != nil {
		t.Fatal(err)
	}

	// Pre-start PrepareStart fails closed before calling node when store write fails.
	failStore := &memProfileStore{saveErr: errors.New("disk full")}
	if _, _, err := book.PrepareStart(ctx, failStore, "box", "", "op-fail", spec, func() string { return "pre-fail" }); err == nil {
		t.Fatal("expected PrepareStart to fail closed when store write fails")
	}

	// Pre-start PrepareStart durably writes both preassigned binding and op_id intent BEFORE node runs.
	preID, finish, err := book.PrepareStart(ctx, st, "box", "", "op-1", spec, func() string { return "pre-1" })
	if err != nil || preID != "pre-1" {
		t.Fatalf("PrepareStart failed: preID=%q err=%v", preID, err)
	}
	// Fresh Book after simulated crash immediately sees pre-1 as router, while unrelated ordinary sessions on the
	// same machine remain unaffected by the residual pending entry.
	var crashed sessionprofile.Book
	got, ok, err := crashed.Lookup(ctx, st, "box", "pre-1", same)
	if err != nil || !ok || !got.Profile().IsRouter() || got.SystemPrompt() != "Triage focus mode." {
		t.Fatalf("post-crash preassigned lookup: got=%+v ok=%v err=%v", got, ok, err)
	}
	if gotOrd, okOrd, errOrd := crashed.Lookup(ctx, st, "box", "ordinary-unrelated", same); errOrd != nil || okOrd || gotOrd.Profile().IsRouter() {
		t.Fatalf("residual pending must not break unrelated ordinary session: got=%+v ok=%v err=%v", gotOrd, okOrd, errOrd)
	}

	// Commit under actual node session ID clears pending op and persists final binding.
	if err := finish("box", "rt-1", nil); err != nil {
		t.Fatalf("finish commit failed: %v", err)
	}

	// Reload in a fresh Book instance to verify persistence across restarts.
	var reloaded sessionprofile.Book
	got, ok, err = reloaded.Lookup(ctx, st, "box", "rt-1", same)
	if err != nil || !ok || !got.Profile().IsRouter() || got.SystemPrompt() != "Triage focus mode." {
		t.Fatalf("reloaded lookup: got=%+v ok=%v err=%v", got, ok, err)
	}

	// Role mutation guard refuses assigning a router session to main/leader/etc.
	if err := reloaded.CheckRoleChange(ctx, st, "rt-1", "main"); !errors.Is(err, sessionprofile.ErrRouterRoleConflict) {
		t.Fatalf("CheckRoleChange(rt-1) = %v, want ErrRouterRoleConflict", err)
	}
	if err := reloaded.CheckRoleChange(ctx, st, "ordinary-1", "main"); err != nil {
		t.Fatalf("CheckRoleChange(ordinary-1) unexpectedly failed: %v", err)
	}

	// Subsequent sends re-attach framed prompt on capable nodes.
	pCapable := map[string]any{"text": "hi", assistantwire.SystemPromptParam: "spoof"}
	if err := reloaded.ApplySendParams(ctx, st, "box", "rt-1", pCapable, true, same); err != nil {
		t.Fatalf("capable send failed: %v", err)
	}
	if pCapable[assistantwire.SystemPromptParam] != spec.FormattedPrompt() ||
		pCapable[assistantwire.SessionProfileParam] != string(assistantwire.SessionProfileRouter) {
		t.Fatalf("capable router send params: %v", pCapable)
	}

	// Subsequent send to a router with non-empty system_prompt on a downgraded/old node MUST fail closed, never silently drop.
	pDowngraded := map[string]any{"text": "hi", assistantwire.SystemPromptParam: "spoof"}
	err = reloaded.ApplySendParams(ctx, st, "box", "rt-1", pDowngraded, false, same)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeSystemPromptUnsupported {
		t.Fatalf("downgraded send with custom prompt err = %v, want code %s", err, assistantwire.CodeSystemPromptUnsupported)
	}
	if _, ok := pDowngraded[assistantwire.SystemPromptParam]; ok {
		t.Fatalf("downgraded node received system_prompt: %v", pDowngraded)
	}

	// Subsequent send to a router WITHOUT custom prompt on an old node MUST ALSO fail closed.
	if err := reloaded.Commit(ctx, st, "box", "rt-empty", "", "", emptyPromptSpec); err != nil {
		t.Fatal(err)
	}
	pDowngradedEmpty := map[string]any{"text": "hi"}
	err = reloaded.ApplySendParams(ctx, st, "box", "rt-empty", pDowngradedEmpty, false, same)
	if !errors.As(err, &re) || re.Code != assistantwire.CodeRouterRuntimeUnsupported {
		t.Fatalf("downgraded send without custom prompt err = %v, want code %s", err, assistantwire.CodeRouterRuntimeUnsupported)
	}
	if _, ok := pDowngradedEmpty[assistantwire.SessionProfileParam]; ok {
		t.Fatalf("downgraded node should omit session_profile: %v", pDowngradedEmpty)
	}

	// Ordinary sessions always strip spoofed fields.
	pOrdinary := map[string]any{"text": "hi", assistantwire.SystemPromptParam: "spoof", assistantwire.SessionProfileParam: "router"}
	if err := reloaded.ApplySendParams(ctx, st, "box", "ordinary-1", pOrdinary, true, same); err != nil {
		t.Fatalf("ordinary send failed: %v", err)
	}
	if len(pOrdinary) != 1 || pOrdinary["text"] != "hi" {
		t.Fatalf("ordinary send kept spoofed router fields: %v", pOrdinary)
	}

	// Commit write failure after reservation returns error and guards rt-2 fail-closed in memory
	// without breaking unrelated ordinary sessions.
	pre2, finish2, err := reloaded.PrepareStart(ctx, st, "box", "", "op-2", spec, func() string { return "pre-2" })
	if err != nil || pre2 != "pre-2" {
		t.Fatalf("PrepareStart 2 failed: %v", err)
	}
	st.failNext = 1
	if err := finish2("box", "rt-2", nil); err == nil {
		t.Fatal("expected Commit failure to propagate error")
	}
	if _, _, err := reloaded.Lookup(ctx, st, "box", "rt-2", same); err == nil {
		t.Fatal("expected fail-closed lookup for rt-2 after Commit write failure")
	}
	if _, okOrd, errOrd := reloaded.Lookup(ctx, st, "box", "ordinary-1", same); errOrd != nil || okOrd {
		t.Fatalf("unrelated ordinary session affected by rt-2 Commit failure: ok=%v err=%v", okOrd, errOrd)
	}
	var afterCommitFail sessionprofile.Book
	if err := afterCommitFail.Commit(ctx, st, "box", "rt-2", "", "op-2", spec); err != nil {
		t.Fatalf("reconciliation commit failed: %v", err)
	}
	// Reconciliation with empty preassigned arg must still have removed pre-2 via pending[op-2].
	if _, okPre2, errPre2 := afterCommitFail.Lookup(ctx, st, "box", "pre-2", same); errPre2 != nil || okPre2 {
		t.Fatalf("reconcile commit leaked preassigned placeholder pre-2: ok=%v err=%v", okPre2, errPre2)
	}

	// Unreadable store fails closed on lookup and role-change check.
	var broken sessionprofile.Book
	if _, _, err := broken.Lookup(ctx, &memProfileStore{readErr: errors.New("db down")}, "box", "rt-1", same); err == nil {
		t.Fatal("expected fail-closed error when store read fails")
	}
	if err := broken.CheckRoleChange(ctx, &memProfileStore{readErr: errors.New("db down")}, "box", "main"); err == nil {
		t.Fatal("expected fail-closed error from CheckRoleChange when store read fails")
	}
}

func TestPrepareStartReleaseUsesStartNotSentAndPropagatesReleaseError(t *testing.T) {
	ctx := t.Context()
	spec, err := sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "Route safely.", false, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	same := func(a, b string) bool { return a == b }

	// Ambiguous / outcome-unknown RPC errors must NOT release the reservation.
	ambiguous := []struct {
		name string
		err  error
	}{
		{name: "start_outcome_unknown", err: &rpc.Error{Code: proto.CodeStartOutcomeUnknown, Message: "unknown"}},
		{name: "assistant_in_doubt", err: &rpc.Error{Code: assistantwire.CodeAssistantInDoubt, Message: "in doubt"}},
		{name: "node_closed", err: &rpc.Error{Code: devicewire.CodeNodeClosed, Message: "closed"}},
		{name: "agy_start_timeout", err: &rpc.Error{Code: proto.CodeAgyStartTimeout, Message: "timed out"}},
		{name: "generic_rpc_error_without_delivered_none", err: &rpc.Error{Code: "internal", Message: "boom"}},
		{name: "delivered_unknown", err: &rpc.Error{Code: "x", Message: "m", Data: json.RawMessage(`{"delivered":"unknown"}`)}},
		{name: "delivered_yes", err: &rpc.Error{Code: "x", Message: "m", Data: json.RawMessage(`{"delivered":"yes"}`)}},
		{name: "deadline_exceeded", err: context.DeadlineExceeded},
		{name: "rpc_closed", err: rpc.ErrClosed},
		{name: "rpc_dropped", err: rpc.ErrDropped},
	}
	for _, tc := range ambiguous {
		t.Run("keep_"+tc.name, func(t *testing.T) {
			st := &memProfileStore{}
			var book sessionprofile.Book
			pre, finish, err := book.PrepareStart(ctx, st, "box", "", "op-amb", spec, func() string { return "pre-amb" })
			if err != nil || pre != "pre-amb" {
				t.Fatalf("PrepareStart: pre=%q err=%v", pre, err)
			}
			if err := finish("box", "", tc.err); err != nil {
				t.Fatalf("finish ambiguous error unexpectedly returned %v", err)
			}
			var check sessionprofile.Book
			got, ok, err := check.Lookup(ctx, st, "box", "pre-amb", same)
			if err != nil || !ok || !got.Profile().IsRouter() {
				t.Fatalf("ambiguous error %s prematurely deleted reservation: got=%+v ok=%v err=%v", tc.name, got, ok, err)
			}
		})
	}

	// Definite StartNotSent errors release the reservation cleanly.
	notSent := []struct {
		name string
		err  error
	}{
		{name: "rpc_not_sent", err: rpc.ErrNotSent},
		{name: "rpc_not_written", err: rpc.ErrNotWritten},
		{name: "machine_offline", err: &rpc.Error{Code: devicewire.CodeMachineOffline, Message: "offline"}},
		{name: "delivered_none", err: &rpc.Error{Code: "refused", Message: "nope", Data: json.RawMessage(`{"delivered":"none"}`)}},
	}
	for _, tc := range notSent {
		t.Run("release_"+tc.name, func(t *testing.T) {
			st := &memProfileStore{}
			var book sessionprofile.Book
			pre, finish, err := book.PrepareStart(ctx, st, "box", "", "op-ns", spec, func() string { return "pre-ns" })
			if err != nil || pre != "pre-ns" {
				t.Fatalf("PrepareStart: pre=%q err=%v", pre, err)
			}
			if err := finish("box", "", tc.err); err != nil {
				t.Fatalf("finish not-sent error returned %v", err)
			}
			var check sessionprofile.Book
			if _, ok, err := check.Lookup(ctx, st, "box", "pre-ns", same); err != nil || ok {
				t.Fatalf("StartNotSent error %s left reservation behind: ok=%v err=%v", tc.name, ok, err)
			}
		})
	}

	// Store failure during ReleaseUnstarted must NOT be swallowed by finish.
	t.Run("release_error_propagated", func(t *testing.T) {
		st := &memProfileStore{}
		var book sessionprofile.Book
		_, finish, err := book.PrepareStart(ctx, st, "box", "", "op-rel-err", spec, func() string { return "pre-rel-err" })
		if err != nil {
			t.Fatal(err)
		}
		st.failNext = 1
		relErr := finish("box", "", rpc.ErrNotSent)
		if relErr == nil {
			t.Fatal("expected ReleaseUnstarted write failure to propagate from finish")
		}
		joined := sessionprofile.JoinFinishError(rpc.ErrNotSent, relErr)
		if !errors.Is(joined, rpc.ErrNotSent) || !strings.Contains(joined.Error(), "injected store write failure") {
			t.Fatalf("JoinFinishError lost error detail: %v", joined)
		}
		if got := sessionprofile.JoinFinishError(rpc.ErrNotSent, nil); got != rpc.ErrNotSent {
			t.Fatalf("JoinFinishError with nil finishErr wrapped base error: %v", got)
		}
	})
}

func TestResidualPendingDoesNotAffectOrdinarySessionAndExpiresByTTL(t *testing.T) {
	ctx := t.Context()
	st := &memProfileStore{}
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	var book sessionprofile.Book
	book.SetClock(func() time.Time { return now })
	book.SetPendingTTL(5 * time.Minute)
	same := func(a, b string) bool { return a == b }

	spec, err := sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "Route only.", false, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	// Commit a confirmed router session first.
	if err := book.Commit(ctx, st, "box", "rt-confirmed", "", "", spec); err != nil {
		t.Fatal(err)
	}
	// Reserve an uncommitted pending router start on the same machine.
	if err := book.Reserve(ctx, st, "box", "pre-stale", "op-stale", spec); err != nil {
		t.Fatal(err)
	}

	// Unrelated ordinary session on the same machine must NOT be impacted by residual pending.
	if _, ok, err := book.Lookup(ctx, st, "box", "ordinary-existing", same); err != nil || ok {
		t.Fatalf("ordinary session impacted by residual pending: ok=%v err=%v", ok, err)
	}
	// Before TTL expiry, exact preassigned ID still matches.
	if got, ok, err := book.Lookup(ctx, st, "box", "pre-stale", same); err != nil || !ok || !got.Profile().IsRouter() {
		t.Fatalf("exact preassigned lookup failed before TTL: got=%+v ok=%v err=%v", got, ok, err)
	}

	// Advance clock past TTL and run PruneExpiredPending.
	now = now.Add(6 * time.Minute)
	pruned, err := book.PruneExpiredPending(ctx, st)
	if err != nil || pruned != 1 {
		t.Fatalf("PruneExpiredPending = (%d, %v), want (1, nil)", pruned, err)
	}
	// Verify pending map in store is now empty while confirmed router binding stays intact.
	var stored struct {
		Bindings map[string]json.RawMessage `json:"bindings"`
		Pending  map[string]json.RawMessage `json:"pending"`
	}
	found, err := st.Setting(ctx, sessionprofile.SettingsKey, &stored)
	if err != nil || !found {
		t.Fatalf("read stored state: found=%v err=%v", found, err)
	}
	if len(stored.Pending) != 0 {
		t.Fatalf("expired pending entry survived prune: %v", stored.Pending)
	}
	if _, ok := stored.Bindings["rt-confirmed"]; !ok {
		t.Fatalf("confirmed router binding was unexpectedly removed by pending prune: %v", stored.Bindings)
	}
	got, ok, err := book.Lookup(ctx, st, "box", "rt-confirmed", same)
	if err != nil || !ok || !got.Profile().IsRouter() {
		t.Fatalf("confirmed router lookup after prune: got=%+v ok=%v err=%v", got, ok, err)
	}
}

func TestConcurrentRouterStartsStrictIsolationAndAmbiguityRefusal(t *testing.T) {
	ctx := t.Context()
	st := &memProfileStore{}
	var book sessionprofile.Book
	same := func(a, b string) bool { return a == b }

	specA, err := sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "Prompt Alpha", false, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	specB, err := sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "Prompt Beta", false, false, false, "")
	if err != nil {
		t.Fatal(err)
	}

	releaseA := book.BeginStart("box", "pre-alpha", specA)
	defer releaseA()
	releaseB := book.BeginStart("box", "pre-beta", specB)
	defer releaseB()

	// Exact matches stay strictly isolated across repeated lookups (no map-order cross-contamination).
	for i := 0; i < 20; i++ {
		gotA, okA, errA := book.Lookup(ctx, st, "box", "pre-alpha", same)
		if errA != nil || !okA || gotA.SystemPrompt() != "Prompt Alpha" {
			t.Fatalf("iter %d pre-alpha lookup: got=%+v ok=%v err=%v", i, gotA, okA, errA)
		}
		gotB, okB, errB := book.Lookup(ctx, st, "box", "pre-beta", same)
		if errB != nil || !okB || gotB.SystemPrompt() != "Prompt Beta" {
			t.Fatalf("iter %d pre-beta lookup: got=%+v ok=%v err=%v", i, gotB, okB, errB)
		}
	}

	// Unmatched session ID while multiple router starts are in flight MUST fail closed rather than
	// nondeterministically picking Prompt Alpha or Prompt Beta.
	for i := 0; i < 20; i++ {
		if got, ok, err := book.Lookup(ctx, st, "box", "rt-unmatched", same); err == nil {
			t.Fatalf("iter %d unmatched concurrent router start must fail closed, got=(%+v, %v)", i, got, ok)
		}
		p := map[string]any{"text": "hello", assistantwire.SystemPromptParam: "spoof"}
		if err := book.ApplySendParams(ctx, st, "box", "rt-unmatched", p, true, same); err == nil {
			t.Fatalf("iter %d ApplySendParams for unmatched concurrent router start must fail closed: %v", i, p)
		}
		if _, hasPrompt := p[assistantwire.SystemPromptParam]; hasPrompt {
			t.Fatalf("spoofed system_prompt leaked after ambiguity error: %v", p)
		}
	}
}

func TestReconcileRetryAndForgetSessionCleanup(t *testing.T) {
	ctx := t.Context()
	st := &memProfileStore{}
	var book sessionprofile.Book
	same := func(a, b string) bool { return a == b }

	spec, err := sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "Reconcile prompt.", false, false, false, "")
	if err != nil {
		t.Fatal(err)
	}

	// Initial attempt reserves pre-1 under op-rec.
	if err := book.Reserve(ctx, st, "box", "pre-1", "op-rec", spec); err != nil {
		t.Fatal(err)
	}
	// Retry of same op-rec with a fresh preassigned ID replaces pre-1 rather than leaking it.
	if err := book.Reserve(ctx, st, "box", "pre-2", "op-rec", spec); err != nil {
		t.Fatal(err)
	}
	if _, ok1, err1 := book.Lookup(ctx, st, "box", "pre-1", same); err1 != nil || ok1 {
		t.Fatalf("superseded placeholder pre-1 leaked after op retry: ok=%v err=%v", ok1, err1)
	}

	// Reconcile commit passes empty preassignedSession (just like reconcileAppConversationStart);
	// Commit must recover pre-2 from pending[op-rec] and delete both pre-2 and op-rec.
	if err := book.Commit(ctx, st, "box", "rt-final", "", "op-rec", spec); err != nil {
		t.Fatal(err)
	}
	if _, ok2, err2 := book.Lookup(ctx, st, "box", "pre-2", same); err2 != nil || ok2 {
		t.Fatalf("reconcile commit leaked pre-2 placeholder: ok=%v err=%v", ok2, err2)
	}
	got, ok, err := book.Lookup(ctx, st, "box", "rt-final", same)
	if err != nil || !ok || !got.Profile().IsRouter() || got.SystemPrompt() != "Reconcile prompt." {
		t.Fatalf("committed rt-final lookup: got=%+v ok=%v err=%v", got, ok, err)
	}

	// ForgetSession removes durable bindings and any matching pending entry on conversation delete.
	if err := book.ForgetSession(ctx, st, "rt-final"); err != nil {
		t.Fatalf("ForgetSession failed: %v", err)
	}
	var reloaded sessionprofile.Book
	if _, okAfter, errAfter := reloaded.Lookup(ctx, st, "box", "rt-final", same); errAfter != nil || okAfter {
		t.Fatalf("ForgetSession did not clear rt-final: ok=%v err=%v", okAfter, errAfter)
	}
}

func TestExternalRuntimeFinalIDAttestationAndStartStatusRecovery(t *testing.T) {
	ctx := t.Context()
	same := func(a, b string) bool { return a == b }

	specA, err := sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "External triage A.", false, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	specB, err := sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "External triage B.", false, false, false, "")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Outcome-unknown external runtime start leaves preassigned + pending[opID] after inflight ends.
	st := &memProfileStore{}
	var book sessionprofile.Book
	assigned, finish, err := book.PrepareStart(ctx, st, "box", "pre-ext-1", "op-ext-1", specA, nil)
	if err != nil || assigned != "pre-ext-1" {
		t.Fatalf("PrepareStart = (%q, %v)", assigned, err)
	}
	releaseInflight := book.BeginStart("box", assigned, specA)
	if err := finish("box", "", &rpc.Error{Code: proto.CodeStartOutcomeUnknown, Message: "unknown"}); err != nil {
		t.Fatalf("finish ambiguous: %v", err)
	}
	releaseInflight()

	// Unrelated ordinary session on the same machine stays unaffected (not router, no error).
	if got, ok, err := book.Lookup(ctx, st, "box", "ord-unrelated", same); err != nil || ok {
		t.Fatalf("ordinary session lookup with residual pending = (%+v, %v, %v), want (zero, false, nil)", got, ok, err)
	}

	// Node-attested Lookup for finalID != preassignedID matches exact opID/preassignedID,
	// durably commits finalID, and cleans up pending[opID] and reserved pre-ext-1.
	attCtx := sessionprofile.WithNodeAttestation(ctx, assistantwire.SessionProfileRouter, "op-ext-1", "pre-ext-1")
	got, ok, err := book.Lookup(attCtx, st, "box", "rt-ext-final-1", same)
	if err != nil || !ok || !got.Profile().IsRouter() || got.SystemPrompt() != "External triage A." {
		t.Fatalf("attested recovery lookup = (%+v, %v, %v)", got, ok, err)
	}
	// Reloaded book WITHOUT attestation now sees rt-ext-final-1 durably and no longer sees pre-ext-1.
	var reloaded sessionprofile.Book
	gotReloaded, okReloaded, errReloaded := reloaded.Lookup(ctx, st, "box", "rt-ext-final-1", same)
	if errReloaded != nil || !okReloaded || !gotReloaded.Profile().IsRouter() || gotReloaded.SystemPrompt() != "External triage A." {
		t.Fatalf("reloaded finalID lookup = (%+v, %v, %v)", gotReloaded, okReloaded, errReloaded)
	}
	if _, okPre, errPre := reloaded.Lookup(ctx, st, "box", "pre-ext-1", same); errPre != nil || okPre {
		t.Fatalf("preassigned placeholder pre-ext-1 leaked after attestation recovery: ok=%v err=%v", okPre, errPre)
	}

	// 2. Without X-Persona-Op-Id (opID == ""), node-attested preassignedSession alone still recovers finalID.
	stNoOp := &memProfileStore{}
	var bookNoOp sessionprofile.Book
	if err := bookNoOp.Reserve(ctx, stNoOp, "box", "pre-noop", "", specA); err != nil {
		t.Fatal(err)
	}
	noOpAttCtx := sessionprofile.WithNodeAttestation(ctx, assistantwire.SessionProfileRouter, "", "pre-noop")
	gotNoOp, okNoOp, errNoOp := bookNoOp.Lookup(noOpAttCtx, stNoOp, "box", "rt-noop-final", same)
	if errNoOp != nil || !okNoOp || !gotNoOp.Profile().IsRouter() || gotNoOp.SystemPrompt() != "External triage A." {
		t.Fatalf("preassigned-only recovery = (%+v, %v, %v)", gotNoOp, okNoOp, errNoOp)
	}
	if _, okPre, errPre := bookNoOp.Lookup(ctx, stNoOp, "box", "pre-noop", same); errPre != nil || okPre {
		t.Fatalf("pre-noop placeholder leaked: ok=%v err=%v", okPre, errPre)
	}

	// 3. Concurrent ambiguous router starts stay strictly isolated by correlation metadata and fail closed
	// when uncorrelatable or conflicting attestation arrives.
	stConc := &memProfileStore{}
	var bookConc sessionprofile.Book
	if err := bookConc.Reserve(ctx, stConc, "box", "pre-ca", "op-ca", specA); err != nil {
		t.Fatal(err)
	}
	if err := bookConc.Reserve(ctx, stConc, "box", "pre-cb", "op-cb", specB); err != nil {
		t.Fatal(err)
	}
	// Attestation without correlation IDs while 2 router intents exist MUST fail closed.
	uncorrCtx := sessionprofile.WithNodeAttestation(ctx, assistantwire.SessionProfileRouter, "", "")
	if _, _, err := bookConc.Lookup(uncorrCtx, stConc, "box", "rt-uncorr", same); err == nil {
		t.Fatal("uncorrelatable router attestation with 2 pending intents must fail closed")
	}
	// Crossed/conflicting opID + preassignedSession MUST fail closed.
	conflictCtx := sessionprofile.WithNodeAttestation(ctx, assistantwire.SessionProfileRouter, "op-ca", "pre-cb")
	if _, _, err := bookConc.Lookup(conflictCtx, stConc, "box", "rt-conflict", same); err == nil {
		t.Fatal("conflicting router attestation metadata must fail closed")
	}
	// Cross-machine opID MUST fail closed.
	crossMachineCtx := sessionprofile.WithNodeAttestation(ctx, assistantwire.SessionProfileRouter, "op-ca", "pre-ca")
	if _, _, err := bookConc.Lookup(crossMachineCtx, stConc, "other-box", "rt-cross", same); err == nil {
		t.Fatal("cross-machine router attestation must fail closed")
	}
	// Exact correlated recovery for A and B binds each with its own prompt and zero cross-contamination.
	gotCA, okCA, errCA := bookConc.Lookup(sessionprofile.WithNodeAttestation(ctx, assistantwire.SessionProfileRouter, "op-ca", "pre-ca"), stConc, "box", "rt-final-ca", same)
	if errCA != nil || !okCA || gotCA.SystemPrompt() != "External triage A." {
		t.Fatalf("correlated recovery A = (%+v, %v, %v)", gotCA, okCA, errCA)
	}
	gotCB, okCB, errCB := bookConc.Lookup(sessionprofile.WithNodeAttestation(ctx, assistantwire.SessionProfileRouter, "op-cb", "pre-cb"), stConc, "box", "rt-final-cb", same)
	if errCB != nil || !okCB || gotCB.SystemPrompt() != "External triage B." {
		t.Fatalf("correlated recovery B = (%+v, %v, %v)", gotCB, okCB, errCB)
	}

	// 4. Store write failure during attestation recovery marks uncommitted and fails closed.
	stFail := &memProfileStore{}
	var bookFail sessionprofile.Book
	if err := bookFail.Reserve(ctx, stFail, "box", "pre-fail", "op-fail", specA); err != nil {
		t.Fatal(err)
	}
	stFail.saveErr = errors.New("disk full")
	if _, _, err := bookFail.Lookup(sessionprofile.WithNodeAttestation(ctx, assistantwire.SessionProfileRouter, "op-fail", "pre-fail"), stFail, "box", "rt-fail-final", same); err == nil {
		t.Fatal("expected store failure during attestation recovery to fail closed")
	}
	stFail.saveErr = nil
	if _, _, err := bookFail.Lookup(ctx, stFail, "box", "rt-fail-final", same); err == nil {
		t.Fatal("subsequent lookup after failed recovery commit must remain fail-closed")
	}

	// 5. StartStatusLookup reconciliation recovers finalID even on plain Lookup / IsRouterSession
	// without node attestation while keeping ordinary sessions unaffected.
	stRec := &memProfileStore{}
	var bookRec sessionprofile.Book
	if err := bookRec.Reserve(ctx, stRec, "box", "pre-status", "op-status", specB); err != nil {
		t.Fatal(err)
	}
	queryNotFound := func(_ context.Context, _, _ string) (proto.StartStatus, bool) {
		return proto.StartStatus{State: proto.StartStatusUnknown}, true
	}
	if gotOrd, okOrd, errOrd := bookRec.Lookup(ctx, stRec, "box", "ord-plain", same, queryNotFound); errOrd != nil || okOrd {
		t.Fatalf("ordinary lookup during not_found start.status = (%+v, %v, %v)", gotOrd, okOrd, errOrd)
	}
	queryStarted := func(_ context.Context, machine, opID string) (proto.StartStatus, bool) {
		if machine == "box" && opID == "op-status" {
			return proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID("rt-status-final")}, true
		}
		return proto.StartStatus{State: proto.StartStatusUnknown}, true
	}
	gotRec, okRec, errRec := bookRec.Lookup(ctx, stRec, "box", "rt-status-final", same, queryStarted)
	if errRec != nil || !okRec || !gotRec.Profile().IsRouter() || gotRec.SystemPrompt() != "External triage B." {
		t.Fatalf("start.status reconciled lookup = (%+v, %v, %v)", gotRec, okRec, errRec)
	}
	if gotOrd2, okOrd2, errOrd2 := bookRec.Lookup(ctx, stRec, "box", "ord-plain", same, queryStarted); errOrd2 != nil || okOrd2 {
		t.Fatalf("ordinary lookup after reconciliation = (%+v, %v, %v)", gotOrd2, okOrd2, errOrd2)
	}
}

func TestCrossMachineFinalIDCollisionFailsClosed(t *testing.T) {
	ctx := t.Context()
	same := func(a, b string) bool { return a == b }
	emptySpec, err := sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "", false, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	promptASpec, err := sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "Machine A router.", false, false, false, "")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Cross-machine start.status recovery with empty prompt and no attestation must fail closed
	// on machine B, preserve machine A's binding, and never fall back to ordinary open visibility.
	st := &memProfileStore{}
	var book sessionprofile.Book
	if err := book.Commit(ctx, st, "box-a", "shared-x", "", "", emptySpec); err != nil {
		t.Fatalf("Commit box-a shared-x: %v", err)
	}
	if err := book.Reserve(ctx, st, "box-b", "pre-b", "op-b", emptySpec); err != nil {
		t.Fatalf("Reserve box-b op-b: %v", err)
	}
	queryStartedX := func(_ context.Context, machine, opID string) (proto.StartStatus, bool) {
		if machine == "box-b" && opID == "op-b" {
			return proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID("shared-x")}, true
		}
		return proto.StartStatus{State: proto.StartStatusUnknown}, true
	}
	if _, _, err := book.Lookup(ctx, st, "box-b", "shared-x", same, queryStartedX); !errors.Is(err, sessionprofile.ErrRouterMachineConflict) {
		t.Fatalf("cross-machine start.status recovery err = %v, want ErrRouterMachineConflict", err)
	}
	// Reloaded book (after hub restart) still fails closed on box-b without attestation or start.status,
	// while keeping box-a's router binding intact and leaving box-b ordinary sessions unaffected.
	var reloaded sessionprofile.Book
	if _, _, err := reloaded.Lookup(ctx, st, "box-b", "shared-x", same); !errors.Is(err, sessionprofile.ErrRouterMachineConflict) {
		t.Fatalf("reloaded box-b lookup err = %v, want ErrRouterMachineConflict", err)
	}
	gotA, okA, errA := reloaded.Lookup(ctx, st, "box-a", "shared-x", same)
	if errA != nil || !okA || !gotA.Profile().IsRouter() || gotA.MachineID() != "box-a" {
		t.Fatalf("box-a binding damaged by box-b collision: (%+v, %v, %v)", gotA, okA, errA)
	}
	if gotOrd, okOrd, errOrd := reloaded.Lookup(ctx, st, "box-b", "ord-b", same); errOrd != nil || okOrd {
		t.Fatalf("unrelated ordinary session on box-b affected: (%+v, %v, %v)", gotOrd, okOrd, errOrd)
	}
	// Scoped ForgetSession on box-b removes only box-b's conflict and keeps box-a's binding.
	if err := reloaded.ForgetSession(ctx, st, "shared-x", "box-b"); err != nil {
		t.Fatalf("ForgetSession(box-b): %v", err)
	}
	if gotA2, okA2, errA2 := reloaded.Lookup(ctx, st, "box-a", "shared-x", same); errA2 != nil || !okA2 || gotA2.MachineID() != "box-a" {
		t.Fatalf("box-a binding removed by box-b ForgetSession: (%+v, %v, %v)", gotA2, okA2, errA2)
	}

	// 2. Direct Commit on box-b for a finalID already confirmed on box-a must refuse overwrite,
	// fail closed durably on box-b, and keep box-a's prompt and binding untouched.
	stCommit := &memProfileStore{}
	var bookCommit sessionprofile.Book
	if err := bookCommit.Commit(ctx, stCommit, "box-a", "shared-commit", "", "", promptASpec); err != nil {
		t.Fatalf("Commit box-a shared-commit: %v", err)
	}
	if err := bookCommit.Reserve(ctx, stCommit, "box-b", "shared-commit", "op-res-b", emptySpec); !errors.Is(err, sessionprofile.ErrRouterMachineConflict) {
		t.Fatalf("Reserve cross-machine preassigned collision err = %v, want ErrRouterMachineConflict", err)
	}
	if err := bookCommit.Reserve(ctx, stCommit, "box-b", "pre-commit-b", "op-commit-b", emptySpec); err != nil {
		t.Fatalf("Reserve box-b: %v", err)
	}
	if err := bookCommit.Commit(ctx, stCommit, "box-b", "shared-commit", "pre-commit-b", "op-commit-b", emptySpec); !errors.Is(err, sessionprofile.ErrRouterMachineConflict) {
		t.Fatalf("Commit cross-machine collision err = %v, want ErrRouterMachineConflict", err)
	}
	var reloadedCommit sessionprofile.Book
	gotAC, okAC, errAC := reloadedCommit.Lookup(ctx, stCommit, "box-a", "shared-commit", same)
	if errAC != nil || !okAC || gotAC.MachineID() != "box-a" || gotAC.SystemPrompt() != "Machine A router." {
		t.Fatalf("box-a binding overwritten by cross-machine Commit: (%+v, %v, %v)", gotAC, okAC, errAC)
	}
	if _, _, err := reloadedCommit.Lookup(ctx, stCommit, "box-b", "shared-commit", same); !errors.Is(err, sessionprofile.ErrRouterMachineConflict) {
		t.Fatalf("reloaded box-b Commit conflict err = %v, want ErrRouterMachineConflict", err)
	}
	// Attested recovery from box-b also hits ErrRouterMachineConflict and preserves box-a.
	attCtxB := sessionprofile.WithNodeAttestation(ctx, assistantwire.SessionProfileRouter, "", "")
	if _, _, err := reloadedCommit.Lookup(attCtxB, stCommit, "box-b", "shared-commit", same); !errors.Is(err, sessionprofile.ErrRouterMachineConflict) {
		t.Fatalf("attested box-b lookup err = %v, want ErrRouterMachineConflict", err)
	}
}

func TestOrdinarySessionHotPathSkipsSlowPendingStartStatus(t *testing.T) {
	ctx := t.Context()
	same := func(a, b string) bool { return a == b }
	routerSpec, err := sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "Route only.", false, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	ordinarySpec, err := sessionprofile.ValidateStart(assistantwire.SessionProfileDefault, "", false, false, false, "")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Confirmed ordinary session (via PrepareStart non-router completion) and pre-existing ordinary
	// session observed before pending router ops skip start.status completely (0 probes, 0 wait).
	st := &memProfileStore{}
	var book sessionprofile.Book
	now := time.Date(2026, 12, 23, 18, 0, 0, 0, time.UTC)
	book.SetClock(func() time.Time { return now })
	book.SetReconcileTimeout(60 * time.Millisecond)
	book.SetProbeBackoff(5 * time.Second)

	_, finishOrd, err := book.PrepareStart(ctx, st, "box", "", "", ordinarySpec, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := finishOrd("box", "ord-started", nil); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := book.Lookup(ctx, st, "box", "ord-seen", same); err != nil || ok || got.Profile().IsRouter() {
		t.Fatalf("pre-observation lookup = (%+v, %v, %v)", got, ok, err)
	}

	// Reserve three pending router ops on the same machine AFTER ord-started and ord-seen.
	for _, id := range []string{"1", "2", "3"} {
		if err := book.Reserve(ctx, st, "box", "pre-slow-"+id, "op-slow-"+id, routerSpec); err != nil {
			t.Fatal(err)
		}
	}

	var blockingCalls atomic.Int32
	slowQuery := func(qctx context.Context, _, _ string) (proto.StartStatus, bool) {
		blockingCalls.Add(1)
		<-qctx.Done()
		return proto.StartStatus{}, false
	}

	for _, sid := range []string{"ord-started", "ord-seen"} {
		if _, ok, err := book.Lookup(ctx, st, "box", sid, same, slowQuery); err != nil || ok {
			t.Fatalf("Lookup(%s) = (ok=%v err=%v), want (false, nil)", sid, ok, err)
		}
		if isRouter, err := book.IsRouterSession(ctx, st, sid, slowQuery); err != nil || isRouter {
			t.Fatalf("IsRouterSession(%s) = (%v, %v), want (false, nil)", sid, isRouter, err)
		}
		if err := book.CheckRoleChange(ctx, st, sid, "main", slowQuery); err != nil {
			t.Fatalf("CheckRoleChange(%s) = %v, want nil", sid, err)
		}
		params := map[string]any{"text": "hi"}
		if err := book.ApplySendParams(ctx, st, "box", sid, params, true, same, slowQuery); err != nil {
			t.Fatalf("ApplySendParams(%s) = %v, want nil", sid, err)
		}
	}
	if got := blockingCalls.Load(); got != 0 {
		t.Fatalf("confirmed ordinary sessions triggered %d start.status probes, want 0", got)
	}

	// 2. Unseen ordinary session after restart with 3 slow pending ops: probes run concurrently
	// with bounded timeout + singleflight deduplication, then back off on timeout and cache
	// StartStatusUnknown per session while still catching a brand-new unattested router finalID.
	var restarted sessionprofile.Book
	restarted.SetClock(func() time.Time { return now })
	restarted.SetReconcileTimeout(60 * time.Millisecond)
	restarted.SetProbeBackoff(5 * time.Second)

	var concurrentCalls atomic.Int32
	slowConcurrent := func(qctx context.Context, _, _ string) (proto.StartStatus, bool) {
		concurrentCalls.Add(1)
		<-qctx.Done()
		return proto.StartStatus{}, false
	}

	startedAt := time.Now()
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range 4 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, ok, err := restarted.Lookup(ctx, st, "box", "ord-unseen", same, slowConcurrent)
			if err != nil || ok {
				errs[idx] = errors.New("unexpected router match or error")
			}
		}(i)
	}
	wg.Wait()
	elapsed := time.Since(startedAt)
	for i, e := range errs {
		if e != nil {
			t.Fatalf("concurrent caller %d failed: %v", i, e)
		}
	}
	if got := concurrentCalls.Load(); got != 3 {
		t.Fatalf("singleflight probe count across 4 callers x 3 ops = %d, want 3", got)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("concurrent bounded reconcile took %v, expected bounded non-serial wait", elapsed)
	}
	// Immediate repeat during probe backoff must issue 0 probes.
	if _, ok, err := restarted.Lookup(ctx, st, "box", "ord-unseen", same, slowConcurrent); err != nil || ok {
		t.Fatalf("backoff lookup = (%v, %v)", ok, err)
	}
	if got := concurrentCalls.Load(); got != 3 {
		t.Fatalf("backoff failed to suppress repeat probes: calls=%d, want 3", got)
	}

	// Advance past backoff: StartStatusUnknown is cached for ord-unseen so repeat lookups do 0 probes,
	// whereas a brand-new unattested router session still reconciles immediately.
	now = now.Add(6 * time.Second)
	var unknownCalls atomic.Int32
	unknownQuery := func(_ context.Context, _, _ string) (proto.StartStatus, bool) {
		unknownCalls.Add(1)
		return proto.StartStatus{State: proto.StartStatusUnknown}, true
	}
	if _, ok, err := restarted.Lookup(ctx, st, "box", "ord-unseen", same, unknownQuery); err != nil || ok {
		t.Fatalf("post-backoff unknown lookup = (%v, %v)", ok, err)
	}
	if got := unknownCalls.Load(); got != 3 {
		t.Fatalf("first post-backoff unknown probes = %d, want 3", got)
	}
	if _, ok, err := restarted.Lookup(ctx, st, "box", "ord-unseen", same, unknownQuery); err != nil || ok {
		t.Fatalf("second lookup for verified ordinary session = (%v, %v)", ok, err)
	}
	if got := unknownCalls.Load(); got != 3 {
		t.Fatalf("verified ordinary session re-probed ops: calls=%d, want 3", got)
	}

	// Brand-new unattested router finalID still probes and reconciles immediately.
	startedQuery := func(_ context.Context, machine, opID string) (proto.StartStatus, bool) {
		if machine == "box" && opID == "op-slow-2" {
			return proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID("rt-late-final")}, true
		}
		return proto.StartStatus{State: proto.StartStatusUnknown}, true
	}
	gotLate, okLate, errLate := restarted.Lookup(ctx, st, "box", "rt-late-final", same, startedQuery)
	if errLate != nil || !okLate || !gotLate.Profile().IsRouter() || gotLate.SystemPrompt() != "Route only." {
		t.Fatalf("unattested late router reconciliation = (%+v, %v, %v)", gotLate, okLate, errLate)
	}
}
