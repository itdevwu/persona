package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

var listChannelsCall = assistantwire.AppCall{AppID: assistantwire.AppChannels, Method: assistantwire.ChannelsList}

func callChannelList(ctx context.Context, h *Manager) error {
	raw, handled, err := h.AppCall(ctx, listChannelsCall)
	if !handled {
		return errors.New("channel list was not handled")
	}
	if err != nil {
		return err
	}
	var result struct{ Channels []json.RawMessage }
	if json.Unmarshal(raw, &result) != nil || len(result.Channels) == 0 {
		return errors.New("missing channel list")
	}
	return nil
}

func TestChannelListStartupLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		run, stop := context.WithCancel(t.Context())
		defer stop()
		h := &Manager{ctx: run, started: make(chan struct{}), stopped: make(chan struct{})}
		offline := func(p assistantwire.AppCall, want time.Duration) {
			t.Helper()
			start := time.Now()
			_, handled, err := h.AppCall(t.Context(), p)
			if !handled || err != errAssistantOffline || time.Since(start) != want {
				t.Fatalf("%s: handled=%v err=%v elapsed=%v, want offline after %v", p.Method, handled, err, time.Since(start), want)
			}
		}
		offline(listChannelsCall, 0)
		h.starting.Store(true)
		offline(assistantwire.AppCall{AppID: assistantwire.AppPlugins, Method: "plugins.list"}, 0)
		offline(assistantwire.AppCall{AppID: assistantwire.AppChannels, Method: assistantwire.ChannelsSend}, 0)
		offline(listChannelsCall, 5*time.Second)

		checkRelease := func(ctx context.Context, release func()) {
			t.Helper()
			done := make(chan error, 1)
			go func() { done <- callChannelList(ctx, h) }()
			synctest.Wait()
			select {
			case err := <-done:
				t.Fatalf("channel list returned before release: %v", err)
			default:
			}
			start := time.Now()
			release()
			if err := <-done; err != errAssistantOffline || time.Since(start) != 0 {
				t.Fatalf("release: %v after %v", err, time.Since(start))
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		checkRelease(ctx, cancel)
		checkRelease(t.Context(), stop)
		h.ctx = t.Context()
		checkRelease(t.Context(), func() { close(h.stopped) })
	})
}

type channelStartupRules struct {
	userRuleStore
	entered chan struct{}
	resume  chan struct{}
}

func (r channelStartupRules) List(ctx context.Context) ([]connector.UserRule, error) {
	close(r.entered)
	select {
	case <-r.resume:
	case <-ctx.Done():
	}
	return nil, nil
}

// Signal when AppCall evaluates the cancellation case in its startup wait.
type channelWaitContext struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (c *channelWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestChannelListDuringRunStartup(t *testing.T) {
	h := newRunOrderTestManager(t)
	rules := channelStartupRules{userRuleStore: h.ruleStore, entered: make(chan struct{}), resume: make(chan struct{})}
	h.ruleStore = rules
	run, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(run); close(done) }()
	defer func() { stop(); <-done }()
	select {
	case <-rules.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("startup did not load rules")
	}

	const callers = 16
	results := make(chan error, callers)
	ctx := &channelWaitContext{Context: t.Context(), waiting: make(chan struct{})}
	go func() { results <- callChannelList(ctx, h) }()
	select {
	case <-ctx.waiting:
	case err := <-results:
		t.Fatalf("channel list returned before readiness: %v", err)
	case <-time.After(time.Second):
		t.Fatal("channel list did not enter the wait")
	}
	for i := 1; i < callers; i++ {
		go func() { results <- callChannelList(t.Context(), h) }()
	}
	close(rules.resume)
	for range callers {
		if err := <-results; err != nil {
			t.Fatalf("channel list across readiness: %v", err)
		}
	}
	for range callers {
		go func() { results <- callChannelList(t.Context(), h) }()
	}
	stop()
	for range callers {
		if err := <-results; err != nil && err != errAssistantOffline {
			t.Fatalf("channel list during shutdown: %v", err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := callChannelList(t.Context(), h); err != errAssistantOffline {
		t.Fatalf("channel list after exit: %v", err)
	}
}
