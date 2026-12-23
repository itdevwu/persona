// Pre-session computer selector button, compact popover, and actionable dispatch notice line.
import { t } from "../../i18n";
import { hubLabel } from "../../lib/mesh";
import { AUTO_MACHINE } from "../../lib/plan-edits";
import type { PlacementRecommendation } from "../../lib/machine-resources";
import type { PlacementLoadState } from "../../lib/placement-recommend";
import type { Machine } from "../../lib/types";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { AnchoredPopover } from "./AnchoredPopover";
import { AGENTS_LAUNCH_MACHINE } from "./launch-bar-layout";
import type { DispatchMachineResources } from "./useDispatchResources";

export type MachineChipOption = Machine & {
  isAutoChoice?: boolean;
  headroom?: string;
  eligible?: boolean;
};

export interface MachineSelectorProps {
  open: boolean;
  anchor: HTMLElement | null;
  triggerRef: React.Ref<HTMLButtonElement>;
  hideTrigger?: boolean;
  onToggle: () => void;
  onClose: () => void;
  machines: Machine[];
  machineChips: MachineChipOption[];
  mid: string;
  pickedMachine: Machine | undefined;
  autoMachine: boolean;
  showAutoChoice: boolean;
  autoTargetName: string;
  hubFallback: boolean;
  selectedRec: PlacementRecommendation | undefined;
  headroomSummary?: string;
  workspaceLocked: boolean;
  onSelectMachine: (id: string) => void;
}

export function MachineSelector({
  open,
  anchor,
  triggerRef,
  hideTrigger = false,
  onToggle,
  onClose,
  machines,
  machineChips,
  mid,
  pickedMachine,
  autoMachine,
  showAutoChoice,
  autoTargetName,
  hubFallback,
  selectedRec,
  headroomSummary,
  workspaceLocked,
  onSelectMachine,
}: MachineSelectorProps) {
  const autoActive = showAutoChoice && autoMachine;
  const dotClass = autoActive
    ? (hubFallback ? "bg-orange" : "bg-accent")
    : !pickedMachine?.online
      ? "bg-ink-3"
      : selectedRec?.eligible === false
        ? "bg-orange"
        : "bg-green";

  const pillLabel = autoActive
    ? (autoTargetName ? t("newagent.machine_auto_recommended", { name: autoTargetName }) : t("newagent.machine_auto"))
    : (pickedMachine?.name ?? t("newagent.computer"));

  const triggerTitle = headroomSummary ? `${pillLabel} · ${headroomSummary}` : pillLabel;

  return (
    <>
      {!hideTrigger && (
        <button
          ref={triggerRef}
          type="button"
          data-testid="new-agent-machine-trigger"
          data-ui-placement={AGENTS_LAUNCH_MACHINE}
          aria-haspopup="dialog"
          aria-expanded={open}
          title={triggerTitle}
          onClick={onToggle}
          className={cx(
            "touch-hit inline-flex h-7 max-w-52 shrink-0 items-center gap-1.5 rounded-lg px-2 text-label font-medium whitespace-nowrap transition-colors duration-150",
            open
              ? "bg-hover text-ink"
              : "text-ink-2 hover:bg-hover hover:text-ink",
          )}
        >
          <span className={cx("size-2 shrink-0 rounded-full", dotClass)} />
          <span className="min-w-0 truncate">{pillLabel}</span>
          <Icon name="chevron" size={12} stroke={2.2} className="shrink-0 text-ink-3" />
        </button>
      )}

      <AnchoredPopover
        open={open}
        anchor={anchor}
        onClose={onClose}
        label={t("newagent.computer")}
        width={288}
        testId="new-agent-machine-popover"
        className="p-1.5"
      >
        <div className="px-2 pt-0.5 pb-1 text-submeta font-medium text-ink-3">
          {t("newagent.computer")}
        </div>
        <div className="flex flex-col gap-0.5">
          {machineChips.map((m) => {
            const pressed = m.isAutoChoice ? autoMachine : (showAutoChoice ? (!autoMachine && mid === m.id) : mid === m.id);
            const itemDot = m.isAutoChoice
              ? (hubFallback ? "bg-orange" : "bg-accent")
              : !m.online
                ? "bg-ink-3"
                : m.eligible === false
                  ? "bg-orange"
                  : "bg-green";
            const disabled = workspaceLocked || !m.online;
            return (
              <button
                key={m.id}
                type="button"
                aria-pressed={pressed}
                title={m.headroom || undefined}
                data-machine-chip={m.id}
                disabled={disabled}
                onClick={() => {
                  if (!(m.isAutoChoice ? autoMachine : (showAutoChoice ? (!autoMachine && m.id === mid) : m.id === mid))) {
                    onSelectMachine(m.id);
                  }
                  onClose();
                }}
                className={cx(
                  "touch-hit flex w-full items-center gap-2 rounded-control px-2 py-1.5 text-left transition-colors duration-150",
                  workspaceLocked && mid === m.id ? "disabled:opacity-100" : "disabled:opacity-45",
                  pressed ? "bg-hover text-ink" : "text-ink-2 enabled:hover:bg-hover enabled:hover:text-ink",
                )}
              >
                <span className={cx("size-2 shrink-0 rounded-full", itemDot)} />
                <span className="min-w-0 flex-1">
                  <span className="flex items-baseline gap-1.5">
                    <span className={cx("truncate text-meta leading-snug", pressed ? "font-medium text-ink" : "text-ink")}>{m.name}</span>
                    {!m.isAutoChoice && hubLabel(m, machines) && (
                      <span className="shrink-0 text-submeta text-ink-3">{hubLabel(m, machines)}</span>
                    )}
                    {!m.online && (
                      <span className="shrink-0 text-submeta text-ink-3">{t("machines.offline")}</span>
                    )}
                  </span>
                  {m.headroom && (
                    <span className={cx("block truncate text-submeta leading-tight", m.eligible === false ? "text-orange" : "text-ink-3")}>
                      {m.headroom}
                    </span>
                  )}
                </span>
                {pressed && <Icon name="check" size={14} stroke={2.4} className="shrink-0 text-ink" />}
              </button>
            );
          })}
        </div>
      </AnchoredPopover>
    </>
  );
}

export interface MachineRecommendationStripProps {
  dispatchState: PlacementLoadState<DispatchMachineResources>;
  showAutoChoice: boolean;
  autoMachine: boolean;
  autoTargetId: string;
  autoTargetName: string;
  mid: string;
  activeAutoSummary: string;
  selectedRec: PlacementRecommendation | undefined;
  selectedRecSummary: string;
  workspaceLocked: boolean;
  onSelectAuto: () => void;
}

export function MachineRecommendationStrip({
  dispatchState,
  showAutoChoice,
  autoMachine,
  autoTargetId,
  autoTargetName,
  mid,
  activeAutoSummary,
  selectedRec,
  selectedRecSummary,
  workspaceLocked,
  onSelectAuto,
}: MachineRecommendationStripProps) {
  const dispatchData = dispatchState.data;
  const canSwitchToRecommended = Boolean(
    autoTargetId && autoTargetId !== mid && !workspaceLocked,
  );
  const selectedIneligible = selectedRec?.eligible === false;

  if (dispatchState.status === "error") {
    return (
      <div
        data-testid="new-agent-machine-recommendation"
        aria-live="polite"
        role="status"
        className="flex items-center gap-x-2 px-1 text-submeta text-ink-3"
      >
        <Icon name="info" size={12} className="shrink-0 text-ink-3" />
        <span className="min-w-0 truncate">{t("newagent.machine_rec_unavailable")}</span>
        <button
          type="button"
          onClick={dispatchState.retry}
          className="touch-hit ml-auto shrink-0 whitespace-nowrap font-medium text-accent-ink hover:underline"
        >
          {t("newagent.retry")}
        </button>
      </div>
    );
  }

  if (dispatchState.status !== "ready" || !dispatchData) return null;

  if (!autoTargetId) {
    return (
      <div
        data-testid="new-agent-machine-recommendation"
        aria-live="polite"
        role="status"
        className="flex items-center gap-x-1.5 px-1 text-submeta text-orange"
      >
        <Icon name="warning" size={12} className="shrink-0 text-orange" />
        <span className="min-w-0 truncate">{t("newagent.machine_rec_no_match")}</span>
      </div>
    );
  }

  if (showAutoChoice && autoMachine) {
    if (!dispatchData.hub_fallback) return null;
    const text = activeAutoSummary
      ? t("newagent.machine_rec_hub_fallback_detail", { name: autoTargetName, summary: activeAutoSummary })
      : t("newagent.machine_rec_hub_fallback", { name: autoTargetName });
    return (
      <div
        data-testid="new-agent-machine-recommendation"
        aria-live="polite"
        role="status"
        className="flex items-center gap-x-1.5 px-1 text-submeta text-orange"
      >
        <Icon name="warning" size={12} className="shrink-0 text-orange" />
        <span className="min-w-0 truncate" title={text}>{text}</span>
      </div>
    );
  }

  if (!selectedIneligible && !canSwitchToRecommended) return null;

  const manualHint = autoTargetId !== mid ? t("newagent.machine_rec_manual_hint", { name: autoTargetName }) : "";
  const detailText = [selectedIneligible ? selectedRecSummary : "", manualHint].filter(Boolean).join(" · ");
  if (!detailText && !canSwitchToRecommended) return null;

  return (
    <div
      data-testid="new-agent-machine-recommendation"
      aria-live="polite"
      className="flex items-center gap-x-2 px-1 text-submeta"
    >
      <Icon
        name={selectedIneligible ? "warning" : "info"}
        size={12}
        className={cx("shrink-0", selectedIneligible ? "text-orange" : "text-ink-3")}
      />
      {detailText && (
        <span
          className={cx("min-w-0 truncate", selectedIneligible ? "text-orange" : "text-ink-3")}
          title={detailText}
        >
          {detailText}
        </span>
      )}
      {canSwitchToRecommended && (
        <button
          type="button"
          data-testid="new-agent-machine-rec-switch"
          onClick={onSelectAuto}
          className="touch-hit ml-auto shrink-0 whitespace-nowrap font-medium text-accent-ink hover:underline"
        >
          {t("newagent.machine_rec_switch", { name: autoTargetName || AUTO_MACHINE })}
        </button>
      )}
    </div>
  );
}
