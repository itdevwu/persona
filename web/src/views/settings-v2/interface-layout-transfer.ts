// Portable, versioned, strictly sanitized UI layout import/export logic (#28869).
// Loaded lazily inside LayoutTransferDialog so startup and initial workbench chunks pay 0 B.
import type { OverviewEntry } from "../../lib/overview-cards";
import { saveOverview } from "../../lib/overview-card-more";
import { chosen, readPrefs, type PageGroup, type SidebarPrefs } from "../../lib/sidebar-pages";
import { restoreSidebarPrefs } from "../../lib/sidebar-page-more";
import {
  patchPublicUIPlacements,
  publicPlacementsSnapshot,
  subscribePublicUIPlacements,
  type PrivatePlacements,
  type PublicPlacementPatchResult,
  type PublicPlacements,
} from "../../lib/ui-placements-client";
import {
  chunkPlacementOperations,
  MAX_UI_PLACEMENT_OPERATIONS,
  type UIPlacementEdit,
} from "../../lib/ui-placements-edits";
export { chunkPlacementOperations } from "../../lib/ui-placements-edits";
import { effectiveUIPlacements } from "../../lib/ui-placements-effective";
import { scopeLayers, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import {
  UIPLACEMENT_INDENT_ANCHORS,
  UIPLACEMENT_TIMELINE_POSITIONS,
  UIPLACEMENT_VISIBILITIES,
  uIPlacementRegionID,
  uIPlacementScope,
  type UIPlacementIndent,
  type UIPlacementIndentChoices,
  type UIPlacementID,
  type UIPlacementRegionID,
  type UIPlacementRevision,
  type UIPlacementScope,
  type UIPlacementTimelineClassID,
  type UIPlacementTimelineDisclosure,
  type UIPlacementTimelineGrouping,
  type UIPlacementTimelinePosition,
  type UIPlacementTimelineStyle,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";
import { COMPOSER_SAVED_PROMPTS_REGION } from "../chat/composer-saved-prompt-placements";
import {
  buildRollbackOps,
  buildTimelineRollbackOps,
  canonicalizeOverviewPrefs,
  captureLayoutHistoryPayload,
  extractScopeOverrides,
  extractTimelineOverridesAtScope,
  layoutHistoryStore,
  type LayoutHistoryEntryOverride,
  type LayoutHistoryRegionState,
  type LayoutHistoryStore,
  type LayoutHistoryTimelineClass,
  type LayoutHistoryTimelineState,
} from "./interface-layout-history";
import { applyOptimisticPlacementEdits, entryChoicesAt } from "./interface-layout-model";

export const LAYOUT_TRANSFER_SCHEMA = "persona.ui-layout.v1" as const;
export const LAYOUT_TRANSFER_VERSION = 1 as const;
export const LAYOUT_TRANSFER_MAX_BYTES = 256 * 1024;

export type LayoutExportRange = "current" | "all_customized";

export interface LayoutTransferScopeData {
  regions: LayoutHistoryRegionState[];
  timeline?: LayoutHistoryTimelineState;
}

/**
 * Self-contained, versioned, strictly sanitized layout portability document.
 * Never includes private saved prompts, manager IDs, Hub URLs, tokens, or hostnames.
 */
export interface LayoutTransferDocument {
  schema: typeof LAYOUT_TRANSFER_SCHEMA;
  version: typeof LAYOUT_TRANSFER_VERSION;
  exported_at: string;
  source_scope: UIPlacementScope;
  scopes: Record<string, LayoutTransferScopeData>;
  sidebar_prefs?: SidebarPrefs;
  overview_prefs?: OverviewEntry[];
}

export interface BuildLayoutExportOptions {
  publicSnapshot: PublicPlacements | undefined;
  sourceScope: UIPlacementScope;
  range: LayoutExportRange;
  includeSidebarPrefs?: boolean;
  includeOverviewPrefs?: boolean;
  sidebarPrefs?: SidebarPrefs;
  overviewPrefs?: readonly OverviewEntry[];
  allowedRegionIds?: ReadonlySet<string>;
  now?: Date;
}

export interface LayoutExportSummary {
  scopes: UIPlacementScope[];
  scopeCount: number;
  customizedScopeCount: number;
  regionCount: number;
  overrideCount: number;
  timelineCount: number;
  hasSidebarPrefs: boolean;
  hasOverviewPrefs: boolean;
}

export type LayoutTransferParseErrorCode =
  | "empty_input"
  | "file_too_large"
  | "invalid_json"
  | "invalid_structure"
  | "unsupported_schema"
  | "unsupported_version"
  | "invalid_source_scope"
  | "empty_scopes"
  | "invalid_scope"
  | "invalid_regions"
  | "invalid_timeline"
  | "invalid_sidebar_prefs"
  | "invalid_overview_prefs";

export interface LayoutTransferParseError {
  ok: false;
  code: LayoutTransferParseErrorCode;
  detail?: string;
  actualBytes?: number;
  maxBytes?: number;
}

export interface LayoutTransferParseSuccess {
  ok: true;
  document: LayoutTransferDocument;
  scopes: UIPlacementScope[];
}

export type LayoutTransferParseResult = LayoutTransferParseSuccess | LayoutTransferParseError;

export type LayoutImportTargetMapping =
  | { mode: "original" }
  | { mode: "to_current"; sourceScope: UIPlacementScope };

export type LayoutImportSkipReason =
  | "private_region"
  | "unavailable_region"
  | "unavailable_entry"
  | "unsupported_option"
  | "timeline_unavailable"
  | "unsupported_timeline_option";

export interface LayoutImportSkippedItem {
  scope: UIPlacementScope;
  reason: LayoutImportSkipReason;
  regionId?: string;
  entryId?: string;
  detail?: string;
}

export interface LayoutImportScopePlan {
  sourceScope: UIPlacementScope;
  targetScope: UIPlacementScope;
  operations: UIPlacementEdit[];
  batches: UIPlacementEdit[][];
  changedRegionIds: string[];
  regionOpCount: number;
  timelineOpCount: number;
  skipped: LayoutImportSkippedItem[];
}

export interface PlanLayoutImportOptions {
  document: LayoutTransferDocument;
  publicSnapshot: PublicPlacements | undefined;
  currentScope: UIPlacementScope;
  mapping: LayoutImportTargetMapping;
  includeSidebarPrefs?: boolean;
  includeOverviewPrefs?: boolean;
  currentSidebarPrefs?: SidebarPrefs;
  currentOverviewPrefs?: readonly OverviewEntry[];
  allowedRegionIds?: ReadonlySet<string>;
  isEntryAvailable?: (entryId: string) => boolean;
}

export interface LayoutImportPlan {
  mapping: LayoutImportTargetMapping;
  scopes: LayoutImportScopePlan[];
  totalOperations: number;
  totalBatches: number;
  changedScopeCount: number;
  changedRegionCount: number;
  regionOpCount: number;
  timelineOpCount: number;
  sidebarIncluded: boolean;
  sidebarWillChange: boolean;
  sidebarTarget?: SidebarPrefs;
  overviewIncluded: boolean;
  overviewWillChange: boolean;
  overviewTarget?: OverviewEntry[];
  skipped: LayoutImportSkippedItem[];
  hasAnyChanges: boolean;
  /** Rebuild a later scope against the snapshot returned after its ancestor patches. */
  replanScope?: (
    sourceScope: UIPlacementScope,
    targetScope: UIPlacementScope,
    snapshot: PublicPlacements,
  ) => LayoutImportScopePlan;
}

export type LayoutImportSourceStatus = "succeeded" | "partial" | "failed" | "conflict" | "skipped";

export interface LayoutImportPublicOutcome {
  status: LayoutImportSourceStatus;
  appliedScopes: UIPlacementScope[];
  failedScope?: UIPlacementScope;
  appliedOps: number;
  totalOps: number;
  batchesSent: number;
  reason?: string;
}

export interface LayoutImportLocalOutcome {
  status: "succeeded" | "failed" | "skipped";
  error?: string;
}

export interface LayoutImportExecutionResult {
  allSucceeded: boolean;
  public: LayoutImportPublicOutcome;
  sidebar: LayoutImportLocalOutcome;
  overview: LayoutImportLocalOutcome;
}

export interface ExecuteLayoutImportOptions {
  plan: LayoutImportPlan;
  publicSnapshot: PublicPlacements | undefined;
  privateSnapshot?: PrivatePlacements | undefined;
  shownManagerId?: string;
  currentScope: UIPlacementScope;
  formFactor: UIPlacementFormFactor;
  currentSidebarPrefs: SidebarPrefs;
  currentOverviewPrefs: readonly OverviewEntry[];
  historyStore?: LayoutHistoryStore;
  patchPublic?: typeof patchPublicUIPlacements;
  getLatestPublicSnapshot?: () => PublicPlacements | undefined;
  subscribePublic?: (listener: () => void) => () => void;
  restoreSidebar?: (prefs: SidebarPrefs) => void;
  saveOverviewFn?: (prefs: OverviewEntry[]) => void;
  revisionSyncTimeoutMs?: number;
}

const textEncoder = new TextEncoder();
const FORBIDDEN_KEYS = new Set(["__proto__", "constructor", "prototype"]);
const CLIENT_SCOPE_RE = /^[a-z][a-z0-9_-]*:(compact|regular)$/;
const TIMELINE_OPS = new Set([
  "set_timeline_position",
  "set_timeline_scene",
  "clear_timeline_override",
  "adopt_timeline_baseline",
]);

function compareCodeUnits(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

function isPlainRecord(value: unknown): value is Record<string, unknown> {
  if (!value || typeof value !== "object" || Array.isArray(value)) return false;
  const proto = Object.getPrototypeOf(value);
  return proto === Object.prototype || proto === null;
}

/** Validate a scope identifier against the protocol grammar (`global`, `compact`, `regular`, or `<host>:<compact|regular>`). */
export function isValidTransferScope(raw: unknown): raw is UIPlacementScope {
  if (typeof raw !== "string") return false;
  if (raw === "global" || raw === "compact" || raw === "regular") return true;
  return CLIENT_SCOPE_RE.test(raw);
}

/** Sanitize sidebar preferences to only documented portable fields, stripping any unknown keys. */
function sanitizePortableSidebarPrefs(prefs: SidebarPrefs | undefined): SidebarPrefs | undefined {
  if (!prefs) return undefined;
  const normalized = readPrefs(prefs);
  const out: SidebarPrefs = {
    order: [...normalized.order],
    shown: [...normalized.shown].sort(compareCodeUnits),
    hidden: [...normalized.hidden].sort(compareCodeUnits),
  };
  if (typeof normalized.more === "boolean") out.more = normalized.more;
  if (normalized.groups?.length) {
    out.groups = normalized.groups.map((g) => (g.title ? { id: g.id, title: g.title } : { id: g.id }));
  }
  if (normalized.assign && Object.keys(normalized.assign).length) {
    const cleanAssign: Record<string, string> = {};
    for (const key of Object.keys(normalized.assign).sort(compareCodeUnits)) {
      if (!FORBIDDEN_KEYS.has(key)) cleanAssign[key] = normalized.assign[key]!;
    }
    if (Object.keys(cleanAssign).length) out.assign = cleanAssign;
  }
  if (normalized.removed?.length) {
    out.removed = [...normalized.removed].sort(compareCodeUnits);
  }
  return chosen(out) ? out : undefined;
}

function sanitizeRegionForExport(region: LayoutHistoryRegionState): LayoutHistoryRegionState | null {
  if (!region.region_id || region.region_id === COMPOSER_SAVED_PROMPTS_REGION) return null;
  const entries: LayoutHistoryEntryOverride[] = [];
  for (const entry of region.entries ?? []) {
    if (!entry.id) continue;
    const clean: LayoutHistoryEntryOverride = { id: entry.id };
    if (entry.visibility !== undefined) clean.visibility = entry.visibility;
    if (typeof entry.slot === "string" && entry.slot) clean.slot = entry.slot;
    if (typeof entry.entry_variant === "string" && entry.entry_variant) clean.entry_variant = entry.entry_variant;
    if (clean.visibility !== undefined || clean.slot !== undefined || clean.entry_variant !== undefined) {
      entries.push(clean);
    }
  }
  const out: LayoutHistoryRegionState = { region_id: region.region_id };
  if (entries.length) out.entries = entries;
  if (region.order?.length) out.order = [...region.order];
  if (region.limit !== undefined) out.limit = region.limit;
  if (region.variant !== undefined) out.variant = region.variant;
  if (region.indent) out.indent = { ...region.indent };
  if (!out.entries && !out.order && out.limit === undefined && out.variant === undefined && !out.indent) {
    return null;
  }
  return out;
}

function extractPublicScopeData(
  snapshot: PublicPlacements | undefined,
  scope: UIPlacementScope,
  allowedRegionIds?: ReadonlySet<string>,
): LayoutTransferScopeData {
  if (!snapshot || snapshot.layout.owner.kind !== "hub_public") {
    return { regions: [] };
  }
  const rawRegions = extractScopeOverrides(snapshot.layout.overrides, scope);
  const regions = rawRegions
    .filter((region) => region.region_id !== COMPOSER_SAVED_PROMPTS_REGION)
    .filter((region) => !allowedRegionIds || allowedRegionIds.has(region.region_id))
    .map(sanitizeRegionForExport)
    .filter((region): region is LayoutHistoryRegionState => region !== null);
  const timeline = extractTimelineOverridesAtScope(snapshot.layout.timeline, scope);
  return timeline ? { regions, timeline } : { regions };
}

function scopeHasOverrides(data: LayoutTransferScopeData): boolean {
  return data.regions.length > 0 || Boolean(data.timeline);
}

/** Return every valid public scope in `snapshot.layout` that currently carries explicit region or timeline overrides. */
export function listCustomizedPublicScopes(
  snapshot: PublicPlacements | undefined,
  allowedRegionIds?: ReadonlySet<string>,
): UIPlacementScope[] {
  if (!snapshot || snapshot.layout.owner.kind !== "hub_public") return [];
  const candidates = new Set<UIPlacementScope>();
  for (const bucket of snapshot.layout.overrides ?? []) {
    if (isValidTransferScope(bucket.scope)) candidates.add(bucket.scope);
  }
  for (const bucket of snapshot.layout.timeline?.overrides ?? []) {
    if (isValidTransferScope(bucket.scope)) candidates.add(bucket.scope);
  }
  const customized: UIPlacementScope[] = [];
  for (const scope of [...candidates].sort(compareCodeUnits)) {
    const data = extractPublicScopeData(snapshot, scope, allowedRegionIds);
    if (scopeHasOverrides(data)) customized.push(scope);
  }
  return customized;
}

/** Build a strictly sanitized, self-contained, versioned layout export document. */
export function buildLayoutExportDocument(opts: BuildLayoutExportOptions): LayoutTransferDocument {
  const {
    publicSnapshot,
    sourceScope,
    range,
    includeSidebarPrefs = true,
    includeOverviewPrefs = true,
    sidebarPrefs,
    overviewPrefs,
    allowedRegionIds,
    now = new Date(),
  } = opts;

  const targetScopes: UIPlacementScope[] =
    range === "all_customized"
      ? listCustomizedPublicScopes(publicSnapshot, allowedRegionIds)
      : [sourceScope];

  // Keep the document valid (`scopes` non-empty) even when `all_customized` has no public overrides yet.
  const effectiveScopes = targetScopes.length > 0 ? targetScopes : [sourceScope];

  const scopes: Record<string, LayoutTransferScopeData> = {};
  for (const scope of effectiveScopes) {
    scopes[scope] = extractPublicScopeData(publicSnapshot, scope, allowedRegionIds);
  }

  const doc: LayoutTransferDocument = {
    schema: LAYOUT_TRANSFER_SCHEMA,
    version: LAYOUT_TRANSFER_VERSION,
    exported_at: now.toISOString(),
    source_scope: sourceScope,
    scopes,
  };

  if (includeSidebarPrefs) {
    const cleanSidebar = sanitizePortableSidebarPrefs(sidebarPrefs);
    if (cleanSidebar) doc.sidebar_prefs = cleanSidebar;
  }
  if (includeOverviewPrefs) {
    const cleanOverview = canonicalizeOverviewPrefs(overviewPrefs);
    if (cleanOverview) doc.overview_prefs = cleanOverview;
  }

  return doc;
}

export function serializeLayoutExportDocument(doc: LayoutTransferDocument): string {
  return `${JSON.stringify(doc, null, 2)}\n`;
}

function countRegionOverrides(region: LayoutHistoryRegionState): number {
  let count = 0;
  for (const entry of region.entries ?? []) {
    if (entry.visibility !== undefined) count++;
    if (entry.slot) count++;
    if (entry.entry_variant) count++;
  }
  if (region.order?.length) count++;
  if (region.limit !== undefined) count++;
  if (region.variant !== undefined) count++;
  if (region.indent) count++;
  return count;
}

function countTimelineOverrides(timeline: LayoutHistoryTimelineState | undefined): number {
  if (!timeline) return 0;
  return (
    (timeline.classes?.length ?? 0) +
    (timeline.initial_disclosure !== undefined ? 1 : 0) +
    (timeline.grouping !== undefined ? 1 : 0) +
    (timeline.style !== undefined ? 1 : 0)
  );
}

export function summarizeLayoutExportDocument(doc: LayoutTransferDocument): LayoutExportSummary {
  const scopes = Object.keys(doc.scopes).sort(compareCodeUnits).map(uIPlacementScope);
  let customizedScopeCount = 0;
  let regionCount = 0;
  let overrideCount = 0;
  let timelineCount = 0;
  for (const scope of scopes) {
    const data = doc.scopes[scope]!;
    if (scopeHasOverrides(data)) customizedScopeCount++;
    regionCount += data.regions.length;
    for (const region of data.regions) {
      overrideCount += countRegionOverrides(region);
    }
    timelineCount += countTimelineOverrides(data.timeline);
  }
  return {
    scopes,
    scopeCount: scopes.length,
    customizedScopeCount,
    regionCount,
    overrideCount,
    timelineCount,
    hasSidebarPrefs: Boolean(doc.sidebar_prefs),
    hasOverviewPrefs: Boolean(doc.overview_prefs?.length),
  };
}

export function layoutExportFilename(
  sourceScope: UIPlacementScope,
  range: LayoutExportRange,
  now: Date = new Date(),
): string {
  const yyyy = String(now.getUTCFullYear());
  const mm = String(now.getUTCMonth() + 1).padStart(2, "0");
  const dd = String(now.getUTCDate()).padStart(2, "0");
  const slug = range === "all_customized" ? "all" : (sourceScope as string).replace(/[^a-z0-9_-]+/gi, "-");
  return `persona-layout-${slug}-${yyyy}-${mm}-${dd}.json`;
}

// ── Strict Fail-Closed Import Parsing ──

function parseIndentField(raw: unknown): UIPlacementIndent | null {
  if (!isPlainRecord(raw)) return null;
  const out: UIPlacementIndent = {};
  if (raw.heading_units !== undefined) {
    if (typeof raw.heading_units !== "number" || !Number.isInteger(raw.heading_units) || raw.heading_units < 0 || raw.heading_units > 12) {
      return null;
    }
    out.heading_units = raw.heading_units;
  }
  if (raw.row_units !== undefined) {
    if (typeof raw.row_units !== "number" || !Number.isInteger(raw.row_units) || raw.row_units < 0 || raw.row_units > 16) {
      return null;
    }
    out.row_units = raw.row_units;
  }
  if (raw.anchor !== undefined) {
    if (typeof raw.anchor !== "string" || !(UIPLACEMENT_INDENT_ANCHORS as readonly string[]).includes(raw.anchor)) {
      return null;
    }
    out.anchor = raw.anchor as UIPlacementIndent["anchor"];
  }
  return out;
}

function parseSingleRegion(item: unknown): LayoutHistoryRegionState | null {
  if (!isPlainRecord(item)) return null;
  if (typeof item.region_id !== "string" || !item.region_id.trim()) return null;

  const region: LayoutHistoryRegionState = { region_id: item.region_id };

  if (item.entries !== undefined) {
    if (!Array.isArray(item.entries)) return null;
    const entries: LayoutHistoryEntryOverride[] = [];
    for (const rawEntry of item.entries) {
      if (!isPlainRecord(rawEntry)) return null;
      if (typeof rawEntry.id !== "string" || !rawEntry.id.trim()) return null;
      const entry: LayoutHistoryEntryOverride = { id: rawEntry.id };
      if (rawEntry.visibility !== undefined) {
        if (typeof rawEntry.visibility !== "string" || !(UIPLACEMENT_VISIBILITIES as readonly string[]).includes(rawEntry.visibility)) {
          return null;
        }
        entry.visibility = rawEntry.visibility as UIPlacementVisibility;
      }
      if (rawEntry.slot !== undefined) {
        if (rawEntry.slot !== null && (typeof rawEntry.slot !== "string" || !rawEntry.slot.trim())) return null;
        if (typeof rawEntry.slot === "string") entry.slot = rawEntry.slot;
      }
      if (rawEntry.entry_variant !== undefined) {
        if (rawEntry.entry_variant !== null && (typeof rawEntry.entry_variant !== "string" || !rawEntry.entry_variant.trim())) {
          return null;
        }
        if (typeof rawEntry.entry_variant === "string") entry.entry_variant = rawEntry.entry_variant;
      }
      entries.push(entry);
    }
    if (entries.length) region.entries = entries;
  }

  if (item.order !== undefined) {
    if (!Array.isArray(item.order)) return null;
    const order: string[] = [];
    const seen = new Set<string>();
    for (const id of item.order) {
      if (typeof id !== "string" || !id.trim()) return null;
      if (!seen.has(id)) {
        seen.add(id);
        order.push(id);
      }
    }
    if (order.length) region.order = order;
  }

  if (item.limit !== undefined) {
    // The server stores this as an int32 (`math.MaxInt32` in the placement value parser).
    if (
      typeof item.limit !== "number" ||
      !Number.isInteger(item.limit) ||
      item.limit < 0 ||
      item.limit > 2147483647
    ) {
      return null;
    }
    region.limit = item.limit;
  }

  if (item.variant !== undefined) {
    if (typeof item.variant !== "string" || !item.variant.trim()) return null;
    region.variant = item.variant;
  }

  if (item.indent !== undefined) {
    const indent = parseIndentField(item.indent);
    if (!indent) return null;
    if (indent.heading_units !== undefined || indent.row_units !== undefined || indent.anchor !== undefined) {
      region.indent = indent;
    }
  }

  return region;
}

function parseRegionsField(raw: unknown): LayoutHistoryRegionState[] | null {
  if (!Array.isArray(raw)) return null;
  const parsed = raw.map(parseSingleRegion);
  if (parsed.some((region) => region === null)) return null;
  return parsed as LayoutHistoryRegionState[];
}

function parseTimelineField(raw: unknown): LayoutHistoryTimelineState | undefined | null {
  if (raw === undefined) return undefined;
  if (!isPlainRecord(raw)) return null;
  const out: LayoutHistoryTimelineState = {};
  if (raw.classes !== undefined) {
    if (!Array.isArray(raw.classes)) return null;
    const classes: LayoutHistoryTimelineClass[] = [];
    for (const item of raw.classes) {
      if (!isPlainRecord(item)) return null;
      if (typeof item.class_id !== "string" || !item.class_id.trim()) return null;
      if (typeof item.position !== "string" || !item.position.trim()) return null;
      classes.push({
        class_id: item.class_id as UIPlacementTimelineClassID,
        position: item.position as UIPlacementTimelinePosition,
      });
    }
    if (classes.length) out.classes = classes;
  }
  if (raw.initial_disclosure !== undefined) {
    if (typeof raw.initial_disclosure !== "string" || !raw.initial_disclosure.trim()) return null;
    out.initial_disclosure = raw.initial_disclosure as UIPlacementTimelineDisclosure;
  }
  if (raw.grouping !== undefined) {
    if (typeof raw.grouping !== "string" || !raw.grouping.trim()) return null;
    out.grouping = raw.grouping as UIPlacementTimelineGrouping;
  }
  if (raw.style !== undefined) {
    if (typeof raw.style !== "string" || !raw.style.trim()) return null;
    out.style = raw.style as UIPlacementTimelineStyle;
  }
  return out.classes || out.initial_disclosure || out.grouping || out.style ? out : undefined;
}

function parseStringArray(raw: unknown): string[] | null {
  if (!Array.isArray(raw)) return null;
  if (!raw.every((value): value is string => typeof value === "string" && value.trim().length > 0)) return null;
  return [...raw];
}

function parseSidebarPrefsField(raw: unknown): SidebarPrefs | undefined | null {
  if (raw === undefined) return undefined;
  if (!isPlainRecord(raw)) return null;
  const order = raw.order === undefined ? [] : parseStringArray(raw.order);
  const shown = raw.shown === undefined ? [] : parseStringArray(raw.shown);
  const hidden = raw.hidden === undefined ? [] : parseStringArray(raw.hidden);
  if (!order || !shown || !hidden) return null;

  const candidate: SidebarPrefs = { order, shown, hidden };
  if (raw.more !== undefined) {
    if (typeof raw.more !== "boolean") return null;
    candidate.more = raw.more;
  }
  if (raw.groups !== undefined) {
    if (!Array.isArray(raw.groups)) return null;
    const groups: PageGroup[] = [];
    for (const group of raw.groups) {
      if (!isPlainRecord(group) || typeof group.id !== "string") return null;
      if (group.title !== undefined && typeof group.title !== "string") return null;
      groups.push(group.title ? { id: group.id, title: group.title } : { id: group.id });
    }
    if (groups.length) candidate.groups = groups;
  }
  if (raw.assign !== undefined) {
    if (!isPlainRecord(raw.assign)) return null;
    const assign: Record<string, string> = {};
    for (const [k, v] of Object.entries(raw.assign)) {
      if (FORBIDDEN_KEYS.has(k) || typeof v !== "string") return null;
      assign[k] = v;
    }
    if (Object.keys(assign).length) candidate.assign = assign;
  }
  if (raw.removed !== undefined) {
    const removed = parseStringArray(raw.removed);
    if (!removed) return null;
    if (removed.length) candidate.removed = removed;
  }
  return sanitizePortableSidebarPrefs(candidate) ?? { order: [], shown: [], hidden: [] };
}

function parseOverviewPrefsField(raw: unknown): OverviewEntry[] | undefined | null {
  if (raw === undefined) return undefined;
  if (!Array.isArray(raw)) return null;
  const out: OverviewEntry[] = [];
  for (const item of raw) {
    if (!isPlainRecord(item)) return null;
    if (item.hidden !== undefined && typeof item.hidden !== "boolean") return null;
    if ("section" in item) {
      if (typeof item.section !== "string" || !item.section.trim()) return null;
      out.push(item.hidden ? { section: item.section, hidden: true } : { section: item.section });
    } else if ("extension" in item || "id" in item) {
      if (typeof item.extension !== "string" || !item.extension.trim()) return null;
      if (typeof item.id !== "string" || !item.id.trim()) return null;
      if (item.span !== undefined && item.span !== "half" && item.span !== "full") return null;
      out.push({
        extension: item.extension,
        id: item.id,
        ...(item.hidden ? { hidden: true } : {}),
        ...(item.span ? { span: item.span } : {}),
      });
    } else {
      return null;
    }
  }
  return out;
}

/** Fail-closed parser and validator for `persona.ui-layout.v1` transfer JSON. */
export function parseLayoutTransferJson(raw: string): LayoutTransferParseResult {
  const actualBytes = textEncoder.encode(raw).byteLength;
  if (actualBytes > LAYOUT_TRANSFER_MAX_BYTES) {
    return {
      ok: false,
      code: "file_too_large",
      actualBytes,
      maxBytes: LAYOUT_TRANSFER_MAX_BYTES,
    };
  }
  if (!raw.trim()) {
    return { ok: false, code: "empty_input" };
  }

  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return { ok: false, code: "invalid_json" };
  }

  if (!isPlainRecord(parsed)) {
    return { ok: false, code: "invalid_structure" };
  }
  if (parsed.schema !== LAYOUT_TRANSFER_SCHEMA) {
    return {
      ok: false,
      code: "unsupported_schema",
      detail: typeof parsed.schema === "string" ? parsed.schema : undefined,
    };
  }
  if (parsed.version !== LAYOUT_TRANSFER_VERSION) {
    return {
      ok: false,
      code: "unsupported_version",
      detail: typeof parsed.version === "number" || typeof parsed.version === "string" ? String(parsed.version) : undefined,
    };
  }
  if (parsed.exported_at !== undefined && typeof parsed.exported_at !== "string") {
    return { ok: false, code: "invalid_structure", detail: "exported_at" };
  }
  if (!isValidTransferScope(parsed.source_scope)) {
    return {
      ok: false,
      code: "invalid_source_scope",
      detail: typeof parsed.source_scope === "string" ? parsed.source_scope : undefined,
    };
  }
  if (!isPlainRecord(parsed.scopes)) {
    return { ok: false, code: "empty_scopes" };
  }

  const rawScopeEntries = Object.entries(parsed.scopes);
  if (rawScopeEntries.length === 0) {
    return { ok: false, code: "empty_scopes" };
  }

  const scopes: Record<string, LayoutTransferScopeData> = {};
  const scopeList: UIPlacementScope[] = [];
  for (const [scopeKey, scopeVal] of rawScopeEntries) {
    if (FORBIDDEN_KEYS.has(scopeKey) || !isValidTransferScope(scopeKey)) {
      return { ok: false, code: "invalid_scope", detail: scopeKey };
    }
    if (!isPlainRecord(scopeVal)) {
      return { ok: false, code: "invalid_regions", detail: scopeKey };
    }
    const regions = parseRegionsField(scopeVal.regions);
    if (!regions) {
      return { ok: false, code: "invalid_regions", detail: scopeKey };
    }
    const timeline = parseTimelineField(scopeVal.timeline);
    if (timeline === null) {
      return { ok: false, code: "invalid_timeline", detail: scopeKey };
    }
    scopes[scopeKey] = timeline ? { regions, timeline } : { regions };
    scopeList.push(scopeKey);
  }
  scopeList.sort(compareCodeUnits);

  const sidebarPrefs = parseSidebarPrefsField(parsed.sidebar_prefs);
  if (sidebarPrefs === null) {
    return { ok: false, code: "invalid_sidebar_prefs" };
  }
  const overviewPrefs = parseOverviewPrefsField(parsed.overview_prefs);
  if (overviewPrefs === null) {
    return { ok: false, code: "invalid_overview_prefs" };
  }

  const doc: LayoutTransferDocument = {
    schema: LAYOUT_TRANSFER_SCHEMA,
    version: LAYOUT_TRANSFER_VERSION,
    exported_at: typeof parsed.exported_at === "string" ? parsed.exported_at : "",
    source_scope: parsed.source_scope,
    scopes,
  };
  if (sidebarPrefs !== undefined) doc.sidebar_prefs = sidebarPrefs;
  if (overviewPrefs !== undefined) doc.overview_prefs = overviewPrefs;

  return { ok: true, document: doc, scopes: scopeList };
}

/** Choose default target scope mapping: single-scope files target current scope; multi-scope files keep original scopes. */
export function defaultImportMapping(
  doc: LayoutTransferDocument,
  _currentScope: UIPlacementScope,
): LayoutImportTargetMapping {
  const scopes = Object.keys(doc.scopes).sort(compareCodeUnits).map(uIPlacementScope);
  if (scopes.length === 1) {
    return { mode: "to_current", sourceScope: scopes[0]! };
  }
  return { mode: "original" };
}

// ── Capability Inspection, Diff Planning & Chunking ──

function matchesHost(scope: UIPlacementScope, hosts: readonly string[]): boolean {
  const separator = scope.indexOf(":");
  return separator < 0 ? hosts.length > 0 : hosts.includes(scope.slice(0, separator));
}

function activeCapabilitiesAt(
  snapshot: PublicPlacements,
  regionId: UIPlacementRegionID,
  scope: UIPlacementScope,
): {
  activeEntries: Map<string, string[]>;
  allowedVariants: Set<string>;
  indentChoice: UIPlacementIndentChoices | undefined;
} {
  const layers = scopeLayers(scope);
  const activeEntries = new Map<string, string[]>();
  const allowedVariants = new Set<string>();
  for (const layer of layers) {
    for (const bucket of snapshot.recommendation.baseline) {
      if (bucket.region_id !== regionId || bucket.scope !== layer) continue;
      if (bucket.variant) allowedVariants.add(bucket.variant);
      for (const entry of bucket.entries ?? []) {
        if (entry.binding !== undefined) activeEntries.set(entry.id, entry.binding.hosts);
      }
    }
  }
  for (const choice of snapshot.recommendation.variant_choices ?? []) {
    if (choice.region_id === regionId && layers.includes(choice.scope)) {
      for (const variant of choice.variants) allowedVariants.add(variant);
    }
  }
  const indentChoice = snapshot.recommendation.indent_choices?.find(
    (choice) => choice.scope === scope && choice.region_id === regionId,
  );
  return { activeEntries, allowedVariants, indentChoice };
}

function indentAllowedByChoices(indent: UIPlacementIndent, choice: UIPlacementIndentChoices): boolean {
  if (
    indent.heading_units !== undefined &&
    (indent.heading_units < choice.min_heading_units || indent.heading_units > choice.max_heading_units)
  ) {
    return false;
  }
  if (
    indent.row_units !== undefined &&
    (indent.row_units < choice.min_row_units || indent.row_units > choice.max_row_units)
  ) {
    return false;
  }
  if (indent.anchor !== undefined && !choice.anchors.includes(indent.anchor)) {
    return false;
  }
  return true;
}

/**
 * Filter imported region overrides against current server capabilities & module availability,
 * recording every safely skipped item with a clear reason, and hydrate `slot`/`entry_variant` clears
 * so `buildRollbackOps` cleanly resets stale overrides not present in the imported document.
 */
function prepareTargetRegionsAndSkipped(
  snapshot: PublicPlacements,
  targetScope: UIPlacementScope,
  sourceRegions: readonly LayoutHistoryRegionState[],
  allowedRegionIds: ReadonlySet<string> | undefined,
  isEntryAvailable: ((entryId: string) => boolean) | undefined,
): {
  targetRegions: LayoutHistoryRegionState[];
  skipped: LayoutImportSkippedItem[];
} {
  const skipped: LayoutImportSkippedItem[] = [];
  const filteredByRegion = new Map<string, LayoutHistoryRegionState>();
  const currentOverrides = extractScopeOverrides(snapshot.layout.overrides, targetScope);
  const currentByRegion = new Map(currentOverrides.map((region) => [region.region_id, region]));

  for (const region of sourceRegions) {
    if (region.region_id === COMPOSER_SAVED_PROMPTS_REGION) {
      skipped.push({ scope: targetScope, reason: "private_region", regionId: region.region_id });
      continue;
    }
    if (allowedRegionIds && !allowedRegionIds.has(region.region_id)) {
      skipped.push({ scope: targetScope, reason: "unavailable_region", regionId: region.region_id });
      continue;
    }

    const regionId = uIPlacementRegionID(region.region_id);
    const { activeEntries, allowedVariants, indentChoice } = activeCapabilitiesAt(snapshot, regionId, targetScope);
    if (activeEntries.size === 0 && allowedVariants.size === 0 && !indentChoice) {
      skipped.push({ scope: targetScope, reason: "unavailable_region", regionId: region.region_id });
      continue;
    }

    const choices = entryChoicesAt(snapshot, regionId, targetScope);
    const currentRegion = currentByRegion.get(region.region_id);
    const currentEntries = new Map((currentRegion?.entries ?? []).map((entry) => [entry.id, entry]));
    const cleanEntries: LayoutHistoryEntryOverride[] = [];

    for (const entry of region.entries ?? []) {
      const currentEntry = currentEntries.get(entry.id);
      const hosts = activeEntries.get(entry.id);
      const available = Boolean(hosts && matchesHost(targetScope, hosts) && (!isEntryAvailable || isEntryAvailable(entry.id)));
      if (!available) {
        skipped.push({
          scope: targetScope,
          reason: "unavailable_entry",
          regionId: region.region_id,
          entryId: entry.id,
        });
        // This entry is only skipped, not reset: carry its current leaves into the desired state.
        if (currentEntry) cleanEntries.push({ ...currentEntry });
        continue;
      }

      const entryChoice = choices.get(entry.id);
      const nextEntry: LayoutHistoryEntryOverride = { id: entry.id };

      if (entry.visibility !== undefined) {
        if (entryChoice?.visibilities && !entryChoice.visibilities.includes(entry.visibility)) {
          skipped.push({
            scope: targetScope,
            reason: "unsupported_option",
            regionId: region.region_id,
            entryId: entry.id,
            detail: `visibility:${entry.visibility}`,
          });
          if (currentEntry?.visibility !== undefined) nextEntry.visibility = currentEntry.visibility;
        } else {
          nextEntry.visibility = entry.visibility;
        }
      }

      if (typeof entry.slot === "string") {
        if (!entryChoice?.slots?.includes(entry.slot as never)) {
          skipped.push({
            scope: targetScope,
            reason: "unsupported_option",
            regionId: region.region_id,
            entryId: entry.id,
            detail: `slot:${entry.slot}`,
          });
          if (currentEntry?.slot !== undefined) nextEntry.slot = currentEntry.slot;
        } else {
          nextEntry.slot = entry.slot;
        }
      }

      if (typeof entry.entry_variant === "string") {
        if (!entryChoice?.variants?.includes(entry.entry_variant as never)) {
          skipped.push({
            scope: targetScope,
            reason: "unsupported_option",
            regionId: region.region_id,
            entryId: entry.id,
            detail: `entry_variant:${entry.entry_variant}`,
          });
          if (currentEntry?.entry_variant !== undefined) nextEntry.entry_variant = currentEntry.entry_variant;
        } else {
          nextEntry.entry_variant = entry.entry_variant;
        }
      }

      if (nextEntry.visibility !== undefined || nextEntry.slot !== undefined || nextEntry.entry_variant !== undefined) {
        cleanEntries.push(nextEntry);
      }
    }

    const hadImportedOrder = (region.order?.length ?? 0) > 0;
    const cleanOrder: string[] = [];
    for (const entryId of region.order ?? []) {
      const hosts = activeEntries.get(entryId);
      const available = Boolean(hosts && matchesHost(targetScope, hosts) && (!isEntryAvailable || isEntryAvailable(entryId)));
      if (!available) {
        // Avoid duplicating unavailable_entry if already recorded in entries for this region
        if (!skipped.some((s) => s.scope === targetScope && s.regionId === region.region_id && s.entryId === entryId && s.reason === "unavailable_entry")) {
          skipped.push({
            scope: targetScope,
            reason: "unavailable_entry",
            regionId: region.region_id,
            entryId,
          });
        }
        continue;
      }
      cleanOrder.push(entryId);
    }

    let cleanVariant: string | undefined;
    if (region.variant !== undefined) {
      if (!allowedVariants.has(region.variant)) {
        skipped.push({
          scope: targetScope,
          reason: "unsupported_option",
          regionId: region.region_id,
          detail: `variant:${region.variant}`,
        });
        // Preserve the current variant instead of treating the skipped import as a reset.
        cleanVariant = currentRegion?.variant;
      } else {
        cleanVariant = region.variant;
      }
    }

    let cleanIndent: UIPlacementIndent | undefined;
    if (region.indent !== undefined) {
      if (!indentChoice || !indentAllowedByChoices(region.indent, indentChoice)) {
        skipped.push({
          scope: targetScope,
          reason: "unsupported_option",
          regionId: region.region_id,
          detail: "indent",
        });
        cleanIndent = currentRegion?.indent ? { ...currentRegion.indent } : undefined;
      } else {
        cleanIndent = { ...region.indent };
      }
    }

    const nextRegion: LayoutHistoryRegionState = { region_id: region.region_id };
    if (cleanEntries.length) nextRegion.entries = cleanEntries;
    if (cleanOrder.length) {
      nextRegion.order = cleanOrder;
    } else if (hadImportedOrder && currentRegion?.order?.length) {
      // Every ordered entry was skipped: keep the current order rather than clearing it.
      nextRegion.order = [...currentRegion.order];
    }
    if (region.limit !== undefined) nextRegion.limit = region.limit;
    if (cleanVariant !== undefined) nextRegion.variant = cleanVariant;
    if (cleanIndent) nextRegion.indent = cleanIndent;
    filteredByRegion.set(region.region_id, nextRegion);
  }

  // Hydrate explicit `slot: null` / `entry_variant: null` clears for any currently overridden slot/entry_variant
  // not specified in the imported target, so `buildRollbackOps` cleanly returns them to inherited defaults.
  for (const curRegion of currentOverrides) {
    if (curRegion.region_id === COMPOSER_SAVED_PROMPTS_REGION) continue;
    if (allowedRegionIds && !allowedRegionIds.has(curRegion.region_id)) continue;
    const regionId = uIPlacementRegionID(curRegion.region_id);
    const choices = entryChoicesAt(snapshot, regionId, targetScope);
    const targetRegion = filteredByRegion.get(curRegion.region_id);
    const targetByEntry = new Map((targetRegion?.entries ?? []).map((e) => [e.id, { ...e }]));
    let touched = false;
    for (const curEntry of curRegion.entries ?? []) {
      const choice = choices.get(curEntry.id);
      if (!choice) continue;
      const existing = targetByEntry.get(curEntry.id) ?? { id: curEntry.id };
      if (
        curEntry.slot &&
        existing.slot === undefined &&
        choice.slots?.includes(curEntry.slot as never)
      ) {
        existing.slot = null;
        touched = true;
      }
      if (
        curEntry.entry_variant &&
        existing.entry_variant === undefined &&
        choice.variants?.includes(curEntry.entry_variant as never)
      ) {
        existing.entry_variant = null;
        touched = true;
      }
      if (touched) targetByEntry.set(curEntry.id, existing);
    }
    if (touched) {
      filteredByRegion.set(curRegion.region_id, {
        ...targetRegion,
        region_id: curRegion.region_id,
        entries: [...targetByEntry.values()],
      });
    }
  }

  return { targetRegions: [...filteredByRegion.values()], skipped };
}

function inspectTimelineSkipped(
  snapshot: PublicPlacements,
  targetScope: UIPlacementScope,
  timeline: LayoutHistoryTimelineState | undefined,
): LayoutImportSkippedItem[] {
  if (!timeline) return [];
  const rec = snapshot.recommendation.timeline;
  if (!rec || !snapshot.layout.timeline) {
    return [{ scope: targetScope, reason: "timeline_unavailable" }];
  }
  const skipped: LayoutImportSkippedItem[] = [];
  const catalogIds = new Set<string>(rec.catalog.map((entry) => entry.class_id));
  for (const item of timeline.classes ?? []) {
    if (!catalogIds.has(item.class_id) || !(UIPLACEMENT_TIMELINE_POSITIONS as readonly string[]).includes(item.position)) {
      skipped.push({
        scope: targetScope,
        reason: "unsupported_timeline_option",
        entryId: item.class_id,
        detail: `${item.class_id}:${item.position}`,
      });
    }
  }
  if (timeline.initial_disclosure !== undefined && !rec.disclosures.includes(timeline.initial_disclosure)) {
    skipped.push({
      scope: targetScope,
      reason: "unsupported_timeline_option",
      detail: `initial_disclosure:${timeline.initial_disclosure}`,
    });
  }
  if (timeline.grouping !== undefined && !rec.groupings.includes(timeline.grouping)) {
    skipped.push({
      scope: targetScope,
      reason: "unsupported_timeline_option",
      detail: `grouping:${timeline.grouping}`,
    });
  }
  if (timeline.style !== undefined && !rec.styles.includes(timeline.style)) {
    skipped.push({
      scope: targetScope,
      reason: "unsupported_timeline_option",
      detail: `style:${timeline.style}`,
    });
  }
  return skipped;
}

function regionIdOfOp(op: UIPlacementEdit): string | null {
  if ("target" in op) return op.target.region_id;
  return null;
}

function importScopeDepth(scope: UIPlacementScope): number {
  if (scope === "global") return 0;
  if (scope === "compact" || scope === "regular") return 1;
  return 2;
}

/** Parent scopes must be written before the form-factor and client scopes that inherit them. */
function compareImportScopes(left: UIPlacementScope, right: UIPlacementScope): number {
  return importScopeDepth(left) - importScopeDepth(right) || compareCodeUnits(left, right);
}

interface PlanSingleScopeOptions {
  sourceScope: UIPlacementScope;
  targetScope: UIPlacementScope;
  sourceData: LayoutTransferScopeData;
  publicSnapshot: PublicPlacements | undefined;
  allowedRegionIds?: ReadonlySet<string>;
  isEntryAvailable?: (entryId: string) => boolean;
}

/** Plan one source→target scope against a specific Hub snapshot. */
export function planSingleScopeImport({
  sourceScope,
  targetScope,
  sourceData,
  publicSnapshot,
  allowedRegionIds,
  isEntryAvailable,
}: PlanSingleScopeOptions): LayoutImportScopePlan {
  if (!publicSnapshot || publicSnapshot.layout.owner.kind !== "hub_public") {
    const skipped: LayoutImportSkippedItem[] = sourceData.regions.map((region) => ({
      scope: targetScope,
      reason: region.region_id === COMPOSER_SAVED_PROMPTS_REGION ? "private_region" : "unavailable_region",
      regionId: region.region_id,
    }));
    if (sourceData.timeline) skipped.push({ scope: targetScope, reason: "timeline_unavailable" });
    return {
      sourceScope,
      targetScope,
      operations: [],
      batches: [],
      changedRegionIds: [],
      regionOpCount: 0,
      timelineOpCount: 0,
      skipped,
    };
  }

  const { targetRegions, skipped: regionSkipped } = prepareTargetRegionsAndSkipped(
    publicSnapshot,
    targetScope,
    sourceData.regions,
    allowedRegionIds,
    isEntryAvailable,
  );
  const timelineSkipped = inspectTimelineSkipped(publicSnapshot, targetScope, sourceData.timeline);
  const skipped = [...regionSkipped, ...timelineSkipped];

  // Exclude private saved prompts from allowed regions even if caller did not pass an allowlist.
  const regionOps = buildRollbackOps(
    publicSnapshot,
    targetScope,
    targetRegions,
    allowedRegionIds,
    { adoptOrderParticipants: true },
  ).filter((op) => !("target" in op) || op.target.region_id !== COMPOSER_SAVED_PROMPTS_REGION);
  const timelineOps = buildTimelineRollbackOps(publicSnapshot, targetScope, sourceData.timeline);
  const operations = [...regionOps, ...timelineOps];
  const batches = chunkPlacementOperations(operations, MAX_UI_PLACEMENT_OPERATIONS);

  const changedRegions = new Set<string>();
  for (const op of regionOps) {
    const rid = regionIdOfOp(op);
    if (rid) changedRegions.add(rid);
    else if (op.op === "adopt_recommendation") {
      for (const conf of op.confirmed) changedRegions.add(conf.target.region_id);
    }
  }

  const changedRegionIds = [...changedRegions].sort(compareCodeUnits);
  const regionOpCount = operations.filter((op) => !TIMELINE_OPS.has(op.op)).length;
  return {
    sourceScope,
    targetScope,
    operations,
    batches,
    changedRegionIds,
    regionOpCount,
    timelineOpCount: operations.length - regionOpCount,
    skipped,
  };
}

/**
 * Plan a fail-safe layout import against the live Hub snapshot and current local preferences.
 * Reuses `buildRollbackOps` and `buildTimelineRollbackOps`, safely skipping unavailable regions/entries/options.
 */
export function planLayoutImport(opts: PlanLayoutImportOptions): LayoutImportPlan {
  const {
    document: doc,
    publicSnapshot,
    currentScope,
    mapping,
    includeSidebarPrefs = true,
    includeOverviewPrefs = true,
    currentSidebarPrefs,
    currentOverviewPrefs,
    allowedRegionIds,
    isEntryAvailable,
  } = opts;

  const pairs: { sourceScope: UIPlacementScope; targetScope: UIPlacementScope }[] = [];
  if (mapping.mode === "to_current") {
    if (Object.prototype.hasOwnProperty.call(doc.scopes, mapping.sourceScope)) {
      pairs.push({ sourceScope: mapping.sourceScope, targetScope: currentScope });
    }
  } else {
    for (const scopeKey of Object.keys(doc.scopes)) {
      const scope = uIPlacementScope(scopeKey);
      pairs.push({ sourceScope: scope, targetScope: scope });
    }
    pairs.sort((left, right) => compareImportScopes(left.targetScope, right.targetScope));
  }

  const scopePlans: LayoutImportScopePlan[] = [];
  const allSkipped: LayoutImportSkippedItem[] = [];
  let totalOperations = 0;
  let totalBatches = 0;
  let changedScopeCount = 0;
  let changedRegionCount = 0;
  let regionOpCount = 0;
  let timelineOpCount = 0;

  for (const { sourceScope, targetScope } of pairs) {
    const sourceData = doc.scopes[sourceScope];
    if (!sourceData) continue;

    const scopePlan = planSingleScopeImport({
      sourceScope,
      targetScope,
      sourceData,
      publicSnapshot,
      allowedRegionIds,
      isEntryAvailable,
    });

    if (scopePlan.operations.length > 0) {
      changedScopeCount++;
      changedRegionCount += scopePlan.changedRegionIds.length;
      regionOpCount += scopePlan.regionOpCount;
      timelineOpCount += scopePlan.timelineOpCount;
      totalOperations += scopePlan.operations.length;
      totalBatches += scopePlan.batches.length;
    }
    allSkipped.push(...scopePlan.skipped);
    scopePlans.push(scopePlan);
  }

  const sidebarIncluded = Boolean(includeSidebarPrefs && doc.sidebar_prefs !== undefined);
  const sidebarTarget = sidebarIncluded ? sanitizePortableSidebarPrefs(doc.sidebar_prefs) ?? { order: [], shown: [], hidden: [] } : undefined;
  const currentSidebarCanonical = sanitizePortableSidebarPrefs(currentSidebarPrefs);
  const sidebarWillChange =
    sidebarIncluded &&
    JSON.stringify(currentSidebarCanonical ?? { order: [], shown: [], hidden: [] }) !==
      JSON.stringify(sidebarTarget ?? { order: [], shown: [], hidden: [] });

  const overviewIncluded = Boolean(includeOverviewPrefs && doc.overview_prefs !== undefined);
  const overviewTarget = overviewIncluded ? canonicalizeOverviewPrefs(doc.overview_prefs) ?? [] : undefined;
  const currentOverviewCanonical = canonicalizeOverviewPrefs(currentOverviewPrefs) ?? [];
  const overviewWillChange =
    overviewIncluded && JSON.stringify(currentOverviewCanonical) !== JSON.stringify(overviewTarget ?? []);

  return {
    mapping,
    scopes: scopePlans,
    totalOperations,
    totalBatches,
    changedScopeCount,
    changedRegionCount,
    regionOpCount,
    timelineOpCount,
    sidebarIncluded,
    sidebarWillChange,
    sidebarTarget,
    overviewIncluded,
    overviewWillChange,
    overviewTarget,
    skipped: allSkipped,
    hasAnyChanges: totalOperations > 0 || sidebarWillChange || overviewWillChange,
    replanScope: (sourceScope, targetScope, snapshot) =>
      planSingleScopeImport({
        sourceScope,
        targetScope,
        sourceData: doc.scopes[sourceScope]!,
        publicSnapshot: snapshot,
        allowedRegionIds,
        isEntryAvailable,
      }),
  };
}

// ── Reversible Serial Execution (No Fake Cross-Source Atomicity) ──

async function waitForPublicRevision(
  targetRevision: UIPlacementRevision,
  getLatest: () => PublicPlacements | undefined,
  subscribe: (listener: () => void) => () => void,
  timeoutMs: number,
): Promise<PublicPlacements | undefined> {
  const existing = getLatest();
  if (existing?.layout.revision === targetRevision) return existing;
  if (timeoutMs <= 0) return existing;
  return new Promise((resolve) => {
    let settled = false;
    const finish = (snap: PublicPlacements | undefined) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      unsubscribe();
      resolve(snap);
    };
    const unsubscribe = subscribe(() => {
      const snap = getLatest();
      if (snap?.layout.revision === targetRevision) finish(snap);
    });
    const timer = setTimeout(() => finish(getLatest()), timeoutMs);
    const immediate = getLatest();
    if (immediate?.layout.revision === targetRevision) finish(immediate);
  });
}

function rebindBatchToBase(batch: readonly UIPlacementEdit[], base: PublicPlacements): UIPlacementEdit[] {
  return batch.map((op) => {
    if (op.op === "adopt_recommendation") {
      return {
        ...op,
        revision: base.layout.revision,
        recommendation_digest: base.recommendation.digest,
      };
    }
    return op;
  });
}

/**
 * Rebuild just enough of a completed scope's post-PATCH state to plan its descendants when the
 * canonical GET snapshot has not arrived yet. The existing optimistic reducer applies adoptions and
 * leaves; move_before only updates the preview, so materialize the resulting order in the override sheet.
 */
function advanceSnapshotAfterScope(
  base: PublicPlacements,
  scope: UIPlacementScope,
  operations: readonly UIPlacementEdit[],
): PublicPlacements {
  const optimistic = applyOptimisticPlacementEdits(base, scope, operations, scope);
  const movesByRegion = new Map<string, { id: UIPlacementID; beforeId: UIPlacementID }[]>();
  for (const op of operations) {
    if (op.op !== "move_before" || !op.target.id) continue;
    const regionId = op.target.region_id;
    const moves = movesByRegion.get(regionId) ?? [];
    moves.push({ id: op.target.id, beforeId: op.before_id });
    movesByRegion.set(regionId, moves);
  }

  if (movesByRegion.size > 0) {
    const projected = effectiveUIPlacements({ ...optimistic, effective: undefined }, scope);
    for (const [regionId, moves] of movesByRegion) {
      const order = [
        ...(projected.find((bucket) => bucket.region_id === regionId)?.entries?.map((entry) => entry.id) ?? []),
      ];
      for (const move of moves) {
        const index = order.indexOf(move.id);
        if (index >= 0) order.splice(index, 1);
        const anchor = order.indexOf(move.beforeId);
        if (anchor >= 0) order.splice(anchor, 0, move.id);
        else order.push(move.id);
      }
      let bucket = optimistic.layout.overrides.find(
        (candidate) => candidate.scope === scope && candidate.region_id === regionId,
      );
      if (!bucket) {
        bucket = { scope, region_id: uIPlacementRegionID(regionId) };
        optimistic.layout.overrides.push(bucket);
      }
      bucket.order = order;
    }
  }

  return { ...optimistic, effective: undefined, effective_timeline: undefined };
}

/**
 * Execute a planned layout import:
 * 1. Writes `"before_restore"` history snapshots for every affected target scope before modifying it.
 *    These capture overrides and local preferences; restoring them does not unadopt baseline entries.
 * 2. Submits public placement batches serially per target scope (<= 64 ops/batch), threading each returned revision.
 * 3. Applies sidebar and overview preferences via their dedicated stores.
 * 4. Reports real per-source outcomes honestly without fabricating cross-source atomicity.
 */
export async function executeLayoutImport(opts: ExecuteLayoutImportOptions): Promise<LayoutImportExecutionResult> {
  const {
    plan,
    publicSnapshot,
    privateSnapshot,
    shownManagerId = "",
    currentScope,
    formFactor,
    currentSidebarPrefs,
    currentOverviewPrefs,
    historyStore = layoutHistoryStore,
    patchPublic = patchPublicUIPlacements,
    getLatestPublicSnapshot = publicPlacementsSnapshot,
    subscribePublic = subscribePublicUIPlacements,
    restoreSidebar = restoreSidebarPrefs,
    saveOverviewFn = saveOverview,
    revisionSyncTimeoutMs = 400,
  } = opts;

  const initialScopesWithOps = plan.scopes.filter((scopePlan) => scopePlan.batches.length > 0);
  const affectedHistoryScopes = new Set<UIPlacementScope>(initialScopesWithOps.map((scopePlan) => scopePlan.targetScope));
  if (plan.sidebarWillChange || plan.overviewWillChange) {
    affectedHistoryScopes.add(currentScope);
  }

  // Capture each affected scope's pre-import overrides before its first write. A child scope that only
  // needs writes after an ancestor patch is still captured from the original snapshot at that point.
  const capturedHistoryScopes = new Set<UIPlacementScope>();
  const captureBeforeRestore = (scope: UIPlacementScope) => {
    if (capturedHistoryScopes.has(scope)) return;
    capturedHistoryScopes.add(scope);
    const prePayload = captureLayoutHistoryPayload({
      publicSnapshot,
      privateSnapshot,
      scope,
      managerId: shownManagerId,
      sidebarPrefs: currentSidebarPrefs,
      overviewPrefs: currentOverviewPrefs,
    });
    historyStore.captureBeforeAction(scope, prePayload, "before_restore");
  };
  for (const scope of affectedHistoryScopes) captureBeforeRestore(scope);

  // 2. Public placements — serial per scope, <= 64 ops per batch using latest returned revision.
  const publicOutcome: LayoutImportPublicOutcome = {
    status: initialScopesWithOps.length > 0 ? "succeeded" : "skipped",
    appliedScopes: [],
    appliedOps: 0,
    totalOps: plan.totalOperations,
    batchesSent: 0,
  };

  if (initialScopesWithOps.length > 0) {
    if (!publicSnapshot) {
      publicOutcome.status = "failed";
      publicOutcome.failedScope = initialScopesWithOps[0]!.targetScope;
      publicOutcome.reason = "not_ready";
    } else {
      // Multi-scope plans are already sorted parent → child; visit empty scopes too because an ancestor
      // reorder can make a child order write necessary even when its preview initially had no diff.
      const executionScopes = plan.replanScope && plan.scopes.length > 1 ? plan.scopes : initialScopesWithOps;
      let currentBase: PublicPlacements = publicSnapshot;
      // `effective` also marks a negotiated ?view= connection for patchPublicUIPlacements. Simulated
      // snapshots drop the stale buckets so replanning projects them from layout; keep the view marker
      // separately and attach it only to the base handed to PATCH, never to the planning projection.
      const viewEffective = publicSnapshot.effective;
      let baseIsCanonicalLayout = true;
      let lastCompletedScope: {
        scope: UIPlacementScope;
        operations: readonly UIPlacementEdit[];
        base: PublicPlacements;
      } | undefined;
      let aborted = false;

      for (const plannedScope of executionScopes) {
        if (aborted) break;

        let scopePlan = plannedScope;
        if (publicOutcome.batchesSent > 0 && plan.replanScope) {
          if (!baseIsCanonicalLayout) {
            const synced = await waitForPublicRevision(
              currentBase.layout.revision,
              getLatestPublicSnapshot,
              subscribePublic,
              revisionSyncTimeoutMs,
            );
            if (synced?.layout.revision === currentBase.layout.revision) {
              currentBase = synced;
            } else if (lastCompletedScope) {
              const simulated = advanceSnapshotAfterScope(
                lastCompletedScope.base,
                lastCompletedScope.scope,
                lastCompletedScope.operations,
              );
              currentBase = {
                ...simulated,
                layout: { ...simulated.layout, revision: currentBase.layout.revision },
              };
            }
            baseIsCanonicalLayout = true;
          }
          const replanned = plan.replanScope(plannedScope.sourceScope, plannedScope.targetScope, currentBase);
          publicOutcome.totalOps += replanned.operations.length - plannedScope.operations.length;
          scopePlan = replanned;
        }
        if (scopePlan.batches.length === 0) continue;

        captureBeforeRestore(scopePlan.targetScope);
        const scopeStartingBase = currentBase;
        let scopeCompleted = true;
        let scopeBatchesSent = 0;

        for (let batchIdx = 0; batchIdx < scopePlan.batches.length; batchIdx++) {
          const rawBatch = scopePlan.batches[batchIdx]!;
          const hasRevisionBoundOp = rawBatch.some((op) => "revision" in op);
          if (hasRevisionBoundOp && publicOutcome.batchesSent > 0) {
            const synced = await waitForPublicRevision(
              currentBase.layout.revision,
              getLatestPublicSnapshot,
              subscribePublic,
              revisionSyncTimeoutMs,
            );
            if (synced && synced.layout.revision === currentBase.layout.revision) {
              currentBase = synced;
            }
          }

          const batch = rebindBatchToBase(rawBatch, currentBase);
          const patchBase = currentBase.effective === undefined && viewEffective !== undefined
            ? { ...currentBase, effective: viewEffective }
            : currentBase;
          let result: PublicPlacementPatchResult;
          try {
            result = await patchPublic({
              base: patchBase,
              formFactor,
              scope: scopePlan.targetScope,
              operations: batch,
            });
          } catch {
            scopeCompleted = false;
            aborted = true;
            publicOutcome.status = publicOutcome.appliedOps > 0 ? "partial" : "failed";
            publicOutcome.failedScope = scopePlan.targetScope;
            publicOutcome.reason = "network_error";
            break;
          }

          if (result.status === "saved") {
            publicOutcome.batchesSent += 1;
            publicOutcome.appliedOps += batch.length;
            scopeBatchesSent += 1;
            const latest = getLatestPublicSnapshot();
            if (latest?.layout.revision === result.revision) {
              currentBase = latest;
              baseIsCanonicalLayout = true;
            } else {
              currentBase = {
                ...currentBase,
                layout: { ...currentBase.layout, revision: result.revision },
              };
              baseIsCanonicalLayout = false;
            }
          } else {
            scopeCompleted = false;
            aborted = true;
            publicOutcome.failedScope = scopePlan.targetScope;
            publicOutcome.reason = result.reason;
            if (publicOutcome.appliedOps > 0) {
              publicOutcome.status = "partial";
            } else {
              publicOutcome.status = result.status === "conflict" ? "conflict" : "failed";
            }
            break;
          }
        }

        if (scopeCompleted && scopeBatchesSent > 0) {
          publicOutcome.appliedScopes.push(scopePlan.targetScope);
          lastCompletedScope = {
            scope: scopePlan.targetScope,
            operations: scopePlan.operations,
            base: scopeStartingBase,
          };
        }
      }
    }
  }

  // 3. Sidebar preferences (independent source)
  const sidebarOutcome: LayoutImportLocalOutcome = { status: "skipped" };
  if (plan.sidebarWillChange && plan.sidebarTarget) {
    try {
      restoreSidebar(plan.sidebarTarget);
      sidebarOutcome.status = "succeeded";
    } catch (error) {
      sidebarOutcome.status = "failed";
      sidebarOutcome.error = error instanceof Error ? error.message : "sidebar_write_failed";
    }
  }

  // 4. Overview card preferences (independent source)
  const overviewOutcome: LayoutImportLocalOutcome = { status: "skipped" };
  if (plan.overviewWillChange && plan.overviewTarget) {
    try {
      saveOverviewFn([...plan.overviewTarget]);
      overviewOutcome.status = "succeeded";
    } catch (error) {
      overviewOutcome.status = "failed";
      overviewOutcome.error = error instanceof Error ? error.message : "overview_write_failed";
    }
  }

  const allSucceeded =
    (publicOutcome.status === "succeeded" || publicOutcome.status === "skipped") &&
    (sidebarOutcome.status === "succeeded" || sidebarOutcome.status === "skipped") &&
    (overviewOutcome.status === "succeeded" || overviewOutcome.status === "skipped");

  return {
    allSucceeded,
    public: publicOutcome,
    sidebar: sidebarOutcome,
    overview: overviewOutcome,
  };
}
