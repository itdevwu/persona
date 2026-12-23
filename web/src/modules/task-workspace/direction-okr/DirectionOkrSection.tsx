// Direction OKR & Effect Attribution section embedded in Task Workspace › Direction › Overview (#39544).
// Placed strictly below urgent write conflicts and pending decisions, and above active tasks.
// - Silently degrades (renders null) if OKR record storage is unavailable (503/404).
// - Renders a single calm inline bar when no cycle and no active proposal exist.
// - Supports all four scenarios (A: refactoring/slimming, B: P95 & noise band, C: ratio scope &
//   definition migration + collaboration, D: independent business/freshness/collection status),
//   three-state attribution, proactive supervisor guidance proposals, and four-way independent controls.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../../i18n";
import { errorText } from "../../../lib/api";
import { Button, IconButton, toast } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import {
  decideDirectionOkrProposal,
  fetchDirectionOkrBoard,
  fetchDirectionOkrGuidance,
  fetchDirectionOkrHistory,
  isOkrUnavailableError,
  rolloverDirectionOkrCycle,
  unmuteDirectionOkrGuidance,
  updateDirectionOkrControls,
  type OkrBoard,
  type OkrCyclePhase,
  type OkrCycleStatus,
  type OkrDecisionAction,
  type OkrGuidanceStatus,
  type OkrHistoryPage,
  type OkrRolloverAction,
} from "../api";
import { OkrControlsPanel, type OkrControlKey } from "./OkrControlsPanel";
import { OkrHistoryDisclosure } from "./OkrHistoryDisclosure";
import { OkrMetricCard } from "./OkrMetricCard";
import { formatOkrPercent, selectPrimarySeries, type OkrTimeWindow } from "./okr-model";
import { OkrProposalCard } from "./OkrProposalCard";

export interface DirectionOkrSectionProps {
  directionId: string;
  directionLabel?: string;
  manager?: string;
  owner: string;
  canWrite: boolean;
  refreshTick: number;
  "data-ui-placement"?: string;
}

function phaseStatusLabel(phase: OkrCyclePhase, status: OkrCycleStatus): string {
  if (status === "paused") return t("task-workspace.okr_status_paused");
  if (status === "completed") return t("task-workspace.okr_status_completed");
  if (status === "archived") return t("task-workspace.okr_status_archived");
  if (status === "draft") return t("task-workspace.okr_status_draft");
  switch (phase) {
    case "planning":
      return t("task-workspace.okr_phase_planning");
    case "review":
      return t("task-workspace.okr_phase_review");
    case "closed":
      return t("task-workspace.okr_phase_closed");
    default:
      return t("task-workspace.okr_phase_tracking");
  }
}

export function DirectionOkrSection({
  directionId,
  manager,
  owner,
  canWrite,
  refreshTick,
  "data-ui-placement": dataUiPlacement,
}: DirectionOkrSectionProps) {
  const [board, setBoard] = useState<OkrBoard | null>(null);
  const [guidance, setGuidance] = useState<OkrGuidanceStatus | null>(null);
  const [history, setHistory] = useState<OkrHistoryPage | null>(null);
  const [historyLoaded, setHistoryLoaded] = useState(false);
  const [historyLoading, setHistoryLoading] = useState(false);
  const [loading, setLoading] = useState(true);
  const [unavailable, setUnavailable] = useState(false);
  const [loadError, setLoadError] = useState<unknown>(null);

  const [selectedMetricId, setSelectedMetricId] = useState<string>("");
  const [timeWindow, setTimeWindow] = useState<OkrTimeWindow>("30d");
  const [controlsOpen, setControlsOpen] = useState(false);
  const [busyControl, setBusyControl] = useState<OkrControlKey | "unmute" | null>(null);
  const [busyProposalAction, setBusyProposalAction] = useState<string | null>(null);
  const [localReload, setLocalReload] = useState(0);
  const [nowMs, setNowMs] = useState<number>(() => Date.now());

  const mountedDirectionRef = useRef(directionId);
  mountedDirectionRef.current = directionId;

  useEffect(() => {
    setSelectedMetricId("");
    setControlsOpen(false);
    setHistory(null);
    setHistoryLoaded(false);
    setUnavailable(false);
    setLoadError(null);
  }, [directionId, manager, owner]);

  useEffect(() => {
    const ac = new AbortController();
    setLoading(true);
    setLoadError(null);
    setNowMs(Date.now());

    const opts = { manager, owner, signal: ac.signal };
    Promise.allSettled([
      fetchDirectionOkrBoard(directionId, opts),
      fetchDirectionOkrGuidance(directionId, opts),
    ]).then(([boardRes, guidanceRes]) => {
      if (ac.signal.aborted) return;

      if (boardRes.status === "rejected") {
        if (isOkrUnavailableError(boardRes.reason)) {
          setUnavailable(true);
          setBoard(null);
          setGuidance(null);
        } else {
          setLoadError(boardRes.reason);
        }
        setLoading(false);
        return;
      }

      setUnavailable(false);
      setBoard(boardRes.value);
      if (guidanceRes.status === "fulfilled") {
        setGuidance(guidanceRes.value);
      } else if (!isOkrUnavailableError(guidanceRes.reason)) {
        // Keep board usable even if guidance read transiently fails.
        setGuidance(null);
      } else {
        setGuidance(null);
      }
      setLoading(false);
    });

    return () => ac.abort();
  }, [directionId, manager, owner, refreshTick, localReload]);

  const reloadAll = useCallback(() => {
    setHistoryLoaded(false);
    setLocalReload((n) => n + 1);
  }, []);

  const loadHistory = useCallback(async () => {
    if (historyLoading || !board) return;
    setHistoryLoading(true);
    try {
      const cycleId = board.cycle?.cycle.id;
      const page = await fetchDirectionOkrHistory(directionId, {
        manager,
        owner,
        tenureId: board.tenure_id || undefined,
        cycleId,
        limit: 50,
      });
      if (mountedDirectionRef.current !== directionId) return;
      setHistory(page);
      setHistoryLoaded(true);
    } catch {
      // History is supplementary; avoid disruptive toasts on disclosure open.
    } finally {
      if (mountedDirectionRef.current === directionId) {
        setHistoryLoading(false);
      }
    }
  }, [board, directionId, historyLoading, manager, owner]);

  const handleToggleControl = useCallback(
    async (key: OkrControlKey, value: boolean) => {
      if (!board || !canWrite) return;
      setBusyControl(key);
      try {
        const updated = await updateDirectionOkrControls(
          directionId,
          {
            tenure_id: board.tenure_id || undefined,
            expected_revision: board.controls_revision,
            [key]: value,
          },
          { manager, owner },
        );
        setBoard((prev) =>
          prev
            ? {
                ...prev,
                controls: {
                  ui_visible: updated.ui_visible,
                  target_accepted: updated.target_accepted,
                  collection_authorized: updated.collection_authorized,
                  alerts_subscribed: updated.alerts_subscribed,
                },
                controls_revision: updated.revision,
              }
            : prev,
        );
        toast(t("task-workspace.okr_controls_saved"), "ok");
      } catch (err) {
        toast(t("task-workspace.okr_action_failed", { error: errorText(err) }), "error");
        reloadAll();
      } finally {
        setBusyControl(null);
      }
    },
    [board, canWrite, directionId, manager, owner, reloadAll],
  );

  const handleUnmute = useCallback(async () => {
    if (!canWrite) return;
    setBusyControl("unmute");
    try {
      await unmuteDirectionOkrGuidance(
        directionId,
        { tenure_id: board?.tenure_id || undefined },
        { manager, owner },
      );
      toast(t("task-workspace.okr_unmuted_toast"), "ok");
      reloadAll();
    } catch (err) {
      toast(t("task-workspace.okr_action_failed", { error: errorText(err) }), "error");
    } finally {
      setBusyControl(null);
    }
  }, [board?.tenure_id, canWrite, directionId, manager, owner, reloadAll]);

  const handleDecide = useCallback(
    async (action: OkrDecisionAction, feedback?: string) => {
      const proposal = guidance?.proposal;
      if (!proposal || !canWrite) return;
      setBusyProposalAction(action);
      try {
        await decideDirectionOkrProposal(
          directionId,
          proposal.id,
          {
            tenure_id: guidance.tenure_id || board?.tenure_id || undefined,
            expected_version: proposal.revision,
            decision: action,
            ...(action === "snooze" ? { snooze_days: 14 } : {}),
            ...(feedback ? { feedback } : {}),
          },
          { manager, owner },
        );
        const toastKey =
          action === "accept"
            ? "task-workspace.okr_toast_adopted"
            : action === "adjust"
              ? "task-workspace.okr_toast_adjusted"
              : action === "snooze"
                ? "task-workspace.okr_toast_snoozed"
                : "task-workspace.okr_toast_muted";
        toast(t(toastKey), "ok");
        reloadAll();
      } catch (err) {
        toast(t("task-workspace.okr_action_failed", { error: errorText(err) }), "error");
        reloadAll();
      } finally {
        setBusyProposalAction(null);
      }
    },
    [board?.tenure_id, canWrite, directionId, guidance, manager, owner, reloadAll],
  );

  const handleRollover = useCallback(
    async (action: OkrRolloverAction, nextTitle?: string) => {
      const cycleSnap = board?.cycle;
      if (!cycleSnap || !canWrite) return;
      setBusyProposalAction(action);
      try {
        const nowIso = new Date().toISOString();
        const nextEndIso = new Date(Date.now() + 30 * 24 * 60 * 60 * 1000).toISOString();
        await rolloverDirectionOkrCycle(
          directionId,
          cycleSnap.cycle.id,
          {
            tenure_id: board.tenure_id || undefined,
            expected_revision: cycleSnap.revision,
            action,
            review_confirmed: true,
            ...(action === "archive_and_start_next" && nextTitle
              ? {
                  next_cycle: {
                    id: `cycle_${Date.now()}`,
                    direction_id: directionId,
                    tenure_id: board.tenure_id || cycleSnap.cycle.tenure_id,
                    title: nextTitle,
                    phase: "tracking",
                    period_start: nowIso,
                    period_end: nextEndIso,
                    status: "active",
                    metrics: cycleSnap.metrics,
                    series: cycleSnap.series,
                  },
                }
              : {}),
          },
          { manager, owner },
        );
        toast(t("task-workspace.okr_toast_rollover_done"), "ok");
        reloadAll();
      } catch (err) {
        toast(t("task-workspace.okr_action_failed", { error: errorText(err) }), "error");
        reloadAll();
      } finally {
        setBusyProposalAction(null);
      }
    },
    [board, canWrite, directionId, manager, owner, reloadAll],
  );

  const activeMetricBoard = useMemo(() => {
    if (!board?.metrics.length) return null;
    if (selectedMetricId) {
      const match = board.metrics.find((m) => m.metric.id === selectedMetricId);
      if (match) return match;
    }
    return board.metrics[0] ?? null;
  }, [board, selectedMetricId]);

  const activeSeries = useMemo(
    () => (activeMetricBoard ? selectPrimarySeries(activeMetricBoard) : null),
    [activeMetricBoard],
  );

  const disclosureEntries = useMemo(() => {
    if (history?.entries?.length) return history.entries;
    if (activeSeries?.recent_entries?.length) return activeSeries.recent_entries;
    return board?.recent_changes ?? [];
  }, [activeSeries, board?.recent_changes, history?.entries]);

  const pastCycles = useMemo(() => {
    const activeCycleId = board?.cycle?.cycle.id;
    return (history?.cycles ?? []).filter((c) => c.cycle.id !== activeCycleId);
  }, [board?.cycle?.cycle.id, history?.cycles]);

  // Silent graceful degradation when host does not support OKR records or routes.
  if (unavailable) return null;

  // Quiet inline placeholder while initial read resolves (never loud or bulky).
  if (loading && !board) return null;

  // Transient error: compact inline retry bar rather than loud modal/card.
  if (!board && loadError) {
    return (
      <section
        className="tw-okr-empty-bar"
        data-ui-placement={dataUiPlacement}
        data-testid="tw-okr-error-bar"
        aria-label={t("task-workspace.okr_section_heading")}
      >
        <div className="flex min-w-0 items-center gap-2 text-submeta text-ink-3">
          <Icon name="target" size={14} className="shrink-0" />
          <span className="truncate">{t("task-workspace.okr_load_error")}</span>
        </div>
        <Button tone="quiet" size="sm" icon="retry" onClick={reloadAll} testId="tw-okr-retry">
          {t("task-workspace.retry")}
        </Button>
      </section>
    );
  }

  if (!board) return null;

  const hasCycle = Boolean(board.cycle);
  const proposal = guidance?.proposal;
  const hasVisibleProposal = Boolean(
    proposal &&
      (proposal.status === "proposed" ||
        proposal.status === "draft" ||
        proposal.status === "adjustment_requested"),
  );
  const isMuted = Boolean(guidance?.muted);
  const isSnoozed = guidance?.state === "snoozed";

  // Direction-level UI visibility switch is OFF: render only a minimal one-line restore strip.
  if (!board.controls.ui_visible) {
    return (
      <section
        className="tw-okr-empty-bar"
        data-ui-placement={dataUiPlacement}
        data-testid="tw-okr-hidden-bar"
        aria-label={t("task-workspace.okr_section_heading")}
      >
        <div className="flex min-w-0 items-center gap-2 text-submeta text-ink-3">
          <Icon name="eyeOff" size={14} className="shrink-0" />
          <span className="truncate">{t("task-workspace.okr_hidden_for_direction")}</span>
        </div>
        {canWrite && (
          <Button
            tone="quiet"
            size="sm"
            busy={busyControl === "ui_visible"}
            testId="tw-okr-restore-visible"
            onClick={() => handleToggleControl("ui_visible", true)}
          >
            {t("task-workspace.okr_show_section")}
          </Button>
        )}
      </section>
    );
  }

  // Lightweight single-line empty state when no cycle and no active proposal exist.
  if (!hasCycle && !hasVisibleProposal) {
    return (
      <section
        className="flex flex-col gap-2"
        data-ui-placement={dataUiPlacement}
        data-testid="tw-okr-empty-bar"
        aria-label={t("task-workspace.okr_section_heading")}
      >
        <div className="tw-okr-empty-bar">
          <div className="flex min-w-0 flex-1 items-center gap-2 text-submeta text-ink-3">
            <Icon name={isMuted ? "bellOff" : "target"} size={14} className="shrink-0" />
            <span className="truncate">
              {isMuted
                ? t("task-workspace.okr_empty_muted")
                : isSnoozed
                  ? t("task-workspace.okr_empty_snoozed")
                  : t("task-workspace.okr_empty_guidance")}
            </span>
          </div>
          <div className="flex shrink-0 items-center gap-1">
            {isMuted && canWrite && (
              <Button
                tone="secondary"
                size="sm"
                busy={busyControl === "unmute"}
                testId="tw-okr-unmute-btn"
                onClick={handleUnmute}
              >
                {t("task-workspace.okr_resume_guidance")}
              </Button>
            )}
            <IconButton
              icon="sliders"
              size={26}
              iconSize={13}
              label={t("task-workspace.okr_controls_heading")}
              active={controlsOpen}
              testId="tw-okr-controls-trigger"
              onClick={() => setControlsOpen((v) => !v)}
            />
          </div>
        </div>
        {controlsOpen && (
          <OkrControlsPanel
            controls={board.controls}
            muted={isMuted}
            canWrite={canWrite}
            busyKey={busyControl}
            onToggleControl={handleToggleControl}
            onUnmute={handleUnmute}
            onClose={() => setControlsOpen(false)}
          />
        )}
      </section>
    );
  }

  return (
    <section
      className="tw-okr-section"
      data-ui-placement={dataUiPlacement}
      data-testid="tw-okr-section"
      aria-label={t("task-workspace.okr_section_heading")}
    >
      {/* Calm flat section header */}
      <div className="tw-okr-header">
        <div className="flex min-w-0 flex-1 flex-col gap-0.5">
          <div className="flex flex-wrap items-center gap-2">
            <h3 className="tw-overview-heading">
              {t("task-workspace.okr_section_heading")}
            </h3>
            {board.cycle && (
              <span className="tw-okr-pill" data-tone={board.cycle.cycle.status === "active" ? "accent" : "muted"}>
                {phaseStatusLabel(board.cycle.cycle.phase, board.cycle.cycle.status)}
              </span>
            )}
            {board.cycle && !board.controls.target_accepted && (
              <span className="tw-okr-pill" data-tone="attention" data-testid="tw-okr-target-unaccepted-badge">
                {t("task-workspace.okr_target_pending_acceptance")}
              </span>
            )}
          </div>
          {board.cycle && (
            <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5">
              <span className="truncate text-card-title font-semibold text-ink" data-testid="tw-okr-cycle-title">
                {board.cycle.cycle.title}
              </span>
              {board.cycle.cycle.objective && (
                <span className="truncate text-submeta text-ink-2">
                  {board.cycle.cycle.objective}
                </span>
              )}
            </div>
          )}
        </div>

        <div className="flex shrink-0 items-center gap-1">
          <IconButton
            icon="retry"
            size={28}
            iconSize={13}
            label={t("task-workspace.refresh")}
            testId="tw-okr-refresh"
            onClick={reloadAll}
          />
          <IconButton
            icon="sliders"
            size={28}
            iconSize={13}
            label={t("task-workspace.okr_controls_heading")}
            active={controlsOpen}
            testId="tw-okr-controls-trigger"
            onClick={() => setControlsOpen((v) => !v)}
          />
        </div>
      </div>

      {/* Four-way independent permission controls panel */}
      {controlsOpen && (
        <OkrControlsPanel
          controls={board.controls}
          muted={isMuted}
          canWrite={canWrite}
          busyKey={busyControl}
          onToggleControl={handleToggleControl}
          onUnmute={handleUnmute}
          onClose={() => setControlsOpen(false)}
        />
      )}

      {/* Proactive guidance proposal or achieved rollover banner */}
      {guidance && (
        <OkrProposalCard
          proposal={guidance.proposal}
          canDecide={guidance.can_decide}
          proposalExpired={guidance.proposal_expired}
          cycle={board.cycle}
          review={guidance.review}
          canWrite={canWrite}
          busyAction={busyProposalAction}
          onDecide={handleDecide}
          onRollover={handleRollover}
        />
      )}

      {/* Multi-KR selector strip when a cycle tracks 2–4 key results */}
      {board.metrics.length > 1 && (
        <div
          className="tw-okr-kr-strip"
          role="tablist"
          aria-label={t("task-workspace.okr_kr_list_label")}
          data-testid="tw-okr-kr-strip"
        >
          {board.metrics.map((mb) => {
            const primary = selectPrimarySeries(mb);
            const selected = activeMetricBoard?.metric.id === mb.metric.id;
            return (
              <button
                key={mb.metric.id}
                type="button"
                role="tab"
                aria-selected={selected}
                className="tw-okr-kr-tab"
                data-testid={`tw-okr-kr-tab-${mb.metric.id}`}
                onClick={() => setSelectedMetricId(mb.metric.id)}
              >
                <span className="truncate">{mb.metric.title}</span>
                <span className="shrink-0 text-submeta text-ink-3 tabular-nums">
                  {formatOkrPercent(primary?.progress_ratio, 0)}
                </span>
              </button>
            );
          })}
        </div>
      )}

      {/* Active Key Result detail + three-state attribution + SVG trend chart */}
      {activeMetricBoard && (
        <OkrMetricCard
          metricBoard={activeMetricBoard}
          controls={board.controls}
          evidence={history?.evidence ?? []}
          timeWindow={timeWindow}
          onSelectWindow={setTimeWindow}
          onRefresh={reloadAll}
          nowMs={nowMs}
        />
      )}

      {/* Collapsible recent changes & milestones */}
      {hasCycle && (
        <OkrHistoryDisclosure
          metric={activeMetricBoard?.metric ?? null}
          entries={disclosureEntries}
          evidence={history?.evidence ?? []}
          pastCycles={pastCycles}
          historyLoaded={historyLoaded}
          historyLoading={historyLoading}
          onRequestHistory={loadHistory}
        />
      )}
    </section>
  );
}
