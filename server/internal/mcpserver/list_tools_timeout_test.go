package mcpserver

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestListToolsTimeoutIncludesLastUpstreamError(t *testing.T) {
	t.Run("final_attempt_deadline_preserves_prior_upstream_error", func(t *testing.T) {
		oldDial, oldRetry := dialNode, retryEvery
		t.Cleanup(func() { dialNode, retryEvery = oldDial, oldRetry })
		retryEvery = 2 * time.Millisecond

		var calls atomic.Int32
		dialNode = func(ctx context.Context, _ any) ([]byte, error) {
			if calls.Add(1) <= 2 {
				return []byte(`{"error":"page routine startup identity is unavailable"}`), nil
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}

		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel()

		_, err := listTools(ctx)
		if err == nil {
			t.Fatal("expected timeout error")
		}
		if !errors.Is(err, errDiscoveryTimeout) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected timeout sentinel chain, got %v", err)
		}
		if !strings.Contains(err.Error(), "last upstream error") || !strings.Contains(err.Error(), "page routine startup identity is unavailable") {
			t.Fatalf("timeout error dropped last upstream error: %v", err)
		}
	})

	t.Run("deadline_during_retry_sleep_includes_last_upstream_error", func(t *testing.T) {
		oldDial, oldRetry := dialNode, retryEvery
		t.Cleanup(func() { dialNode, retryEvery = oldDial, oldRetry })
		retryEvery = 200 * time.Millisecond

		dialNode = func(_ context.Context, _ any) ([]byte, error) {
			return []byte(`{"error":"hub disconnected during mcp.tools"}`), nil
		}

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()

		_, err := listTools(ctx)
		if err == nil {
			t.Fatal("expected timeout error")
		}
		if !errors.Is(err, errDiscoveryTimeout) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected timeout sentinel chain, got %v", err)
		}
		if !strings.Contains(err.Error(), "hub disconnected during mcp.tools") {
			t.Fatalf("timeout error dropped upstream error: %v", err)
		}
	})

	t.Run("context_only_failures_keep_clean_timeout_error", func(t *testing.T) {
		oldDial, oldRetry := dialNode, retryEvery
		t.Cleanup(func() { dialNode, retryEvery = oldDial, oldRetry })
		retryEvery = 2 * time.Millisecond

		dialNode = func(_ context.Context, _ any) ([]byte, error) {
			return nil, context.DeadlineExceeded
		}

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()

		_, err := listTools(ctx)
		if !errors.Is(err, errDiscoveryTimeout) {
			t.Fatalf("expected errDiscoveryTimeout, got %v", err)
		}
		if strings.Contains(err.Error(), "last upstream error") {
			t.Fatalf("unexpected last upstream error suffix for context-only failure: %v", err)
		}
	})
}
