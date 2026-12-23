package outboundreceipt

import (
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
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

// Regression for #39689 P2: after ReleaseProbe(id, false) frees the HalfOpen probe slot (e.g.
// owner withdrawal), unrelated stale in-flight completions (adopted=true or adopted=false) must
// NOT close or re-open the breaker, and a subsequent probe must succeed and transition cleanly.
func TestActionLedgerHalfOpenUnboundProbeIgnoresStaleCompletionsAndCoverageRatio(t *testing.T) {
	tripAndReleaseHalfOpen := func(t *testing.T, clock *time.Time) *ActionLedger {
		t.Helper()
		ledger := NewActionLedger(
			WithLedgerClock(func() time.Time { return *clock }),
			WithBreakerThreshold(5),
			WithBreakerWindow(15*time.Minute),
			WithBreakerCooldown(10*time.Minute),
		)
		return ledger
	}

	t.Run("stale_adopted_true_cannot_close_unbound_half_open", func(t *testing.T) {
		now := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
		ledger := tripAndReleaseHalfOpen(t, &now)

		// Unrelated in-flight call starts BEFORE breaker opens.
		staleID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		staleHash := HashPayload("stale composed candidate")
		ledger.RecordModelCall(staleID, NewModelCallRecord(true, "m", 20, 10, 80, CallOK, staleHash, AirlockPassed))

		// Trip breaker OPEN with 5 zero-render failures.
		for range 5 {
			id := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
			if !ledger.AllowPaidGeneration(id, now) {
				t.Fatal("expected closed breaker to allow failure before threshold")
			}
			ledger.RecordModelCall(id, NewModelCallRecord(true, "m", 10, 5, 50, CallTimeout, "", AirlockDegradedPlain))
			now = now.Add(10 * time.Second)
		}
		if ledger.CoverageSnapshot().BreakerState() != BreakerOpen {
			t.Fatalf("expected BreakerOpen, got %s", ledger.CoverageSnapshot().BreakerState())
		}

		// Advance past cooldown -> bind probe -> owner withdraws via ReleaseProbe(probeID, false).
		now = now.Add(11 * time.Minute)
		probeID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		if !ledger.AllowPaidGeneration(probeID, now) {
			t.Fatal("expected half-open probe admission")
		}
		ledger.ReleaseProbe(probeID, false)
		if ledger.CoverageSnapshot().BreakerState() != BreakerHalfOpen {
			t.Fatalf("expected BreakerHalfOpen after ReleaseProbe(false), got %s", ledger.CoverageSnapshot().BreakerState())
		}

		// Stale in-flight completion arrives with adopted=true while no probe is bound:
		// MUST NOT close the breaker!
		ledger.RecordRenderedCard(staleID, staleHash)
		if got := ledger.CoverageSnapshot().BreakerState(); got != BreakerHalfOpen {
			t.Fatalf("stale adopted=true completion closed unbound HalfOpen breaker: got %s, want half_open", got)
		}

		// Next probe MUST be admitted and cleanly close the breaker on matching render.
		nextProbeID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		if !ledger.AllowPaidGeneration(nextProbeID, now) {
			t.Fatal("next half-open probe must be admitted")
		}
		nextHash := HashPayload("fresh probe candidate")
		ledger.RecordModelCall(nextProbeID, NewModelCallRecord(true, "m", 20, 10, 60, CallOK, nextHash, AirlockPassed))
		ledger.RecordRenderedCard(nextProbeID, nextHash)
		if got := ledger.CoverageSnapshot().BreakerState(); got != BreakerClosed {
			t.Fatalf("next probe did not close HalfOpen breaker: got %s, want closed", got)
		}
	})

	t.Run("stale_adopted_false_and_abort_cannot_reopen_unbound_half_open", func(t *testing.T) {
		now := time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)
		ledger := tripAndReleaseHalfOpen(t, &now)

		// Two unrelated in-flight calls start BEFORE breaker opens.
		staleMismatch := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		ledger.RecordModelCall(staleMismatch, NewModelCallRecord(true, "m", 20, 10, 80, CallOK, HashPayload("cand-1"), AirlockPassed))
		staleAbort := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		ledger.RecordModelCall(staleAbort, NewModelCallRecord(true, "m", 20, 10, 80, CallOK, HashPayload("cand-2"), AirlockPassed))

		// Trip breaker OPEN with 5 failures.
		for range 5 {
			id := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
			ledger.RecordModelCall(id, NewModelCallRecord(true, "m", 10, 5, 50, CallTimeout, "", AirlockDegradedPlain))
			now = now.Add(10 * time.Second)
		}
		now = now.Add(11 * time.Minute)
		probeID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		if !ledger.AllowPaidGeneration(probeID, now) {
			t.Fatal("expected half-open probe admission")
		}
		ledger.ReleaseProbe(probeID, false)

		// Stale in-flight mismatch (adopted=false) and render abort MUST NOT re-open the breaker.
		ledger.RecordRenderedCard(staleMismatch, HashPayload("different-baseline"))
		if got := ledger.CoverageSnapshot().BreakerState(); got != BreakerHalfOpen {
			t.Fatalf("stale adopted=false completion re-opened unbound HalfOpen breaker: got %s, want half_open", got)
		}
		ledger.RecordRenderAborted(staleAbort)
		if got := ledger.CoverageSnapshot().BreakerState(); got != BreakerHalfOpen {
			t.Fatalf("stale render abort re-opened unbound HalfOpen breaker: got %s, want half_open", got)
		}

		// Subsequent probe MUST still be admitted immediately (no bogus cooldown) and can re-open if it fails.
		nextProbeID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		if !ledger.AllowPaidGeneration(nextProbeID, now) {
			t.Fatal("next half-open probe must be admitted immediately without bogus cooldown")
		}
		ledger.RecordModelCall(nextProbeID, NewModelCallRecord(true, "m", 20, 10, 60, CallTimeout, "", AirlockDegradedPlain))
		if got := ledger.CoverageSnapshot().BreakerState(); got != BreakerOpen {
			t.Fatalf("failed next probe did not re-open HalfOpen breaker: got %s, want open", got)
		}
	})

	t.Run("coverage_ratio_universal_denominator", func(t *testing.T) {
		ledger := NewActionLedger()
		if got := ledger.CoverageSnapshot().CoverageRatio(); got != 0 {
			t.Fatalf("empty CoverageRatio() = %v, want 0", got)
		}
		ledger.BeginAction("", "doc", "main", AudienceExternalHuman, true, EligibilityEligible)
		ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		ledger.BeginAction("", "larkcli", "main", AudienceSelf, false, EligibilitySkippedSelfChat)
		snapFull := ledger.CoverageSnapshot()
		if snapFull.TotalEligibleExternal() != 2 || snapFull.CoveredCount() != 2 || snapFull.UncoveredBypassCount() != 0 || snapFull.CoverageRatio() != 1.0 {
			t.Fatalf("full coverage mismatch: %+v ratio=%v", snapFull, snapFull.CoverageRatio())
		}
		ledger.RecordUncoveredBypass("", "doc", "bash_cli", AudienceExternalHuman, "", "")
		ledger.RecordUncoveredBypass("", "im", "bash_cli", AudienceExternalHuman, "", "")
		ledger.RecordUncoveredBypass("", "im", "bash_cli", AudienceExternalHuman, "", "")
		snapGap := ledger.CoverageSnapshot()
		if snapGap.TotalEligibleExternal() != 5 || snapGap.CoveredCount() != 2 || snapGap.UncoveredBypassCount() != 3 || snapGap.CoverageRatio() != 0.4 {
			t.Fatalf("gap coverage mismatch: %+v ratio=%v", snapGap, snapGap.CoverageRatio())
		}
	})
}

func TestActionLedgerHalfOpenProbeHardeningAndClaimCLIObserveAtomicSingleUse(t *testing.T) {
	t.Run("half_open_rejects_empty_and_already_accounted_ids_without_wedging", func(t *testing.T) {
		now := time.Date(2026, 12, 23, 16, 0, 0, 0, time.UTC)
		ledger := NewActionLedger(
			WithLedgerClock(func() time.Time { return now }),
			WithBreakerThreshold(5),
			WithBreakerWindow(15*time.Minute),
			WithBreakerCooldown(10*time.Minute),
		)
		// Already-accounted doc action_id before tripping breaker.
		accountedID := ledger.BeginAction("", "doc", "main", AudienceExternalHuman, true, EligibilityEligible)
		candHash := HashPayload("already accounted")
		ledger.RecordModelCall(accountedID, NewModelCallRecord(true, "m", 10, 5, 20, CallOK, candHash, AirlockPassed))
		ledger.RecordRenderedCard(accountedID, candHash)
		if rec, ok := ledger.Get(accountedID); !ok || !rec.BreakerAccounted() {
			t.Fatalf("expected BreakerAccounted=true, got ok=%v rec=%+v", ok, rec)
		}

		// Trip breaker OPEN with 5 zero-render failures.
		for range 5 {
			id := ledger.BeginAction("", "doc", "main", AudienceExternalHuman, true, EligibilityEligible)
			ledger.RecordModelCall(id, NewModelCallRecord(true, "m", 10, 5, 20, CallTimeout, "", AirlockDegradedPlain))
			now = now.Add(10 * time.Second)
		}
		if ledger.CoverageSnapshot().BreakerState() != BreakerOpen {
			t.Fatalf("expected BreakerOpen, got %s", ledger.CoverageSnapshot().BreakerState())
		}

		// Past cooldown: empty actionID and already-accounted actionID MUST NOT enter or wedge HalfOpen.
		now = now.Add(11 * time.Minute)
		if ledger.AllowPaidGeneration("", now) {
			t.Fatal("AllowPaidGeneration(\"\") must be refused on HalfOpen transition")
		}
		if ledger.AllowPaidGeneration("   ", now) {
			t.Fatal("AllowPaidGeneration(whitespace) must be refused on HalfOpen transition")
		}
		if ledger.AllowPaidGeneration(accountedID, now) {
			t.Fatal("AllowPaidGeneration(alreadyAccountedID) must be refused on HalfOpen transition")
		}

		// A fresh unaccounted probe MUST immediately succeed, and after ReleaseProbe(false)
		// empty / alreadyAccountedID remain refused while a second fresh probe succeeds.
		probe1 := ledger.BeginAction("", "doc", "main", AudienceExternalHuman, true, EligibilityEligible)
		if !ledger.AllowPaidGeneration(probe1, now) {
			t.Fatal("fresh probe1 must be admitted immediately")
		}
		// Unrelated ReleaseProbe must NOT release probe1's slot.
		ledger.ReleaseProbe("obe_00000000000000000000000000000000", false)
		probeBlocked := ledger.BeginAction("", "doc", "main", AudienceExternalHuman, true, EligibilityEligible)
		if ledger.AllowPaidGeneration(probeBlocked, now) {
			t.Fatal("unrelated ReleaseProbe must not free active HalfOpen probe slot")
		}
		ledger.ReleaseProbe(probe1, false)
		if ledger.AllowPaidGeneration("", now) || ledger.AllowPaidGeneration(accountedID, now) || ledger.AllowPaidGeneration(probe1, now) {
			t.Fatal("empty, accounted, or released probe1 IDs must be refused in unbound HalfOpen")
		}
		probe2 := ledger.BeginAction("", "doc", "main", AudienceExternalHuman, true, EligibilityEligible)
		if !ledger.AllowPaidGeneration(probe2, now) {
			t.Fatal("fresh probe2 must be admitted after ReleaseProbe(probe1, false)")
		}
		h2 := HashPayload("probe2 ok")
		ledger.RecordModelCall(probe2, NewModelCallRecord(true, "m", 10, 5, 20, CallOK, h2, AirlockPassed))
		ledger.RecordRenderedCard(probe2, h2)
		if got := ledger.CoverageSnapshot().BreakerState(); got != BreakerClosed {
			t.Fatalf("probe2 did not close breaker: got %s", got)
		}
	})

	t.Run("claim_cli_observe_single_use_resolution_platform_and_race", func(t *testing.T) {
		ledger := NewActionLedger()
		matchIM := func(ch string) bool { return ch == "larkcli" || ch == "im" }
		matchDoc := func(ch string) bool { return ch == "doc" }

		// 1. IM receipt: single-use claim settles PlatformSent; 2nd replay fails.
		imID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		if !ledger.ClaimCLIObserve(imID, false, matchIM) {
			t.Fatal("first IM ClaimCLIObserve must succeed")
		}
		if rec, _ := ledger.Get(imID); rec.PlatformOutcome() != PlatformSent {
			t.Fatalf("claimed IM receipt platform = %s, want sent", rec.PlatformOutcome())
		}
		if ledger.ClaimCLIObserve(imID, false, matchIM) {
			t.Fatal("replayed IM ClaimCLIObserve must fail")
		}

		// 2. IM receipt already PlatformSent (e.g. sent via card) cannot be claimed by Bash CLI.
		imSentID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		ledger.RecordPlatformOutcome(imSentID, PlatformSent, "h1", "h1")
		if ledger.ClaimCLIObserve(imSentID, false, matchIM) {
			t.Fatal("already-sent IM receipt must not be claimable by Bash CLI")
		}

		// 3. Declined, withdrawn, and expired receipts must be rejected.
		for _, res := range []UserResolution{ResolutionDeclined, ResolutionWithdrawn, ResolutionExpired} {
			id := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
			ledger.RecordUserResolution(id, res, "")
			if ledger.ClaimCLIObserve(id, false, matchIM) {
				t.Fatalf("receipt with user resolution %s must be rejected", res)
			}
		}

		// 4. Doc receipt already PlatformSent (from 2-step readback) allowed ONCE, 2nd replay rejected;
		//    PlatformRefused / PlatformUnavailable / PlatformAlreadyDelivered rejected.
		docSentID := ledger.BeginAction("", "doc", "main", AudienceExternalHuman, true, EligibilityEligible)
		ledger.RecordPlatformOutcome(docSentID, PlatformSent, "h2", "h2")
		if !ledger.ClaimCLIObserve(docSentID, true, matchDoc) {
			t.Fatal("doc receipt with PlatformSent must allow first CLI observe claim")
		}
		if ledger.ClaimCLIObserve(docSentID, true, matchDoc) {
			t.Fatal("doc receipt must reject second replayed CLI observe claim")
		}
		for _, badPlat := range []PlatformOutcome{PlatformRefused, PlatformUnavailable, PlatformAlreadyDelivered, PlatformUncoveredBypass} {
			id := ledger.BeginAction("", "doc", "main", AudienceExternalHuman, true, EligibilityEligible)
			ledger.RecordPlatformOutcome(id, badPlat, "", "")
			if ledger.ClaimCLIObserve(id, true, matchDoc) {
				t.Fatalf("doc receipt with platform %s must be rejected", badPlat)
			}
		}

		// 5. Concurrent TOCTOU double-claim race: strictly 1 winner across 16 goroutines.
		raceID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		const workers = 16
		start := make(chan struct{})
		var winners atomic.Int32
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				<-start
				if ledger.ClaimCLIObserve(raceID, false, matchIM) {
					winners.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		if got := winners.Load(); got != 1 {
			t.Fatalf("concurrent ClaimCLIObserve winners = %d, want 1", got)
		}
	})
}
