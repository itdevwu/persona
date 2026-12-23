// Four-way independent OKR permission controls panel (#39544).
// Each switch patches ONLY its own boolean field with expected_revision; toggling one control
// never implicitly changes another (UI visibility / Target acceptance / Collection / Alerts).
// Explicit unmute is also exposed independently without modifying any of the four controls.
import { t } from "../../../i18n";
import { Button, Switch } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import type { OkrControls } from "../api";

export type OkrControlKey = keyof OkrControls;

export interface OkrControlsPanelProps {
  controls: OkrControls;
  muted: boolean;
  canWrite: boolean;
  busyKey: OkrControlKey | "unmute" | null;
  onToggleControl: (key: OkrControlKey, value: boolean) => void;
  onUnmute: () => void;
  onClose: () => void;
}

interface ControlItemMeta {
  key: OkrControlKey;
  titleKey: string;
  descKey: string;
}

const CONTROL_ITEMS: readonly ControlItemMeta[] = [
  {
    key: "ui_visible",
    titleKey: "task-workspace.okr_ctrl_ui_visible",
    descKey: "task-workspace.okr_ctrl_ui_visible_desc",
  },
  {
    key: "target_accepted",
    titleKey: "task-workspace.okr_ctrl_target_accepted",
    descKey: "task-workspace.okr_ctrl_target_accepted_desc",
  },
  {
    key: "collection_authorized",
    titleKey: "task-workspace.okr_ctrl_collection_authorized",
    descKey: "task-workspace.okr_ctrl_collection_authorized_desc",
  },
  {
    key: "alerts_subscribed",
    titleKey: "task-workspace.okr_ctrl_alerts_subscribed",
    descKey: "task-workspace.okr_ctrl_alerts_subscribed_desc",
  },
];

export function OkrControlsPanel({
  controls,
  muted,
  canWrite,
  busyKey,
  onToggleControl,
  onUnmute,
  onClose,
}: OkrControlsPanelProps) {
  return (
    <div
      className="tw-okr-controls-panel"
      role="region"
      aria-label={t("task-workspace.okr_controls_heading")}
      data-testid="tw-okr-controls-panel"
    >
      <div className="flex items-center justify-between gap-2">
        <div className="flex min-w-0 flex-col gap-0.5">
          <h4 className="text-meta font-semibold text-ink">
            {t("task-workspace.okr_controls_heading")}
          </h4>
          <p className="text-submeta text-ink-3">
            {t("task-workspace.okr_controls_hint")}
          </p>
        </div>
        <Button tone="quiet" size="sm" onClick={onClose} testId="tw-okr-controls-close">
          {t("task-workspace.dismiss")}
        </Button>
      </div>

      <div className="tw-okr-controls-list">
        {CONTROL_ITEMS.map((item) => {
          const checked = controls[item.key];
          const label = t(item.titleKey);
          return (
            <div
              key={item.key}
              className="tw-okr-control-row"
              data-testid={`tw-okr-control-${item.key}`}
            >
              <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                <span className="text-meta font-medium text-ink">{label}</span>
                <span className="text-submeta text-ink-3">{t(item.descKey)}</span>
              </div>
              <Switch
                on={checked}
                disabled={!canWrite || busyKey !== null}
                label={label}
                onChange={(next) => onToggleControl(item.key, next)}
              />
            </div>
          );
        })}
      </div>

      {muted && (
        <div className="tw-okr-unmute-row" data-testid="tw-okr-controls-unmute-row">
          <div className="flex min-w-0 items-center gap-2 text-submeta text-ink-2">
            <Icon name="bellOff" size={14} className="shrink-0 text-ink-3" />
            <span>{t("task-workspace.okr_muted_status")}</span>
          </div>
          {canWrite && (
            <Button
              tone="secondary"
              size="sm"
              busy={busyKey === "unmute"}
              disabled={busyKey !== null}
              testId="tw-okr-controls-unmute"
              onClick={onUnmute}
            >
              {t("task-workspace.okr_resume_guidance")}
            </Button>
          )}
        </div>
      )}
    </div>
  );
}
