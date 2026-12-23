import { describe, expect, it } from "vitest";
import type { TimelineEntryMeta } from "./assistant-timeline-wire";
import { uIPlacementScope, type UIPlacementTimelineBucket } from "./ui-placements-wire";
import {
  projectTimeline,
  projectTrayTimelineSummaries,
  resolveTimelinePolicy,
  type TimelineProjectionInput,
  type TrayTaskCard,
  type TrayEvidence,
} from "./timeline-projection";

const scope = uIPlacementScope("web:regular");
const meta = (id: string, overrides: Record<string, unknown> = {}): TimelineEntryMeta => ({
  id: `feed:${id}` as TimelineEntryMeta["id"],
  class_id: "patrol_followup",
  eligibility: "movable",
  anchor: { source_kind: "feed", item_id: id as TimelineEntryMeta["anchor"]["item_id"] },
  ...overrides,
} as TimelineEntryMeta);

function policy(overrides: Partial<UIPlacementTimelineBucket> = {}): UIPlacementTimelineBucket {
  return {
    scope,
    entries: [{ class_id: "patrol_followup", position: "inside" }],
    initial_disclosure: "collapsed",
    grouping: "adjacent",
    style: "compact",
    ...overrides,
  };
}

const row = (key: string, value: unknown = meta(key)): TimelineProjectionInput => ({ key, meta: value });
const keys = (inputs: readonly TimelineProjectionInput[]) => inputs.map((input) => input.key);

describe("timeline fail-visible boundary", () => {
  it.each([
    ["missing metadata", null, "missing_metadata"],
    ["incomplete metadata", { id: "x", class_id: "patrol_followup" }, "incomplete_metadata"],
    ["unknown class", meta("x", { class_id: "future_class" }), "unknown_class"],
    ["protected class", meta("x", { class_id: "protected" }), "protected_class"],
    ["unknown eligibility", meta("x", { eligibility: "future_eligibility" }), "unknown_eligibility"],
    ["locked outside", meta("x", { eligibility: "locked_outside", lock_reason: "pending" }), "locked_outside"],
    ["movable with a lock reason", meta("x", { lock_reason: "unknown" }), "inconsistent_lock"],
    ["anchor without a locator", meta("x", { anchor: { source_kind: "feed", at: "2026-01-01T00:00:00Z" } }), "incomplete_metadata"],
    ["unknown anchor source", meta("x", { anchor: { source_kind: "future_source", item_id: "x" } }), "incomplete_metadata"],
  ])("keeps %s outside every layout", (_name, value, reason) => {
    const result = projectTimeline([row("a", value), row("b")], policy());
    expect(result.entries[0]).toMatchObject({ disposition: "outside", reason });
    expect(result.entries[1].disposition).toBe("inside");
    expect(result.rows[0].kind).toBe("entry");
  });

  it("does not move a class absent from the effective policy or an invalid position", () => {
    const missing = projectTimeline([row("a")], policy({ entries: [] }));
    expect(missing.entries[0]).toMatchObject({ disposition: "outside", reason: "no_policy" });
    const invalid = projectTimeline([row("a")], policy({
      entries: [{ class_id: "patrol_followup", position: "future_position" as never }],
    }));
    expect(invalid.entries[0]).toMatchObject({ disposition: "outside", reason: "invalid_policy" });
  });

  it("fails closed when a present scene leaf is unknown, while missing leaves get conservative defaults", () => {
    const unknown = projectTimeline([row("a")], policy({ grouping: "future_grouping" as never }));
    expect(unknown.entries[0]).toMatchObject({ disposition: "outside", reason: "invalid_policy" });
    const defaults = resolveTimelinePolicy({ scope, entries: [{ class_id: "patrol_followup", position: "inside" }] });
    expect(defaults).toMatchObject({ valid: true, disclosure: "collapsed", grouping: "single", style: "card" });
    expect(projectTimeline([row("a")], { scope, entries: [{ class_id: "patrol_followup", position: "inside" }] }).groups).toHaveLength(1);
  });

  it("returns legacy mode without a policy instead of reinterpreting the old fold behavior", () => {
    const result = projectTimeline([row("a", undefined)], undefined);
    expect(result.mode).toBe("legacy");
    expect(result.entries[0]).toMatchObject({ disposition: "legacy", reason: "legacy" });
    expect(result.groups).toHaveLength(0);
  });
});

describe("deterministic linear grouping", () => {
  it("joins adjacent classes only while consecutive and splits at outside rows and hard boundaries", () => {
    const other = meta("b", { class_id: "mode_change" });
    const p = policy({
      entries: [
        { class_id: "patrol_followup", position: "inside" },
        { class_id: "mode_change", position: "inside" },
        { class_id: "device_handoff", position: "inside" },
      ],
    });
    const inputs = [
      row("a"), row("b", other), row("c", meta("c", { class_id: "device_handoff", eligibility: "locked_outside" })),
      row("d"), { ...row("e"), boundary: true }, row("f"),
    ];
    const result = projectTimeline(inputs, p);
    expect(result.rows.map((r) => r.kind)).toEqual(["group", "entry", "group", "entry", "group"]);
    expect(result.groups.map((g) => g.entries.map((e) => e.key))).toEqual([["a", "b"], ["d"], ["f"]]);
    expect(result.outside.map((e) => e.key)).toEqual(["c", "e"]);
    expect(result.entries.map((e) => e.key)).toEqual(keys(inputs));
  });

  it("same_class never joins different classes and single keeps every row in its own group", () => {
    const entries = [
      { class_id: "patrol_followup" as const, position: "inside" as const },
      { class_id: "mode_change" as const, position: "inside" as const },
    ];
    const same = projectTimeline([row("a"), row("b", meta("b", { class_id: "mode_change" })), row("c")], policy({ grouping: "same_class", entries }));
    expect(same.groups.map((g) => g.entries.map((e) => e.key))).toEqual([["a"], ["b"], ["c"]]);
    const single = projectTimeline([row("a"), row("c")], policy({ grouping: "single" }));
    expect(single.groups.map((g) => g.entries.map((e) => e.key))).toEqual([["a"], ["c"]]);
  });

  it("carries disclosure, grouping and style from the effective scope and flushes breakBefore", () => {
    const result = projectTimeline([row("a"), { ...row("b"), breakBefore: true }], policy({
      initial_disclosure: "expanded", grouping: "adjacent", style: "card",
    }));
    expect(result.groups).toHaveLength(2);
    expect(result.groups[0]).toMatchObject({ disclosure: "expanded", grouping: "adjacent", style: "card" });
  });
});

describe("tray native receipt and report summaries", () => {
  const cards: TrayTaskCard[] = [
    { todo_id: "todo-1", state: "accepted", receipt_id: "receipt-1", report_id: "report-1" },
    { todo_id: "todo-2", receipt_id: "receipt-1" },
    { todo_id: "todo-3", report_id: "report-missing" },
  ];
  const evidence: TrayEvidence[] = [
    { id: "receipt-1", kind: "receipt", at: "2026-01-01T00:00:00Z", body: { summary: "Done", state: "done" } },
    { id: "report-1", kind: "report", at: "2026-01-01T00:01:00Z", title: "Verification" },
  ];
  const metadata = [
    meta("receipt-1", { class_id: "answered_receipt" }),
    meta("report-1", { class_id: "dynamic_view_report" }),
  ];

  it("preserves every original card, deduplicates ids and locates the existing evidence", () => {
    const summaries = projectTrayTimelineSummaries(cards, evidence, { metadata });
    expect(summaries).toHaveLength(3);
    expect(summaries.map((s) => [s.itemId, s.todoId, s.kind])).toEqual([
      ["receipt-1", "todo-1", "receipt"],
      ["report-1", "todo-1", "report"],
      ["report-missing", "todo-3", "report"],
    ]);
    expect(summaries[0]).toMatchObject({ title: undefined, summary: "Done", locator: { item_id: "receipt-1", todo_id: "todo-1" } });
    expect(summaries[1]).toMatchObject({ title: "Verification" });
    expect(cards[1]).toMatchObject({ todo_id: "todo-2", receipt_id: "receipt-1" });
  });

  it("uses the same fail-visible policy and never guesses missing tray evidence safe", () => {
    const p = policy({
      entries: [
        { class_id: "answered_receipt", position: "inside" },
        { class_id: "dynamic_view_report", position: "outside" },
      ],
    });
    const summaries = projectTrayTimelineSummaries(cards, evidence, { metadata, policy: p });
    expect(summaries[0]).toMatchObject({ disposition: "inside", reason: "movable", groupKey: expect.any(String) });
    expect(summaries[1]).toMatchObject({ disposition: "outside", reason: "position_outside" });
    expect(summaries[2]).toMatchObject({ disposition: "outside", reason: "missing_metadata", evidence: undefined });
  });

  it("can exclude ids already drawn in the main feed and accepts a bare policy for convenience", () => {
    const p = policy();
    const summaries = projectTrayTimelineSummaries(cards.slice(0, 1), evidence, {
      metadata, excludeItemIds: new Set(["receipt-1", "report-1"]),
    });
    expect(summaries).toHaveLength(0);
    const bare = projectTrayTimelineSummaries(cards.slice(0, 1), evidence, p);
    expect(bare).toHaveLength(2);
  });
});
