package schedule

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func toolStartupRefusal(code, message, delivered, reason string, retryable bool) error {
	data := map[string]any{
		"delivered": delivered,
		"retryable": retryable,
	}
	if reason != "" {
		data["reason"] = reason
	}
	return nodeRefusal(code, message, data)
}

func TestToolStartupPreDeliveryErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		name       string
		err        error
		wantRetry  bool
		wantReason string
	}{
		{
			name:       "codex startup_timeout retryable",
			err:        toolStartupRefusal("persona_tools_startup_timeout", "startup timed out", "none", "startup_timeout", true),
			wantRetry:  true,
			wantReason: "startup_timeout",
		},
		{
			name:       "codex startup_failed retryable wrapped",
			err:        fmt.Errorf("on node-a: %w", toolStartupRefusal("persona_tools_startup_failed", "startup failed", "none", "startup_failed", true)),
			wantRetry:  true,
			wantReason: "startup_failed",
		},
		{
			name:       "agy preload_timeout retryable",
			err:        toolStartupRefusal(proto.CodeAgyMCPUnavailable, "Antigravity could not load Persona tools.", "none", "preload_timeout", true),
			wantRetry:  true,
			wantReason: "preload_timeout",
		},
		{
			name:       "agy discovery_unconfirmed retryable",
			err:        toolStartupRefusal(proto.CodeAgyMCPUnavailable, "Antigravity could not load Persona tools.", "none", "discovery_unconfirmed", true),
			wantRetry:  true,
			wantReason: "discovery_unconfirmed",
		},
		{
			name:       "agy google_unreachable retryable",
			err:        toolStartupRefusal(proto.CodeAgyMCPUnavailable, "Antigravity cannot reach Google right now.", "none", "google_unreachable", true),
			wantRetry:  true,
			wantReason: "google_unreachable",
		},
		{
			name:      "codex missing_tools never retries even with timeout text",
			err:       toolStartupRefusal("persona_tools_missing_tools", "missing tools after 503 timeout", "none", "missing_tools", false),
			wantRetry: false,
		},
		{
			name:      "codex missing_tools never retries even if retryable true",
			err:       toolStartupRefusal("persona_tools_missing_tools", "missing tools", "none", "missing_tools", true),
			wantRetry: false,
		},
		{
			name:      "agy discovery_failed never retries",
			err:       toolStartupRefusal(proto.CodeAgyMCPUnavailable, "Antigravity could not load Persona tools.", "none", "discovery_failed", false),
			wantRetry: false,
		},
		{
			name:      "agy discovery_failed never retries even if retryable true",
			err:       toolStartupRefusal(proto.CodeAgyMCPUnavailable, "Antigravity could not load Persona tools.", "none", "discovery_failed", true),
			wantRetry: false,
		},
		{
			name:      "agy missing_tools never retries",
			err:       toolStartupRefusal(proto.CodeAgyMCPUnavailable, "Antigravity could not load Persona tools.", "none", "missing_tools", true),
			wantRetry: false,
		},
		{
			name:      "agy non-retryable reason never retries even with 503 text",
			err:       toolStartupRefusal(proto.CodeAgyMCPUnavailable, "503 unavailable", "none", "empty_catalog", false),
			wantRetry: false,
		},
		{
			name:      "codex startup_timeout with unknown delivery never retries",
			err:       toolStartupRefusal("persona_tools_startup_timeout", "startup timed out", "unknown", "startup_timeout", true),
			wantRetry: false,
		},
		{
			name:      "nativeThreadStartedError blocks codex startup_timeout retry",
			err:       nativeThreadStartedError{toolStartupRefusal("persona_tools_startup_timeout", "startup timed out", "none", "startup_timeout", true)},
			wantRetry: false,
		},
		{
			name:      "nativeThreadStartedError blocks agy preload_timeout retry",
			err:       nativeThreadStartedError{toolStartupRefusal(proto.CodeAgyMCPUnavailable, "preload timed out", "none", "preload_timeout", true)},
			wantRetry: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isTransientPreDeliveryError(tc.err); got != tc.wantRetry {
				t.Errorf("isTransientPreDeliveryError = %v, want %v", got, tc.wantRetry)
			}
			gotTool, gotReason := toolStartupPreDeliveryReason(tc.err)
			if gotTool != tc.wantRetry || (tc.wantRetry && gotReason != tc.wantReason) {
				t.Errorf("toolStartupPreDeliveryReason = (%v, %q), want (%v, %q)", gotTool, gotReason, tc.wantRetry, tc.wantReason)
			}
		})
	}
}

type recordingStartHost struct {
	*startSequenceHost
	mu          sync.Mutex
	attemptTime []time.Time
	logs        []string
}

func (h *recordingStartHost) StartTaskConversation(ctx context.Context, task Task, text string, ex TaskExecution, newID string) (proto.Session, error) {
	h.mu.Lock()
	h.attemptTime = append(h.attemptTime, time.Now())
	h.mu.Unlock()
	return h.startSequenceHost.StartTaskConversation(ctx, task, text, ex, newID)
}

func (h *recordingStartHost) Logf(format string, args ...any) {
	h.mu.Lock()
	h.logs = append(h.logs, fmt.Sprintf(format, args...))
	h.mu.Unlock()
}

func newRecordingToolStartupHarness(t *testing.T, runCtx context.Context, errs ...error) (*Component, *recordingStartHost) {
	t.Helper()
	_, fh := newFallbackHarness(t, false, runCtx)
	sh := &startSequenceHost{fallbackHost: fh, errs: errs}
	sh.sendUnknown = func(error) bool { return false }
	h := &recordingStartHost{startSequenceHost: sh}
	c := NewWithFeatures(h, nil, nil, h.PushRoutine)
	c.sched.Loaded = true
	c.setTransientRandForTest(func(int64) int64 { return 0 })
	// Default policy: 3 general retries; tool-startup refusals must still tighten to 2 retries (10s -> 25s).
	c.SetTransientRetryPolicy(DefaultTransientMaxRetries, 0, DefaultTransientDispatchBaseDelay, DefaultTransientDispatchMaxDelay, time.Minute, 5*time.Minute)
	return c, h
}

func TestToolStartupRefusalsRetryWithBoundedBackoffAndSucceed(t *testing.T) {
	cases := []struct {
		name   string
		errs   []error
		reason string
	}{
		{
			name: "codex_startup_timeout",
			errs: []error{
				toolStartupRefusal("persona_tools_startup_timeout", "startup timed out", "none", "startup_timeout", true),
				toolStartupRefusal("persona_tools_startup_timeout", "startup timed out", "none", "startup_timeout", true),
			},
			reason: "startup_timeout",
		},
		{
			name: "codex_startup_failed",
			errs: []error{
				toolStartupRefusal("persona_tools_startup_failed", "startup failed", "none", "startup_failed", true),
			},
			reason: "startup_failed",
		},
		{
			name: "agy_preload_timeout",
			errs: []error{
				toolStartupRefusal(proto.CodeAgyMCPUnavailable, "Antigravity could not load Persona tools.", "none", "preload_timeout", true),
			},
			reason: "preload_timeout",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runCtx, cancel := context.WithCancel(context.Background())
				defer cancel()
				c, h := newRecordingToolStartupHarness(t, runCtx, tc.errs...)
				now := time.Now().UTC()
				task := fallbackTask(now)
				task.RunSessionID, task.RunLauncher = "", ""
				c.sched.Tasks = []Task{task}

				sess, err := c.RunTask(task, now, now, false, false)
				if err != nil {
					t.Fatalf("RunTask failed despite bounded retries: %v", err)
				}
				if sess.SessionID != "new-1" {
					t.Fatalf("session = %+v, want new-1", sess)
				}
				h.mu.Lock()
				times := append([]time.Time(nil), h.attemptTime...)
				logs := append([]string(nil), h.logs...)
				h.mu.Unlock()
				if len(times) != len(tc.errs)+1 {
					t.Fatalf("attempts = %d, want %d", len(times), len(tc.errs)+1)
				}
				if got := times[1].Sub(times[0]); got != 10*time.Second {
					t.Fatalf("first retry backoff = %v, want 10s", got)
				}
				if len(times) >= 3 {
					if got := times[2].Sub(times[1]); got != 25*time.Second {
						t.Fatalf("second retry backoff = %v, want 25s", got)
					}
				}
				wantLog := "reason=" + tc.reason
				logged := false
				for _, line := range logs {
					if strings.Contains(line, wantLog) && strings.Contains(line, "(1/2,") {
						logged = true
						break
					}
				}
				if !logged {
					t.Fatalf("expected retry log with count and %q, got %v", wantLog, logs)
				}
				cancel()
				synctest.Wait()
			})
		})
	}
}

func TestToolStartupRetryBudgetStopsAfterTwoRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		errTimeout := toolStartupRefusal("persona_tools_startup_timeout", "startup timed out", "none", "startup_timeout", true)
		c, h := newRecordingToolStartupHarness(t, runCtx, errTimeout, errTimeout, errTimeout, errTimeout)
		now := time.Now().UTC()
		task := fallbackTask(now)
		task.RunSessionID, task.RunLauncher = "", ""
		c.sched.Tasks = []Task{task}

		_, err := c.RunTask(task, now, now, false, false)
		if err == nil {
			t.Fatal("expected failure after exhausting tool-startup retry budget")
		}
		h.mu.Lock()
		times := append([]time.Time(nil), h.attemptTime...)
		h.mu.Unlock()
		if len(times) != 3 {
			t.Fatalf("attempts = %d, want 3 (1 initial + 2 retries)", len(times))
		}
		if d1 := times[1].Sub(times[0]); d1 != 10*time.Second {
			t.Fatalf("first retry delay = %v, want 10s", d1)
		}
		if d2 := times[2].Sub(times[1]); d2 != 25*time.Second {
			t.Fatalf("second retry delay = %v, want 25s", d2)
		}
		cancel()
		synctest.Wait()
	})
}

func TestDeterministicToolCatalogFailuresDoNotRetry(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{
			name: "codex_missing_tools",
			err:  toolStartupRefusal("persona_tools_missing_tools", "missing space tools", "none", "missing_tools", false),
		},
		{
			name: "agy_discovery_failed",
			err:  toolStartupRefusal(proto.CodeAgyMCPUnavailable, "Antigravity could not load Persona tools.", "none", "discovery_failed", false),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runCtx, cancel := context.WithCancel(context.Background())
				defer cancel()
				c, h := newRecordingToolStartupHarness(t, runCtx, tc.err)
				now := time.Now().UTC()
				task := fallbackTask(now)
				task.RunSessionID, task.RunLauncher = "", ""
				c.sched.Tasks = []Task{task}

				_, err := c.RunTask(task, now, now, false, false)
				if err == nil {
					t.Fatal("expected immediate failure without retry")
				}
				h.mu.Lock()
				attempts := len(h.attemptTime)
				h.mu.Unlock()
				if attempts != 1 {
					t.Fatalf("attempts = %d, want 1 (no retry)", attempts)
				}
				cancel()
				synctest.Wait()
			})
		})
	}
}
