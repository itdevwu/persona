package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/larkxdm"
	"github.com/nwverse/persona/server/internal/rpc"
)

func larkxDMTestMessage(id, sender, trigger string) json.RawMessage {
	owner := false
	raw, _ := json.Marshal(map[string]any{
		"id": id, "text": "hello", "chat_id": "oc_dm", "chat_kind": "direct", "owner": owner,
		"guest": map[string]any{"version": 1, "sender_id": sender, "chat_id": "oc_dm", "trigger": trigger, "request_id": id},
	})
	return raw
}

func larkxDMTestWorld(t *testing.T, mode string) *channelWorld {
	t.Helper()
	w := newChannelWorld(t)
	w.h.guestDM = &larkxdm.Service{}
	reg := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	manifest := &extension.Manifest{ManifestVersion: extension.ManifestVersion, ID: "larkx", Name: "larkx", Version: "1.0.0",
		Engines: extension.Engines{ExtensionProtocol: extension.Protocol}, ActivationEvents: []string{extension.OnStartup},
		Configuration: json.RawMessage(`{"type":"object","properties":{
			"guest_dm_enabled":{"type":"boolean"},"guest_dm_mode":{"type":"string"},
			"guest_dm_allowed_senders":{"type":"array","items":{"type":"string"}}}}`)}
	if err := reg.AddBuiltin(manifest, t.TempDir(), true); err != nil {
		t.Fatal(err)
	}
	config, _ := json.Marshal(map[string]any{"guest_dm_enabled": true, "guest_dm_mode": mode,
		"guest_dm_allowed_senders": []string{"u_guest"}})
	if err := reg.SetConfig(context.Background(), "larkx", config, "test"); err != nil {
		t.Fatal(err)
	}
	w.h.extensions.reg = reg
	return w
}

func TestLarkxDMReceiveForwardsOnlyAdmittedGuest(t *testing.T) {
	w := larkxDMTestWorld(t, "shadow")
	raw := larkxDMTestMessage("om_1", "u_guest", "agent")
	handled, err := w.h.receiveLarkxDM(context.Background(), raw)
	if !handled || err != nil {
		t.Fatalf("receive handled=%v err=%v", handled, err)
	}
	got := w.a.got(assistantwire.MethodLarkxDMGuest)
	if len(got) != 1 {
		t.Fatalf("larkx.guest calls=%d", len(got))
	}
	var turn assistantwire.LarkxDMGuestTurn
	if err := json.Unmarshal(got[0], &turn); err != nil || turn.RequestID != "om_1" || turn.Mode != "shadow" {
		t.Fatalf("turn=%+v err=%v", turn, err)
	}
	if len(w.a.got(assistantwire.MethodChannelReceive)) != 0 {
		t.Fatal("visitor entered the owner channel receive path")
	}
	if _, err := w.h.receiveLarkxDM(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if _, err := w.h.receiveLarkxDM(context.Background(), larkxDMTestMessage("om_2", "u_stranger", "agent")); err != nil {
		t.Fatal(err)
	}
	if len(w.a.got(assistantwire.MethodLarkxDMGuest)) != 1 {
		t.Fatal("duplicate or stranger started another guest turn")
	}
}

// A busy assistant refusal is retried with the same id; the failed hand-over consumes no quota.
func TestLarkxDMGuestBusyIsRetriedNotDropped(t *testing.T) {
	w := larkxDMTestWorld(t, "auto")
	busy := true
	w.a.on(assistantwire.MethodLarkxDMGuest, func(json.RawMessage) (any, error) {
		if busy {
			return nil, &rpc.Error{Code: assistantwire.CodeGuestBusy, Message: "the previous question is still being answered"}
		}
		return map[string]any{}, nil
	})
	raw := larkxDMTestMessage("om_q", "u_guest", "mention")
	w.st.takeAudit()
	if _, err := w.h.receiveLarkxDM(context.Background(), raw); err == nil {
		t.Fatal("a busy refusal must fail so the extension retries")
	}
	var reasons []string
	for _, row := range w.st.takeAudit() {
		reasons = append(reasons, row.Action+":"+fmt.Sprint(row.Detail["reason"]))
	}
	if !slices.Contains(reasons, "larkx_dm_failed:guest_busy") {
		t.Fatalf("audit = %v, want larkx_dm_failed:guest_busy", reasons)
	}
	busy = false
	if _, err := w.h.receiveLarkxDM(context.Background(), raw); err != nil {
		t.Fatalf("retry of the same id: %v", err)
	}
	if n := len(w.a.got(assistantwire.MethodLarkxDMGuest)); n != 2 {
		t.Fatalf("assistant calls=%d, want the retry delivered", n)
	}
	if got := w.h.guestDM.(*larkxdm.Service).HourlyCount("u_guest/oc_dm"); got != 1 {
		t.Fatalf("hourly count=%d, want only the accepted attempt", got)
	}
	if _, err := w.h.receiveLarkxDM(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if n := len(w.a.got(assistantwire.MethodLarkxDMGuest)); n != 2 {
		t.Fatalf("accepted id handed over again: %d", n)
	}
}

// A deterministic plain Go error returned by an in-process assistant handler must not trigger a
// 20-second retry storm spawning duplicate orphan guest sessions or be masked as errAssistantOffline.
func TestLarkxDMGuestDeterministicErrorDoesNotRetryStorm(t *testing.T) {
	w := larkxDMTestWorld(t, "auto")
	withAssistantWaits(t, 10*time.Millisecond, 10*time.Millisecond)
	var calls atomic.Int32
	w.a.on(assistantwire.MethodLarkxDMGuest, func(json.RawMessage) (any, error) {
		calls.Add(1)
		return nil, errors.New("guest session id changed")
	})

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := w.h.receiveLarkxDM(ctx, larkxDMTestMessage("om_det_err", "u_guest", "agent"))
	if err == nil || !strings.Contains(err.Error(), "guest session id changed") {
		t.Fatalf("err = %v, want deterministic error preserved", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("larkx.guest attempts = %d, want 1 (must not retry deterministic failure)", got)
	}
}

// An in-flight timeout on larkx.guest must not blind-retry because the node may already have started
// a guest session; only undelivered errors (offline/not-sent/try_again) may retry within budget.
func TestLarkxDMGuestTimeoutDoesNotBlindRetry(t *testing.T) {
	h := newTestManager(t)
	withAssistantWaits(t, 10*time.Millisecond, 10*time.Millisecond)
	var calls atomic.Int32
	h.opts.Assistant = func(ctx context.Context, _ string, _ json.RawMessage) (json.RawMessage, error) {
		calls.Add(1)
		<-ctx.Done()
		return nil, ctx.Err()
	}

	err := h.callAssistantWaitingCtx(context.Background(), assistantwire.MethodLarkxDMGuest,
		assistantwire.LarkxDMGuestTurn{RequestID: "om_timeout"}, nil,
		time.Now().Add(400*time.Millisecond), 50*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("larkx.guest attempts = %d, want 1 (must not blind-retry in-doubt start)", got)
	}
}

// Undelivered errors (assistant offline / try_again / not-sent) still retry for larkx.guest within deadline.
func TestLarkxDMGuestRetriesUndeliveredErrors(t *testing.T) {
	h := newTestManager(t)
	withAssistantWaits(t, 10*time.Millisecond, 10*time.Millisecond)
	var calls atomic.Int32
	h.opts.Assistant = func(_ context.Context, _ string, _ json.RawMessage) (json.RawMessage, error) {
		if calls.Add(1) == 1 {
			return nil, &rpc.Error{Code: assistantwire.CodeTryAgain, Message: "starting"}
		}
		return json.RawMessage(`{}`), nil
	}

	err := h.callAssistantWaitingCtx(context.Background(), assistantwire.MethodLarkxDMGuest,
		assistantwire.LarkxDMGuestTurn{RequestID: "om_retry_ok"}, nil,
		time.Now().Add(400*time.Millisecond), 100*time.Millisecond)
	if err != nil {
		t.Fatalf("err = %v, want nil after try_again retry", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("larkx.guest attempts = %d, want 2", got)
	}
}
