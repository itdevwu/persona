# Proposal: dual-track verification for UX experience and core stability and performance

Status: proposal. Tracking issue: #39657. Related review-standard issues: #22564 and #39450. Audience:
contributors, maintainers, human reviewers and the PR review automation.

## 1. Why this exists

Persona moves on two axes at once: visible UX quality (experience, interaction, mode clarity, accessibility
and the speed people feel) and the stability and performance of the core beneath it (continuity, sync,
storage, envelope, gates, permissions, role orchestration, the extension manager and the shared Rust core).
Either axis can rot while the other looks green: a UI polish can blur permission or approval states or
duplicate optimistic sends, while a core change can silently regress ordering, memory, crash safety or
rolling-upgrade behavior that most PRs never exercise.

This proposal defines a dual-track verification route that weighs both axes equally, reuses the repository's
existing test stack, and evolves from observation to ratchets to path-based blocking without redundant
third-party frameworks, committed screenshot baselines or any new hosted GitHub Actions CI.

## 2. The two tracks

### 2.1 Core stability and performance track

Scope: `Continuity`, `Sync`, `Storage`, `Envelope`, `Gates`, `persona-core-runtime`, `persona-core-ffi`,
permission confirmation (`server/internal/assistant/task/permconfirm`), the role pipeline
(`server/internal/assistant/rolepipeline`) and the extension manager (`server/internal/extmgr`), plus shared
fixture contracts. The scoped rules live in `docs/review/app-core.md` and `docs/review/server.md`.

Required evidence for a change in scope:

1. Property tests for new or changed invariants: reuse the repository's bounded-generator Rust property
   tests in `native/app-core/crates/` (for example
   `native/app-core/crates/persona-core/tests/wire_snapshot_properties.rs`) or equivalent bounded coverage,
   and Go `rapid` tests on server state machines, parsers, schedulers and gates. The Rust core does not
   depend on `proptest` today; adopting it is a later decision and not a requirement. Fixed examples stay
   as regression tests, while property tests carry the general invariant.
2. Minimized counterexamples under `spec/fixtures/` with the domain README updated (`spec/README.md`),
   replayed by every consumer the domain names. Expected values are never generated from the implementation
   under test.
3. Hot-path benchmark numbers for performance-sensitive paths: Go `*_bench_test.go` (for example
   `server/internal/sessionlist/benchmark_test.go`, `server/internal/hubedge/edge_bench_test.go` or
   `server/internal/proxyproto/header_bench_test.go`) or the Rust core's existing boundary-cost and device
   benchmark harnesses (`native/app-core/README.md`). Report before and after numbers on the exact head and
   keep main-thread work bounded.
4. Rolling-upgrade compatibility checks: old and new peers keep talking and wire changes stay additive
   (`docs/architecture/evolution-guide.md`, `docs/protocol/rolling-upgrade-compatibility.md`).

### 2.2 UX experience and mode-confusion track

Scope: every client (Web, Apple, Android, HarmonyOS, Desktop), the hub's UI-facing projections, settings,
defaults, cards, streaming Markdown and counted state.

Review against `docs/design/PRINCIPLES.md`, `docs/design/AGENT_CHECKLIST.md` and
`docs/design/DESIGN_SYSTEM.md`. The hard invariants U1–U6 and performance budgets R4–R5 are defined in
`docs/review/ux.md` and are not restated here. Core UI Governance stays the existing
enforcement base for optional Core entries: apply the objective rules and manifests under
`spec/ui-governance/`, and the existing `scripts/ci/changed_ratchets.py --ui-only`,
`scripts/ci/ui_placement_ratchet.py` and `UI_GUARDS` integrity checks in
`scripts/ci/ui_governance/integrity.py` rather than adding a parallel placement system.

Each invariant maps to at least one executable test or fixture plus, for visual changes, light and dark
evidence in the PR (never committed).

## 3. Reuse the native test bases

| Platform | Native base to reuse | What it verifies |
| --- | --- | --- |
| Go server | `rapid` property tests, `*_bench_test.go`, existing test binaries | State-machine invariants, parsers, gates, allocations and hot paths |
| Web | Playwright (`web/playwright.config.ts`, `web/e2e/`) plus the in-repo `web-telemetry` helper | Interaction, layout stability, input latency and mode clarity in a real browser |
| Apple | `PerfTestCase` / `XCTHitchMetric` (`apple/PersonaUITests/PerfTestCase.swift`), `docs/apple/performance.md` rules | Launch, scroll hitch, main-thread blocking, memory and UI invariants |
| Android | Robolectric Compose tests using `captureToImage` for assertions, plus `RustCoreDeviceBenchmark` (`android/core/rustcore-android/src/androidTest/kotlin/persona/core/rustcore/RustCoreDeviceBenchmark.kt`) | UI state and screenshot assertions in memory, and core frame costs |
| HarmonyOS | `scripts/ci/harmony-host.sh` and `PerformanceAndLeaks.test.ets` (`harmony/entry/src/ohosTest/ets/test/PerformanceAndLeaks.test.ets`) | Host projection parity, memory and leak checks, and core behavior |
| Shared Rust core | `cargo test` through `scripts/ci/core.sh`, existing fixture replay, bounded-generator property tests (`proptest` is not a current dependency and is a later decision) | Continuity, sync, transport and envelope, stream repair and bounded parsing |
| UI governance | `scripts/ci/changed_ratchets.py --ui-only`, `scripts/ci/ui_placement_ratchet.py`, `UI_GUARDS` integrity checks | Optional Core entry ownership, default visibility, placement parity and protected guard edits |

Rules for the base:

- No new third-party test framework when the platform's native runner can express the check.
- No PNG or recording baselines in git; UI assertions compare in-memory bitmaps or DOM and accessibility
  state, and review evidence goes in the PR (`scripts/test/test_no_committed_screenshots.py`).
- Fixtures stay minimal, invented and domain-owned under `spec/fixtures/` (`spec/README.md`).
- Zero new hosted GitHub Actions CI. Keep the three local verification objects distinct and attribute every
  result to the object it actually verified (`docs/operations/main-verification.md`):
  - author local checks run on the exact PR HEAD;
  - `scripts/hooks/merge-pr.sh` runs `scripts/ci/merge_verify.py` under the merge lock against the temporary
    pre-merge merge tree of the latest base plus the PR head, and skips pure Rust changes that touch neither
    Go modules nor web files;
  - post-merge `main-verify-fix-loop` and its configured `extra_lanes` verify the merged `main` SHA.
  Each passed SHA is recorded only with its own commands and results; a pass on the temporary merge tree
  or on merged `main` is never evidence for the original PR HEAD. The existing hosted fast guards
  (`pr-fast-guards.yml`, `ui-governance.yml`) stay as they are.

## 4. Formal verification and local isolation boundary

Formal methods are a later layer for rules not already covered, not a build dependency. The repository
already runs a path-gated TLA+/TLC and Go trace-refinement workflow for the controlled upgrade cutover
(`.github/workflows/upgrade-formal.yml` to `scripts/ci/upgrade_formal.sh` to
`server/internal/upgrade/spec/tools/run_suite.sh`): TLC base gates, the reverse fixed-point proof and
probes, the B3 ablation, the orthogonal mutant matrix and the JSONL trace refinement and tamper check.
Future formal work is adding Lean 4 proofs in a planned top-level formal directory that does not exist yet
for the most critical core rules (for example permission revision equality, envelope and gate ordering, and
continuity invariants), alongside that existing workflow rather than replacing it. Boundary:

- Zero `sorry` and zero custom `axiom` in accepted Lean 4 specifications.
- Formal sources never enter the five-platform normal builds (server, web, Apple, Android, HarmonyOS),
  never require a Lean toolchain for ordinary PR checks, and never add or alter hosted GitHub Actions CI.
- The existing upgrade formal workflow `.github/workflows/upgrade-formal.yml` stays an independent lane; it
  is never weakened or replaced by the future formal lane.
- Nightly-only `loom` and `miri` checks and the future Lean 4 proofs live in local opt-in lanes that run
  only when their paths change or when a maintainer invokes them: they do not run in normal PR builds, do
  not install tools on developer machines, and do not block ordinary PRs until Step 1B ratchets and path
  blocking are explicitly enabled.

## 5. Evolution: observe, ratchet, path blocking

Stacked PR 1 (the review-standard layer):

- Root `REVIEW.md` defines the shared P0/P1/P2 semantics, review discipline, skip rules, the L1/L2/L3 layer
  split and path routing to the scoped guides `docs/review/app-core.md`, `docs/review/server.md` and
  `docs/review/ux.md`.
- `.claude/skills/ma-review/SKILL.md` and `.claude/skills/pr-review-merge-loop/SKILL.md` point reviewers to
  that shared standard, loaded from the PR's trusted base commit; candidate edits to the standard are
  reviewed as ordinary diff. Loading it inside `scripts/operations/pr_watch_review.py` and aligning the
  watcher's severity policy follow in a later stacked PR.

Step 1A (observe):

- Run the dual-track checks on affected paths and publish their results as advisory signals on the exact
  head.
- Record baselines and failure signatures for core property tests, benchmarks, UX invariants and web CLS/INP
  without blocking merges or raising any existing baseline.
- Keep the existing Core UI Governance checks (`scripts/ci/changed_ratchets.py --ui-only`, `UI_GUARDS`) and
  PR Fast Guards (`--pr-static`) green while collecting the new observations.
- Acceptance: every core-scope path maps to at least one property, fixture or benchmark check; every UX
  invariant in `docs/review/ux.md` maps to at least one executable test or fixture; the
  observed baseline report is reproducible from a clean main checkout; no new third-party test framework is
  introduced; no PNG baseline is committed; existing ratchets, UI governance checks and tests stay green.

Step 1B (ratchet and path blocking):

- Convert observed budgets into shrink-only ratchets using `scripts/ci/changed_ratchets.py` and
  `scripts/ci/lower_baselines.py`; baselines never rise and `UI_GUARDS` never narrows.
- Add path-based required checks: a PR touching a core-scope path runs the core property, fixture and
  benchmark lane; a PR touching UI or client paths runs the UX invariant and `--ui-only` lane; a PR touching
  the planned Lean 4 formal directory runs the opt-in formal lane. All heavy lanes stay local: on the exact
  PR HEAD before merge and on the merged `main` SHA after merge; no new hosted GitHub Actions CI is added.
- Acceptance: a deliberate regression in each track fails on the exact head through the matching path
  check; ratchet baselines cannot be raised; formal specs still have zero `sorry` and custom `axiom` and
  never affect the five-platform builds; verification runtime stays within the agreed local budget; no new
  third-party framework or committed image baseline is added; the PR template and `REVIEW.md` cite the same
  checks.
