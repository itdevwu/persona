// Pure unified timeline projection (#37328 / #28869). This module is intentionally kept out of the eager first-screen
// graph: ChatView loads it only after timeline metadata and an effective layout policy are available.
import {
  parseTimelineEligibility,
  parseTimelineEntryClass,
  parseTimelineSourceKind,
  type TimelineEntryClass,
  type TimelineEntryMeta,
} from "./assistant-timeline-wire";
import type {
  UIPlacementTimelineBucket,
  UIPlacementTimelineDisclosure,
  UIPlacementTimelineGrouping,
  UIPlacementTimelineStyle,
} from "./ui-placements-wire";

export type TimelineSafetyReason =
  | "legacy"
  | "boundary"
  | "missing_metadata"
  | "incomplete_metadata"
  | "unknown_class"
  | "protected_class"
  | "unknown_eligibility"
  | "locked_outside"
  | "inconsistent_lock"
  | "no_policy"
  | "invalid_policy"
  | "position_outside"
  | "movable";

export interface TimelineProjectionInput<T = unknown> {
  /** Stable existing row identity. Original array order is always retained. */
  key?: string;
  id?: string;
  /** Slice 1 metadata; absent metadata is not treated as safe. */
  meta?: unknown;
  /** Alternate names used by source rows and fixture payloads. */
  timeline?: unknown;
  timeline_entry?: unknown;
  /** A real history/day/window boundary: it stays outside and splits every group. */
  boundary?: boolean;
  /** Flush before this row without forcing the row itself outside. */
  breakBefore?: boolean;
  breakAfter?: boolean;
  data?: T;
}

export interface TimelineAssessment {
  disposition: "inside" | "outside" | "legacy";
  reason: TimelineSafetyReason;
  classId?: TimelineEntryClass;
  meta?: TimelineEntryMeta;
}

export interface TimelineProjectedEntry<T = unknown> extends TimelineAssessment {
  key: string;
  input: TimelineProjectionInput<T>;
  index: number;
}

export interface TimelineGroup<T = unknown> {
  kind: "group";
  key: string;
  entries: TimelineProjectedEntry<T>[];
  classId?: TimelineEntryClass;
  disclosure: UIPlacementTimelineDisclosure;
  grouping: UIPlacementTimelineGrouping;
  style: UIPlacementTimelineStyle;
}

export interface TimelineOutsideRow<T = unknown> {
  kind: "entry";
  entry: TimelineProjectedEntry<T>;
}

export type TimelineRow<T = unknown> = TimelineOutsideRow<T> | TimelineGroup<T>;

export interface TimelineProjection<T = unknown> {
  mode: "timeline" | "legacy";
  rows: TimelineRow<T>[];
  entries: TimelineProjectedEntry<T>[];
  groups: TimelineGroup<T>[];
  outside: TimelineProjectedEntry<T>[];
}

export interface ResolvedTimelinePolicy {
  scope: string;
  positions: ReadonlyMap<string, "inside" | "outside" | "invalid">;
  disclosure: UIPlacementTimelineDisclosure;
  grouping: UIPlacementTimelineGrouping;
  style: UIPlacementTimelineStyle;
  valid: boolean;
}

const record = (value: unknown): Record<string, unknown> | undefined =>
  value !== null && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : undefined;
const nonEmptyString = (value: unknown): value is string => typeof value === "string" && value.length > 0;
const finiteNumber = (value: unknown): value is number => typeof value === "number" && Number.isFinite(value);

/** Resolve one already-effective scope. Missing scene leaves use conservative values; a present unknown leaf makes
 *  the whole policy unusable for moving entries. No baseline/override inheritance is repeated in the client. */
export function resolveTimelinePolicy(bucket: UIPlacementTimelineBucket | undefined): ResolvedTimelinePolicy | undefined {
  if (!bucket || typeof bucket.scope !== "string" || !bucket.scope) return undefined;
  let valid = true;
  let disclosure: UIPlacementTimelineDisclosure = "collapsed";
  let grouping: UIPlacementTimelineGrouping = "single";
  let style: UIPlacementTimelineStyle = "card";
  if (bucket.initial_disclosure !== undefined) {
    if (bucket.initial_disclosure === "collapsed" || bucket.initial_disclosure === "expanded") disclosure = bucket.initial_disclosure;
    else valid = false;
  }
  if (bucket.grouping !== undefined) {
    if (bucket.grouping === "adjacent" || bucket.grouping === "same_class" || bucket.grouping === "single") grouping = bucket.grouping;
    else valid = false;
  }
  if (bucket.style !== undefined) {
    if (bucket.style === "compact" || bucket.style === "card") style = bucket.style;
    else valid = false;
  }
  const positions = new Map<string, "inside" | "outside" | "invalid">();
  for (const entry of Array.isArray(bucket.entries) ? bucket.entries : []) {
    const value = record(entry);
    if (!value || !nonEmptyString(value.class_id)) continue;
    if (value.position === "inside" || value.position === "outside") positions.set(value.class_id, value.position);
    else positions.set(value.class_id, "invalid");
  }
  return { scope: bucket.scope, positions, disclosure, grouping, style, valid };
}

function validAnchor(value: unknown): boolean {
  const anchor = record(value);
  if (!anchor || !nonEmptyString(anchor.source_kind)) return false;
  const source = parseTimelineSourceKind(anchor.source_kind);
  if (typeof source !== "string") return false;
  for (const key of ["seq", "through_seq", "boundary_ordinal", "source_rank"]) {
    if (anchor[key] !== undefined && !finiteNumber(anchor[key])) return false;
  }
  for (const key of ["item_id", "event_id", "at"]) {
    if (anchor[key] !== undefined && !nonEmptyString(anchor[key])) return false;
  }
  // `at` and source_rank only break ties. A stable read-path locator is required before an entry may move.
  return finiteNumber(anchor.seq) || finiteNumber(anchor.through_seq) || finiteNumber(anchor.boundary_ordinal)
    || nonEmptyString(anchor.item_id) || nonEmptyString(anchor.event_id);
}

function metadataOf<T>(input: TimelineProjectionInput<T>): unknown {
  return input.meta ?? input.timeline ?? input.timeline_entry;
}

/** Validate the external wire boundary. Every absent, malformed, unknown or hard-locked record stays outside. */
export function assessTimelineEntry(meta: unknown, policy: ResolvedTimelinePolicy | undefined): TimelineAssessment {
  const raw = record(meta);
  if (!raw) return { disposition: "outside", reason: "missing_metadata" };
  if (!nonEmptyString(raw.id) || !nonEmptyString(raw.class_id) || !nonEmptyString(raw.eligibility) || raw.anchor === undefined) {
    return { disposition: "outside", reason: "incomplete_metadata" };
  }
  const classId = parseTimelineEntryClass(raw.class_id);
  if (typeof classId !== "string") return { disposition: "outside", reason: "unknown_class" };
  if (classId === "protected") return { disposition: "outside", reason: "protected_class", classId };
  if (classId === "unknown") return { disposition: "outside", reason: "unknown_class", classId };
  const eligibility = parseTimelineEligibility(raw.eligibility);
  if (typeof eligibility !== "string") return { disposition: "outside", reason: "unknown_eligibility", classId };
  if (eligibility === "locked_outside") return { disposition: "outside", reason: "locked_outside", classId };
  if (raw.lock_reason !== undefined) return { disposition: "outside", reason: "inconsistent_lock", classId };
  if (!validAnchor(raw.anchor)) return { disposition: "outside", reason: "incomplete_metadata", classId };
  if (!policy?.valid) return { disposition: "outside", reason: "invalid_policy", classId };
  const position = policy.positions.get(classId);
  if (!position) return { disposition: "outside", reason: "no_policy", classId };
  if (position === "invalid") return { disposition: "outside", reason: "invalid_policy", classId };
  if (position === "outside") return { disposition: "outside", reason: "position_outside", classId };
  return {
    disposition: "inside",
    reason: "movable",
    classId,
    meta: raw as unknown as TimelineEntryMeta,
  };
}

const inputKey = <T>(input: TimelineProjectionInput<T>, index: number): string =>
  input.key ?? input.id ?? `timeline-row-${index}`;

/** Deterministically merge already ordered rows. The server, not this module, decides whether source content is safe. */
export function projectTimeline<T>(
  inputs: readonly TimelineProjectionInput<T>[],
  bucket?: UIPlacementTimelineBucket,
): TimelineProjection<T> {
  const policy = resolveTimelinePolicy(bucket);
  const entries: TimelineProjectedEntry<T>[] = [];
  const groups: TimelineGroup<T>[] = [];
  const outside: TimelineProjectedEntry<T>[] = [];
  const rows: TimelineRow<T>[] = [];
  let current: TimelineGroup<T> | undefined;
  let breakAfter = false;

  const flush = () => {
    if (current) {
      groups.push(current);
      rows.push(current);
      current = undefined;
    }
  };

  inputs.forEach((input, index) => {
    const key = inputKey(input, index);
    if (!policy) {
      const entry: TimelineProjectedEntry<T> = {
        key, input, index, disposition: "legacy", reason: "legacy",
      };
      entries.push(entry);
      rows.push({ kind: "entry", entry });
      return;
    }
    if (input.breakBefore || breakAfter) flush();
    breakAfter = Boolean(input.breakAfter);
    const assessment = input.boundary
      ? { disposition: "outside" as const, reason: "boundary" as const }
      : assessTimelineEntry(metadataOf(input), policy);
    const entry: TimelineProjectedEntry<T> = { key, input, index, ...assessment };
    entries.push(entry);
    if (entry.disposition !== "inside") {
      flush();
      outside.push(entry);
      rows.push({ kind: "entry", entry });
      if (breakAfter) flush();
      return;
    }
    const joins = current && policy.grouping === "adjacent"
      || current && policy.grouping === "same_class" && current.classId === entry.classId;
    if (!joins) {
      flush();
      current = {
        kind: "group", key: `timeline-group-${index}-${key}`, entries: [], classId: entry.classId,
        disclosure: policy.disclosure, grouping: policy.grouping, style: policy.style,
      };
    }
    current!.entries.push(entry);
    if (policy.grouping === "single" || input.breakAfter) flush();
  });
  flush();
  return { mode: policy ? "timeline" : "legacy", rows, entries, groups, outside };
}

export interface TrayTaskCard {
  todo_id?: string;
  receipt_id?: string;
  report_id?: string;
  state?: string;
  [key: string]: unknown;
}

export interface TrayEvidence {
  id: string;
  kind?: string;
  at?: string;
  title?: string;
  text?: string;
  summary?: string;
  body?: unknown;
  meta?: unknown;
  timeline?: unknown;
  [key: string]: unknown;
}

export interface TrayTimelineSummary<TCard extends TrayTaskCard = TrayTaskCard, TEvidence extends TrayEvidence = TrayEvidence> {
  key: string;
  itemId: string;
  todoId?: string;
  kind: "receipt" | "report";
  at?: string;
  title?: string;
  summary?: string;
  evidence?: TEvidence;
  card: TCard;
  /** The original tray entry is untouched; these fields only locate its existing receipt/report. */
  locator: { item_id: string; todo_id?: string; at?: string };
  disposition: TimelineAssessment["disposition"];
  reason: TimelineSafetyReason;
  classId?: TimelineEntryClass;
  meta?: TimelineEntryMeta;
  groupKey?: string;
}

export interface TrayProjectionOptions {
  policy?: UIPlacementTimelineBucket;
  metadata?: readonly TimelineEntryMeta[];
  /** Feed item ids already drawn as ordinary timeline rows. */
  excludeItemIds?: ReadonlySet<string>;
}

function evidenceText(evidence: TrayEvidence | undefined, key: "title" | "summary"): string | undefined {
  if (!evidence) return undefined;
  const direct = evidence[key];
  if (nonEmptyString(direct)) return direct;
  if (key === "summary" && nonEmptyString(evidence.text)) return evidence.text;
  const body = record(evidence.body);
  const value = body?.[key] ?? (key === "summary" ? body?.text : body?.subject);
  return nonEmptyString(value) ? value : undefined;
}

/** Project locatable native summaries for receipt/report rows already owned by the task tray. This never removes or
 *  mutates the tray card and never invents missing safety evidence: an absent item/meta stays outside. */
export function projectTrayTimelineSummaries<TCard extends TrayTaskCard, TEvidence extends TrayEvidence>(
  cards: readonly TCard[],
  evidence: readonly TEvidence[],
  options: TrayProjectionOptions | UIPlacementTimelineBucket = {},
): TrayTimelineSummary<TCard, TEvidence>[] {
  const opts: TrayProjectionOptions = "scope" in options && typeof options.scope === "string"
    ? { policy: options as UIPlacementTimelineBucket }
    : options as TrayProjectionOptions;
  const byID = new Map(evidence.map((item) => [item.id, item]));
  const metadataByItem = new Map<string, unknown>();
  for (const meta of opts.metadata ?? []) {
    const anchor = record(meta?.anchor);
    if (nonEmptyString(anchor?.item_id) && !metadataByItem.has(anchor.item_id)) metadataByItem.set(anchor.item_id, meta);
  }
  const seen = new Set<string>();
  const summaries: TrayTimelineSummary<TCard, TEvidence>[] = [];
  const inputs: TimelineProjectionInput<TEvidence>[] = [];
  for (const card of cards) {
    for (const [kind, itemId] of [["receipt", card.receipt_id], ["report", card.report_id]] as const) {
      if (!nonEmptyString(itemId) || seen.has(itemId) || opts.excludeItemIds?.has(itemId)) continue;
      seen.add(itemId);
      const item = byID.get(itemId);
      const meta = metadataByItem.get(itemId) ?? item?.meta ?? item?.timeline;
      const key = `tray-${itemId}`;
      inputs.push({ key, id: itemId, meta, data: item });
      summaries.push({
        key, itemId, todoId: nonEmptyString(card.todo_id) ? card.todo_id : undefined,
        kind, at: nonEmptyString(item?.at) ? item.at : undefined,
        title: evidenceText(item, "title"), summary: evidenceText(item, "summary"), evidence: item, card,
        locator: { item_id: itemId, ...(nonEmptyString(card.todo_id) ? { todo_id: card.todo_id } : {}) },
        disposition: "outside", reason: "missing_metadata",
      });
    }
  }
  const projected = projectTimeline(inputs, opts.policy);
  const byKey = new Map(projected.entries.map((entry) => [entry.key, entry]));
  const groupByEntry = new Map<string, string>();
  for (const group of projected.groups) for (const entry of group.entries) groupByEntry.set(entry.key, group.key);
  return summaries.map((summary) => {
    const entry = byKey.get(summary.key);
    return {
      ...summary,
      disposition: entry?.disposition ?? "outside",
      reason: entry?.reason ?? "missing_metadata",
      classId: entry?.classId,
      meta: entry?.meta,
      groupKey: groupByEntry.get(summary.key),
    };
  });
}
