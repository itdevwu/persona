// Collapsible disclosures for recent attribution changes and achieved milestones / past cycles (#39544).
// Keeps the direction overview scannable while offering full evidence inspection on demand.
import { useState } from "react";
import { t } from "../../../i18n";
import { DisclosureChevron, DisclosurePanel } from "../../../ui/Disclosure";
import { Icon } from "../../../ui/icons";
import { When } from "../../../ui/When";
import type {
  OkrAttributionEntry,
  OkrCycleHistory,
  OkrEvidence,
  OkrMetricSpec,
} from "../api";
import {
  entrySummaryRefs,
  extractMilestones,
  formatOkrDelta,
  isDeltaImprovement,
  isDeltaRegression,
} from "./okr-model";

export interface OkrHistoryDisclosureProps {
  metric: OkrMetricSpec | null;
  entries: readonly OkrAttributionEntry[];
  evidence: readonly OkrEvidence[];
  pastCycles: readonly OkrCycleHistory[];
  historyLoaded: boolean;
  historyLoading: boolean;
  onRequestHistory: () => void;
}

function stateBadgeLabel(state: OkrAttributionEntry["state"]): string {
  switch (state) {
    case "verified_self":
      return t("task-workspace.okr_attr_self");
    case "verified_external":
      return t("task-workspace.okr_attr_external");
    default:
      return t("task-workspace.okr_attr_unverified");
  }
}

export function OkrHistoryDisclosure({
  metric,
  entries,
  evidence,
  pastCycles,
  historyLoaded,
  historyLoading,
  onRequestHistory,
}: OkrHistoryDisclosureProps) {
  const [changesOpen, setChangesOpen] = useState(false);
  const [milestonesOpen, setMilestonesOpen] = useState(false);

  const milestones = extractMilestones(evidence);
  const reversedEntries = entries.slice().reverse();

  const toggleChanges = () => {
    const next = !changesOpen;
    setChangesOpen(next);
    if (next && !historyLoaded) onRequestHistory();
  };

  const toggleMilestones = () => {
    const next = !milestonesOpen;
    setMilestonesOpen(next);
    if (next && !historyLoaded) onRequestHistory();
  };

  return (
    <div className="tw-okr-disclosures" data-testid="tw-okr-disclosures">
      <div className="tw-okr-disclosure-item">
        <button
          type="button"
          aria-expanded={changesOpen}
          onClick={toggleChanges}
          className="tw-okr-disclosure-btn"
          data-testid="tw-okr-toggle-changes"
        >
          <DisclosureChevron open={changesOpen} />
          <span>
            {t("task-workspace.okr_changes_disclosure", { count: reversedEntries.length })}
          </span>
        </button>
        <DisclosurePanel open={changesOpen}>
          <div className="tw-okr-disclosure-body" data-testid="tw-okr-changes-list">
            {historyLoading && reversedEntries.length === 0 ? (
              <p className="text-submeta text-ink-3">{t("task-workspace.okr_history_loading")}</p>
            ) : reversedEntries.length === 0 ? (
              <p className="text-submeta text-ink-3">{t("task-workspace.okr_changes_empty")}</p>
            ) : (
              reversedEntries.map((entry) => {
                const tone = metric
                  ? isDeltaImprovement(entry.delta, metric.direction)
                    ? "good"
                    : isDeltaRegression(entry.delta, metric.direction)
                      ? "bad"
                      : "neutral"
                  : "neutral";
                return (
                  <div key={entry.id} className="tw-okr-change-row">
                    <span className="tw-okr-point-tag" data-state={entry.state}>
                      {stateBadgeLabel(entry.state)}
                    </span>
                    <span className="min-w-0 flex-1 truncate text-submeta text-ink-2">
                      {entrySummaryRefs(entry)}
                    </span>
                    {entry.reverts_entry_id && (
                      <span className="tw-okr-ref-chip">
                        {t("task-workspace.okr_reverts_badge")}
                      </span>
                    )}
                    <span
                      className="tw-okr-point-delta shrink-0 tabular-nums"
                      data-tone={tone}
                    >
                      {formatOkrDelta(entry.delta, metric?.unit)}
                    </span>
                  </div>
                );
              })
            )}
          </div>
        </DisclosurePanel>
      </div>

      <div className="tw-okr-disclosure-item">
        <button
          type="button"
          aria-expanded={milestonesOpen}
          onClick={toggleMilestones}
          className="tw-okr-disclosure-btn"
          data-testid="tw-okr-toggle-milestones"
        >
          <DisclosureChevron open={milestonesOpen} />
          <span>
            {t("task-workspace.okr_milestones_disclosure", {
              count: milestones.length + pastCycles.length,
            })}
          </span>
        </button>
        <DisclosurePanel open={milestonesOpen}>
          <div className="tw-okr-disclosure-body" data-testid="tw-okr-milestones-list">
            {historyLoading && milestones.length === 0 && pastCycles.length === 0 ? (
              <p className="text-submeta text-ink-3">{t("task-workspace.okr_history_loading")}</p>
            ) : milestones.length === 0 && pastCycles.length === 0 ? (
              <p className="text-submeta text-ink-3">{t("task-workspace.okr_milestones_empty")}</p>
            ) : (
              <>
                {milestones.map((ms) => (
                  <div key={ms.id} className="tw-okr-milestone-row">
                    <Icon name="check" size={12} className="shrink-0 text-green" />
                    <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                      <span className="truncate text-submeta font-medium text-ink">
                        {ms.title || ms.reference || ms.id}
                      </span>
                      {ms.detail && (
                        <span className="truncate text-submeta text-ink-3">{ms.detail}</span>
                      )}
                    </div>
                    {ms.occurred_at && (
                      <When at={ms.occurred_at} className="shrink-0 text-submeta text-ink-3" />
                    )}
                  </div>
                ))}
                {pastCycles.map((item) => (
                  <div key={item.cycle.id} className="tw-okr-milestone-row">
                    <Icon name="archive" size={12} className="shrink-0 text-ink-3" />
                    <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                      <span className="truncate text-submeta font-medium text-ink">
                        {item.cycle.title}
                      </span>
                      {item.cycle.objective && (
                        <span className="truncate text-submeta text-ink-3">
                          {item.cycle.objective}
                        </span>
                      )}
                    </div>
                    <span className="tw-okr-pill" data-tone="muted">
                      {item.cycle.status === "completed"
                        ? t("task-workspace.okr_status_completed")
                        : t("task-workspace.okr_status_archived")}
                    </span>
                  </div>
                ))}
              </>
            )}
          </div>
        </DisclosurePanel>
      </div>
    </div>
  );
}
