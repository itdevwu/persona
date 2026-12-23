package workflowbudget

import (
	"bytes"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type shadowWarnTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *shadowWarnTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *shadowWarnTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func TestLogShadowBreachCoalescesByWorkflowAndDimension(t *testing.T) {
	clock := &shadowWarnTestClock{now: time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)}
	var logs bytes.Buffer
	ctrl := NewController(nil, WithMode(ModeShadow), WithClock(clock.Now))
	ctrl.log = slog.New(slog.NewTextHandler(&logs, nil))

	emit := func(workflow assistantwire.WorkflowID, dim Dimension) {
		ctrl.afterMutation(ModeShadow, assistantwire.WorkflowBudgetSnapshot{WorkflowID: workflow}, dim, true, false)
	}

	emit("wf-1", DimTokens)
	emit("wf-1", DimTokens)
	clock.Advance(shadowWarnCooldown - time.Second)
	emit("wf-1", DimTokens)
	if got := strings.Count(logs.String(), "workflow budget shadow breach"); got != 1 {
		t.Fatalf("cooldown log count = %d, want 1; logs=%q", got, logs.String())
	}

	clock.Advance(time.Second)
	emit("wf-1", DimTokens)
	if got := strings.Count(logs.String(), "workflow budget shadow breach"); got != 2 {
		t.Fatalf("post-cooldown log count = %d, want 2; logs=%q", got, logs.String())
	}
	if !strings.Contains(logs.String(), "suppressed=2") {
		t.Fatalf("post-cooldown warning lacks suppressed count: %q", logs.String())
	}

	emit("wf-1", DimCostUSD)
	emit("wf-2", DimTokens)
	if got := strings.Count(logs.String(), "workflow budget shadow breach"); got != 4 {
		t.Fatalf("independent key log count = %d, want 4; logs=%q", got, logs.String())
	}
}

func TestLogShadowBreachMapRemainsBoundedUnderConcurrency(t *testing.T) {
	clock := &shadowWarnTestClock{now: time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)}
	ctrl := NewController(nil, WithClock(clock.Now))
	ctrl.log = slog.New(slog.NewTextHandler(io.Discard, nil))

	const workers = 32
	const entriesPerWorker = maxShadowWarnEntries / workers * 2
	var wg sync.WaitGroup
	for worker := range workers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for entry := range entriesPerWorker {
				workflow := assistantwire.WorkflowID("wf-" + strconv.Itoa(worker*entriesPerWorker+entry))
				ctrl.logShadowBreach(workflow, DimTokens)
			}
		}(worker)
	}
	wg.Wait()

	ctrl.mu.Lock()
	got := len(ctrl.shadowWarnings)
	ctrl.mu.Unlock()
	if got > maxShadowWarnEntries {
		t.Fatalf("shadow warning map len = %d, exceeds cap %d", got, maxShadowWarnEntries)
	}
}

func TestLogShadowBreachMapEvictsOldestEntry(t *testing.T) {
	clock := &shadowWarnTestClock{now: time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)}
	ctrl := NewController(nil, WithClock(clock.Now))
	ctrl.log = slog.New(slog.NewTextHandler(io.Discard, nil))

	for i := range maxShadowWarnEntries {
		ctrl.logShadowBreach(assistantwire.WorkflowID("wf-"+strconv.Itoa(i)), DimTokens)
	}
	first := shadowWarnKey{workflow: assistantwire.WorkflowID("wf-0"), dimension: DimTokens}
	ctrl.logShadowBreach(assistantwire.WorkflowID("wf-new"), DimTokens)

	ctrl.mu.Lock()
	_, stillPresent := ctrl.shadowWarnings[first]
	got := len(ctrl.shadowWarnings)
	ctrl.mu.Unlock()
	if stillPresent {
		t.Fatal("oldest shadow warning entry was not evicted")
	}
	if got != maxShadowWarnEntries {
		t.Fatalf("shadow warning map len = %d, want %d", got, maxShadowWarnEntries)
	}
}
