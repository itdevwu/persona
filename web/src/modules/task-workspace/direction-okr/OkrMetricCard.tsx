// Primary key-result card rendering all four scenarios (A: refactoring/slimming, B: P95 & noise band,
// C: ratio scope & definition migration + collaboration, D: independent business/freshness/collection
// alerts) with strict separation of the four numeric dimensions and three-state attribution ledger.
import { useMemo } from "react";
import { t } from "../../../i18n";
import { Button } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { When } from "../../../ui/When";
import type {
  OkrControls,
  OkrEvidence,
  OkrMetricBoard,
} from "../api";
import {
  attributionShares,
  buildTrendPoints,
  deriveThreeAxisStatus,
  filterTrendWindow,
  formatOkrChangeRate,
  formatOkrDelta,
  formatOkrPercent,
  formatOkrValue,
  isDeltaImprovement,
  isDeltaRegression,
  OKR_TIME_WINDOWS,
  progressBarPercent,
  remainingToTarget,
  selectPrimarySeries,
  type OkrTimeWindow,
} from "./okr-model";
import { OkrTrendChart } from "./OkrTrendChart";

export interface OkrMetricCardProps {
  metricBoard: OkrMetricBoard;
  controls: OkrControls;
  evidence: readonly OkrEvidence[];
  timeWindow: OkrTimeWindow;
  onSelectWindow: (next: OkrTimeWindow) => void;
  onRefresh?: () => void;
  nowMs: number;
}

export function OkrMetricCard({
  metricBoard,
  controls,
  evidence,
  timeWindow,
  onSelectWindow,
  onRefresh,
  nowMs,
}: OkrMetricCardProps) {
  const { metric } = metricBoard;
  const seriesState = useMemo(() => selectPrimarySeries(metricBoard), [metricBoard]);
  const threeAxis = useMemo(
    () => deriveThreeAxisStatus(metric, seriesState, controls, nowMs),
    [metric, seriesState, controls, nowMs],
  );

  const allPoints = useMemo(
    () => (seriesState ? buildTrendPoints(seriesState, evidence) : []),
    [seriesState, evidence],
  );
  const windowed = useMemo(
    () => filterTrendWindow(allPoints, timeWindow, nowMs),
    [allPoints, timeWindow, nowMs],
  );

  const shares = useMemo(
    () =>
      seriesState
        ? attributionShares(seriesState)
        : { selfPct: 0, externalPct: 0, unverifiedPct: 0, hasAny: false },
    [seriesState],
  );

  const remaining = seriesState ? remainingToTarget(metric, seriesState.current) : null;
  const barPct = progressBarPercent(seriesState?.progress_ratio);
  const isStaleOrOffline =
    threeAxis.freshness === "stale" ||
    threeAxis.freshness === "missing" ||
    threeAxis.freshness === "untrusted" ||
    threeAxis.collection === "offline" ||
    threeAxis.collection === "unauthorized";

  const showThreeAxisBanner =
    isStaleOrOffline ||
    threeAxis.business === "exceeded" ||
    threeAxis.freshness === "provisional";

  const hasNoiseSignal =
    seriesState &&
    (seriesState.change_significance === "normal_jitter" ||
      seriesState.change_significance === "pending_retest" ||
      seriesState.change_significance === "confirmed_change" ||
      seriesState.change_significance === "observing");

  const hasExternalCollaboration =
    seriesState &&
    Math.abs(seriesState.verified_external) > 1e-9 &&
    isDeltaImprovement(seriesState.verified_external, metric.direction);

  return (
    <div className="tw-okr-metric-body" data-testid={`tw-okr-metric-${metric.id}`}>
      {/* Scenario D: Three strictly independent status axes (Business / Data freshness / Collection) */}
      {showThreeAxisBanner && (
        <div className="tw-okr-status-strip" data-testid="tw-okr-three-axis-status">
          {/* Axis 1: Business budget state */}
          {threeAxis.business !== "not_configured" && (
            <span
              className="tw-okr-axis-pill"
              data-axis="business"
              data-tone={
                threeAxis.business === "exceeded"
                  ? "danger"
                  : threeAxis.business === "within"
                    ? "green"
                    : "muted"
              }
              data-testid="tw-okr-axis-business"
            >
              <Icon
                name={threeAxis.business === "exceeded" ? "warning" : "check"}
                size={12}
                className="shrink-0"
              />
              {threeAxis.business === "exceeded" && threeAxis.budgetExcess !== null
                ? t("task-workspace.okr_business_exceeded", {
                    excess: formatOkrValue(threeAxis.budgetExcess, metric.unit),
                  })
                : threeAxis.business === "within"
                  ? t("task-workspace.okr_business_within")
                  : t("task-workspace.okr_business_unknown")}
            </span>
          )}

          {/* Axis 2: Data freshness state — never disguises stale value as live */}
          <span
            className="tw-okr-axis-pill"
            data-axis="freshness"
            data-tone={
              threeAxis.freshness === "fresh"
                ? "green"
                : threeAxis.freshness === "stale" || threeAxis.freshness === "provisional"
                  ? "attention"
                  : "danger"
            }
            data-testid="tw-okr-axis-freshness"
          >
            <Icon name="clock" size={12} className="shrink-0" />
            {threeAxis.freshness === "stale"
              ? t("task-workspace.okr_data_stale")
              : threeAxis.freshness === "missing"
                ? t("task-workspace.okr_data_missing")
                : threeAxis.freshness === "untrusted"
                  ? t("task-workspace.okr_data_untrusted")
                  : threeAxis.freshness === "provisional"
                    ? t("task-workspace.okr_data_provisional")
                    : threeAxis.freshness === "definition_changed"
                      ? t("task-workspace.okr_data_definition_changed")
                      : t("task-workspace.okr_data_fresh")}
          </span>

          {/* Axis 3: Collection health state */}
          <span
            className="tw-okr-axis-pill"
            data-axis="collection"
            data-tone={
              threeAxis.collection === "active"
                ? "green"
                : threeAxis.collection === "offline"
                  ? "danger"
                  : "attention"
            }
            data-testid="tw-okr-axis-collection"
          >
            <Icon
              name={threeAxis.collection === "offline" ? "warning" : "activity"}
              size={12}
              className="shrink-0"
            />
            {threeAxis.collection === "offline"
              ? t("task-workspace.okr_collection_offline")
              : threeAxis.collection === "unauthorized"
                ? t("task-workspace.okr_collection_unauthorized")
                : threeAxis.collection === "unconfigured"
                  ? t("task-workspace.okr_collection_unconfigured")
                  : t("task-workspace.okr_collection_active")}
          </span>

          {threeAxis.freshness === "stale" && threeAxis.lastMeasuredAt && (
            <span className="tw-okr-stale-note" data-testid="tw-okr-stale-timestamp">
              {t("task-workspace.okr_stale_last_valid_prefix")}{" "}
              <When at={threeAxis.lastMeasuredAt} className="font-medium text-ink" />
            </span>
          )}

          {threeAxis.collection === "offline" && onRefresh && (
            <Button
              tone="quiet"
              size="sm"
              icon="retry"
              testId="tw-okr-recheck-btn"
              onClick={onRefresh}
            >
              {t("task-workspace.okr_recheck")}
            </Button>
          )}
        </div>
      )}

      {/* Scenario C: Definition / denominator migration notice (prevents false regression reading) */}
      {seriesState?.migration && (
        <div className="tw-okr-migration-banner" data-testid="tw-okr-migration-banner">
          <Icon name="info" size={14} className="shrink-0 text-attention" />
          <div className="flex min-w-0 flex-1 flex-col gap-0.5">
            <span className="text-submeta font-medium text-ink">
              {t("task-workspace.okr_migration_title", {
                from: seriesState.migration.from_definition_version,
                to: seriesState.migration.to_definition_version,
              })}
            </span>
            <span className="text-submeta text-ink-2">
              {seriesState.migration.from_denominator_id &&
              seriesState.migration.to_denominator_id &&
              seriesState.migration.from_denominator_id !== seriesState.migration.to_denominator_id
                ? t("task-workspace.okr_migration_denominator", {
                    from: seriesState.migration.from_denominator_id,
                    to: seriesState.migration.to_denominator_id,
                  })
                : t("task-workspace.okr_migration_hint")}
            </span>
          </div>
        </div>
      )}

      {/* Headline: Metric title, Current / Target, and strictly distinct Progress % vs Actual Change % */}
      <div className="tw-okr-headline">
        <div className="flex min-w-0 flex-col gap-1">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="text-meta font-semibold text-ink">{metric.title}</span>
            {metric.statistic && (
              <span className="tw-okr-stat-chip">{metric.statistic}</span>
            )}
            {metric.ratio_scope && (
              <span className="tw-okr-scope-chip" data-testid="tw-okr-ratio-scope">
                {t("task-workspace.okr_ratio_scope", {
                  numerator: metric.ratio_scope.numerator_id,
                  denominator: metric.ratio_scope.denominator_id,
                })}
                {metric.ratio_scope.population_id ? ` · ${metric.ratio_scope.population_id}` : ""}
              </span>
            )}
          </div>

          <div className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5 tabular-nums">
            <span
              className="tw-okr-current-val"
              data-stale={threeAxis.freshness === "stale" ? "true" : "false"}
              data-testid="tw-okr-current-value"
            >
              {seriesState && seriesState.measurement_trust !== "missing"
                ? formatOkrValue(seriesState.current, metric.unit)
                : "—"}
            </span>
            {metric.target !== undefined && (
              <span className="text-meta text-ink-3">
                / {formatOkrValue(metric.target, metric.unit)}
              </span>
            )}
            {threeAxis.freshness === "stale" && (
              <span className="text-submeta text-attention">
                ({t("task-workspace.okr_last_valid_label")})
              </span>
            )}
          </div>
        </div>

        {/* Dimension 1: Strictly distinct Target Completion % and Actual Optimization Rate % */}
        <div className="tw-okr-ratios" data-testid="tw-okr-ratios">
          <div className="tw-okr-ratio-cell" data-testid="tw-okr-target-progress">
            <span className="text-submeta text-ink-3">
              {t("task-workspace.okr_dim_target_completion")}
            </span>
            <span className="tw-okr-ratio-primary tabular-nums">
              {seriesState?.target_status === "incomparable"
                ? t("task-workspace.okr_incomparable")
                : formatOkrPercent(seriesState?.progress_ratio, 0)}
            </span>
          </div>
          <div className="tw-okr-ratio-cell" data-testid="tw-okr-actual-rate">
            <span className="text-submeta text-ink-3">
              {t("task-workspace.okr_dim_actual_change")}
            </span>
            <span className="tw-okr-ratio-secondary tabular-nums">
              {formatOkrChangeRate(seriesState?.change_rate)}
            </span>
          </div>
        </div>
      </div>

      {/* Slim flat progress bar */}
      <div
        className="tw-okr-progress-track"
        role="progressbar"
        aria-label={metric.title}
        aria-valuenow={Math.round(barPct)}
        aria-valuemin={0}
        aria-valuemax={100}
      >
        <div
          className="tw-okr-progress-fill"
          data-tone={
            threeAxis.business === "exceeded"
              ? "danger"
              : seriesState?.target_status === "achieved"
                ? "green"
                : "accent"
          }
          style={{ width: `${barPct.toFixed(1)}%` }}
        />
      </div>

      {/* Baseline / Net change / Remaining / Optional Budget limit strip */}
      {seriesState && (
        <div className="tw-okr-facts-strip tabular-nums">
          <span>
            <span className="text-ink-3">{t("task-workspace.okr_fact_baseline")} </span>
            <span className="font-medium text-ink">
              {formatOkrValue(seriesState.baseline, metric.unit)}
            </span>
          </span>
          <span>
            <span className="text-ink-3">{t("task-workspace.okr_fact_net_change")} </span>
            <span className="font-medium text-ink">
              {formatOkrDelta(seriesState.net_change, metric.unit)}
            </span>
          </span>
          {remaining !== null && (
            <span>
              <span className="text-ink-3">
                {remaining <= 1e-9
                  ? t("task-workspace.okr_fact_achieved")
                  : `${t("task-workspace.okr_fact_remaining")} `}
              </span>
              {remaining > 1e-9 && (
                <span className="font-medium text-ink">
                  {formatOkrValue(remaining, metric.unit)}
                </span>
              )}
            </span>
          )}
          {metric.budget_limit !== undefined && (
            <span data-testid="tw-okr-budget-summary">
              <span className="text-ink-3">{t("task-workspace.okr_fact_budget_limit")} </span>
              <span
                className={
                  threeAxis.business === "exceeded"
                    ? "font-semibold text-red"
                    : "font-medium text-ink"
                }
              >
                {formatOkrValue(metric.budget_limit, metric.unit)}
              </span>
            </span>
          )}
        </div>
      )}

      {/* Scenario B: Noise / Retest significance badge kept strictly separate from attribution */}
      {hasNoiseSignal && seriesState && (
        <div
          className="tw-okr-noise-row"
          data-significance={seriesState.change_significance}
          data-testid="tw-okr-noise-status"
        >
          <span
            className="tw-okr-pill"
            data-tone={
              seriesState.change_significance === "confirmed_change"
                ? isDeltaRegression(seriesState.net_change, metric.direction)
                  ? "danger"
                  : "green"
                : seriesState.change_significance === "pending_retest"
                  ? "attention"
                  : "muted"
            }
          >
            {seriesState.change_significance === "normal_jitter"
              ? t("task-workspace.okr_sig_normal_jitter")
              : seriesState.change_significance === "pending_retest"
                ? t("task-workspace.okr_sig_pending_retest", {
                    current: seriesState.noise.consecutive_windows,
                    required: seriesState.noise.required_windows,
                  })
                : seriesState.change_significance === "confirmed_change"
                  ? isDeltaRegression(seriesState.net_change, metric.direction)
                    ? t("task-workspace.okr_sig_confirmed_regression")
                    : t("task-workspace.okr_sig_confirmed_change")
                  : t("task-workspace.okr_sig_observing")}
          </span>
          <span className="text-submeta text-ink-3">
            {seriesState.change_significance === "pending_retest"
              ? t("task-workspace.okr_sig_pending_retest_hint")
              : seriesState.change_significance === "normal_jitter"
                ? t("task-workspace.okr_sig_normal_jitter_hint")
                : t("task-workspace.okr_sig_independent_hint")}
          </span>
        </div>
      )}

      {/* Three-state conserved attribution breakdown */}
      {seriesState && (
        <div className="tw-okr-attribution" data-testid="tw-okr-attribution">
          <div className="tw-okr-attr-grid tabular-nums">
            <div className="tw-okr-attr-cell" data-state="verified_self" data-testid="tw-okr-attr-self">
              <span className="tw-okr-attr-label">
                <span className="tw-okr-attr-dot" />
                {t("task-workspace.okr_attr_self")}
              </span>
              <span className="tw-okr-attr-value">
                {formatOkrDelta(seriesState.verified_self, metric.unit)}
              </span>
            </div>

            <div className="tw-okr-attr-cell" data-state="verified_external" data-testid="tw-okr-attr-external">
              <span className="tw-okr-attr-label">
                <span className="tw-okr-attr-dot" />
                {hasExternalCollaboration
                  ? t("task-workspace.okr_attr_external_collab")
                  : t("task-workspace.okr_attr_external")}
              </span>
              <span className="tw-okr-attr-value">
                {formatOkrDelta(seriesState.verified_external, metric.unit)}
              </span>
            </div>

            <div
              className="tw-okr-attr-cell"
              data-state="unverified"
              data-nonzero={Math.abs(seriesState.unverified) > 1e-9 ? "true" : "false"}
              data-testid="tw-okr-attr-unverified"
            >
              <span className="tw-okr-attr-label">
                <span className="tw-okr-attr-dot" />
                {t("task-workspace.okr_attr_unverified")}
              </span>
              <span className="tw-okr-attr-value">
                {formatOkrDelta(seriesState.unverified, metric.unit)}
              </span>
            </div>

            <div className="tw-okr-attr-cell" data-state="net" data-testid="tw-okr-attr-net">
              <span className="tw-okr-attr-label">{t("task-workspace.okr_attr_net")}</span>
              <span className="tw-okr-attr-value font-semibold">
                {formatOkrDelta(seriesState.net_change, metric.unit)}
              </span>
            </div>
          </div>

          {shares.hasAny && (
            <div className="tw-okr-attr-bar" aria-hidden="true">
              {shares.selfPct > 0 && (
                <span className="tw-okr-attr-seg" data-state="verified_self" style={{ width: `${shares.selfPct}%` }} />
              )}
              {shares.externalPct > 0 && (
                <span className="tw-okr-attr-seg" data-state="verified_external" style={{ width: `${shares.externalPct}%` }} />
              )}
              {shares.unverifiedPct > 0 && (
                <span className="tw-okr-attr-seg" data-state="unverified" style={{ width: `${shares.unverifiedPct}%` }} />
              )}
            </div>
          )}

          {Math.abs(seriesState.unverified) > 1e-9 && (
            <p className="text-submeta text-ink-3" data-testid="tw-okr-unverified-hint">
              {t("task-workspace.okr_attr_unverified_hint")}
            </p>
          )}
        </div>
      )}

      {/* Time window switcher + Dimension 2 (Selected time-window delta) + Trend chart */}
      <div className="tw-okr-window-bar">
        <div
          className="tw-okr-window-tabs"
          role="tablist"
          aria-label={t("task-workspace.okr_window_label")}
        >
          {OKR_TIME_WINDOWS.map((win) => (
            <button
              key={win}
              type="button"
              role="tab"
              aria-selected={timeWindow === win}
              data-testid={`tw-okr-window-${win}`}
              className="tw-okr-window-btn"
              onClick={() => onSelectWindow(win)}
            >
              {win === "all" ? t("task-workspace.okr_window_all") : win}
            </button>
          ))}
        </div>

        <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5 text-submeta tabular-nums">
          <span data-testid="tw-okr-window-delta">
            <span className="text-ink-3">
              {t("task-workspace.okr_dim_window_delta", {
                window: timeWindow === "all" ? t("task-workspace.okr_window_all") : timeWindow,
              })}{" "}
            </span>
            <span className="font-medium text-ink">
              {formatOkrDelta(windowed.summary.delta, metric.unit)}
            </span>
          </span>
          {seriesState?.updated_at && (
            <span className="text-ink-3">
              {t("task-workspace.okr_updated_prefix")}{" "}
              <When at={seriesState.updated_at} className="text-ink-2" />
            </span>
          )}
        </div>
      </div>

      <OkrTrendChart
        metric={metric}
        points={windowed.points}
        stale={threeAxis.freshness === "stale"}
        hasMigration={Boolean(seriesState?.migration)}
      />
    </div>
  );
}
