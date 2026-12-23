package supervisequeue

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

type denoiseEntry struct {
	todo   string
	kind   string
	report string
	text   string
	note   string
}

type denoiseSignal struct {
	direction string
	todo      string
	kind      string
	report    string
	key       string
	immediate bool
	at        time.Time
}

func testNoticeOf(e denoiseEntry, s denoiseSignal) DirectionNotice {
	return DescribeDirectionNotice(s.direction, s.todo, s.kind, s.report, e.text, s.immediate, s.at, s.key)
}

func testAnnotate(e denoiseEntry, siblings []string) denoiseEntry {
	e.note = FormatFoldedSiblingsNote(siblings)
	return e
}

func TestFoldDirectionBatchCollapsesParallelSiblingRoutineReports(t *testing.T) {
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	entries := []denoiseEntry{
		{todo: "todo_1", kind: "report", report: "progress", text: "Waiting on shared CI pipeline"},
		{todo: "todo_2", kind: "report", report: "progress", text: "Waiting  on   shared\tCI pipeline"},
		{todo: "todo_3", kind: "report", report: "progress", text: "Waiting on shared CI pipeline"},
		{todo: "todo_4", kind: "report", report: "progress", text: "Waiting on shared CI pipeline"},
		{todo: "todo_5", kind: "report", report: "progress", text: "Waiting on shared CI pipeline"},
	}
	signals := make([]denoiseSignal, len(entries))
	for i, e := range entries {
		signals[i] = denoiseSignal{
			direction: "lead-alpha",
			todo:      e.todo,
			kind:      e.kind,
			report:    e.report,
			key:       fmt.Sprintf("k-%d", i),
			at:        base.Add(time.Duration(i) * time.Second),
		}
	}

	keptEntries, keptSignals, updates, suppressed, stats := FoldDirectionBatch(
		entries, signals, base.Add(10*time.Second), DefaultDirectionDenoiseWindow, nil, testNoticeOf, testAnnotate,
	)

	if len(keptEntries) != 1 || len(keptSignals) != 1 {
		t.Fatalf("expected 1 representative entry after folding 5 parallel sibling reports, got %d", len(keptEntries))
	}
	if keptEntries[0].todo != "todo_1" {
		t.Fatalf("expected first task todo_1 as representative, got %s", keptEntries[0].todo)
	}
	wantNote := "[folded 4 sibling task(s) in this direction: todo_2, todo_3, todo_4, todo_5]"
	if keptEntries[0].note != wantNote {
		t.Fatalf("unexpected folded note: got %q, want %q", keptEntries[0].note, wantNote)
	}
	if stats.FoldedInBatch() != 4 || stats.SuppressedCrossBatch() != 0 || !stats.Changed() {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if len(suppressed) != 0 {
		t.Fatalf("expected no cross-batch suppressed indices, got %v", suppressed)
	}
	if len(updates) != 1 {
		t.Fatalf("expected 1 direction update, got %d", len(updates))
	}
}

func TestFoldDirectionBatchSuppressesConfirmedShortWindowAndFailsOpenOnUnconfirmed(t *testing.T) {
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	n1 := DescribeDirectionNotice("lead-alpha", "todo_1", "no_progress", "", "waiting for build lock", false, base)
	key, hash, ok := DirectionFingerprint(n1)
	if !ok {
		t.Fatal("expected valid direction fingerprint")
	}
	compKey := DirectionCompositeKey(key, hash)

	entries := []denoiseEntry{{todo: "todo_2", kind: "no_progress", text: "waiting for build lock"}}
	signals := []denoiseSignal{{direction: "lead-alpha", todo: "todo_2", kind: "no_progress", key: "k-2", at: base.Add(30 * time.Second)}}

	// Unconfirmed (crash-reserved) entry must fail open and never suppress sibling tasks.
	unconfirmed := map[string]DirectionSeen{
		compKey: DescribeDirectionSeen(hash, "todo_1", DirectionReservationToken("todo_1", "k-1"), base),
	}
	keptEntries, _, _, suppressed, stats := FoldDirectionBatch(
		entries, signals, base.Add(30*time.Second), DefaultDirectionDenoiseWindow, unconfirmed, testNoticeOf, testAnnotate,
	)
	if len(keptEntries) != 1 || len(suppressed) != 0 || stats.SuppressedCrossBatch() != 0 {
		t.Fatalf("unconfirmed reservation must not suppress sibling: kept=%d suppressed=%v stats=%+v", len(keptEntries), suppressed, stats)
	}

	// Confirmed delivery suppresses identical routine notice from sibling within the 5-minute window.
	confirmed := map[string]DirectionSeen{
		compKey: DescribeDirectionSeen(hash, "todo_1", "", base),
	}
	keptEntries, keptSignals, updates, suppressed, stats := FoldDirectionBatch(
		entries, signals, base.Add(2*time.Minute), DefaultDirectionDenoiseWindow, confirmed, testNoticeOf, testAnnotate,
	)
	if len(keptEntries) != 0 || len(keptSignals) != 0 || len(updates) != 0 {
		t.Fatalf("confirmed delivery within window must suppress sibling: kept=%d updates=%d", len(keptEntries), len(updates))
	}
	if len(suppressed) != 1 || suppressed[0] != 0 || stats.SuppressedCrossBatch() != 1 {
		t.Fatalf("expected suppressed index [0], got %v stats=%+v", suppressed, stats)
	}

	// After the short window expires, the routine notice delivers fresh again.
	keptEntries, _, _, suppressed, stats = FoldDirectionBatch(
		entries, signals, base.Add(DefaultDirectionDenoiseWindow), DefaultDirectionDenoiseWindow, confirmed, testNoticeOf, testAnnotate,
	)
	if len(keptEntries) != 1 || len(suppressed) != 0 || stats.Changed() {
		t.Fatalf("expired window must allow fresh delivery: kept=%d suppressed=%v stats=%+v", len(keptEntries), suppressed, stats)
	}
}

func TestFoldDirectionBatchNeverSuppressesUrgentOrGenuineNewState(t *testing.T) {
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	urgentKinds := []struct {
		kind      string
		report    string
		immediate bool
	}{
		{"report", "done", false},
		{"report", "blocked", false},
		{"report", "question", false},
		{"review", "", false},
		{"ask", "", false},
		{"needs_you", "", false},
		{"write_conflict", "", false},
		{"pr_conflict", "", false},
		{"failed", "", false},
		{"all_stopped", "", false},
		{"stalled", "blocked", false},
		{"report", "progress", true}, // P0 / immediate override
		{"idle", "", true},           // handoff / immediate override
	}
	var entries []denoiseEntry
	var signals []denoiseSignal
	for i, tc := range urgentKinds {
		for j := range 2 {
			todoID := fmt.Sprintf("todo_%d_%d", i, j)
			entries = append(entries, denoiseEntry{todo: todoID, kind: tc.kind, report: tc.report, text: "same body"})
			signals = append(signals, denoiseSignal{
				direction: "lead-alpha",
				todo:      todoID,
				kind:      tc.kind,
				report:    tc.report,
				key:       fmt.Sprintf("k-%d-%d", i, j),
				immediate: tc.immediate,
				at:        base,
			})
		}
	}

	keptEntries, _, updates, suppressed, stats := FoldDirectionBatch(
		entries, signals, base, DefaultDirectionDenoiseWindow, nil, testNoticeOf, testAnnotate,
	)
	if len(keptEntries) != len(entries) || len(updates) != 0 || len(suppressed) != 0 || stats.Changed() {
		t.Fatalf("urgent/non-routine signals must never be folded: kept=%d want=%d stats=%+v", len(keptEntries), len(entries), stats)
	}

	// Genuine new content or different direction passes right through even for routine kinds.
	routineEntries := []denoiseEntry{
		{todo: "todo_a", kind: "report", report: "progress", text: "Step 1: compiling server"},
		{todo: "todo_b", kind: "report", report: "progress", text: "Step 2: running database tests"},
		{todo: "todo_c", kind: "report", report: "progress", text: "Step 1: compiling server"},
		{todo: "todo_d", kind: "report", report: "progress", text: ""},
		{todo: "todo_e", kind: "report", report: "progress", text: ""},
	}
	routineSignals := []denoiseSignal{
		{direction: "lead-alpha", todo: "todo_a", kind: "report", report: "progress", key: "ka", at: base},
		{direction: "lead-alpha", todo: "todo_b", kind: "report", report: "progress", key: "kb", at: base},
		{direction: "lead-beta", todo: "todo_c", kind: "report", report: "progress", key: "kc", at: base},
		{direction: "lead-alpha", todo: "todo_d", kind: "report", report: "progress", key: "kd", at: base},
		{direction: "lead-alpha", todo: "todo_e", kind: "report", report: "progress", key: "ke", at: base},
	}
	keptEntries, _, _, _, stats = FoldDirectionBatch(
		routineEntries, routineSignals, base, DefaultDirectionDenoiseWindow, nil, testNoticeOf, testAnnotate,
	)
	if len(keptEntries) != len(routineEntries) || stats.Changed() {
		t.Fatalf("distinct content, distinct directions, or empty content must not fold: kept=%d want=%d stats=%+v", len(keptEntries), len(routineEntries), stats)
	}
}

func TestDirectionEntryContentIncludesBothDetailAndLast(t *testing.T) {
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	buildFailed := prompts.SuperviseEntry{
		ID:     "todo_1",
		Kind:   "stalled",
		Detail: "No output for 15 minutes",
		Last:   "build failed on auth.go: undefined symbol",
	}
	runningTests := prompts.SuperviseEntry{
		ID:     "todo_2",
		Kind:   "stalled",
		Detail: "No output for 15 minutes",
		Last:   "running unit test suite across server packages",
	}
	sameAsFirst := prompts.SuperviseEntry{
		ID:     "todo_3",
		Kind:   "stalled",
		Detail: "No output for 15 minutes",
		Last:   "build failed on auth.go:   undefined symbol",
	}

	c1 := DirectionEntryContent(buildFailed, "")
	c2 := DirectionEntryContent(runningTests, "")
	c3 := DirectionEntryContent(sameAsFirst, "")
	if c1 == "" || c2 == "" || c1 == c2 {
		t.Fatalf("same Detail with different Last must produce distinct content: c1=%q c2=%q", c1, c2)
	}
	if c1 != c3 {
		t.Fatalf("same Detail and normalized Last must match: c1=%q c3=%q", c1, c3)
	}

	entries := []prompts.SuperviseEntry{buildFailed, runningTests, sameAsFirst}
	signals := []denoiseSignal{
		{direction: "lead-alpha", todo: "todo_1", kind: "stalled", key: "k1", at: base},
		{direction: "lead-alpha", todo: "todo_2", kind: "stalled", key: "k2", at: base},
		{direction: "lead-alpha", todo: "todo_3", kind: "stalled", key: "k3", at: base},
	}
	kept, _, _, _, stats := FoldDirectionBatch(
		entries, signals, base, DefaultDirectionDenoiseWindow, nil,
		func(e prompts.SuperviseEntry, s denoiseSignal) DirectionNotice {
			return DescribeDirectionNotice(s.direction, s.todo, s.kind, s.report, DirectionEntryContent(e, ""), s.immediate, s.at, s.key)
		},
		AnnotateDirectionEntry,
	)
	if len(kept) != 2 || stats.FoldedInBatch() != 1 {
		t.Fatalf("expected buildFailed+sameAsFirst folded while runningTests stays distinct: kept=%d stats=%+v", len(kept), stats)
	}
	if kept[0].ID != "todo_1" || kept[1].ID != "todo_2" {
		t.Fatalf("unexpected surviving entries: %q, %q", kept[0].ID, kept[1].ID)
	}
	if !strings.Contains(kept[0].Detail, "todo_3") || strings.Contains(kept[1].Detail, "[folded ") {
		t.Fatalf("unexpected annotations: kept0=%q kept1=%q", kept[0].Detail, kept[1].Detail)
	}
}

func TestDirectionDenoisePreservesKeyNewsKindsWithDistinctEventKeys(t *testing.T) {
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		kind   string
		report string
	}{
		{kind: "loop_noop"},
		{kind: "overdue"},
		{kind: "estimate_due"},
		{kind: "check", report: "no_progress"},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			if IsDirectionDenoisable(tc.kind, tc.report, false) {
				t.Fatalf("key-news kind %q must not be direction-denoisable", tc.kind)
			}
			entries := []denoiseEntry{
				{todo: "todo_1", kind: tc.kind, report: tc.report, text: "Same mechanical body"},
				{todo: "todo_2", kind: tc.kind, report: tc.report, text: "Same mechanical body"},
			}
			signals := []denoiseSignal{
				{direction: "lead-alpha", todo: "todo_1", kind: tc.kind, report: tc.report, key: "episode-1", at: base},
				{direction: "lead-alpha", todo: "todo_2", kind: tc.kind, report: tc.report, key: "episode-2", at: base.Add(time.Minute)},
			}
			kept, _, updates, suppressed, stats := FoldDirectionBatch(
				entries, signals, base.Add(time.Minute), DefaultDirectionDenoiseWindow, nil, testNoticeOf, testAnnotate,
			)
			if len(kept) != 2 || len(updates) != 0 || len(suppressed) != 0 || stats.Changed() {
				t.Fatalf("same body with distinct event keys must never fold or suppress: kept=%d updates=%d stats=%+v", len(kept), len(updates), stats)
			}
		})
	}
}

func TestDirectionDenoiseWallClockRollbackPassesThroughAndPrunesFutureTimestamps(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	futureAt := now.Add(2 * time.Hour)
	validAt := now.Add(-2 * time.Minute)
	expiredAt := now.Add(-6 * time.Minute)

	n := DescribeDirectionNotice("lead-alpha", "todo_1", "stalled", "", "waiting on CI", false, now, "k1")
	key, hash, ok := DirectionFingerprint(n)
	if !ok {
		t.Fatal("expected valid fingerprint")
	}
	compKey := DirectionCompositeKey(key, hash)

	// Negative elapsed time (wall clock stepped backward relative to persisted seen timestamp)
	// must NOT suppress the routine notice.
	futureSeen := map[string]DirectionSeen{
		compKey: DescribeDirectionSeen(hash, "todo_1", "", futureAt),
	}
	entries := []denoiseEntry{{todo: "todo_2", kind: "stalled", text: "waiting on CI"}}
	signals := []denoiseSignal{{direction: "lead-alpha", todo: "todo_2", kind: "stalled", key: "k2", at: now}}
	kept, _, _, suppressed, stats := FoldDirectionBatch(
		entries, signals, now, DefaultDirectionDenoiseWindow, futureSeen, testNoticeOf, testAnnotate,
	)
	if len(kept) != 1 || len(suppressed) != 0 || stats.SuppressedCrossBatch() != 0 {
		t.Fatalf("wall-clock rollback must pass through instead of amplifying window: kept=%d suppressed=%v stats=%+v", len(kept), suppressed, stats)
	}

	// PruneDirectionFingerprints must remove both expired and anomalous future timestamps while
	// keeping valid in-window timestamps.
	storeMap := map[string]time.Time{
		DirectionDenoiseKeyPrefix + "future":  futureAt,
		DirectionDenoiseKeyPrefix + "valid":   validAt,
		DirectionDenoiseKeyPrefix + "expired": expiredAt,
		"non_direction_key":                   futureAt,
	}
	PruneDirectionFingerprints(storeMap, now, DefaultDirectionDenoiseWindow, func(at time.Time) time.Time { return at })
	if _, exists := storeMap[DirectionDenoiseKeyPrefix+"future"]; exists {
		t.Fatal("expected anomalous future direction fingerprint to be pruned")
	}
	if _, exists := storeMap[DirectionDenoiseKeyPrefix+"expired"]; exists {
		t.Fatal("expected expired direction fingerprint to be pruned")
	}
	if _, exists := storeMap[DirectionDenoiseKeyPrefix+"valid"]; !exists {
		t.Fatal("expected valid in-window direction fingerprint to remain")
	}
	if _, exists := storeMap["non_direction_key"]; !exists {
		t.Fatal("non-direction key must remain untouched")
	}

	// DirectionNoiseTracker must likewise pass through and prune anomalous future entries when clock rolls back.
	var tracker DirectionNoiseTracker
	nFuture := DescribeDirectionNotice("lead-alpha", "todo_1", "stalled", "", "waiting on CI", false, futureAt, "kf")
	_, _, confirm, _, _ := tracker.Filter([]DirectionNotice{nFuture}, futureAt, DefaultDirectionDenoiseWindow, func(x DirectionNotice) string {
		return DirectionReservationToken(x.todo, x.signalKey)
	})
	confirm()

	nRolledBack := DescribeDirectionNotice("lead-alpha", "todo_2", "stalled", "", "waiting on CI", false, now, "kn")
	keptTracked, _, _, _, trackedStats := tracker.Filter([]DirectionNotice{nRolledBack}, now, DefaultDirectionDenoiseWindow, func(x DirectionNotice) string {
		return DirectionReservationToken(x.todo, x.signalKey)
	})
	if len(keptTracked) != 1 || trackedStats.SuppressedCrossBatch() != 0 {
		t.Fatalf("tracker must pass through on wall-clock rollback: kept=%d stats=%+v", len(keptTracked), trackedStats)
	}
}

func TestResolveDirectionScopeBypassesMainBackgroundEmptyUnknownAndFallback(t *testing.T) {
	cases := []struct {
		name           string
		recipient      string
		mainConv       string
		bgConv         string
		taskDirection  string
		todoFound      bool
		knownDirection bool
		want           string
	}{
		{name: "valid_same_direction", recipient: "lead-alpha", mainConv: "main-conv", bgConv: "bg-conv", taskDirection: "lead-alpha", todoFound: true, knownDirection: true, want: "lead-alpha"},
		{name: "main_conversation", recipient: "main-conv", mainConv: "main-conv", bgConv: "bg-conv", taskDirection: "main-conv", todoFound: true, knownDirection: true, want: ""},
		{name: "background_supervisor", recipient: "bg-conv", mainConv: "main-conv", bgConv: "bg-conv", taskDirection: "bg-conv", todoFound: true, knownDirection: true, want: ""},
		{name: "empty_direction", recipient: "lead-alpha", mainConv: "main-conv", bgConv: "bg-conv", taskDirection: "", todoFound: true, knownDirection: true, want: ""},
		{name: "missing_todo", recipient: "lead-alpha", mainConv: "main-conv", bgConv: "bg-conv", taskDirection: "lead-alpha", todoFound: false, knownDirection: true, want: ""},
		{name: "unknown_direction", recipient: "side-chat", mainConv: "main-conv", bgConv: "bg-conv", taskDirection: "side-chat", todoFound: true, knownDirection: false, want: ""},
		{name: "fallback_to_main", recipient: "main-conv", mainConv: "main-conv", bgConv: "bg-conv", taskDirection: "lead-alpha", todoFound: true, knownDirection: true, want: ""},
		{name: "cross_direction_mismatch", recipient: "lead-beta", mainConv: "main-conv", bgConv: "bg-conv", taskDirection: "lead-alpha", todoFound: true, knownDirection: true, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveDirectionScope(tc.recipient, tc.mainConv, tc.bgConv, tc.taskDirection, tc.todoFound, tc.knownDirection)
			if got != tc.want {
				t.Fatalf("ResolveDirectionScope = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestIsDirectionHighPriority(t *testing.T) {
	for _, p := range []string{"high", "HIGH", " urgent ", "p0", "P0"} {
		if !IsDirectionHighPriority(p) {
			t.Fatalf("expected %q to be high priority", p)
		}
	}
	for _, p := range []string{"", "normal", "low", "medium"} {
		if IsDirectionHighPriority(p) {
			t.Fatalf("expected %q not to be high priority", p)
		}
	}
}

func TestFoldDirectionBatchABAFoldsNonAdjacentIdenticalNotices(t *testing.T) {
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	entries := []denoiseEntry{
		{todo: "todo_a1", kind: "stalled", text: "Waiting on CI lock A"},
		{todo: "todo_b1", kind: "stalled", text: "Waiting on staging deploy B"},
		{todo: "todo_a2", kind: "stalled", text: "Waiting on CI lock A"},
	}
	signals := []denoiseSignal{
		{direction: "lead-alpha", todo: "todo_a1", kind: "stalled", key: "k-a1", at: base},
		{direction: "lead-alpha", todo: "todo_b1", kind: "stalled", key: "k-b1", at: base.Add(time.Second)},
		{direction: "lead-alpha", todo: "todo_a2", kind: "stalled", key: "k-a2", at: base.Add(2 * time.Second)},
	}

	keptEntries, keptSignals, updates, suppressed, stats := FoldDirectionBatch(
		entries, signals, base.Add(3*time.Second), DefaultDirectionDenoiseWindow, nil, testNoticeOf, testAnnotate,
	)
	if len(keptEntries) != 2 || len(keptSignals) != 2 {
		t.Fatalf("ABA batch must fold the two A notices and keep B: got %d kept", len(keptEntries))
	}
	if keptEntries[0].todo != "todo_a1" || keptEntries[1].todo != "todo_b1" {
		t.Fatalf("unexpected kept order: %q, %q", keptEntries[0].todo, keptEntries[1].todo)
	}
	if want := "[folded 1 sibling task(s) in this direction: todo_a2]"; keptEntries[0].note != want {
		t.Fatalf("expected todo_a1 annotated with todo_a2, got %q", keptEntries[0].note)
	}
	if keptEntries[1].note != "" {
		t.Fatalf("expected todo_b1 unannotated, got %q", keptEntries[1].note)
	}
	if stats.FoldedInBatch() != 1 || len(suppressed) != 0 {
		t.Fatalf("unexpected stats=%+v suppressed=%v", stats, suppressed)
	}
	if len(updates) != 2 {
		t.Fatalf("expected 2 distinct composite updates for A and B, got %d", len(updates))
	}

	// Confirm both A and B updates, then verify a second batch within 5m suppresses both A and B.
	confirmed := make(map[string]DirectionSeen, len(updates))
	for k, u := range updates {
		confirmed[k] = DescribeDirectionSeen(u.Hash(), u.OwnerTodo(), "", u.At())
	}
	wave2Entries := []denoiseEntry{
		{todo: "todo_a3", kind: "stalled", text: "Waiting on CI lock A"},
		{todo: "todo_b2", kind: "stalled", text: "Waiting on staging deploy B"},
	}
	wave2Signals := []denoiseSignal{
		{direction: "lead-alpha", todo: "todo_a3", kind: "stalled", key: "k-a3", at: base.Add(time.Minute)},
		{direction: "lead-alpha", todo: "todo_b2", kind: "stalled", key: "k-b2", at: base.Add(time.Minute)},
	}
	kept2, _, _, sup2, stats2 := FoldDirectionBatch(
		wave2Entries, wave2Signals, base.Add(time.Minute), DefaultDirectionDenoiseWindow, confirmed, testNoticeOf, testAnnotate,
	)
	if len(kept2) != 0 || len(sup2) != 2 || stats2.SuppressedCrossBatch() != 2 {
		t.Fatalf("both A and B must remain independently suppressed across batches: kept=%d sup=%v stats=%+v", len(kept2), sup2, stats2)
	}

	// DirectionNoiseTracker must match the exact ABA folding semantics.
	var tracker DirectionNoiseTracker
	notices := []DirectionNotice{
		DescribeDirectionNotice("lead-alpha", "todo_a1", "stalled", "", "Waiting on CI lock A", false, base, "k-a1"),
		DescribeDirectionNotice("lead-alpha", "todo_b1", "stalled", "", "Waiting on staging deploy B", false, base, "k-b1"),
		DescribeDirectionNotice("lead-alpha", "todo_a2", "stalled", "", "Waiting on CI lock A", false, base, "k-a2"),
	}
	keptTracked, foldedByIdx, _, _, _ := tracker.Filter(notices, base, DefaultDirectionDenoiseWindow, func(n DirectionNotice) string {
		return DirectionReservationToken(n.todo, n.signalKey)
	})
	if len(keptTracked) != 2 || !slices.Equal(foldedByIdx[0], []string{"todo_a2"}) || len(foldedByIdx[1]) != 0 {
		t.Fatalf("tracker ABA mismatch: kept=%d folded=%+v", len(keptTracked), foldedByIdx)
	}
}

func TestBuildDirectionContentDistinguishesStepsAndEvidence(t *testing.T) {
	a := BuildDirectionContent("running checks", 1, 3, []string{"unit passed"})
	b := BuildDirectionContent("running checks", 2, 3, []string{"unit passed"})
	c := BuildDirectionContent("running checks", 1, 3, []string{"race passed"})
	if a == b || a == c || b == c {
		t.Fatalf("distinct step/evidence must yield distinct canonical content: a=%q b=%q c=%q", a, b, c)
	}
	if empty := BuildDirectionContent("   ", 1, 3, []string{"ev"}); empty != "" {
		t.Fatalf("empty primary text must yield empty content, got %q", empty)
	}
}

func TestFormatFoldedSiblingsNoteCapsDisplayList(t *testing.T) {
	todos := []string{"t1", "t2", "t3", "t4", "t5", "t6", "t7", "t8", "t9", "t10"}
	got := FormatFoldedSiblingsNote(todos)
	if !strings.Contains(got, "folded 10 sibling task(s)") || !strings.Contains(got, "+2 more") {
		t.Fatalf("unexpected capped note: %q", got)
	}
}

func countDirectionEntries[F any](m map[string]F) (total int, byDir map[string]int) {
	byDir = make(map[string]int)
	for k := range m {
		if !strings.HasPrefix(k, DirectionDenoiseKeyPrefix) {
			continue
		}
		total++
		byDir[directionKeyBucket(k)]++
	}
	return total, byDir
}

func TestPruneAndApplyDirectionDenoiseEnforcePerDirectionAndGlobalCapsFailOpen(t *testing.T) {
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	now := base.Add(2 * time.Minute)
	const maxPerDir = DefaultMaxDirectionFingerprintsPerDirection
	const maxGlobal = DefaultMaxDirectionFingerprintsGlobal

	// 1. Seed an oversized persisted map (simulating restart reload):
	//    - 90 distinct hashes in lead-alpha (exceeds per-direction cap 64)
	//    - 10 additional directions x 55 hashes = 550 (total 640, exceeds global cap 512)
	//    - 1 non-direction key that must remain untouched.
	storeMap := map[string]DirectionSeen{
		`["todo_keep","stalled"]`: DescribeDirectionSeen("keep-hash", "todo_keep", "", base),
	}
	var alphaOldestKey, alphaNewestKey string
	var alphaOldestContent, alphaNewestContent string
	for i := range 90 {
		content := fmt.Sprintf("alpha-distinct-message-%03d", i)
		at := base.Add(time.Duration(i) * time.Second)
		n := DescribeDirectionNotice("lead-alpha", fmt.Sprintf("todo_a_%d", i), "stalled", "", content, false, at, fmt.Sprintf("ka-%d", i))
		k, h, ok := DirectionFingerprint(n)
		if !ok {
			t.Fatalf("expected valid fingerprint for %d", i)
		}
		ck := DirectionCompositeKey(k, h)
		storeMap[ck] = DescribeDirectionSeen(h, n.todo, "", at)
		if i == 0 {
			alphaOldestKey, alphaOldestContent = ck, content
		}
		if i == 89 {
			alphaNewestKey, alphaNewestContent = ck, content
		}
	}
	for d := range 10 {
		dir := fmt.Sprintf("lead-dir-%02d", d)
		for i := range 55 {
			content := fmt.Sprintf("dir-%02d-msg-%03d", d, i)
			at := base.Add(time.Duration(d*60+i) * time.Millisecond)
			n := DescribeDirectionNotice(dir, fmt.Sprintf("todo_%d_%d", d, i), "stalled", "", content, false, at, fmt.Sprintf("k-%d-%d", d, i))
			k, h, ok := DirectionFingerprint(n)
			if !ok {
				t.Fatalf("expected valid fingerprint for %s/%d", dir, i)
			}
			storeMap[DirectionCompositeKey(k, h)] = DescribeDirectionSeen(h, n.todo, "", at)
		}
	}

	PruneDirectionFingerprints(storeMap, now, DefaultDirectionDenoiseWindow, func(s DirectionSeen) time.Time { return s.At() })

	total, byDir := countDirectionEntries(storeMap)
	if total > maxGlobal {
		t.Fatalf("after reload prune: total direction entries = %d, want <= %d", total, maxGlobal)
	}
	for dir, cnt := range byDir {
		if cnt > maxPerDir {
			t.Fatalf("after reload prune: direction %q has %d entries, want <= %d", dir, cnt, maxPerDir)
		}
	}
	if _, ok := storeMap[`["todo_keep","stalled"]`]; !ok {
		t.Fatal("non-direction key must remain untouched after pruning")
	}
	if _, exists := storeMap[alphaOldestKey]; exists {
		t.Fatal("oldest entry in over-cap direction must be evicted first")
	}
	if _, exists := storeMap[alphaNewestKey]; !exists {
		t.Fatal("newest entry in over-cap direction must survive")
	}

	// Evicted oldest entry fails open (delivers again), while surviving newest entry still suppresses.
	probeEntries := []denoiseEntry{
		{todo: "todo_probe_old", kind: "stalled", text: alphaOldestContent},
		{todo: "todo_probe_new", kind: "stalled", text: alphaNewestContent},
	}
	probeSignals := []denoiseSignal{
		{direction: "lead-alpha", todo: "todo_probe_old", kind: "stalled", key: "kp-old", at: now},
		{direction: "lead-alpha", todo: "todo_probe_new", kind: "stalled", key: "kp-new", at: now},
	}
	kept, _, _, suppressed, stats := FoldDirectionBatch(
		probeEntries, probeSignals, now, DefaultDirectionDenoiseWindow, storeMap, testNoticeOf, testAnnotate,
	)
	if len(kept) != 1 || kept[0].todo != "todo_probe_old" {
		t.Fatalf("evicted oldest entry must fail open and newest must suppress: kept=%+v", kept)
	}
	if len(suppressed) != 1 || suppressed[0] != 1 || stats.SuppressedCrossBatch() != 1 {
		t.Fatalf("expected newest probe suppressed: suppressed=%v stats=%+v", suppressed, stats)
	}

	// Tie-breaking at identical timestamps must deterministically evict lexicographically smallest keys.
	sameAt := now.Add(-10 * time.Second)
	tieMap := make(map[string]DirectionSeen, 80)
	allTieKeys := make([]string, 0, 80)
	for i := range 80 {
		n := DescribeDirectionNotice("lead|pipe", fmt.Sprintf("todo_tie_%d", i), "stalled", "", fmt.Sprintf("tie-content-%03d", i), false, sameAt, fmt.Sprintf("kt-%d", i))
		k, h, ok := DirectionFingerprint(n)
		if !ok {
			t.Fatal("expected valid fingerprint")
		}
		ck := DirectionCompositeKey(k, h)
		tieMap[ck] = DescribeDirectionSeen(h, n.todo, "", sameAt)
		allTieKeys = append(allTieKeys, ck)
	}
	slices.Sort(allTieKeys)
	PruneDirectionFingerprints(tieMap, now, DefaultDirectionDenoiseWindow, func(s DirectionSeen) time.Time { return s.At() })
	if len(tieMap) != maxPerDir {
		t.Fatalf("same-timestamp direction must cap to %d, got %d", maxPerDir, len(tieMap))
	}
	for _, evictedKey := range allTieKeys[:80-maxPerDir] {
		if _, exists := tieMap[evictedKey]; exists {
			t.Fatalf("expected lexicographically smallest key %q to be evicted on timestamp tie", evictedKey)
		}
	}
	for _, keptKey := range allTieKeys[80-maxPerDir:] {
		if _, exists := tieMap[keptKey]; !exists {
			t.Fatalf("expected lexicographically larger key %q to survive timestamp tie", keptKey)
		}
	}

	// ApplyDirectionDenoise with a burst of 90 distinct entries in one batch must cap both next and previous.
	prevOversized := make(map[string]DirectionSeen, 90)
	nextBurst := make(map[string]DirectionSeen, 90)
	burstEntries := make([]denoiseEntry, 0, 90)
	burstSignals := make([]denoiseSignal, 0, 90)
	burstOutKeys := make([]string, 0, 90)
	for i := range 90 {
		at := base.Add(time.Duration(i) * time.Second)
		n := DescribeDirectionNotice("lead-alpha", fmt.Sprintf("todo_prev_%d", i), "stalled", "", fmt.Sprintf("prev-content-%03d", i), false, at, fmt.Sprintf("kp-%d", i))
		k, h, _ := DirectionFingerprint(n)
		prevOversized[DirectionCompositeKey(k, h)] = DescribeDirectionSeen(h, n.todo, "", at)

		burstEntries = append(burstEntries, denoiseEntry{todo: fmt.Sprintf("todo_b_%d", i), kind: "stalled", text: fmt.Sprintf("burst-content-%03d", i)})
		burstSignals = append(burstSignals, denoiseSignal{direction: "lead-alpha", todo: fmt.Sprintf("todo_b_%d", i), kind: "stalled", key: fmt.Sprintf("kb-%d", i), at: now})
		burstOutKeys = append(burstOutKeys, fmt.Sprintf("task-key-%d", i))
	}
	ApplyDirectionDenoise(
		burstEntries, burstSignals, burstOutKeys, now, DefaultDirectionDenoiseWindow, prevOversized, nextBurst,
		func(s DirectionSeen) string { return s.Hash() },
		func(s DirectionSeen) string { return s.ReservedKey() },
		func(s DirectionSeen) time.Time { return s.At() },
		func(hash, token string, at time.Time) DirectionSeen {
			return DescribeDirectionSeen(hash, "", token, at)
		},
		testNoticeOf, testAnnotate,
	)
	if totalNext, byDirNext := countDirectionEntries(nextBurst); totalNext > maxGlobal || byDirNext["lead-alpha"] > maxPerDir {
		t.Fatalf("ApplyDirectionDenoise must cap next: total=%d alpha=%d", totalNext, byDirNext["lead-alpha"])
	}
	if totalPrev, byDirPrev := countDirectionEntries(prevOversized); totalPrev > maxGlobal || byDirPrev["lead-alpha"] > maxPerDir {
		t.Fatalf("ApplyDirectionDenoise must cap rollback previous: total=%d alpha=%d", totalPrev, byDirPrev["lead-alpha"])
	}

	// AckDirectionSignals with atOf must confirm matching reservations and enforce caps on oversized maps.
	ackMap := make(map[string]DirectionSeen, 90)
	var newestAckKey string
	for i := range 90 {
		at := base.Add(time.Duration(i) * time.Second)
		todoID := fmt.Sprintf("todo_ack_%d", i)
		sigKey := fmt.Sprintf("kack-%d", i)
		n := DescribeDirectionNotice("lead-alpha", todoID, "stalled", "", fmt.Sprintf("ack-content-%03d", i), false, at, sigKey)
		k, h, _ := DirectionFingerprint(n)
		ck := DirectionCompositeKey(k, h)
		ackMap[ck] = DescribeDirectionSeen(h, todoID, DirectionReservationToken(todoID, sigKey), at)
		if i == 89 {
			newestAckKey = ck
		}
	}
	ackChanged := AckDirectionSignals(
		ackMap,
		[]denoiseSignal{{todo: "todo_ack_89", key: "kack-89"}},
		func(g denoiseSignal) string { return DirectionReservationToken(g.todo, g.key) },
		func(s DirectionSeen) string { return s.ReservedKey() },
		func(s DirectionSeen) DirectionSeen { return DescribeDirectionSeen(s.Hash(), s.OwnerTodo(), "", s.At()) },
		func(s DirectionSeen) time.Time { return s.At() },
	)
	if !ackChanged {
		t.Fatal("expected AckDirectionSignals to report changed on confirm + cap trim")
	}
	if totalAck, byDirAck := countDirectionEntries(ackMap); totalAck > maxGlobal || byDirAck["lead-alpha"] > maxPerDir {
		t.Fatalf("AckDirectionSignals must cap confirmed map: total=%d alpha=%d", totalAck, byDirAck["lead-alpha"])
	}
	if got := ackMap[newestAckKey]; got.ReservedKey() != "" {
		t.Fatalf("expected newest entry reservation cleared on confirm, got %q", got.ReservedKey())
	}
}

func TestDirectionNoiseTrackerEnforcesCapsAcrossReserveConfirmAndRollback(t *testing.T) {
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	const maxPerDir = DefaultMaxDirectionFingerprintsPerDirection
	const maxGlobal = DefaultMaxDirectionFingerprintsGlobal

	var tracker DirectionNoiseTracker
	// Inject 90 distinct notices into one direction within the 5-minute window and confirm each.
	for i := range 90 {
		at := base.Add(time.Duration(i) * time.Second)
		n := DescribeDirectionNotice("lead-alpha", fmt.Sprintf("todo_a_%d", i), "stalled", "", fmt.Sprintf("alpha-msg-%03d", i), false, at, fmt.Sprintf("ka-%d", i))
		_, _, confirm, _, _ := tracker.Filter([]DirectionNotice{n}, at, DefaultDirectionDenoiseWindow, func(x DirectionNotice) string {
			return DirectionReservationToken(x.todo, x.signalKey)
		})
		confirm()
		total, byDir := countDirectionEntries(tracker.seen)
		if total > maxGlobal || byDir["lead-alpha"] > maxPerDir {
			t.Fatalf("step %d: tracker exceeded cap after confirm: total=%d alpha=%d", i, total, byDir["lead-alpha"])
		}
	}

	// Oldest entry (i=0) was evicted and must pass through fail-open, while newest entry (i=89) suppresses.
	checkAt := base.Add(95 * time.Second)
	nOld := DescribeDirectionNotice("lead-alpha", "todo_probe_old", "stalled", "", "alpha-msg-000", false, checkAt, "kp-old")
	nNew := DescribeDirectionNotice("lead-alpha", "todo_probe_new", "stalled", "", "alpha-msg-089", false, checkAt, "kp-new")
	kept, _, _, rollback, stats := tracker.Filter([]DirectionNotice{nOld, nNew}, checkAt, DefaultDirectionDenoiseWindow, func(x DirectionNotice) string {
		return DirectionReservationToken(x.todo, x.signalKey)
	})
	if len(kept) != 1 || kept[0].todo != "todo_probe_old" || stats.SuppressedCrossBatch() != 1 {
		t.Fatalf("expected evicted oldest to fail open and newest to suppress: kept=%+v stats=%+v", kept, stats)
	}
	rollback()
	if total, byDir := countDirectionEntries(tracker.seen); total > maxGlobal || byDir["lead-alpha"] > maxPerDir {
		t.Fatalf("tracker exceeded cap after rollback: total=%d alpha=%d", total, byDir["lead-alpha"])
	}

	// Flood 12 directions x 60 distinct notices = 720 within 5 minutes and verify global cap 512.
	for d := range 12 {
		dir := fmt.Sprintf("lead-flood-%02d", d)
		batch := make([]DirectionNotice, 0, 60)
		at := base.Add(2*time.Minute + time.Duration(d)*time.Second)
		for i := range 60 {
			batch = append(batch, DescribeDirectionNotice(dir, fmt.Sprintf("todo_%d_%d", d, i), "stalled", "", fmt.Sprintf("flood-%d-%03d", d, i), false, at, fmt.Sprintf("kf-%d-%d", d, i)))
		}
		_, _, confirm, rollbackFlood, _ := tracker.Filter(batch, at, DefaultDirectionDenoiseWindow, func(x DirectionNotice) string {
			return DirectionReservationToken(x.todo, x.signalKey)
		})
		if d%3 == 0 {
			rollbackFlood()
		} else {
			confirm()
		}
		total, byDir := countDirectionEntries(tracker.seen)
		if total > maxGlobal {
			t.Fatalf("dir %s: tracker exceeded global cap: total=%d > %d", dir, total, maxGlobal)
		}
		for kDir, cnt := range byDir {
			if cnt > maxPerDir {
				t.Fatalf("dir %s: direction %q exceeded per-direction cap: %d > %d", dir, kDir, cnt, maxPerDir)
			}
		}
	}
}

func TestDirectionNoiseTrackerConcurrentRace(t *testing.T) {
	var tracker DirectionNoiseTracker
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			dir := fmt.Sprintf("lead-%d", worker%2)
			for step := range 25 {
				now := base.Add(time.Duration(step) * 30 * time.Second)
				notices := []DirectionNotice{
					DescribeDirectionNotice(dir, fmt.Sprintf("todo_%d_%d_a", worker, step), "report", "progress", "waiting on shared build", false, now, fmt.Sprintf("ka-%d-%d", worker, step)),
					DescribeDirectionNotice(dir, fmt.Sprintf("todo_%d_%d_b", worker, step), "report", "progress", "waiting on shared build", false, now, fmt.Sprintf("kb-%d-%d", worker, step)),
					DescribeDirectionNotice(dir, fmt.Sprintf("todo_%d_%d_u", worker, step), "report", "blocked", "waiting on shared build", true, now, fmt.Sprintf("ku-%d-%d", worker, step)),
				}
				kept, _, confirm, rollback, _ := tracker.Filter(notices, now, DefaultDirectionDenoiseWindow, func(n DirectionNotice) string {
					return DirectionReservationToken(n.todo, n.signalKey)
				})
				urgentKept := 0
				for _, k := range kept {
					if k.immediate {
						urgentKept++
					}
				}
				if urgentKept != 1 {
					t.Errorf("worker %d step %d: expected urgent notice preserved, got %d", worker, step, urgentKept)
				}
				if step%3 == 0 {
					rollback()
				} else {
					confirm()
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestDirectionNoiseTrackerConcurrentCapRace(t *testing.T) {
	var tracker DirectionNoiseTracker
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	var wg sync.WaitGroup
	for g := range 10 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			dir := fmt.Sprintf("lead-race-%02d", worker)
			for step := range 80 {
				now := base.Add(time.Duration(step) * time.Second)
				n := DescribeDirectionNotice(
					dir,
					fmt.Sprintf("todo_%d_%d", worker, step),
					"stalled",
					"",
					fmt.Sprintf("distinct-race-%d-%03d", worker, step),
					false,
					now,
					fmt.Sprintf("kr-%d-%d", worker, step),
				)
				_, _, confirm, rollback, _ := tracker.Filter([]DirectionNotice{n}, now, DefaultDirectionDenoiseWindow, func(x DirectionNotice) string {
					return DirectionReservationToken(x.todo, x.signalKey)
				})
				if step%4 == 0 {
					rollback()
				} else {
					confirm()
				}
			}
		}(g)
	}
	wg.Wait()

	total, byDir := countDirectionEntries(tracker.seen)
	if total > DefaultMaxDirectionFingerprintsGlobal {
		t.Fatalf("concurrent tracker exceeded global cap: total=%d > %d", total, DefaultMaxDirectionFingerprintsGlobal)
	}
	for dir, cnt := range byDir {
		if cnt > DefaultMaxDirectionFingerprintsPerDirection {
			t.Fatalf("concurrent tracker direction %q exceeded per-direction cap: %d > %d", dir, cnt, DefaultMaxDirectionFingerprintsPerDirection)
		}
	}
}

func TestDirectionDenoisePreservesForegroundStalledEpisodes(t *testing.T) {
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	const body = "The Agent may be stuck. Its terminal and work history have stopped changing. Let the owner know and leave the Agent running."

	if IsDirectionDenoisable("foreground_stalled", "", false) {
		t.Fatal("foreground_stalled must not be on the cross-batch direction denoise allowlist")
	}

	var tracker DirectionNoiseTracker
	ep1 := DescribeDirectionNotice("lead-alpha", "todo_1", "foreground_stalled", "", body, false, base, "sess-1@2026-12-23T10:00:00Z")
	kept1, _, confirm1, _, stats1 := tracker.Filter([]DirectionNotice{ep1}, base, DefaultDirectionDenoiseWindow, func(n DirectionNotice) string {
		return DirectionReservationToken(n.todo, n.signalKey)
	})
	if len(kept1) != 1 || stats1.Changed() {
		t.Fatalf("first foreground_stalled episode must pass through: kept=%d stats=%+v", len(kept1), stats1)
	}
	confirm1()

	ep2 := DescribeDirectionNotice("lead-alpha", "todo_1", "foreground_stalled", "", body, false, base.Add(2*time.Minute), "sess-1@2026-12-23T10:02:00Z")
	kept2, _, confirm2, _, stats2 := tracker.Filter([]DirectionNotice{ep2}, base.Add(2*time.Minute), DefaultDirectionDenoiseWindow, func(n DirectionNotice) string {
		return DirectionReservationToken(n.todo, n.signalKey)
	})
	if len(kept2) != 1 || stats2.SuppressedCrossBatch() != 0 {
		t.Fatalf("second foreground_stalled episode within 5m with distinct key must not be suppressed: kept=%d stats=%+v", len(kept2), stats2)
	}
	confirm2()
}

func TestApplyDirectionDenoisePreservesFoldedSiblingsInRetrySet(t *testing.T) {
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	now := base.Add(time.Minute)

	// Seed one confirmed cross-batch fingerprint so we verify cross-batch suppressed signals
	// stay excluded from retry while in-batch folded siblings are retained in retry.
	priorNotice := DescribeDirectionNotice("lead-alpha", "todo_prev", "stalled", "", "already confirmed", false, base, "k-prev")
	priorKey, priorHash, ok := DirectionFingerprint(priorNotice)
	if !ok {
		t.Fatal("expected valid prior fingerprint")
	}
	priorCompKey := DirectionCompositeKey(priorKey, priorHash)
	previous := map[string]DirectionSeen{
		priorCompKey: DescribeDirectionSeen(priorHash, "todo_prev", "", base),
	}
	next := map[string]DirectionSeen{
		priorCompKey: DescribeDirectionSeen(priorHash, "todo_prev", "", base),
		"task-1":     DescribeDirectionSeen("h1", "todo_1", "k1", now),
		"task-2":     DescribeDirectionSeen("h2", "todo_2", "k2", now),
		"task-3":     DescribeDirectionSeen("h3", "todo_3", "k3", now),
		"task-sup":   DescribeDirectionSeen("h4", "todo_sup", "ksup", now),
	}
	entries := []denoiseEntry{
		{todo: "todo_1", kind: "stalled", text: "Waiting on shared CI"},
		{todo: "todo_2", kind: "stalled", text: "Waiting on shared CI"},
		{todo: "todo_sup", kind: "stalled", text: "already confirmed"},
		{todo: "todo_3", kind: "stalled", text: "Waiting on shared CI"},
	}
	signals := []denoiseSignal{
		{direction: "lead-alpha", todo: "todo_1", kind: "stalled", key: "k1", at: now},
		{direction: "lead-alpha", todo: "todo_2", kind: "stalled", key: "k2", at: now},
		{direction: "lead-alpha", todo: "todo_sup", kind: "stalled", key: "ksup", at: now},
		{direction: "lead-alpha", todo: "todo_3", kind: "stalled", key: "k3", at: now},
	}
	outKeys := []string{"task-1", "task-2", "task-sup", "task-3"}

	out, kept, retry, stats := ApplyDirectionDenoise(
		entries, signals, outKeys, now, DefaultDirectionDenoiseWindow, previous, next,
		func(s DirectionSeen) string { return s.Hash() },
		func(s DirectionSeen) string { return s.ReservedKey() },
		func(s DirectionSeen) time.Time { return s.At() },
		func(hash, token string, at time.Time) DirectionSeen {
			return DescribeDirectionSeen(hash, "", token, at)
		},
		testNoticeOf, testAnnotate,
	)

	if len(out) != 1 || len(kept) != 1 || kept[0].todo != "todo_1" {
		t.Fatalf("delivered set must contain only representative todo_1: out=%d kept=%+v", len(out), kept)
	}
	if stats.FoldedInBatch() != 2 || stats.SuppressedCrossBatch() != 1 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	gotRetry := make([]string, len(retry))
	for i, g := range retry {
		gotRetry[i] = g.todo
	}
	wantRetry := []string{"todo_1", "todo_2", "todo_3"}
	if !slices.Equal(gotRetry, wantRetry) {
		t.Fatalf("retry set = %v, want %v (folded siblings retained, cross-batch suppressed excluded)", gotRetry, wantRetry)
	}

	target := NewDirectionReserveTarget[denoiseSignal]("lead-alpha")
	if target.To() != "lead-alpha" {
		t.Fatalf("target.To() = %q, want lead-alpha", target.To())
	}
	target.SetRetry(retry)
	if got := target.RetryOr(kept); len(got) != 3 {
		t.Fatalf("RetryOr must return captured retry set, got %d", len(got))
	}
	var emptyTarget DirectionReserveTarget[denoiseSignal]
	if got := emptyTarget.RetryOr(kept); len(got) != 1 || got[0].todo != "todo_1" {
		t.Fatalf("empty RetryOr must fall back to kept, got %+v", got)
	}
	if got := FirstOrFallback([][]denoiseSignal{retry}, kept); len(got) != 3 {
		t.Fatalf("FirstOrFallback with override must return retry, got %d", len(got))
	}
	if got := FirstOrFallback(nil, kept); len(got) != 1 || got[0].todo != "todo_1" {
		t.Fatalf("FirstOrFallback without override must fall back to kept, got %+v", got)
	}

	// When every signal in the batch is suppressed cross-batch, retry must be empty.
	supOut, supKept, supRetry, supStats := ApplyDirectionDenoise(
		[]denoiseEntry{{todo: "todo_sup2", kind: "stalled", text: "already confirmed"}},
		[]denoiseSignal{{direction: "lead-alpha", todo: "todo_sup2", kind: "stalled", key: "ksup2", at: now}},
		[]string{"task-sup2"},
		now, DefaultDirectionDenoiseWindow, previous, next,
		func(s DirectionSeen) string { return s.Hash() },
		func(s DirectionSeen) string { return s.ReservedKey() },
		func(s DirectionSeen) time.Time { return s.At() },
		func(hash, token string, at time.Time) DirectionSeen {
			return DescribeDirectionSeen(hash, "", token, at)
		},
		testNoticeOf, testAnnotate,
	)
	if len(supOut) != 0 || len(supKept) != 0 || len(supRetry) != 0 || supStats.SuppressedCrossBatch() != 1 {
		t.Fatalf("all-suppressed batch must yield empty out/kept/retry: out=%d kept=%d retry=%d stats=%+v", len(supOut), len(supKept), len(supRetry), supStats)
	}
}
