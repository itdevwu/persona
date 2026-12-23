// Pure SVG trend line/area chart for the Direction OKR & Attribution board (#39544).
// Renders:
// - Segmented polyline & soft area fill (breaks cleanly across definition migrations)
// - Optional dashed target line + optional warning budget ceiling line (Scenarios B & D)
// - Optional translucent performance noise band (Scenario B)
// - Interactive 3-state attribution event markers showing bucket value & single-event delta separately
// Uses zero third-party chart libraries and only Persona semantic CSS tokens.
import { useMemo, useState } from "react";
import { t } from "../../../i18n";
import { Icon } from "../../../ui/icons";
import type { OkrMetricSpec } from "../api";
import {
  formatOkrDelta,
  formatOkrValue,
  isDeltaImprovement,
  isDeltaRegression,
  noiseBandHalfWidth,
  type OkrTrendPoint,
} from "./okr-model";

export interface OkrTrendChartProps {
  metric: OkrMetricSpec;
  points: readonly OkrTrendPoint[];
  stale?: boolean;
  hasMigration?: boolean;
}

const VIEW_W = 760;
const VIEW_H = 196;
const PAD_L = 58;
const PAD_R = 22;
const PAD_T = 22;
const PAD_B = 28;
const PLOT_W = VIEW_W - PAD_L - PAD_R;
const PLOT_H = VIEW_H - PAD_T - PAD_B;

function attributionLabel(state: OkrTrendPoint["state"]): string {
  switch (state) {
    case "verified_self":
      return t("task-workspace.okr_attr_self");
    case "verified_external":
      return t("task-workspace.okr_attr_external");
    case "unverified":
      return t("task-workspace.okr_attr_unverified");
    default:
      return t("task-workspace.okr_point_baseline");
  }
}

export function OkrTrendChart({
  metric,
  points,
  stale = false,
  hasMigration = false,
}: OkrTrendChartProps) {
  const [activeId, setActiveId] = useState<string | null>(null);

  const geometry = useMemo(() => {
    if (points.length === 0) return null;

    const referenceAnchor = points.length >= 2 ? points[points.length - 2]!.value : points[0]!.value;
    const noiseHalf = noiseBandHalfWidth(metric, referenceAnchor);

    const allVals: number[] = points.map((p) => p.value);
    if (metric.target !== undefined && Number.isFinite(metric.target)) allVals.push(metric.target);
    if (metric.budget_limit !== undefined && Number.isFinite(metric.budget_limit)) allVals.push(metric.budget_limit);
    if (noiseHalf !== null) {
      allVals.push(referenceAnchor - noiseHalf, referenceAnchor + noiseHalf);
    }

    let minVal = Math.min(...allVals);
    let maxVal = Math.max(...allVals);
    if (Math.abs(maxVal - minVal) < 1e-6) {
      const pad = Math.max(1, Math.abs(minVal) * 0.15);
      minVal -= pad;
      maxVal += pad;
    } else {
      const margin = (maxVal - minVal) * 0.12;
      minVal -= margin;
      maxVal += margin;
    }

    const toX = (idx: number) =>
      points.length <= 1 ? PAD_L + PLOT_W / 2 : PAD_L + (idx / (points.length - 1)) * PLOT_W;
    const toY = (v: number) => PAD_T + ((maxVal - v) / (maxVal - minVal)) * PLOT_H;

    const coords = points.map((p, idx) => ({
      point: p,
      x: toX(idx),
      y: toY(p.value),
    }));

    // Split into contiguous polyline/area segments whenever a definition migration boundary occurs
    // so incompatible definitions are never falsely connected by a continuous trend line.
    const segments: (typeof coords)[] = [];
    let currentSeg: typeof coords = [];
    for (const c of coords) {
      currentSeg.push(c);
      if (c.point.migrationAfter) {
        segments.push(currentSeg);
        currentSeg = [];
      }
    }
    if (currentSeg.length > 0) segments.push(currentSeg);

    const migrationXList = coords
      .filter((c) => c.point.migrationAfter)
      .map((c, idx) => {
        const next = coords[coords.indexOf(c) + 1];
        return {
          key: `mig-${idx}`,
          x: next ? (c.x + next.x) / 2 : Math.min(PAD_L + PLOT_W, c.x + 14),
        };
      });

    const targetY =
      metric.target !== undefined && Number.isFinite(metric.target) ? toY(metric.target) : null;
    const budgetY =
      metric.budget_limit !== undefined && Number.isFinite(metric.budget_limit)
        ? toY(metric.budget_limit)
        : null;

    const noiseBand =
      noiseHalf !== null
        ? {
            top: toY(referenceAnchor + noiseHalf),
            bottom: toY(referenceAnchor - noiseHalf),
            halfWidth: noiseHalf,
          }
        : null;

    const yTicks = [maxVal, (maxVal + minVal) / 2, minVal].map((v, idx) => ({
      key: `y-${idx}`,
      value: v,
      y: toY(v),
    }));

    return {
      coords,
      segments,
      migrationXList,
      targetY,
      budgetY,
      noiseBand,
      yTicks,
      baselineY: PAD_T + PLOT_H,
    };
  }, [metric, points]);

  const activePoint = useMemo(() => {
    if (!points.length) return null;
    if (activeId) {
      const found = points.find((p) => p.id === activeId);
      if (found) return found;
    }
    return points[points.length - 1] ?? null;
  }, [points, activeId]);

  if (!geometry) {
    return (
      <div className="tw-okr-chart-empty" data-testid="tw-okr-chart-empty">
        <span className="text-submeta text-ink-3">{t("task-workspace.okr_chart_empty")}</span>
      </div>
    );
  }

  return (
    <div className="tw-okr-chart-wrap" data-testid="tw-okr-trend-chart" data-stale={stale ? "true" : "false"}>
      <svg
        className="tw-okr-chart-svg"
        viewBox={`0 0 ${VIEW_W} ${VIEW_H}`}
        role="img"
        aria-label={t("task-workspace.okr_chart_aria", { metric: metric.title })}
      >
        {/* Subtle horizontal gridlines & Y-axis ticks */}
        {geometry.yTicks.map((tick) => (
          <g key={tick.key}>
            <line
              x1={PAD_L}
              x2={VIEW_W - PAD_R}
              y1={tick.y}
              y2={tick.y}
              className="tw-okr-chart-grid"
            />
            <text
              x={PAD_L - 8}
              y={tick.y}
              dy="0.35em"
              textAnchor="end"
              className="tw-okr-chart-axis"
            >
              {formatOkrValue(tick.value, metric.unit === "%" ? "%" : undefined)}
            </text>
          </g>
        ))}

        {/* Performance noise band (Scenario B) */}
        {geometry.noiseBand && (
          <rect
            data-testid="tw-okr-noise-band"
            x={PAD_L}
            y={Math.min(geometry.noiseBand.top, geometry.noiseBand.bottom)}
            width={PLOT_W}
            height={Math.max(2, Math.abs(geometry.noiseBand.bottom - geometry.noiseBand.top))}
            className="tw-okr-chart-noise-band"
          />
        )}

        {/* Budget ceiling dashed line (Scenarios B & D) */}
        {geometry.budgetY !== null && metric.budget_limit !== undefined && (() => {
          const lastCoord = geometry.coords[geometry.coords.length - 1];
          const nearLastDot = lastCoord && Math.abs(lastCoord.y - geometry.budgetY) < 20;
          const labelY = nearLastDot
            ? Math.min(geometry.baselineY - 4, geometry.budgetY + 14)
            : Math.max(PAD_T + 10, geometry.budgetY - 5);
          return (
            <g data-testid="tw-okr-budget-line">
              <line
                x1={PAD_L}
                x2={VIEW_W - PAD_R}
                y1={geometry.budgetY}
                y2={geometry.budgetY}
                className="tw-okr-chart-budget-line"
              />
              <text
                x={VIEW_W - PAD_R - 8}
                y={labelY}
                textAnchor="end"
                className="tw-okr-chart-budget-label"
              >
                {t("task-workspace.okr_chart_budget", {
                  value: formatOkrValue(metric.budget_limit, metric.unit),
                })}
              </text>
            </g>
          );
        })()}

        {/* Target dashed line */}
        {geometry.targetY !== null && metric.target !== undefined && (
          <g data-testid="tw-okr-target-line">
            <line
              x1={PAD_L}
              x2={VIEW_W - PAD_R}
              y1={geometry.targetY}
              y2={geometry.targetY}
              className="tw-okr-chart-target-line"
            />
            <text
              x={PAD_L + 4}
              y={Math.max(PAD_T + 8, geometry.targetY - 4)}
              textAnchor="start"
              className="tw-okr-chart-target-label"
            >
              {t("task-workspace.okr_chart_target", {
                value: formatOkrValue(metric.target, metric.unit),
              })}
            </text>
          </g>
        )}

        {/* Definition migration vertical split lines (Scenario C) */}
        {geometry.migrationXList.map((mig) => (
          <line
            key={mig.key}
            data-testid="tw-okr-migration-line"
            x1={mig.x}
            x2={mig.x}
            y1={PAD_T}
            y2={geometry.baselineY}
            className="tw-okr-chart-migration-line"
          />
        ))}

        {/* Area fills & polylines per contiguous definition segment */}
        {geometry.segments.map((seg, idx) => {
          if (seg.length < 2) return null;
          const linePath = seg
            .map((c, i) => `${i === 0 ? "M" : "L"}${c.x.toFixed(1)},${c.y.toFixed(1)}`)
            .join(" ");
          const first = seg[0]!;
          const last = seg[seg.length - 1]!;
          const areaPath = `${linePath} L${last.x.toFixed(1)},${geometry.baselineY.toFixed(1)} L${first.x.toFixed(1)},${geometry.baselineY.toFixed(1)} Z`;
          return (
            <g key={`seg-${idx}`}>
              <path d={areaPath} className="tw-okr-chart-area" />
              <path d={linePath} className="tw-okr-chart-line" />
            </g>
          );
        })}

        {/* Interactive observation points */}
        {geometry.coords.map(({ point, x, y }) => {
          const isSelected = activePoint?.id === point.id;
          return (
            <g key={point.id}>
              <circle
                cx={x}
                cy={y}
                r={isSelected ? 5.5 : 3.8}
                className="tw-okr-chart-dot"
                data-state={point.state}
                data-selected={isSelected ? "true" : "false"}
                tabIndex={0}
                role="button"
                aria-label={t("task-workspace.okr_chart_point_aria", {
                  label: point.label,
                  value: formatOkrValue(point.value, metric.unit),
                  delta: formatOkrDelta(point.eventDelta, metric.unit),
                })}
                onMouseEnter={() => setActiveId(point.id)}
                onFocus={() => setActiveId(point.id)}
                onClick={() => setActiveId(point.id)}
                onKeyDown={(e) => {
                  if (e.key === "Enter" || e.key === " ") {
                    e.preventDefault();
                    setActiveId(point.id);
                  }
                }}
              />
              {/* X-axis tick labels for first, last, and selected point */}
              {(point.index === 0 ||
                point.index === points.length - 1 ||
                isSelected) && (
                <text
                  x={x}
                  y={VIEW_H - 6}
                  textAnchor={
                    point.index === 0
                      ? "start"
                      : point.index === points.length - 1
                        ? "end"
                        : "middle"
                  }
                  className="tw-okr-chart-axis"
                >
                  {point.label}
                </text>
              )}
            </g>
          );
        })}
      </svg>

      {/* Legend + interactive selected-point detail bar (Bucket value vs Single-event delta) */}
      <div className="tw-okr-chart-footer">
        <div className="tw-okr-chart-legend" aria-hidden="true">
          <span className="tw-okr-legend-item" data-state="verified_self">
            <span className="tw-okr-legend-dot" />
            {t("task-workspace.okr_attr_self")}
          </span>
          <span className="tw-okr-legend-item" data-state="verified_external">
            <span className="tw-okr-legend-dot" />
            {t("task-workspace.okr_attr_external")}
          </span>
          <span className="tw-okr-legend-item" data-state="unverified">
            <span className="tw-okr-legend-dot" />
            {t("task-workspace.okr_attr_unverified")}
          </span>
          {geometry.noiseBand && (
            <span className="tw-okr-legend-item" data-state="noise">
              <span className="tw-okr-legend-swatch" />
              {t("task-workspace.okr_legend_noise_band")}
            </span>
          )}
          {hasMigration && (
            <span className="tw-okr-legend-item" data-state="migration">
              <Icon name="warning" size={11} className="shrink-0 text-attention" />
              {t("task-workspace.okr_legend_migration")}
            </span>
          )}
        </div>

        {activePoint && (
          <div className="tw-okr-point-detail" data-testid="tw-okr-point-detail">
            <span className="tw-okr-point-tag" data-state={activePoint.state}>
              {attributionLabel(activePoint.state)}
            </span>
            <span className="text-submeta text-ink tabular-nums">
              {t("task-workspace.okr_point_bucket_value", {
                value: formatOkrValue(activePoint.value, metric.unit),
              })}
            </span>
            {activePoint.state !== "baseline" && (
              <span
                className="tw-okr-point-delta tabular-nums"
                data-tone={
                  isDeltaImprovement(activePoint.eventDelta, metric.direction)
                    ? "good"
                    : isDeltaRegression(activePoint.eventDelta, metric.direction)
                      ? "bad"
                      : "neutral"
                }
              >
                {t("task-workspace.okr_point_event_delta", {
                  delta: formatOkrDelta(activePoint.eventDelta, metric.unit),
                })}
              </span>
            )}
            {activePoint.sourceRefs.length > 0 && (
              <span className="truncate text-submeta text-ink-3">
                {activePoint.sourceRefs.join(" · ")}
              </span>
            )}
          </div>
        )}
      </div>
    </div>
  );
}
