// Pure view-model helpers for the Direction OKR & Effect Attribution board (#39544).
// Keeps four numeric dimensions strictly distinct:
// 1. Cycle target completion (`progress_ratio`) & actual optimization rate (`change_rate`)
// 2. Selected time-window delta (24h / 7d / 30d / all)
// 3. Trend chart bucket points
// 4. Individual event deltas
// Also derives independent business, data-freshness, and collection status states for Scenario D.
import type {
  OkrAttributionEntry,
  OkrAttributionState,
  OkrControls,
  OkrEvidence,
  OkrMetricBoard,
  OkrMetricDirection,
  OkrMetricSpec,
  OkrSeriesState,
} from "../api";

export type OkrTimeWindow = "24h" | "7d" | "30d" | "all";

export const OKR_TIME_WINDOWS: readonly OkrTimeWindow[] = ["24h", "7d", "30d", "all"];

export interface OkrTrendPoint {
  id: string;
  index: number;
  label: string;
  value: number;
  /** Single-event delta from the previous settled observation (0 for the baseline origin point). */
  eventDelta: number;
  state: OkrAttributionState | "baseline";
  sourceRefs: readonly string[];
  occurredAt?: string;
  revertsEntryId?: string;
  /** True when a definition migration happened immediately after this point (splits polyline cleanly). */
  migrationAfter?: boolean;
}

export interface OkrWindowDeltaSummary {
  window: OkrTimeWindow;
  delta: number;
  eventCount: number;
  hasTimestamps: boolean;
}

export type OkrBusinessHealth = "not_configured" | "within" | "exceeded" | "unknown";
export type OkrDataFreshness = "fresh" | "stale" | "missing" | "untrusted" | "provisional" | "definition_changed";
export type OkrCollectionHealth = "active" | "unauthorized" | "offline" | "unconfigured";

export interface OkrThreeAxisStatus {
  business: OkrBusinessHealth;
  budgetExcess: number | null;
  freshness: OkrDataFreshness;
  collection: OkrCollectionHealth;
  lastMeasuredAt?: string;
  staleAgeMs?: number;
}

/** Picks the primary comparable series for a metric board, falling back to the first series. */
export function selectPrimarySeries(metricBoard: OkrMetricBoard): OkrSeriesState | null {
  if (!metricBoard.series.length) return null;
  if (metricBoard.primary_series_id) {
    const exact = metricBoard.series.find((s) => s.series.id === metricBoard.primary_series_id);
    if (exact) return exact;
  }
  const primary = metricBoard.series.find((s) => s.series.role === "primary");
  return primary ?? metricBoard.series[0] ?? null;
}

/** Formats a numeric metric value cleanly with its unit (handles %, ms, MB, LOC, ratios). */
export function formatOkrValue(value: number, unit?: string): string {
  if (!Number.isFinite(value)) return "—";
  const abs = Math.abs(value);
  const maxFrac = abs >= 100 || Number.isInteger(value) ? 0 : abs >= 10 ? 1 : 2;
  const formatted = new Intl.NumberFormat(undefined, {
    maximumFractionDigits: maxFrac,
  }).format(value);
  if (!unit) return formatted;
  if (unit === "%") return `${formatted}%`;
  return `${formatted} ${unit}`;
}

/** Formats a signed delta with explicit + / − sign (Unicode minus for crisp typography). */
export function formatOkrDelta(delta: number, unit?: string): string {
  if (!Number.isFinite(delta)) return "—";
  if (Object.is(delta, -0) || Math.abs(delta) < 1e-9) {
    return unit === "%" ? "0%" : unit ? `0 ${unit}` : "0";
  }
  const sign = delta > 0 ? "+" : "−";
  const abs = Math.abs(delta);
  const maxFrac = abs >= 100 || Number.isInteger(abs) ? 0 : abs >= 10 ? 1 : 2;
  const formatted = new Intl.NumberFormat(undefined, {
    maximumFractionDigits: maxFrac,
  }).format(abs);
  if (!unit) return `${sign}${formatted}`;
  if (unit === "%") return `${sign}${formatted}%`;
  return `${sign}${formatted} ${unit}`;
}

/** Formats a ratio (0..1+) as a whole percentage (e.g., 0.87 -> "87%"). */
export function formatOkrPercent(ratio: number | undefined, decimals = 0): string {
  if (ratio === undefined || !Number.isFinite(ratio)) return "—";
  const pct = ratio * 100;
  return `${pct.toFixed(decimals)}%`;
}

/** Formats actual optimization change_rate with explicit sign (e.g. -0.39 -> "−39.0%"). */
export function formatOkrChangeRate(changeRate: number | undefined): string {
  if (changeRate === undefined || !Number.isFinite(changeRate)) return "—";
  const pct = changeRate * 100;
  if (Math.abs(pct) < 0.05) return "0%";
  const sign = pct > 0 ? "+" : "−";
  return `${sign}${Math.abs(pct).toFixed(1)}%`;
}

/** Returns true when a delta moves in the metric's improvement direction. */
export function isDeltaImprovement(delta: number, direction: OkrMetricDirection): boolean {
  if (Math.abs(delta) < 1e-9) return false;
  return direction === "lower_is_better" ? delta < 0 : delta > 0;
}

/** Returns true when a delta moves opposite the metric's improvement direction (regression). */
export function isDeltaRegression(delta: number, direction: OkrMetricDirection): boolean {
  if (Math.abs(delta) < 1e-9) return false;
  return direction === "lower_is_better" ? delta > 0 : delta < 0;
}

/** Computes remaining distance to target (0 when already achieved or exceeded). */
export function remainingToTarget(metric: OkrMetricSpec, current: number): number | null {
  if (metric.target === undefined || !Number.isFinite(metric.target) || !Number.isFinite(current)) return null;
  if (metric.direction === "lower_is_better") {
    return Math.max(0, current - metric.target);
  }
  return Math.max(0, metric.target - current);
}

/** Computes visual clamp [0, 100] for the progress bar without mutating the authoritative progress_ratio. */
export function progressBarPercent(progressRatio: number | undefined): number {
  if (progressRatio === undefined || !Number.isFinite(progressRatio)) return 0;
  return Math.max(0, Math.min(100, progressRatio * 100));
}

/**
 * Reconstructs ordered trend bucket points from baseline + settled attribution entries.
 * Each point preserves its bucket value AND its single-event delta separately.
 */
export function buildTrendPoints(
  seriesState: OkrSeriesState,
  evidence: readonly OkrEvidence[] = [],
): OkrTrendPoint[] {
  const entries = seriesState.recent_entries ?? [];
  const timeByChangeId = new Map<string, string>();
  for (const item of evidence) {
    if (item.change?.id && item.occurred_at) {
      timeByChangeId.set(item.change.id, item.occurred_at);
    }
  }

  // Reconstruct starting anchor for the visible sequence:
  // If recent_entries covers the full cycle, anchor == baseline; if truncated to recent N entries,
  // back-calculate from current minus sum of recent deltas so the last point always equals current.
  const entriesSum = entries.reduce((acc, e) => acc + e.delta, 0);
  const startValue = entries.length > 0 ? seriesState.current - entriesSum : seriesState.baseline;
  const migrationFromId = seriesState.migration?.from_obs_id;

  const points: OkrTrendPoint[] = [
    {
      id: seriesState.baseline_observation_id || "baseline",
      index: 0,
      label: "B0",
      value: startValue,
      eventDelta: 0,
      state: "baseline",
      sourceRefs: [],
      migrationAfter: Boolean(migrationFromId && migrationFromId === seriesState.baseline_observation_id),
    },
  ];

  let running = startValue;
  entries.forEach((entry, idx) => {
    running += entry.delta;
    const occurredAt = (entry.change_ids ?? [])
      .map((cid) => timeByChangeId.get(cid))
      .find((ts): ts is string => Boolean(ts));
    points.push({
      id: entry.to_obs_id || entry.id,
      index: idx + 1,
      label: `#${idx + 1}`,
      value: running,
      eventDelta: entry.delta,
      state: entry.state,
      sourceRefs: entry.source_refs ?? [],
      occurredAt,
      revertsEntryId: entry.reverts_entry_id,
      migrationAfter: Boolean(migrationFromId && migrationFromId === entry.to_obs_id),
    });
  });

  // When there is a settled current measurement but no interval entries yet, emit the current point.
  if (entries.length === 0 && seriesState.current_observation_id && seriesState.current_observation_id !== seriesState.baseline_observation_id) {
    points.push({
      id: seriesState.current_observation_id,
      index: 1,
      label: "#1",
      value: seriesState.current,
      eventDelta: seriesState.net_change,
      state: "unverified",
      sourceRefs: [],
      occurredAt: seriesState.updated_at,
    });
  }

  return points;
}

const WINDOW_MS: Record<Exclude<OkrTimeWindow, "all">, number> = {
  "24h": 24 * 60 * 60 * 1000,
  "7d": 7 * 24 * 60 * 60 * 1000,
  "30d": 30 * 24 * 60 * 60 * 1000,
};

/**
 * Filters trend points for the selected time window (`24h` / `7d` / `30d` / `all`) and computes
 * the window-specific net delta (kept strictly distinct from cycle-to-date net_change).
 */
export function filterTrendWindow(
  points: readonly OkrTrendPoint[],
  window: OkrTimeWindow,
  nowMs: number,
): { points: OkrTrendPoint[]; summary: OkrWindowDeltaSummary } {
  if (points.length === 0) {
    return {
      points: [],
      summary: { window, delta: 0, eventCount: 0, hasTimestamps: false },
    };
  }
  const eventPoints = points.slice(1);
  if (window === "all") {
    const delta = eventPoints.reduce((acc, p) => acc + p.eventDelta, 0);
    return {
      points: [...points],
      summary: {
        window,
        delta,
        eventCount: eventPoints.length,
        hasTimestamps: eventPoints.some((p) => Boolean(p.occurredAt)),
      },
    };
  }

  const cutoff = nowMs - WINDOW_MS[window];
  const timedEvents = eventPoints.filter((p) => p.occurredAt && Number.isFinite(Date.parse(p.occurredAt)));
  if (timedEvents.length > 0) {
    const inWindow = eventPoints.filter((p) => {
      if (!p.occurredAt) return false;
      const ts = Date.parse(p.occurredAt);
      return Number.isFinite(ts) && ts >= cutoff;
    });
    const firstInWindowIdx = inWindow.length > 0 ? points.indexOf(inWindow[0]!) : -1;
    const anchor = firstInWindowIdx > 0 ? points[firstInWindowIdx - 1]! : points[points.length - 1]!;
    const slice = inWindow.length > 0 ? [anchor, ...inWindow] : [anchor];
    const delta = inWindow.reduce((acc, p) => acc + p.eventDelta, 0);
    return {
      points: slice,
      summary: { window, delta, eventCount: inWindow.length, hasTimestamps: true },
    };
  }

  // Fallback when observations are ordered by mainline_order without per-change timestamps:
  // slice tail buckets proportionally so switching windows still provides meaningful recent inspection.
  const keepCount = window === "24h" ? 2 : window === "7d" ? 5 : 10;
  const tailEvents = eventPoints.slice(-keepCount);
  const firstIdx = tailEvents.length > 0 ? points.indexOf(tailEvents[0]!) : -1;
  const anchor = firstIdx > 0 ? points[firstIdx - 1]! : points[0]!;
  const slice = tailEvents.length > 0 ? [anchor, ...tailEvents] : [points[0]!];
  const delta = tailEvents.reduce((acc, p) => acc + p.eventDelta, 0);
  return {
    points: slice,
    summary: { window, delta, eventCount: tailEvents.length, hasTimestamps: false },
  };
}

/**
 * Derives Scenario D's three strictly independent status axes:
 * - Business status (within/exceeded budget, independent of staleness/collection)
 * - Data freshness status (fresh/stale/missing/untrusted/provisional/definition_changed)
 * - Collection health status (active/unauthorized/offline/unconfigured)
 */
export function deriveThreeAxisStatus(
  metric: OkrMetricSpec,
  seriesState: OkrSeriesState | null,
  controls: OkrControls,
  nowMs: number,
): OkrThreeAxisStatus {
  if (!seriesState) {
    return {
      business: metric.budget_limit !== undefined ? "unknown" : "not_configured",
      budgetExcess: null,
      freshness: "missing",
      collection: controls.collection_authorized ? "unconfigured" : "unauthorized",
    };
  }

  const business: OkrBusinessHealth = seriesState.budget_status;
  let budgetExcess: number | null = null;
  if (business === "exceeded" && metric.budget_limit !== undefined) {
    budgetExcess = Math.max(0, seriesState.current - metric.budget_limit);
  }

  const updatedMs = seriesState.updated_at ? Date.parse(seriesState.updated_at) : NaN;
  const cadenceNs = seriesState.series.expected_cadence ?? 0;
  const cadenceMs = cadenceNs > 0 ? cadenceNs / 1_000_000 : 0;
  const ageMs = Number.isFinite(updatedMs) ? Math.max(0, nowMs - updatedMs) : undefined;
  const isOverdue = cadenceMs > 0 && ageMs !== undefined && ageMs > cadenceMs * 2;

  let freshness: OkrDataFreshness;
  if (seriesState.measurement_trust === "definition_changed" || seriesState.migration) {
    freshness = "definition_changed";
  } else if (seriesState.measurement_trust === "missing") {
    freshness = "missing";
  } else if (seriesState.measurement_trust === "untrusted") {
    freshness = "untrusted";
  } else if (isOverdue) {
    freshness = "stale";
  } else if (seriesState.measurement_trust === "provisional") {
    freshness = "provisional";
  } else {
    freshness = "fresh";
  }

  let collection: OkrCollectionHealth;
  if (!controls.collection_authorized) {
    collection = "unauthorized";
  } else if (isOverdue) {
    collection = "offline";
  } else if (seriesState.measurement_trust === "missing" && cadenceMs === 0) {
    collection = "unconfigured";
  } else {
    collection = "active";
  }

  return {
    business,
    budgetExcess,
    freshness,
    collection,
    lastMeasuredAt: seriesState.updated_at || undefined,
    staleAgeMs: isOverdue ? ageMs : undefined,
  };
}

/** Computes half-width of the metric's configured noise band around a reference value. */
export function noiseBandHalfWidth(metric: OkrMetricSpec, referenceValue: number): number | null {
  const policy = metric.noise_policy;
  if (!policy) return null;
  const abs = policy.absolute_threshold && policy.absolute_threshold > 0 ? policy.absolute_threshold : 0;
  const rel =
    policy.relative_threshold && policy.relative_threshold > 0
      ? Math.abs(referenceValue) * policy.relative_threshold
      : 0;
  const half = Math.max(abs, rel);
  return half > 0 ? half : null;
}

/** Summarizes three-state attribution proportions for visual stacked segments. */
export function attributionShares(rec: Pick<OkrSeriesState, "verified_self" | "verified_external" | "unverified">): {
  selfPct: number;
  externalPct: number;
  unverifiedPct: number;
  hasAny: boolean;
} {
  const selfAbs = Math.abs(rec.verified_self);
  const extAbs = Math.abs(rec.verified_external);
  const unvAbs = Math.abs(rec.unverified);
  const total = selfAbs + extAbs + unvAbs;
  if (total < 1e-9) {
    return { selfPct: 0, externalPct: 0, unverifiedPct: 0, hasAny: false };
  }
  return {
    selfPct: (selfAbs / total) * 100,
    externalPct: (extAbs / total) * 100,
    unverifiedPct: (unvAbs / total) * 100,
    hasAny: true,
  };
}

/** Collects milestones from evidence records in reverse chronological order. */
export function extractMilestones(evidence: readonly OkrEvidence[] | undefined): OkrEvidence[] {
  if (!evidence?.length) return [];
  return evidence
    .filter((e) => e.kind === "milestone")
    .slice()
    .sort((a, b) => (b.occurred_at ?? "").localeCompare(a.occurred_at ?? ""));
}

/** Resolves a human-friendly short reference label from an attribution entry. */
export function entrySummaryRefs(entry: OkrAttributionEntry): string {
  if (entry.source_refs?.length) return entry.source_refs.join(" · ");
  if (entry.change_ids?.length) return entry.change_ids.join(" · ");
  return `${entry.from_obs_id} → ${entry.to_obs_id}`;
}
