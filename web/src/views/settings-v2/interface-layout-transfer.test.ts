// @vitest-environment node
import { describe, expect, it, vi } from "vitest";
import type { OverviewEntry } from "../../lib/overview-cards";
import type { SidebarPrefs } from "../../lib/sidebar-pages";
import type { PrivatePlacements, PublicPlacementPatchResult, PublicPlacements } from "../../lib/ui-placements-client";
import { MAX_UI_PLACEMENT_OPERATIONS, type UIPlacementEdit } from "../../lib/ui-placements-edits";
import { projectUIPlacements } from "../../lib/ui-placements-projection";
import {
  uIPlacementEntryVariantID,
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  uIPlacementSlotID,
  uIPlacementVariantID,
  type UIPlacementBucket,
  type UIPlacementRevision,
  type UIPlacementScope,
} from "../../lib/ui-placements-wire";
import { COMPOSER_SAVED_PROMPTS_REGION } from "../chat/composer-saved-prompt-placements";
import { createLayoutHistoryStore } from "./interface-layout-history";
import {
  buildLayoutExportDocument,
  chunkPlacementOperations,
  defaultImportMapping,
  executeLayoutImport,
  isValidTransferScope,
  LAYOUT_TRANSFER_MAX_BYTES,
  LAYOUT_TRANSFER_SCHEMA,
  LAYOUT_TRANSFER_VERSION,
  layoutExportFilename,
  listCustomizedPublicScopes,
  parseLayoutTransferJson,
  planLayoutImport,
  serializeLayoutExportDocument,
  summarizeLayoutExportDocument,
  type LayoutTransferDocument,
} from "./interface-layout-transfer";

const WEB_REGULAR = uIPlacementScope("web:regular");
const WEB_COMPACT = uIPlacementScope("web:compact");
const IOS_COMPACT = uIPlacementScope("ios:compact");
const GLOBAL_SCOPE = uIPlacementScope("global");

const HEADER_REGION = uIPlacementRegionID("core/conversation.header");
const COMPOSER_REGION = uIPlacementRegionID("core/composer.actions");
const SIDEBAR_REGION = uIPlacementRegionID("core/navigation.sidebar-conversations");

const TASKS_ID = uIPlacementID("core/conversation.tasks");
const FILES_ID = uIPlacementID("core/conversation.files");
const VOICE_ID = uIPlacementID("module/voice/open");
const ATTACH_ID = uIPlacementID("core/composer.attach");
const MODEL_ID = uIPlacementID("core/composer.model");

function makePublicSnapshot(opts?: {
  revision?: string;
  overrides?: UIPlacementBucket[];
  timelineOverrides?: NonNullable<PublicPlacements["layout"]["timeline"]>["overrides"];
  withoutTimeline?: boolean;
  extraBaseline?: UIPlacementBucket[];
}): PublicPlacements {
  const baseline: UIPlacementBucket[] = [
    {
      scope: GLOBAL_SCOPE,
      region_id: HEADER_REGION,
      variant: uIPlacementVariantID("default"),
      entries: [
        { id: TASKS_ID, visibility: "pinned", binding: { hosts: ["web", "ios"] } },
        { id: FILES_ID, visibility: "more", binding: { hosts: ["web"] } },
        { id: VOICE_ID, visibility: "hidden", binding: { hosts: ["web"] } },
      ],
    },
    {
      scope: GLOBAL_SCOPE,
      region_id: COMPOSER_REGION,
      entries: [
        { id: ATTACH_ID, visibility: "pinned", binding: { hosts: ["web", "ios"] } },
        { id: MODEL_ID, visibility: "pinned", binding: { hosts: ["web", "ios"] } },
      ],
    },
    {
      scope: GLOBAL_SCOPE,
      region_id: SIDEBAR_REGION,
      entries: [],
    },
    ...(opts?.extraBaseline ?? []),
  ];

  const snapshot: PublicPlacements = {
    layout: {
      owner: {
        kind: "hub_public",
        hub_scope: "https://secret-hub.internal:8443",
        manager_id: uIPlacementManagerID("mgr-secret-42"),
      },
      revision: uIPlacementRevision(opts?.revision ?? "rev-1"),
      baseline,
      overrides: opts?.overrides ?? [],
      ...(opts?.withoutTimeline
        ? {}
        : {
            timeline: {
              adopted: true,
              baseline: [],
              overrides: opts?.timelineOverrides ?? [],
            },
          }),
    },
    recommendation: {
      digest: "digest-1",
      baseline,
      variant_choices: [
        {
          scope: GLOBAL_SCOPE,
          region_id: HEADER_REGION,
          variants: [uIPlacementVariantID("default"), uIPlacementVariantID("compact")],
        },
      ],
      entry_choices: [
        {
          scope: WEB_REGULAR,
          region_id: COMPOSER_REGION,
          id: ATTACH_ID,
          slots: [uIPlacementSlotID("in-composer-left"), uIPlacementSlotID("bottom-bar")],
          variants: [uIPlacementEntryVariantID("icon"), uIPlacementEntryVariantID("icon-label")],
          visibilities: ["pinned", "more"],
        },
        {
          scope: WEB_REGULAR,
          region_id: COMPOSER_REGION,
          id: MODEL_ID,
          slots: [uIPlacementSlotID("in-composer-left"), uIPlacementSlotID("bottom-bar")],
          variants: [uIPlacementEntryVariantID("compact"), uIPlacementEntryVariantID("full")],
          visibilities: ["pinned", "more"],
        },
      ],
      indent_choices: [
        {
          scope: WEB_REGULAR,
          region_id: SIDEBAR_REGION,
          min_heading_units: 0,
          max_heading_units: 4,
          default_heading_units: 1,
          min_row_units: 0,
          max_row_units: 6,
          default_row_units: 2,
          anchors: ["disclosure", "dot"],
          default_anchor: "disclosure",
        },
      ],
      ...(opts?.withoutTimeline
        ? {}
        : {
            timeline: {
              catalog: [
                { class_id: "patrol_followup", hosts: ["web", "ios"], default_position: "inside" },
                { class_id: "scheduled_task", hosts: ["web"], default_position: "outside" },
              ],
              baseline: [],
              disclosures: ["collapsed", "expanded"],
              groupings: ["adjacent", "same_class", "single"],
              styles: ["compact", "card"],
            },
          }),
    },
  };
  snapshot.effective = [
    ...projectUIPlacements(snapshot.layout, snapshot.recommendation, WEB_REGULAR),
    ...projectUIPlacements(snapshot.layout, snapshot.recommendation, WEB_COMPACT),
    ...projectUIPlacements(snapshot.layout, snapshot.recommendation, IOS_COMPACT),
  ];
  return snapshot;
}

describe("interface-layout-transfer: export & sanitization", () => {
  it("exports current scope with strict sanitization and excludes private prompts / hub secrets", () => {
    const snapshot = makePublicSnapshot({
      overrides: [
        {
          scope: WEB_REGULAR,
          region_id: HEADER_REGION,
          entries: [{ id: TASKS_ID, visibility: "hidden" }],
          limit: 3,
          variant: uIPlacementVariantID("compact"),
        },
        {
          // Even if a private region leaked into overrides, export must strip it.
          scope: WEB_REGULAR,
          region_id: COMPOSER_SAVED_PROMPTS_REGION,
          entries: [{ id: uIPlacementID("private/prompt-secret"), visibility: "pinned" }],
        },
        {
          scope: IOS_COMPACT,
          region_id: HEADER_REGION,
          entries: [{ id: TASKS_ID, visibility: "more" }],
        },
      ],
      timelineOverrides: [
        {
          scope: WEB_REGULAR,
          entries: [{ class_id: "patrol_followup", position: "outside" }],
          grouping: "same_class",
          style: "card",
        },
      ],
    });

    const sidebarPrefs: SidebarPrefs = {
      order: ["home", "inbox", "todos"],
      shown: ["inbox"],
      hidden: ["kb"],
      more: true,
      ...({ secret_token: "tok-123", hubUrl: "https://private.lan" } as Record<string, unknown>),
    };
    const overviewPrefs: OverviewEntry[] = [
      { section: "computers" },
      { section: "tokens", hidden: true },
    ];

    const doc = buildLayoutExportDocument({
      publicSnapshot: snapshot,
      sourceScope: WEB_REGULAR,
      range: "current",
      includeSidebarPrefs: true,
      includeOverviewPrefs: true,
      sidebarPrefs,
      overviewPrefs,
      now: new Date("2026-12-23T10:00:00.000Z"),
    });

    const raw = serializeLayoutExportDocument(doc);
    expect(doc.schema).toBe(LAYOUT_TRANSFER_SCHEMA);
    expect(doc.version).toBe(LAYOUT_TRANSFER_VERSION);
    expect(doc.exported_at).toBe("2026-12-23T10:00:00.000Z");
    expect(doc.source_scope).toBe(WEB_REGULAR);
    expect(Object.keys(doc.scopes)).toEqual([WEB_REGULAR]);
    expect(doc.scopes[WEB_REGULAR]?.regions).toEqual([
      {
        region_id: HEADER_REGION,
        entries: [{ id: TASKS_ID, visibility: "hidden" }],
        limit: 3,
        variant: "compact",
      },
    ]);
    expect(doc.scopes[WEB_REGULAR]?.timeline).toEqual({
      classes: [{ class_id: "patrol_followup", position: "outside" }],
      grouping: "same_class",
      style: "card",
    });
    expect(doc.sidebar_prefs).toEqual({
      order: ["home", "inbox", "todos"],
      shown: ["inbox"],
      hidden: ["kb"],
      more: true,
    });
    expect(doc.overview_prefs).toEqual(overviewPrefs);

    // Strict privacy assertions: zero leaks of private prompts, manager_id, hub_scope, or extra keys.
    expect(raw).not.toContain("mgr-secret-42");
    expect(raw).not.toContain("secret-hub.internal");
    expect(raw).not.toContain("prompt-secret");
    expect(raw).not.toContain(COMPOSER_SAVED_PROMPTS_REGION);
    expect(raw).not.toContain("tok-123");
    expect(raw).not.toContain("private.lan");
    expect(raw).not.toContain("privateSavedPrompts");
  });

  it("exports all customized scopes including timeline-only customized scopes, and allows omitting sidebar/overview", () => {
    const snapshot = makePublicSnapshot({
      overrides: [
        {
          scope: WEB_REGULAR,
          region_id: HEADER_REGION,
          entries: [{ id: TASKS_ID, visibility: "more" }],
        },
      ],
      timelineOverrides: [
        {
          scope: IOS_COMPACT,
          initial_disclosure: "expanded",
        },
      ],
    });

    expect(listCustomizedPublicScopes(snapshot)).toEqual([IOS_COMPACT, WEB_REGULAR]);

    const doc = buildLayoutExportDocument({
      publicSnapshot: snapshot,
      sourceScope: WEB_REGULAR,
      range: "all_customized",
      includeSidebarPrefs: false,
      includeOverviewPrefs: false,
      sidebarPrefs: { order: ["home"], shown: [], hidden: [] },
      overviewPrefs: [{ section: "computers" }],
    });

    expect(Object.keys(doc.scopes).sort()).toEqual([IOS_COMPACT, WEB_REGULAR]);
    expect(doc.scopes[IOS_COMPACT]?.timeline).toEqual({ initial_disclosure: "expanded" });
    expect(doc.sidebar_prefs).toBeUndefined();
    expect(doc.overview_prefs).toBeUndefined();

    const summary = summarizeLayoutExportDocument(doc);
    expect(summary).toMatchObject({
      scopeCount: 2,
      customizedScopeCount: 2,
      regionCount: 1,
      overrideCount: 1,
      timelineCount: 1,
      hasSidebarPrefs: false,
      hasOverviewPrefs: false,
    });
  });

  it("formats deterministic export filenames", () => {
    const now = new Date("2026-12-23T08:00:00.000Z");
    expect(layoutExportFilename(WEB_REGULAR, "current", now)).toBe("persona-layout-web-regular-2026-12-23.json");
    expect(layoutExportFilename(WEB_REGULAR, "all_customized", now)).toBe("persona-layout-all-2026-12-23.json");
  });
});

describe("interface-layout-transfer: fail-closed parsing", () => {
  it("validates scope grammar strictly", () => {
    expect(isValidTransferScope("global")).toBe(true);
    expect(isValidTransferScope("regular")).toBe(true);
    expect(isValidTransferScope("compact")).toBe(true);
    expect(isValidTransferScope("web:regular")).toBe(true);
    expect(isValidTransferScope("ios:compact")).toBe(true);
    expect(isValidTransferScope("Web:regular")).toBe(false);
    expect(isValidTransferScope("web:tablet")).toBe(false);
    expect(isValidTransferScope("__proto__")).toBe(false);
    expect(isValidTransferScope("")).toBe(false);
  });

  it("rejects empty input, invalid JSON, oversized payload (>256 KiB), schema/version mismatch, and malformed fields", () => {
    expect(parseLayoutTransferJson("   ")).toMatchObject({ ok: false, code: "empty_input" });
    expect(parseLayoutTransferJson("{not json")).toMatchObject({ ok: false, code: "invalid_json" });

    const oversized = " ".repeat(LAYOUT_TRANSFER_MAX_BYTES + 1);
    const sizeErr = parseLayoutTransferJson(oversized);
    expect(sizeErr.ok).toBe(false);
    if (!sizeErr.ok) {
      expect(sizeErr.code).toBe("file_too_large");
      expect(sizeErr.actualBytes).toBeGreaterThan(LAYOUT_TRANSFER_MAX_BYTES);
    }

    expect(
      parseLayoutTransferJson(JSON.stringify({ schema: "wrong", version: 1, source_scope: "web:regular", scopes: { "web:regular": { regions: [] } } })),
    ).toMatchObject({ ok: false, code: "unsupported_schema" });

    expect(
      parseLayoutTransferJson(JSON.stringify({ schema: LAYOUT_TRANSFER_SCHEMA, version: 2, source_scope: "web:regular", scopes: { "web:regular": { regions: [] } } })),
    ).toMatchObject({ ok: false, code: "unsupported_version" });

    expect(
      parseLayoutTransferJson(JSON.stringify({ schema: LAYOUT_TRANSFER_SCHEMA, version: 1, source_scope: "bad scope", scopes: { "web:regular": { regions: [] } } })),
    ).toMatchObject({ ok: false, code: "invalid_source_scope" });

    expect(
      parseLayoutTransferJson(JSON.stringify({ schema: LAYOUT_TRANSFER_SCHEMA, version: 1, source_scope: "web:regular", scopes: {} })),
    ).toMatchObject({ ok: false, code: "empty_scopes" });

    expect(
      parseLayoutTransferJson(JSON.stringify({ schema: LAYOUT_TRANSFER_SCHEMA, version: 1, source_scope: "web:regular", scopes: { "bad:scope": { regions: [] } } })),
    ).toMatchObject({ ok: false, code: "invalid_scope" });

    expect(
      parseLayoutTransferJson(
        JSON.stringify({
          schema: LAYOUT_TRANSFER_SCHEMA,
          version: 1,
          source_scope: "web:regular",
          scopes: {
            "web:regular": {
              regions: [{ region_id: HEADER_REGION, entries: [{ id: TASKS_ID, visibility: "bogus" }] }],
            },
          },
        }),
      ),
    ).toMatchObject({ ok: false, code: "invalid_regions" });

    expect(
      parseLayoutTransferJson(
        JSON.stringify({
          schema: LAYOUT_TRANSFER_SCHEMA,
          version: 1,
          source_scope: "web:regular",
          scopes: { "web:regular": { regions: [], timeline: { classes: "bad" } } },
        }),
      ),
    ).toMatchObject({ ok: false, code: "invalid_timeline" });

    expect(
      parseLayoutTransferJson(
        JSON.stringify({
          schema: LAYOUT_TRANSFER_SCHEMA,
          version: 1,
          source_scope: "web:regular",
          scopes: { "web:regular": { regions: [] } },
          sidebar_prefs: { order: [123] },
        }),
      ),
    ).toMatchObject({ ok: false, code: "invalid_sidebar_prefs" });

    expect(
      parseLayoutTransferJson(
        JSON.stringify({
          schema: LAYOUT_TRANSFER_SCHEMA,
          version: 1,
          source_scope: "web:regular",
          scopes: { "web:regular": { regions: [] } },
          overview_prefs: [{ unknown: true }],
        }),
      ),
    ).toMatchObject({ ok: false, code: "invalid_overview_prefs" });
  });

  it("rejects limits above the server's int32 maximum during parsing", () => {
    const documentWithLimit = (limit: number) => JSON.stringify({
      schema: LAYOUT_TRANSFER_SCHEMA,
      version: 1,
      source_scope: "web:regular",
      scopes: {
        "web:regular": {
          regions: [{ region_id: HEADER_REGION, limit }],
        },
      },
    });

    expect(parseLayoutTransferJson(documentWithLimit(2147483647)).ok).toBe(true);
    expect(parseLayoutTransferJson(documentWithLimit(2147483648))).toMatchObject({
      ok: false,
      code: "invalid_regions",
    });
  });

  it("round-trips valid export JSON cleanly", () => {
    const snapshot = makePublicSnapshot({
      overrides: [
        {
          scope: WEB_REGULAR,
          region_id: HEADER_REGION,
          entries: [{ id: TASKS_ID, visibility: "hidden" }],
          order: [FILES_ID, TASKS_ID],
          limit: 2,
          variant: uIPlacementVariantID("compact"),
        },
      ],
    });
    const exported = buildLayoutExportDocument({
      publicSnapshot: snapshot,
      sourceScope: WEB_REGULAR,
      range: "current",
    });
    const parsed = parseLayoutTransferJson(serializeLayoutExportDocument(exported));
    expect(parsed.ok).toBe(true);
    if (parsed.ok) {
      expect(parsed.scopes).toEqual([WEB_REGULAR]);
      expect(parsed.document).toEqual(exported);
    }
  });
});

describe("interface-layout-transfer: planning, scope mapping & capability filtering", () => {
  it("defaults single-scope file to current scope and multi-scope file to original scopes", () => {
    const singleDoc = buildLayoutExportDocument({
      publicSnapshot: makePublicSnapshot(),
      sourceScope: IOS_COMPACT,
      range: "current",
    });
    expect(defaultImportMapping(singleDoc, WEB_REGULAR)).toEqual({
      mode: "to_current",
      sourceScope: IOS_COMPACT,
    });

    const multiDoc = buildLayoutExportDocument({
      publicSnapshot: makePublicSnapshot({
        overrides: [
          { scope: WEB_REGULAR, region_id: HEADER_REGION, entries: [{ id: TASKS_ID, visibility: "more" }] },
          { scope: IOS_COMPACT, region_id: HEADER_REGION, entries: [{ id: TASKS_ID, visibility: "hidden" }] },
        ],
      }),
      sourceScope: WEB_REGULAR,
      range: "all_customized",
    });
    expect(defaultImportMapping(multiDoc, WEB_REGULAR)).toEqual({ mode: "original" });
  });

  it("gracefully skips private regions, uninstalled modules, retired regions, and unsupported options", () => {
    const snapshot = makePublicSnapshot({
      overrides: [
        {
          scope: WEB_REGULAR,
          region_id: COMPOSER_REGION,
          entries: [
            { id: ATTACH_ID, slot: uIPlacementSlotID("bottom-bar") },
            { id: MODEL_ID, slot: uIPlacementSlotID("bottom-bar") },
          ],
        },
      ],
    });

    const raw = JSON.stringify({
      schema: LAYOUT_TRANSFER_SCHEMA,
      version: 1,
      exported_at: "2026-12-23T00:00:00.000Z",
      source_scope: "web:regular",
      scopes: {
        "web:regular": {
          regions: [
            { region_id: COMPOSER_SAVED_PROMPTS_REGION, entries: [{ id: "prompt:1", visibility: "pinned" }] },
            { region_id: "module/retired/panel", entries: [{ id: "module/retired/btn", visibility: "pinned" }] },
            {
              region_id: HEADER_REGION,
              entries: [
                { id: TASKS_ID, visibility: "hidden" },
                { id: VOICE_ID, visibility: "pinned" }, // disabled by isEntryAvailable below
              ],
              variant: "nonexistent-variant",
            },
            {
              region_id: COMPOSER_REGION,
              entries: [
                {
                  id: ATTACH_ID,
                  visibility: "hidden", // not in entry_choices.visibilities (only pinned/more)
                  slot: "unsupported-slot",
                  entry_variant: "unsupported-variant",
                },
              ],
            },
            {
              region_id: SIDEBAR_REGION,
              indent: { heading_units: 12, row_units: 2, anchor: "dot" }, // heading_units exceeds max_heading_units (4)
            },
          ],
          timeline: {
            classes: [
              { class_id: "patrol_followup", position: "outside" },
              { class_id: "unknown_future_class", position: "inside" },
            ],
            grouping: "future_grouping",
            style: "card",
          },
        },
      },
    });

    const parsed = parseLayoutTransferJson(raw);
    expect(parsed.ok).toBe(true);
    if (!parsed.ok) return;

    const plan = planLayoutImport({
      document: parsed.document,
      publicSnapshot: snapshot,
      currentScope: WEB_REGULAR,
      mapping: { mode: "to_current", sourceScope: WEB_REGULAR },
      isEntryAvailable: (id) => id !== VOICE_ID,
    });

    expect(plan.hasAnyChanges).toBe(true);
    const reasons = plan.skipped.map((s) => s.reason);
    expect(reasons).toContain("private_region");
    expect(reasons).toContain("unavailable_region");
    expect(reasons).toContain("unavailable_entry");
    expect(reasons).toContain("unsupported_option");
    expect(reasons).toContain("unsupported_timeline_option");

    // Valid ops still planned cleanly (TASKS_ID visibility, clearing stale MODEL_ID slot while keeping ATTACH_ID untouched since its imported slot was unsupported)
    const ops = plan.scopes[0]!.operations;
    expect(ops).toContainEqual({
      op: "set_visibility",
      target: { region_id: HEADER_REGION, id: TASKS_ID },
      visibility: "hidden",
    });
    expect(ops).toContainEqual({
      op: "clear_override",
      target: { region_id: COMPOSER_REGION, id: MODEL_ID },
      leaf: "slot",
    });
    expect(ops.some((op) => "target" in op && op.target.id === ATTACH_ID)).toBe(false);
    expect(ops).toContainEqual({
      op: "set_timeline_position",
      class_id: "patrol_followup",
      position: "outside",
    });
    expect(ops).toContainEqual({
      op: "set_timeline_scene",
      style: "card",
    });
    // Must never emit ops for unsupported variant, disabled entry, or private region.
    expect(ops.some((op) => "target" in op && op.target.region_id === COMPOSER_SAVED_PROMPTS_REGION)).toBe(false);
    expect(ops.some((op) => "target" in op && op.target.id === VOICE_ID)).toBe(false);
    expect(ops.some((op) => op.op === "set_variant")).toBe(false);
    expect(ops.some((op) => op.op === "set_indent")).toBe(false);
  });

  it("reports timeline_unavailable when target Hub does not support timeline", () => {
    const snapshot = makePublicSnapshot({ withoutTimeline: true });
    const parsed = parseLayoutTransferJson(
      JSON.stringify({
        schema: LAYOUT_TRANSFER_SCHEMA,
        version: 1,
        source_scope: "web:regular",
        scopes: {
          "web:regular": {
            regions: [],
            timeline: { style: "card" },
          },
        },
      }),
    );
    expect(parsed.ok).toBe(true);
    if (!parsed.ok) return;

    const plan = planLayoutImport({
      document: parsed.document,
      publicSnapshot: snapshot,
      currentScope: WEB_REGULAR,
      mapping: { mode: "to_current", sourceScope: WEB_REGULAR },
    });
    expect(plan.hasAnyChanges).toBe(false);
    expect(plan.skipped).toEqual([{ scope: WEB_REGULAR, reason: "timeline_unavailable" }]);
  });

  it("preserves current overrides for skipped entries, options, and an all-unavailable order", () => {
    const snapshot = makePublicSnapshot({
      overrides: [
        {
          scope: WEB_REGULAR,
          region_id: HEADER_REGION,
          entries: [{ id: VOICE_ID, visibility: "hidden" }],
          order: [TASKS_ID, FILES_ID],
          variant: uIPlacementVariantID("compact"),
        },
        {
          scope: WEB_REGULAR,
          region_id: COMPOSER_REGION,
          entries: [{
            id: ATTACH_ID,
            visibility: "more",
            slot: uIPlacementSlotID("bottom-bar"),
            variant: uIPlacementEntryVariantID("icon"),
          }],
        },
        {
          scope: WEB_REGULAR,
          region_id: SIDEBAR_REGION,
          indent: { heading_units: 2, row_units: 1, anchor: "dot" },
        },
      ],
    });

    const doc: LayoutTransferDocument = {
      schema: LAYOUT_TRANSFER_SCHEMA,
      version: LAYOUT_TRANSFER_VERSION,
      exported_at: "2026-12-23T00:00:00.000Z",
      source_scope: WEB_REGULAR,
      scopes: {
        [WEB_REGULAR]: {
          regions: [
            {
              region_id: HEADER_REGION,
              // VOICE is disabled by isEntryAvailable; the variant is not offered; the order's only
              // participant is unavailable. All three must preserve the current target state.
              entries: [{ id: VOICE_ID, visibility: "pinned" }],
              order: [VOICE_ID],
              variant: "nonexistent-variant",
            },
            {
              region_id: COMPOSER_REGION,
              entries: [{
                id: ATTACH_ID,
                visibility: "hidden",
                slot: "unsupported-slot",
                entry_variant: "unsupported-variant",
              }],
            },
            {
              region_id: SIDEBAR_REGION,
              indent: { heading_units: 12 },
            },
          ],
        },
      },
    };

    const plan = planLayoutImport({
      document: doc,
      publicSnapshot: snapshot,
      currentScope: WEB_REGULAR,
      mapping: { mode: "to_current", sourceScope: WEB_REGULAR },
      isEntryAvailable: (id) => id !== VOICE_ID,
    });

    expect(plan.skipped.map((item) => item.detail ?? item.reason)).toEqual(
      expect.arrayContaining([
        "unavailable_entry",
        "variant:nonexistent-variant",
        "visibility:hidden",
        "slot:unsupported-slot",
        "entry_variant:unsupported-variant",
        "indent",
      ]),
    );
    // Every imported leaf was skipped, so the desired state equals the current state and no
    // clear_override (or any other write) may be emitted.
    expect(plan.scopes[0]!.operations).toEqual([]);
    expect(plan.hasAnyChanges).toBe(false);
  });

  it("adopts recommended but unadopted order participants before writing their order", () => {
    const snapshot = makePublicSnapshot();
    // Keep VOICE in the recommendation catalog but remove its adopted layout binding.
    snapshot.layout.baseline = snapshot.layout.baseline.map((bucket) =>
      bucket.region_id === HEADER_REGION
        ? { ...bucket, entries: bucket.entries?.filter((entry) => entry.id !== VOICE_ID) }
        : bucket,
    );
    delete snapshot.effective;

    const doc: LayoutTransferDocument = {
      schema: LAYOUT_TRANSFER_SCHEMA,
      version: LAYOUT_TRANSFER_VERSION,
      exported_at: "2026-12-23T00:00:00.000Z",
      source_scope: WEB_REGULAR,
      scopes: {
        [WEB_REGULAR]: {
          regions: [{
            region_id: HEADER_REGION,
            order: [VOICE_ID, TASKS_ID, "module/retired/button"],
          }],
        },
      },
    };

    const plan = planLayoutImport({
      document: doc,
      publicSnapshot: snapshot,
      currentScope: WEB_REGULAR,
      mapping: { mode: "to_current", sourceScope: WEB_REGULAR },
    });

    const ops = plan.scopes[0]!.operations;
    expect(ops[0]).toMatchObject({
      op: "adopt_recommendation",
      confirmed: [{ target: { region_id: HEADER_REGION, id: VOICE_ID }, leaf: "binding" }],
    });
    expect(ops).toContainEqual({
      op: "move_before",
      target: { region_id: HEADER_REGION, id: VOICE_ID },
      before_id: TASKS_ID,
    });
    expect(plan.skipped).toContainEqual({
      scope: WEB_REGULAR,
      reason: "unavailable_entry",
      regionId: HEADER_REGION,
      entryId: "module/retired/button",
    });
  });
});

describe("interface-layout-transfer: batch chunking, before_restore history & execution", () => {
  it("chunks >64 operations into <=64-op batches and keeps indent clear+set pairs together", () => {
    const ops: UIPlacementEdit[] = [];
    for (let i = 0; i < 63; i++) {
      ops.push({
        op: "set_visibility",
        target: { region_id: HEADER_REGION, id: uIPlacementID(`core/bulk.item-${i}`) },
        visibility: "hidden",
      });
    }
    // Index 63 & 64: indent clear + set pair must not split across batch boundary
    ops.push({ op: "clear_override", target: { region_id: SIDEBAR_REGION }, leaf: "indent" });
    ops.push({ op: "set_indent", target: { region_id: SIDEBAR_REGION }, indent: { heading_units: 2 } });
    ops.push({
      op: "set_visibility",
      target: { region_id: HEADER_REGION, id: uIPlacementID("core/bulk.item-65") },
      visibility: "more",
    });

    const batches = chunkPlacementOperations(ops, MAX_UI_PLACEMENT_OPERATIONS);
    expect(batches).toHaveLength(2);
    expect(batches[0]).toHaveLength(63);
    expect(batches[1]).toHaveLength(3);
    expect(batches[1]![0]!.op).toBe("clear_override");
    expect(batches[1]![1]!.op).toBe("set_indent");
    for (const batch of batches) {
      expect(batch.length).toBeLessThanOrEqual(MAX_UI_PLACEMENT_OPERATIONS);
    }
  });

  it("writes before_restore snapshots, executes batched PATCHes serially with advancing revisions, and saves sidebar/overview", async () => {
    const bulkRegion = uIPlacementRegionID("core/bulk.region");
    const bulkEntries = Array.from({ length: 70 }, (_, i) => ({
      id: uIPlacementID(`core/bulk.item-${i}`),
      visibility: "pinned" as const,
      binding: { hosts: ["web"] },
    }));
    const snapshot = makePublicSnapshot({
      revision: "rev-10",
      extraBaseline: [{ scope: GLOBAL_SCOPE, region_id: bulkRegion, entries: bulkEntries }],
    });

    const doc = {
      schema: LAYOUT_TRANSFER_SCHEMA,
      version: LAYOUT_TRANSFER_VERSION,
      exported_at: "2026-12-23T00:00:00.000Z",
      source_scope: WEB_REGULAR,
      scopes: {
        [WEB_REGULAR]: {
          regions: [
            {
              region_id: bulkRegion,
              entries: bulkEntries.map((e) => ({ id: e.id, visibility: "hidden" as const })),
            },
          ],
        },
        [WEB_COMPACT]: {
          regions: [
            {
              region_id: HEADER_REGION,
              entries: [{ id: TASKS_ID, visibility: "hidden" as const }],
            },
          ],
        },
      },
      sidebar_prefs: { order: ["todos", "home"], shown: ["todos"], hidden: ["kb"] },
      overview_prefs: [{ section: "tokens" }, { section: "computers", hidden: true }],
    };

    const plan = planLayoutImport({
      document: doc,
      publicSnapshot: snapshot,
      currentScope: WEB_REGULAR,
      mapping: { mode: "original" },
      includeSidebarPrefs: true,
      includeOverviewPrefs: true,
      currentSidebarPrefs: { order: [], shown: [], hidden: [] },
      currentOverviewPrefs: [],
    });

    expect(plan.totalOperations).toBe(71);
    expect(plan.totalBatches).toBe(3); // 64 + 6 for web:regular, 1 for web:compact

    const historyStore = createLayoutHistoryStore({ storage: null });
    const patchCalls: { revision: UIPlacementRevision; scope: UIPlacementScope | undefined; count: number }[] = [];
    let revSeq = 10;
    const patchPublic = vi.fn(async (args): Promise<PublicPlacementPatchResult> => {
      patchCalls.push({
        revision: args.base!.layout.revision,
        scope: args.scope as UIPlacementScope | undefined,
        count: args.operations.length,
      });
      revSeq += 1;
      return { status: "saved", revision: uIPlacementRevision(`rev-${revSeq}`) };
    });
    const restoreSidebar = vi.fn();
    const saveOverviewFn = vi.fn();

    const result = await executeLayoutImport({
      plan,
      publicSnapshot: snapshot,
      privateSnapshot: undefined as PrivatePlacements | undefined,
      shownManagerId: "m-1",
      currentScope: WEB_REGULAR,
      formFactor: "regular",
      currentSidebarPrefs: { order: [], shown: [], hidden: [] },
      currentOverviewPrefs: [],
      historyStore,
      patchPublic,
      getLatestPublicSnapshot: () => undefined,
      subscribePublic: () => () => {},
      restoreSidebar,
      saveOverviewFn,
      revisionSyncTimeoutMs: 0,
    });

    expect(result.allSucceeded).toBe(true);
    expect(result.public).toEqual({
      status: "succeeded",
      appliedScopes: [WEB_COMPACT, WEB_REGULAR],
      appliedOps: 71,
      totalOps: 71,
      batchesSent: 3,
    });
    expect(result.sidebar).toEqual({ status: "succeeded" });
    expect(result.overview).toEqual({ status: "succeeded" });

    // Verified serial revision chaining across all 3 batches (scopes sorted alphabetically: web:compact then web:regular)
    expect(patchCalls).toEqual([
      { revision: "rev-10", scope: WEB_COMPACT, count: 1 },
      { revision: "rev-11", scope: WEB_REGULAR, count: 64 },
      { revision: "rev-12", scope: WEB_REGULAR, count: 6 },
    ]);

    // Both affected scopes received a "before_restore" history snapshot
    expect(historyStore.getEntries(WEB_REGULAR)[0]?.reason).toBe("before_restore");
    expect(historyStore.getEntries(WEB_COMPACT)[0]?.reason).toBe("before_restore");
    expect(restoreSidebar).toHaveBeenCalledWith({
      order: ["todos", "home"],
      shown: ["todos"],
      hidden: ["kb"],
    });
    expect(saveOverviewFn).toHaveBeenCalledWith([
      { section: "tokens" },
      { section: "computers", hidden: true },
    ]);
  });

  it("replans a child scope after an ancestor reorder so its imported order is not lost", async () => {
    const snapshot = makePublicSnapshot({ revision: "rev-1" });
    delete snapshot.effective;

    const doc: LayoutTransferDocument = {
      schema: LAYOUT_TRANSFER_SCHEMA,
      version: LAYOUT_TRANSFER_VERSION,
      exported_at: "2026-12-23T00:00:00.000Z",
      source_scope: GLOBAL_SCOPE,
      scopes: {
        [WEB_REGULAR]: {
          // Equals the pre-import effective order, so the preview emits no child write.
          regions: [{ region_id: HEADER_REGION, order: [TASKS_ID, FILES_ID, VOICE_ID] }],
        },
        [GLOBAL_SCOPE]: {
          regions: [{ region_id: HEADER_REGION, order: [VOICE_ID, FILES_ID, TASKS_ID] }],
        },
      },
    };

    const plan = planLayoutImport({
      document: doc,
      publicSnapshot: snapshot,
      currentScope: WEB_REGULAR,
      mapping: { mode: "original" },
    });

    expect(plan.scopes.map((scope) => scope.targetScope)).toEqual([GLOBAL_SCOPE, WEB_REGULAR]);
    expect(plan.scopes[0]!.operations.length).toBeGreaterThan(0);
    expect(plan.scopes[1]!.operations).toEqual([]);

    const historyStore = createLayoutHistoryStore({ storage: null });
    const patchCalls: { scope: UIPlacementScope | undefined; operations: readonly UIPlacementEdit[] }[] = [];
    const patchPublic = vi.fn(async (args): Promise<PublicPlacementPatchResult> => {
      patchCalls.push({ scope: args.scope, operations: args.operations });
      return {
        status: "saved",
        revision: uIPlacementRevision(args.scope === GLOBAL_SCOPE ? "rev-2" : "rev-3"),
      };
    });

    const result = await executeLayoutImport({
      plan,
      publicSnapshot: snapshot,
      currentScope: WEB_REGULAR,
      formFactor: "regular",
      currentSidebarPrefs: { order: [], shown: [], hidden: [] },
      currentOverviewPrefs: [],
      historyStore,
      patchPublic,
      getLatestPublicSnapshot: () => undefined,
      subscribePublic: () => () => {},
      restoreSidebar: () => {},
      saveOverviewFn: () => {},
      revisionSyncTimeoutMs: 0,
    });

    expect(result.allSucceeded).toBe(true);
    expect(patchCalls.map((call) => call.scope)).toEqual([GLOBAL_SCOPE, WEB_REGULAR]);
    expect(patchCalls[1]!.operations.some((op) => op.op === "move_before")).toBe(true);
    expect(result.public.appliedScopes).toEqual([GLOBAL_SCOPE, WEB_REGULAR]);
    expect(result.public.appliedOps).toBe(result.public.totalOps);
    expect(result.public.appliedOps).toBeGreaterThan(2);
    // The child gained its own order override, so it also got a restorable before_restore snapshot.
    expect(historyStore.getEntries(WEB_REGULAR)[0]?.reason).toBe("before_restore");
  });

  it("keeps the negotiated view marker on PATCH bases when revision sync times out", async () => {
    const snapshot = makePublicSnapshot({ revision: "rev-1" });
    // A negotiated ?view= response carries effective buckets for every scope used by the planner.
    snapshot.effective = [
      ...(snapshot.effective ?? []),
      ...projectUIPlacements(snapshot.layout, snapshot.recommendation, GLOBAL_SCOPE),
    ];

    const doc: LayoutTransferDocument = {
      schema: LAYOUT_TRANSFER_SCHEMA,
      version: LAYOUT_TRANSFER_VERSION,
      exported_at: "2026-12-23T00:00:00.000Z",
      source_scope: GLOBAL_SCOPE,
      scopes: {
        [WEB_REGULAR]: {
          // Equals the pre-import effective order, so only the ancestor reorder makes this write necessary.
          regions: [{ region_id: HEADER_REGION, order: [TASKS_ID, FILES_ID, VOICE_ID] }],
        },
        [GLOBAL_SCOPE]: {
          regions: [{ region_id: HEADER_REGION, order: [VOICE_ID, FILES_ID, TASKS_ID] }],
        },
      },
    };

    const plan = planLayoutImport({
      document: doc,
      publicSnapshot: snapshot,
      currentScope: WEB_REGULAR,
      mapping: { mode: "original" },
    });
    expect(plan.scopes.map((scope) => scope.targetScope)).toEqual([GLOBAL_SCOPE, WEB_REGULAR]);
    expect(plan.scopes[1]!.operations).toEqual([]);

    const historyStore = createLayoutHistoryStore({ storage: null });
    const patchCalls: {
      scope: UIPlacementScope | undefined;
      hasEffective: boolean;
      operations: readonly UIPlacementEdit[];
    }[] = [];
    const patchPublic = vi.fn(async (args): Promise<PublicPlacementPatchResult> => {
      patchCalls.push({
        scope: args.scope as UIPlacementScope | undefined,
        hasEffective: args.base?.effective !== undefined,
        operations: args.operations,
      });
      // Mirrors patchPublicUIPlacements(): effective is the negotiated ?view= marker.
      if (args.base?.effective === undefined) return { status: "read_only", reason: "owner_changed" };
      return {
        status: "saved",
        revision: uIPlacementRevision(args.scope === GLOBAL_SCOPE ? "rev-2" : "rev-3"),
      };
    });

    const result = await executeLayoutImport({
      plan,
      publicSnapshot: snapshot,
      currentScope: WEB_REGULAR,
      formFactor: "regular",
      currentSidebarPrefs: { order: [], shown: [], hidden: [] },
      currentOverviewPrefs: [],
      historyStore,
      patchPublic,
      getLatestPublicSnapshot: () => undefined,
      subscribePublic: () => () => {},
      restoreSidebar: () => {},
      saveOverviewFn: () => {},
      revisionSyncTimeoutMs: 10,
    });

    expect(result.allSucceeded).toBe(true);
    expect(result.public.status).toBe("succeeded");
    expect(result.public.appliedScopes).toEqual([GLOBAL_SCOPE, WEB_REGULAR]);
    expect(patchCalls.map((call) => call.scope)).toEqual([GLOBAL_SCOPE, WEB_REGULAR]);
    expect(patchCalls.map((call) => call.hasEffective)).toEqual([true, true]);
    // The child plan was rebuilt from the simulated layout, not the stale effective buckets.
    expect(patchCalls[1]!.operations.some((op) => op.op === "move_before")).toBe(true);
  });

  it("reports partial failure honestly without faking cross-source atomicity", async () => {
    const snapshot = makePublicSnapshot({ revision: "rev-1" });
    const doc = {
      schema: LAYOUT_TRANSFER_SCHEMA,
      version: LAYOUT_TRANSFER_VERSION,
      exported_at: "2026-12-23T00:00:00.000Z",
      source_scope: WEB_REGULAR,
      scopes: {
        [WEB_COMPACT]: {
          regions: [{ region_id: HEADER_REGION, entries: [{ id: TASKS_ID, visibility: "hidden" as const }] }],
        },
        [WEB_REGULAR]: {
          regions: [{ region_id: HEADER_REGION, entries: [{ id: TASKS_ID, visibility: "more" as const }] }],
        },
      },
      sidebar_prefs: { order: ["inbox", "home"], shown: ["inbox"], hidden: [] },
      overview_prefs: [{ section: "knowledge" }],
    };

    const plan = planLayoutImport({
      document: doc,
      publicSnapshot: snapshot,
      currentScope: WEB_REGULAR,
      mapping: { mode: "original" },
      currentSidebarPrefs: { order: [], shown: [], hidden: [] },
      currentOverviewPrefs: [],
    });

    let calls = 0;
    const patchPublic = vi.fn(async (): Promise<PublicPlacementPatchResult> => {
      calls += 1;
      if (calls === 1) return { status: "saved", revision: uIPlacementRevision("rev-2") };
      return { status: "conflict", reason: "revision_conflict" };
    });

    const result = await executeLayoutImport({
      plan,
      publicSnapshot: snapshot,
      currentScope: WEB_REGULAR,
      formFactor: "regular",
      currentSidebarPrefs: { order: [], shown: [], hidden: [] },
      currentOverviewPrefs: [],
      historyStore: createLayoutHistoryStore({ storage: null }),
      patchPublic,
      getLatestPublicSnapshot: () => undefined,
      subscribePublic: () => () => {},
      restoreSidebar: () => {},
      saveOverviewFn: () => {
        throw new Error("quota_exceeded");
      },
      revisionSyncTimeoutMs: 0,
    });

    expect(result.allSucceeded).toBe(false);
    expect(result.public).toEqual({
      status: "partial",
      appliedScopes: [WEB_COMPACT],
      failedScope: WEB_REGULAR,
      appliedOps: 1,
      totalOps: 2,
      batchesSent: 1,
      reason: "revision_conflict",
    });
    expect(result.sidebar).toEqual({ status: "succeeded" });
    expect(result.overview).toEqual({ status: "failed", error: "quota_exceeded" });
  });
});
