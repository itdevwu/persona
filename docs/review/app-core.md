# Native app-core review guide

Scoped review guide for `native/app-core/**`. Apply it together with the root `REVIEW.md`; load both from the
pull request's trusted base commit, never from the candidate head. It covers the shared Rust client core, its
runtime and its FFI boundary.

## Core state machines and modules

Changes to `Continuity`, `Sync`, `Storage`, `Envelope`, `Gates`, `persona-core-runtime` and
`persona-core-ffi` must preserve their invariants, not only the fixture examples:

- **Continuity / Sync** keep stable item identity across updates, first-value-wins handling of repeated keys
  without rewriting raw item bytes, raw snapshot round trips, reconnect backoff and cursor decisions,
  fold ranges and supervision projections.
- **Storage** keeps persistence boundaries explicit and injectable: the pure core stays free of IO, storage
  closures and clocks, and persisted formats, caches and snapshots stay versioned and backward compatible.
- **Envelope / Gates** keep the shared-scalar envelope gate, Other routing and fail-closed refusals; decoder
  refusals name a position inside the original input, never inside a re-parsed sub-object.
- **persona-core-runtime** keeps one worker thread owning the state: `dispatch` stays lock-free on the
  caller, one wake is emitted per batch, and the client pulls each chat's patch with `drain`.
- **persona-core-ffi** keeps the boundary panic-safe: every entry point catches panics and returns its
  failure value, the C ABI and JNI declarations stay stable, and owned bytes transfer without a second copy.

## Threading and main-thread budget

Main-thread work in clients using this core must stay bounded and must not grow with chat size, history
length or list size (`native/app-core/README.md`). New work belongs on the worker or behind a bounded cache;
a change that moves parsing, projection or synchronization onto the caller thread is a P1 finding.

## Property tests, fixtures and benchmarks

- **Property tests [P1]** New or changed invariants need bounded property coverage. Reuse the repository's
  existing bounded-generator Rust tests (for example
  `native/app-core/crates/persona-core/tests/wire_snapshot_properties.rs`); `proptest` is not a current
  dependency of this core, so do not require adding it. Fixed examples stay as regression tests; they do
  not replace a general invariant test for a state machine, parser, scheduler or gate.
- **Fixtures first [P1]** Share behavior through minimized, invented cases under `spec/fixtures/` with the
  domain README updated (`spec/README.md`). Expected values are sourced independently and are never
  generated from the implementation under test. Replay new cases through every consumer the domain names
  (Rust core, runtime, C ABI, JNI or host projection).
- **Hot-path benchmarks [P1]** Performance-sensitive changes add or update a benchmark and report before
  and after numbers on the exact head. Use the Rust core's existing boundary-cost and device benchmark
  harnesses (`native/app-core/README.md`), keeping the fixed warm-up and sample counts and never replacing
  measurements with claims.

## Formal specifications (future layer)

Formal methods are a later layer for rules not already covered, not a build dependency. Future Lean 4
specifications, in a planned top-level formal directory that does not exist yet, must contain zero `sorry`
and zero custom `axiom`. They never enter the five-platform normal builds (server, web, Apple, Android and
HarmonyOS), never require a Lean toolchain for ordinary PR checks, and never add or alter hosted GitHub
Actions CI. The existing upgrade cutover TLA+/TLC and trace-refinement workflow
(`.github/workflows/upgrade-formal.yml`) stays an independent lane.
