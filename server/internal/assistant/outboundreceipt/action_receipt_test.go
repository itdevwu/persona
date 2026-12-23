package outboundreceipt

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestActionLedgerPreSkipIDRingBoundsAdoptionAndWarnings(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	ledger := NewActionLedger(
		WithLedgerCapacity(3),
		WithLedgerClock(func() time.Time { return now }),
	)

	// Pre-skip action_id format ("obe_" + 32 lowercase hex chars).
	id1 := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	if !strings.HasPrefix(id1, ActionIDPrefix) || len(id1) != len(ActionIDPrefix)+32 {
		t.Fatalf("unexpected action_id format: %q", id1)
	}

	candHash := HashPayload("Composed first draft for peer.")
	// Generator recording model call NEVER self-reports ComposedAdopted=true.
	ledger.RecordModelCall(id1, NewModelCallRecord(
		true, "direct-model", 100, 40, 210, CallOK, candHash, AirlockPassed,
		"Keep literal term: ABC-7\x00", strings.Repeat("w", 250),
	))
	rec, ok := ledger.Get(id1)
	if !ok {
		t.Fatal("receipt missing after RecordModelCall")
	}
	if rec.ComposedAdopted() {
		t.Fatal("ComposedAdopted must stay false until card publisher stamps RenderedCardHash")
	}
	if ws := rec.PreSendWarnings(); len(ws) != 2 || strings.ContainsRune(ws[0], 0) || len([]rune(ws[1])) > maxReceiptWarningRunes {
		t.Fatalf("PreSendWarnings not sanitized/bounded: %#v", ws)
	}

	// Card publisher stamps matching hash -> ComposedAdopted becomes true.
	ledger.RecordRenderedCard(id1, candHash)
	ledger.RecordUserResolution(id1, ResolutionAllowedIdentitySwitched, "approved-hash-1")
	ledger.RecordPlatformOutcome(id1, PlatformSent, "approved-hash-1", "approved-hash-1")

	rec, _ = ledger.Get(id1)
	if !rec.ComposedAdopted() || rec.RenderedCardHash() != candHash || rec.UserResolution() != ResolutionAllowedIdentitySwitched || rec.PlatformOutcome() != PlatformSent {
		t.Fatalf("unexpected settled receipt: adopted=%v render=%q res=%s plat=%s",
			rec.ComposedAdopted(), rec.RenderedCardHash(), rec.UserResolution(), rec.PlatformOutcome())
	}
	rawSnap, err := rec.SnapshotJSON()
	if err != nil {
		t.Fatalf("SnapshotJSON error: %v", err)
	}
	var snap map[string]any
	if err := json.Unmarshal(rawSnap, &snap); err != nil {
		t.Fatalf("SnapshotJSON invalid JSON: %v", err)
	}
	if snap["action_id"] != id1 || snap["composed_adopted"] != true || snap["user_resolution"] != "allowed_identity_switched" {
		t.Fatalf("unexpected SnapshotJSON fields: %s", string(rawSnap))
	}

	// Mismatched RenderedCardHash (baseline shown instead of candidate) -> ComposedAdopted stays false.
	id2 := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	ledger.RecordModelCall(id2, NewModelCallRecord(true, "direct-model", 50, 20, 120, CallOK, HashPayload("candidate A"), AirlockPassed))
	ledger.RecordRenderedCard(id2, HashPayload("baseline B"))
	rec2, _ := ledger.Get(id2)
	if rec2.ComposedAdopted() {
		t.Fatal("mismatched RenderedCardHash must NOT set ComposedAdopted=true")
	}

	// Uncovered bypass path recorded honestly in CoverageSnapshot.
	id3 := ledger.RecordUncoveredBypass("", "larkcli", "main", AudienceExternalHuman, "h3", "h3")
	// 4th entry evicts id1 from capacity-3 ring cleanly.
	id4 := ledger.BeginAction("", "larkcli", "main", AudienceSelf, false, EligibilitySkippedSelfChat)
	if _, found := ledger.Get(id1); found {
		t.Fatalf("ring capacity=3 should have evicted oldest entry %s", id1)
	}
	for _, keep := range []string{id2, id3, id4} {
		if _, found := ledger.Get(keep); !found {
			t.Fatalf("expected %s to remain in ring", keep)
		}
	}
	cov := ledger.CoverageSnapshot()
	if cov.TotalEligibleExternal() != 2 || cov.CoveredCount() != 1 || cov.UncoveredBypassCount() != 1 || cov.PaidModelCalls() != 1 || cov.PaidZeroRenderCount() != 1 {
		t.Fatalf("unexpected CoverageSnapshot: %+v", cov)
	}
}

func TestActionLedgerPaidGenZeroRenderCircuitBreakerLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	var logs []string
	ledger := NewActionLedger(
		WithLedgerClock(func() time.Time { return now }),
		WithBreakerThreshold(5),
		WithBreakerWindow(15*time.Minute),
		WithBreakerCooldown(10*time.Minute),
		WithBreakerLogf(func(format string, args ...any) { logs = append(logs, format) }),
	)

	// 4 paid calls with zero render keep breaker closed.
	for i := range 4 {
		id := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		if !ledger.AllowPaidGeneration(id, now) {
			t.Fatalf("call %d unexpectedly blocked before threshold", i+1)
		}
		ledger.RecordModelCall(id, NewModelCallRecord(true, "m", 10, 5, 100, CallTimeout, "", AirlockDegradedPlain))
		now = now.Add(30 * time.Second)
	}
	if ledger.CoverageSnapshot().BreakerState() != BreakerClosed {
		t.Fatalf("breaker tripped early: %s", ledger.CoverageSnapshot().BreakerState())
	}

	// 5th paid-gen-zero-render trips breaker OPEN and logs a single warning.
	id5 := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	if !ledger.AllowPaidGeneration(id5, now) {
		t.Fatal("5th call should still be allowed before tripping")
	}
	ledger.RecordModelCall(id5, NewModelCallRecord(true, "m", 10, 5, 100, CallOK, HashPayload("bad"), AirlockRejectedFabricatedURL))
	if ledger.CoverageSnapshot().BreakerState() != BreakerOpen {
		t.Fatalf("expected BreakerOpen after 5 failures, got %s", ledger.CoverageSnapshot().BreakerState())
	}
	if len(logs) != 1 {
		t.Fatalf("expected 1 warning log when opening breaker, got %d", len(logs))
	}

	// During cooldown, AllowPaidGeneration returns false (0 tokens burned).
	now = now.Add(5 * time.Minute)
	if ledger.AllowPaidGeneration("obe_during_cooldown", now) {
		t.Fatal("breaker OPEN must block paid generation during cooldown")
	}

	// After cooldown elapses, strictly 1 half-open probe is admitted; concurrent 2nd call is blocked.
	now = now.Add(6 * time.Minute)
	probeFail := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	if !ledger.AllowPaidGeneration(probeFail, now) {
		t.Fatal("expected single half-open probe after cooldown")
	}
	if ledger.CoverageSnapshot().BreakerState() != BreakerHalfOpen {
		t.Fatalf("expected BreakerHalfOpen, got %s", ledger.CoverageSnapshot().BreakerState())
	}
	if ledger.AllowPaidGeneration("obe_concurrent_second", now) {
		t.Fatal("second concurrent call while half-open probe is in flight must be blocked")
	}

	// Probe fails (aborted before render) -> breaker re-opens for another cooldown.
	ledger.RecordModelCall(probeFail, NewModelCallRecord(true, "m", 10, 5, 100, CallOK, HashPayload("probe-1"), AirlockPassed))
	ledger.RecordRenderAborted(probeFail)
	if ledger.CoverageSnapshot().BreakerState() != BreakerOpen {
		t.Fatalf("failed half-open probe must re-open breaker, got %s", ledger.CoverageSnapshot().BreakerState())
	}
	if ledger.AllowPaidGeneration("obe_reopen_cooldown", now.Add(2*time.Minute)) {
		t.Fatal("re-opened breaker must stay closed to paid generation during new cooldown")
	}

	// Advance past second cooldown; probe succeeds with matching RenderedCardHash -> closes breaker!
	now = now.Add(11 * time.Minute)
	probeOK := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	if !ledger.AllowPaidGeneration(probeOK, now) {
		t.Fatal("expected half-open probe after second cooldown")
	}
	hOK := HashPayload("Clean composed probe text.")
	ledger.RecordModelCall(probeOK, NewModelCallRecord(true, "m", 10, 5, 100, CallOK, hOK, AirlockPassed))
	ledger.RecordRenderedCard(probeOK, hOK)
	if ledger.CoverageSnapshot().BreakerState() != BreakerClosed {
		t.Fatalf("successful half-open probe must close breaker, got %s", ledger.CoverageSnapshot().BreakerState())
	}
	if !ledger.AllowPaidGeneration("obe_after_close", now) {
		t.Fatal("closed breaker must allow subsequent paid generation")
	}
}

func TestActionLedgerBreakerHardeningProbeTTLWindowEvictionLockAndResolutions(t *testing.T) {
	now := time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC)
	var ledger *ActionLedger
	logCalls := 0
	ledger = NewActionLedger(
		WithLedgerCapacity(2),
		WithLedgerClock(func() time.Time { return now }),
		WithBreakerThreshold(5),
		WithBreakerWindow(15*time.Minute),
		WithBreakerCooldown(10*time.Minute),
		WithBreakerProbeTTL(45*time.Second),
		WithBreakerLogf(func(string, ...any) {
			// Proves logf is invoked strictly AFTER l.mu.Unlock (re-entering CoverageSnapshot must not deadlock).
			_ = ledger.CoverageSnapshot()
			logCalls++
		}),
	)

	// 1. Sliding window in BreakerClosed: 4 fails + 1 win + 1 fail MUST still trip OPEN!
	stalePending := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	ledger.RecordModelCall(stalePending, NewModelCallRecord(true, "m", 10, 5, 50, CallOK, HashPayload("stale"), AirlockPassed))
	for i := range 4 {
		id := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		if !ledger.AllowPaidGeneration(id, now) {
			t.Fatalf("fail %d unexpectedly blocked", i+1)
		}
		ledger.RecordModelCall(id, NewModelCallRecord(true, "m", 10, 5, 50, CallTimeout, "", AirlockDegradedPlain))
		now = now.Add(10 * time.Second)
	}
	winID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	winH := HashPayload("good")
	ledger.RecordModelCall(winID, NewModelCallRecord(true, "m", 10, 5, 50, CallOK, winH, AirlockPassed))
	ledger.RecordRenderedCard(winID, winH)
	if ledger.CoverageSnapshot().BreakerState() != BreakerClosed {
		t.Fatalf("expected closed after 4 fails + 1 win, got %s", ledger.CoverageSnapshot().BreakerState())
	}
	// 5th fail in window trips OPEN (single win did NOT clear zeroRenderTimes).
	tripID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	ledger.RecordModelCall(tripID, NewModelCallRecord(true, "m", 10, 5, 50, CallTimeout, "", AirlockDegradedPlain))
	if ledger.CoverageSnapshot().BreakerState() != BreakerOpen || logCalls != 1 {
		t.Fatalf("expected BreakerOpen + 1 log after 5th fail in window, got state=%s logs=%d", ledger.CoverageSnapshot().BreakerState(), logCalls)
	}

	// 2. Stale completion arriving during BreakerOpen must NOT extend openUntil.
	ledger.RecordRenderAborted(stalePending)
	now = now.Add(10*time.Minute + time.Second)

	// 3. Half-open probe bound to probeID: unrelated stale completion cannot transition breaker; ReleaseProbe(false) frees slot cleanly.
	probeWithdrawn := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	if !ledger.AllowPaidGeneration(probeWithdrawn, now) {
		t.Fatal("expected half-open probe after cooldown")
	}
	unrelated := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	hUnrel := HashPayload("unrelated")
	ledger.RecordModelCall(unrelated, NewModelCallRecord(true, "m", 10, 5, 50, CallOK, hUnrel, AirlockPassed))
	ledger.RecordRenderedCard(unrelated, hUnrel)
	if ledger.CoverageSnapshot().BreakerState() != BreakerHalfOpen {
		t.Fatalf("unrelated completion must NOT close HalfOpen breaker, got %s", ledger.CoverageSnapshot().BreakerState())
	}
	ledger.ReleaseProbe(probeWithdrawn, false)
	if ledger.CoverageSnapshot().BreakerState() != BreakerHalfOpen {
		t.Fatalf("user withdrawal ReleaseProbe(false) must keep breaker HalfOpen for next probe, got %s", ledger.CoverageSnapshot().BreakerState())
	}

	// 4. Hung half-open probe exceeding probeTTL re-opens breaker cleanly (zero permanent deadlock).
	probeHung := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	if !ledger.AllowPaidGeneration(probeHung, now) {
		t.Fatal("expected half-open slot after ReleaseProbe(false)")
	}
	now = now.Add(46 * time.Second)
	if ledger.AllowPaidGeneration("obe_after_ttl", now) {
		t.Fatal("expired half-open probe must re-open breaker and reject caller")
	}
	if ledger.CoverageSnapshot().BreakerState() != BreakerOpen {
		t.Fatalf("expected BreakerOpen after hung probe TTL expiry, got %s", ledger.CoverageSnapshot().BreakerState())
	}

	// 5. Ring eviction during active half-open probe still settles cleanly via RecordRenderAborted.
	now = now.Add(11 * time.Minute)
	probeEvicted := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	if !ledger.AllowPaidGeneration(probeEvicted, now) {
		t.Fatal("expected half-open probe after TTL re-open cooldown")
	}
	// Capacity is 2: adding 2 more entries evicts probeEvicted from ring.
	_ = ledger.BeginAction("", "larkcli", "main", AudienceSelf, false, EligibilitySkippedSelfChat)
	_ = ledger.BeginAction("", "larkcli", "main", AudienceSelf, false, EligibilitySkippedSelfChat)
	if _, found := ledger.Get(probeEvicted); found {
		t.Fatal("expected probeEvicted to be evicted from capacity-2 ring")
	}
	ledger.RecordRenderAborted(probeEvicted)
	if ledger.CoverageSnapshot().BreakerState() != BreakerOpen {
		t.Fatalf("evicted half-open probe must still settle and re-open breaker, got %s", ledger.CoverageSnapshot().BreakerState())
	}

	// 6. RecordUserResolution never downgrades settled allowed_* resolutions.
	resID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	ledger.RecordUserResolution(resID, ResolutionAllowedUnedited, "h1")
	ledger.RecordUserResolution(resID, ResolutionWithdrawn, "")
	ledger.RecordUserResolution(resID, ResolutionDeclined, "")
	ledger.RecordUserResolution(resID, ResolutionExpired, "")
	ledger.RecordUserResolution(resID, ResolutionPending, "")
	rec, _ := ledger.Get(resID)
	if rec.UserResolution() != ResolutionAllowedUnedited {
		t.Fatalf("allowed resolution must never be downgraded, got %s", rec.UserResolution())
	}
}
