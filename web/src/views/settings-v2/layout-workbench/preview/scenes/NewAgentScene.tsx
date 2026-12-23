// Pure New Agent preview scene (`core/agents.launch-bar`; lazy-loaded on scene selection).
// Mirrors the real centered /agents/new canvas (StagedNewAgentPage.tsx) with a frameless
// pre-session launch strip, expandable Options menu, muted execution route line, and recent setups.
import { useEffect, useState } from "react";
import { t } from "../../../../../i18n";
import { cx } from "../../../../../ui/atoms";
import { Icon } from "../../../../../ui/icons";
import { MenuRowFace, menuRowClass } from "../../../../SidebarLazyAtoms";
import type { ResolvedWorkbenchItem } from "../../../interface-layout-model";
import {
  createPickItem,
  entryOf,
  PreviewZone,
  visibleForBar,
  type PreviewSceneCommonProps,
} from "../previewShared";

const LAUNCH_REGION = "core/agents.launch-bar";
const LAUNCH_RECENT_SETUPS_ID = "core/agents.launch-recent-setups";
const LAUNCH_EMPTY_START_ID = "core/agents.launch-empty-start";
const LAUNCH_PICKER_IDS = new Set([
  "core/agents.launch-machine",
  "core/agents.launch-workspace",
  "core/agents.launch-engine-host",
]);

const LAUNCH_GHOST_CLASS =
  "inline-flex h-7 shrink-0 items-center gap-1.5 rounded-lg px-2 text-label font-medium whitespace-nowrap text-ink-2 transition-colors duration-150 hover:bg-hover hover:text-ink";

function launchStripLabel(entry: ResolvedWorkbenchItem): string {
  switch (entry.item.id) {
    case "core/agents.launch-machine":
      return t("newagent.machine_auto_recommended", { name: "macbook-pro" });
    case "core/agents.launch-workspace":
      return "~/workspace/persona";
    case "core/agents.launch-empty-start":
      return t("newagent.quick_empty_start");
    default:
      return t(entry.item.titleKey);
  }
}

export function NewAgentScene({
  formFactor,
  regionsById,
  activeRegionId,
  focusedItemId,
  showHidden,
  onSelectZone,
  onSelectItem,
}: PreviewSceneCommonProps) {
  const [expanded, setExpanded] = useState(false);
  const pickItem = createPickItem(onSelectItem);
  const isCompact = formFactor === "compact";

  useEffect(() => {
    if (!expanded) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") setExpanded(false);
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [expanded]);

  const region = regionsById.get("core/agents.launch-bar")!;
  const split = visibleForBar(region.items, showHidden, region.limit);
  const barExposed = split.exposed.filter((entry) => entry.item.id !== LAUNCH_RECENT_SETUPS_ID);
  const overflowIds = new Set(split.overflow.map((entry) => entry.item.id));
  const menuOverflowCount = split.overflow.filter((entry) => entry.item.id !== LAUNCH_RECENT_SETUPS_ID).length;

  const machineEntry = entryOf(region, "core/agents.launch-machine");
  const workspaceEntry = entryOf(region, "core/agents.launch-workspace");
  const emptyStartEntry = entryOf(region, "core/agents.launch-empty-start");
  const recentSetupsEntry = entryOf(region, "core/agents.launch-recent-setups");
  const worktreeEntry = entryOf(region, "core/agents.launch-worktree");
  const compareRunsEntry = entryOf(region, "core/agents.launch-compare-runs");
  const projectDocEntry = entryOf(region, "core/agents.launch-project-document");
  const engineHostEntry = entryOf(region, "core/agents.launch-engine-host");

  const shown = (entry: ResolvedWorkbenchItem | undefined): boolean => {
    if (!entry) return false;
    if (entry.item.id === LAUNCH_RECENT_SETUPS_ID) {
      return entry.visibility !== "hidden" || showHidden;
    }
    return overflowIds.has(entry.item.id);
  };

  const toggleExpanded = (e: React.MouseEvent<HTMLButtonElement>) => {
    e.stopPropagation();
    onSelectZone(LAUNCH_REGION, null);
    setExpanded((prev) => !prev);
  };

  const menuOpen = expanded && menuOverflowCount > 0;

  return (
    <div
      className="flex h-full min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-page text-ink"
      data-testid="uil-preview-new-agent"
      data-compact={isCompact ? "true" : undefined}
    >
      <div
        className={cx(
          "flex min-h-0 flex-1 flex-col overflow-y-auto",
          isCompact ? "px-3.5 py-6" : "px-6 py-8",
        )}
      >
        <div className="mx-auto my-auto flex w-full max-w-xl shrink-0 flex-col items-center gap-5 pb-6">
          {/* Centered New Agent Hero (mirrors StagedNewAgentPage.tsx) */}
          <div aria-hidden="true" className="flex flex-col items-center text-center">
            <span className="mb-3 flex size-9 items-center justify-center rounded-xl border border-line bg-surface text-ink-2 shadow-hairline">
              <Icon name="robot" size={18} stroke={1.8} />
            </span>
            <h1 className="m-0 text-xl font-semibold tracking-tight text-ink">
              {t("newagent.title")}
            </h1>
            <p className="mt-1.5 mb-0 max-w-md text-meta text-ink-2">
              {t("newagent.staged_subtitle")}
            </p>
          </div>

          {/* Centered Composer Card + Pre-Session Launch Bar */}
          <div className="flex w-full min-w-0 flex-col gap-2">
            {/* Decorative staged composer matching /agents/new */}
            <div
              aria-hidden="true"
              className="flex flex-col gap-2 rounded-card border border-line bg-surface p-2.5 shadow-card"
            >
              <div className="min-h-12 px-2 pt-1 text-sm leading-relaxed text-ink-3">
                {t("newagent.prompt_placeholder")}
              </div>
              <div className="flex items-center gap-1 pt-0.5">
                <span className="flex size-8 shrink-0 items-center justify-center rounded-full text-ink-2">
                  <Icon name="plus" size={16} stroke={2} />
                </span>
                <span className="inline-flex h-7 items-center gap-1 rounded-lg px-2 text-label font-medium text-ink-2">
                  <Icon name="shield" size={12} stroke={2} className="shrink-0 text-ink-3" />
                  <span>{t("lib-session-actions.mode_bypass_permissions")}</span>
                  <Icon name="chevron" size={11} stroke={2.2} className="shrink-0 text-ink-3" />
                </span>
                <div className="ml-auto flex min-w-0 items-center gap-2">
                  <span className="truncate rounded-control px-1.5 py-0.5 text-label font-medium text-ink-2">
                    Claude Sonnet 4.5
                  </span>
                  <span className="flex size-8 shrink-0 items-center justify-center rounded-full bg-ink/85 text-surface">
                    <Icon name="up" size={15} stroke={2.4} />
                  </span>
                </div>
              </div>
            </div>

            {/* Governed core/agents.launch-bar directly below the composer */}
            {region && (
              <PreviewZone
                regionId={LAUNCH_REGION}
                activeRegionId={activeRegionId}
                focusedItemId={focusedItemId}
                onSelectZone={onSelectZone}
                className={cx("flex w-full flex-col gap-2 px-0.5 py-0.5", menuOpen && "z-30")}
              >
                <div className="flex flex-wrap items-center gap-1">
                  {barExposed.map((entry) => {
                    const isMachine = entry.item.id === "core/agents.launch-machine";
                    const isEmptyStart = entry.item.id === LAUNCH_EMPTY_START_ID;
                    const isPicker = LAUNCH_PICKER_IDS.has(entry.item.id);
                    return (
                      <button
                        key={entry.item.id}
                        type="button"
                        className={cx(
                          LAUNCH_GHOST_CLASS,
                          isEmptyStart && !isCompact && "order-last ml-auto",
                        )}
                        data-ui-placement={entry.item.id}
                        data-ui-protected={entry.item.hostProtected ? "true" : undefined}
                        data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                        data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                        onClick={pickItem(LAUNCH_REGION, entry.item.id)}
                      >
                        {isMachine ? (
                          <span aria-hidden="true" className="size-2 shrink-0 rounded-full bg-accent" />
                        ) : (
                          <Icon name={entry.item.icon} size={13} className="shrink-0 text-ink-3" />
                        )}
                        <span className={cx("truncate", entry.item.id === "core/agents.launch-workspace" && "font-mono text-submeta")}>
                          {launchStripLabel(entry)}
                        </span>
                        {isPicker && (
                          <Icon name="chevron" size={11} stroke={2.2} className="shrink-0 text-ink-3" />
                        )}
                      </button>
                    );
                  })}

                  {menuOverflowCount > 0 && (
                    <div className="relative">
                      <button
                        type="button"
                        aria-label={t("newagent.more_options")}
                        aria-haspopup="menu"
                        aria-expanded={menuOpen}
                        data-testid="uil-new-agent-launch-more"
                        className={cx(LAUNCH_GHOST_CLASS, menuOpen && "bg-hover text-ink")}
                        onClick={toggleExpanded}
                      >
                        <Icon name="sliders" size={13} className="shrink-0 text-ink-3" />
                        <span>{t("newagent.more_options")}</span>
                        <span className="rounded-chip bg-field px-1.5 py-px text-submeta tabular-nums text-ink-3">
                          {menuOverflowCount}
                        </span>
                      </button>
                      {menuOpen && (
                        <div
                          role="menu"
                          data-testid="uil-new-agent-launch-menu"
                          className="absolute top-full left-0 z-50 mt-1.5 flex min-w-52 flex-col rounded-card border border-line bg-surface p-1.5 shadow-overlay"
                        >
                          {shown(machineEntry) && (
                            <button
                              type="button"
                              role="menuitem"
                              className={menuRowClass({ className: "h-7 px-2 text-label" })}
                              data-ui-placement="core/agents.launch-machine"
                              data-ui-focused={focusedItemId === "core/agents.launch-machine" ? "true" : undefined}
                              onClick={pickItem("core/agents.launch-bar", "core/agents.launch-machine")}
                            >
                              <MenuRowFace icon={machineEntry!.item.icon} label={t(machineEntry!.item.titleKey)} />
                            </button>
                          )}
                          {shown(workspaceEntry) && (
                            <button
                              type="button"
                              role="menuitem"
                              className={menuRowClass({ className: "h-7 px-2 text-label" })}
                              data-ui-placement="core/agents.launch-workspace"
                              data-ui-focused={focusedItemId === "core/agents.launch-workspace" ? "true" : undefined}
                              onClick={pickItem("core/agents.launch-bar", "core/agents.launch-workspace")}
                            >
                              <MenuRowFace icon={workspaceEntry!.item.icon} label={t(workspaceEntry!.item.titleKey)} />
                            </button>
                          )}
                          {shown(worktreeEntry) && (
                            <button
                              type="button"
                              role="menuitem"
                              className={menuRowClass({ className: "h-7 px-2 text-label" })}
                              data-ui-placement="core/agents.launch-worktree"
                              data-ui-focused={focusedItemId === "core/agents.launch-worktree" ? "true" : undefined}
                              onClick={pickItem("core/agents.launch-bar", "core/agents.launch-worktree")}
                            >
                              <MenuRowFace icon={worktreeEntry!.item.icon} label={t(worktreeEntry!.item.titleKey)} />
                            </button>
                          )}
                          {shown(compareRunsEntry) && (
                            <button
                              type="button"
                              role="menuitem"
                              className={menuRowClass({ className: "h-7 px-2 text-label" })}
                              data-ui-placement="core/agents.launch-compare-runs"
                              data-ui-focused={focusedItemId === "core/agents.launch-compare-runs" ? "true" : undefined}
                              onClick={pickItem("core/agents.launch-bar", "core/agents.launch-compare-runs")}
                            >
                              <MenuRowFace icon={compareRunsEntry!.item.icon} label={t(compareRunsEntry!.item.titleKey)} />
                            </button>
                          )}
                          {shown(projectDocEntry) && (
                            <button
                              type="button"
                              role="menuitem"
                              className={menuRowClass({ className: "h-7 px-2 text-label" })}
                              data-ui-placement="core/agents.launch-project-document"
                              data-ui-focused={focusedItemId === "core/agents.launch-project-document" ? "true" : undefined}
                              onClick={pickItem("core/agents.launch-bar", "core/agents.launch-project-document")}
                            >
                              <MenuRowFace icon={projectDocEntry!.item.icon} label={t(projectDocEntry!.item.titleKey)} />
                            </button>
                          )}
                          {shown(engineHostEntry) && (
                            <button
                              type="button"
                              role="menuitem"
                              className={menuRowClass({ className: "h-7 px-2 text-label" })}
                              data-ui-placement="core/agents.launch-engine-host"
                              data-ui-focused={focusedItemId === "core/agents.launch-engine-host" ? "true" : undefined}
                              onClick={pickItem("core/agents.launch-bar", "core/agents.launch-engine-host")}
                            >
                              <MenuRowFace icon={engineHostEntry!.item.icon} label={t(engineHostEntry!.item.titleKey)} />
                            </button>
                          )}
                          {shown(emptyStartEntry) && (
                            <button
                              type="button"
                              role="menuitem"
                              className={menuRowClass({ className: "h-7 px-2 text-label" })}
                              data-ui-placement="core/agents.launch-empty-start"
                              data-ui-focused={focusedItemId === "core/agents.launch-empty-start" ? "true" : undefined}
                              onClick={pickItem("core/agents.launch-bar", "core/agents.launch-empty-start")}
                            >
                              <MenuRowFace icon={emptyStartEntry!.item.icon} label={t(emptyStartEntry!.item.titleKey)} />
                            </button>
                          )}
                        </div>
                      )}
                    </div>
                  )}
                </div>

                {/* Muted execution route summary line matching ExecutionCheck compact state */}
                <div
                  aria-hidden="true"
                  className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5 px-1 text-submeta text-ink-3"
                >
                  <span>{t("execution.route_show")}</span>
                  <span>·</span>
                  <span>Claude Code</span>
                  <span>·</span>
                  <span>{t("execution.channel_native", { runtime: "Claude Code" })}</span>
                </div>

                {/* Lightweight Recent Setups placeholder card beneath the launch bar */}
                {shown(recentSetupsEntry) && (
                  <div className="mt-3 flex w-full flex-col gap-1.5">
                    <div aria-hidden="true" className="px-0.5 text-submeta font-medium text-ink-3">
                      {t("newagent.recent_setups")}
                    </div>
                    <button
                      type="button"
                      className="flex w-full items-center justify-between gap-3 rounded-card border border-line bg-surface px-3 py-2 text-left shadow-hairline transition-colors duration-150 hover:border-line-strong hover:bg-hover"
                      data-ui-placement="core/agents.launch-recent-setups"
                      data-ui-focused={focusedItemId === "core/agents.launch-recent-setups" ? "true" : undefined}
                      data-ui-ghost={showHidden && recentSetupsEntry?.visibility === "hidden" ? "true" : undefined}
                      onClick={pickItem("core/agents.launch-bar", "core/agents.launch-recent-setups")}
                    >
                      <span className="flex min-w-0 flex-col gap-0.5">
                        <span className="flex min-w-0 items-baseline gap-1.5 text-label">
                          <span className="truncate font-medium text-ink">persona</span>
                          <span className="shrink-0 text-ink-3">·</span>
                          <span className="truncate text-ink-2">macbook-pro</span>
                        </span>
                        <span className="truncate text-submeta text-ink-3">
                          Claude Code · Claude Sonnet 4.5 · {t("lib-session-actions.mode_bypass_permissions")}
                        </span>
                      </span>
                      <Icon name="clock" size={13} className="shrink-0 text-ink-3" />
                    </button>
                  </div>
                )}
              </PreviewZone>
            )}
          </div>
        </div>
      </div>
    </div>
  );
}
