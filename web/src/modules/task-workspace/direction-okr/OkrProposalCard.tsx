// Proactive direction-lead OKR guidance & cycle rollover card (#39544).
// Renders evidence-backed proposals (initial draft / calibration / next cycle) with four explicit
// decision choices (Adopt / Adjust / Later 14d / Don't track) and end-of-cycle rollover actions.
import { useState } from "react";
import { t } from "../../../i18n";
import { Button } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import type {
  OkrCycleReview,
  OkrCycleSnapshot,
  OkrDecisionAction,
  OkrProposal,
  OkrProposalKind,
  OkrRolloverAction,
} from "../api";
import { formatOkrValue } from "./okr-model";

export interface OkrProposalCardProps {
  proposal?: OkrProposal;
  canDecide: boolean;
  proposalExpired?: boolean;
  cycle?: OkrCycleSnapshot;
  review?: OkrCycleReview;
  canWrite: boolean;
  busyAction: string | null;
  onDecide: (action: OkrDecisionAction, feedback?: string) => void;
  onRollover: (action: OkrRolloverAction, nextTitle?: string) => void;
}

function proposalHeading(kind: OkrProposalKind): string {
  switch (kind) {
    case "calibration":
      return t("task-workspace.okr_proposal_title_calibration");
    case "next_cycle":
      return t("task-workspace.okr_proposal_title_next_cycle");
    default:
      return t("task-workspace.okr_proposal_title_initial");
  }
}

function proposalKindTag(kind: OkrProposalKind): string {
  switch (kind) {
    case "calibration":
      return t("task-workspace.okr_proposal_kind_calibration");
    case "next_cycle":
      return t("task-workspace.okr_proposal_kind_next_cycle");
    default:
      return t("task-workspace.okr_proposal_kind_initial");
  }
}

export function OkrProposalCard({
  proposal,
  canDecide,
  proposalExpired = false,
  cycle,
  review,
  canWrite,
  busyAction,
  onDecide,
  onRollover,
}: OkrProposalCardProps) {
  const [adjusting, setAdjusting] = useState(false);
  const [feedback, setFeedback] = useState("");
  const [nextTitle, setNextTitle] = useState("");

  const showActiveProposal = Boolean(
    proposal &&
      (proposal.status === "proposed" ||
        proposal.status === "draft" ||
        proposal.status === "adjustment_requested"),
  );
  const showRolloverBanner = Boolean(
    !showActiveProposal &&
      cycle &&
      cycle.cycle.status === "active" &&
      review?.ready &&
      review?.achieved,
  );

  if (!showActiveProposal && !showRolloverBanner) return null;

  if (showRolloverBanner && cycle) {
    const canStartNext = nextTitle.trim().length > 0;
    return (
      <div className="tw-okr-proposal-card" data-tone="achieved" data-testid="tw-okr-rollover-card">
        <div className="tw-okr-proposal-head">
          <div className="flex min-w-0 items-center gap-2">
            <Icon name="check" size={14} className="shrink-0 text-green" />
            <h4 className="text-meta font-semibold text-ink">
              {t("task-workspace.okr_rollover_achieved_title")}
            </h4>
          </div>
          <span className="tw-okr-pill" data-tone="green">
            {t("task-workspace.okr_rollover_ready_badge")}
          </span>
        </div>

        <p className="text-submeta text-ink-2">
          {t("task-workspace.okr_rollover_achieved_desc", { title: cycle.cycle.title })}
        </p>

        {canWrite && (
          <div className="flex flex-col gap-2">
            <input
              type="text"
              className="tw-okr-inline-input"
              value={nextTitle}
              onChange={(e) => setNextTitle(e.target.value)}
              placeholder={t("task-workspace.okr_rollover_next_title_placeholder")}
              aria-label={t("task-workspace.okr_rollover_next_title_placeholder")}
              data-testid="tw-okr-rollover-next-title"
            />
            <div className="tw-okr-proposal-actions">
              <Button
                tone="primary"
                size="sm"
                disabled={!canStartNext || busyAction !== null}
                busy={busyAction === "archive_and_start_next"}
                testId="tw-okr-rollover-start-next"
                onClick={() => onRollover("archive_and_start_next", nextTitle.trim())}
              >
                {t("task-workspace.okr_rollover_archive_and_next")}
              </Button>
              <Button
                tone="secondary"
                size="sm"
                disabled={busyAction !== null}
                busy={busyAction === "archive_only"}
                testId="tw-okr-rollover-archive-only"
                onClick={() => onRollover("archive_only")}
              >
                {t("task-workspace.okr_rollover_archive_only")}
              </Button>
              <Button
                tone="quiet"
                size="sm"
                disabled={busyAction !== null}
                busy={busyAction === "keep_observing"}
                testId="tw-okr-rollover-keep"
                onClick={() => onRollover("keep_observing")}
              >
                {t("task-workspace.okr_rollover_keep_observing")}
              </Button>
            </div>
          </div>
        )}
      </div>
    );
  }

  if (!proposal) return null;

  const metrics = (proposal.draft?.metrics ?? []).slice(0, 4);
  const disabledActions = !canWrite || !canDecide || proposalExpired || busyAction !== null;

  return (
    <div
      className="tw-okr-proposal-card"
      data-kind={proposal.kind}
      data-testid="tw-okr-proposal-card"
    >
      <div className="tw-okr-proposal-head">
        <div className="flex min-w-0 items-center gap-2">
          <Icon name="spark" size={14} className="shrink-0 text-accent-ink" />
          <h4 className="text-meta font-semibold text-ink">
            {proposalHeading(proposal.kind)}
          </h4>
        </div>
        <span className="tw-okr-pill" data-tone="accent">
          {proposalKindTag(proposal.kind)}
        </span>
      </div>

      {proposal.draft?.title && (
        <p className="text-meta font-medium text-ink">{proposal.draft.title}</p>
      )}
      {(proposal.evidence_summary || proposal.draft?.objective) && (
        <p className="text-submeta text-ink-2">
          {proposal.evidence_summary || proposal.draft?.objective}
        </p>
      )}

      {proposal.status === "adjustment_requested" && proposal.feedback && (
        <div className="tw-okr-inline-note" data-tone="muted">
          <Icon name="info" size={13} className="shrink-0 text-ink-3" />
          <span>{t("task-workspace.okr_proposal_adjustment_sent", { feedback: proposal.feedback })}</span>
        </div>
      )}

      {proposalExpired && (
        <div className="tw-okr-inline-note" data-tone="attention">
          <Icon name="clock" size={13} className="shrink-0 text-attention" />
          <span>{t("task-workspace.okr_proposal_expired")}</span>
        </div>
      )}

      {metrics.length > 0 && (
        <div className="tw-okr-proposal-table-wrap">
          <table className="tw-okr-proposal-table" data-testid="tw-okr-proposal-metrics">
            <thead>
              <tr>
                <th>{t("task-workspace.okr_proposal_col_metric")}</th>
                <th className="text-right">{t("task-workspace.okr_proposal_col_current")}</th>
                <th className="text-right">{t("task-workspace.okr_proposal_col_target")}</th>
              </tr>
            </thead>
            <tbody>
              {metrics.map((m) => (
                <tr key={m.id}>
                  <td className="font-medium text-ink">
                    <span>{m.title}</span>
                    {m.budget_limit !== undefined && (
                      <span className="ml-1.5 text-submeta text-ink-3">
                        {t("task-workspace.okr_proposal_budget_tag", {
                          value: formatOkrValue(m.budget_limit, m.unit),
                        })}
                      </span>
                    )}
                  </td>
                  <td className="text-right text-ink-2 tabular-nums">
                    {m.baseline !== undefined ? formatOkrValue(m.baseline, m.unit) : "—"}
                  </td>
                  <td className="text-right font-medium text-ink tabular-nums">
                    {m.target !== undefined ? formatOkrValue(m.target, m.unit) : "—"}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {proposal.evidence_refs && proposal.evidence_refs.length > 0 && (
        <div className="flex flex-wrap items-center gap-1.5 text-submeta text-ink-3">
          <span>{t("task-workspace.okr_proposal_evidence_label")}</span>
          {proposal.evidence_refs.slice(0, 3).map((ref) => (
            <span key={ref} className="tw-okr-ref-chip">
              {ref}
            </span>
          ))}
        </div>
      )}

      {adjusting ? (
        <div className="flex flex-col gap-2" data-testid="tw-okr-adjust-form">
          <input
            type="text"
            className="tw-okr-inline-input"
            value={feedback}
            onChange={(e) => setFeedback(e.target.value)}
            placeholder={t("task-workspace.okr_adjust_placeholder")}
            aria-label={t("task-workspace.okr_adjust_placeholder")}
            data-testid="tw-okr-adjust-input"
          />
          <div className="tw-okr-proposal-actions">
            <Button
              tone="primary"
              size="sm"
              disabled={!feedback.trim() || disabledActions}
              busy={busyAction === "adjust"}
              testId="tw-okr-adjust-submit"
              onClick={() => {
                const text = feedback.trim();
                if (!text) return;
                onDecide("adjust", text);
                setAdjusting(false);
                setFeedback("");
              }}
            >
              {t("task-workspace.okr_adjust_submit")}
            </Button>
            <Button
              tone="quiet"
              size="sm"
              onClick={() => {
                setAdjusting(false);
                setFeedback("");
              }}
            >
              {t("task-workspace.cancel")}
            </Button>
          </div>
        </div>
      ) : (
        canWrite &&
        canDecide &&
        !proposalExpired && (
          <div className="tw-okr-proposal-actions" data-testid="tw-okr-proposal-actions">
            <Button
              tone="primary"
              size="sm"
              disabled={disabledActions}
              busy={busyAction === "accept"}
              testId="tw-okr-decide-accept"
              onClick={() => onDecide("accept")}
            >
              {t("task-workspace.okr_action_adopt")}
            </Button>
            <Button
              tone="secondary"
              size="sm"
              disabled={disabledActions}
              testId="tw-okr-decide-adjust"
              onClick={() => setAdjusting(true)}
            >
              {t("task-workspace.okr_action_adjust")}
            </Button>
            <Button
              tone="quiet"
              size="sm"
              disabled={disabledActions}
              busy={busyAction === "snooze"}
              testId="tw-okr-decide-snooze"
              onClick={() => onDecide("snooze")}
            >
              {t("task-workspace.okr_action_later")}
            </Button>
            <Button
              tone="quiet"
              size="sm"
              disabled={disabledActions}
              busy={busyAction === "mute"}
              testId="tw-okr-decide-mute"
              onClick={() => onDecide("mute")}
            >
              {t("task-workspace.okr_action_mute")}
            </Button>
          </div>
        )
      )}
    </div>
  );
}
