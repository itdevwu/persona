// Named assistant behavior section inside the Background & Timeline workbench scene (#37328 Slice 3).
// Strictly reads and writes the selected assistant's `/assistant` profile (delivery destination & turn rhythm),
// completely isolated from the layout scope and public ui_placements resource above.
import { useCallback, useEffect, useState } from "react";
import { t } from "../../../i18n";
import { api, errorText } from "../../../lib/api";
import { MANAGER_HEADER } from "../../../lib/manager-choice";
import { refreshAssistant, useStore } from "../../../lib/store";
import { Loading, Switch, cx, toast } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { settingsFieldClass } from "../../settings/SettingsParts";
import type { WorkbenchManagementLink } from "../interface-layout-catalog";

interface AssistantTimelineBehaviorProfile {
  manager?: string;
  main_tasks_quiet?: boolean;
  main_background_to_notifications?: boolean;
  interject_background?: boolean;
}

const AUTOMATION_FLOW_LINK: WorkbenchManagementLink = {
  labelKey: "settings-ui-layout.tl_behavior_open_automation",
  route: { category: "automation", anchor: "conversation-flow" },
  assistantScoped: true,
};

export interface TimelineAssistantBehaviorSectionProps {
  managerId: string;
  assistantName: string;
  onJumpToAutomation?: (link: WorkbenchManagementLink, sourceLabel: string) => void;
}

export function TimelineAssistantBehaviorSection({
  managerId,
  assistantName,
  onJumpToAutomation,
}: TimelineAssistantBehaviorSectionProps) {
  const readOnlySession = useStore((s) => s.readOnlySession);
  const [profile, setProfile] = useState<AssistantTimelineBehaviorProfile | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [busyField, setBusyField] = useState<string | null>(null);

  const scopedApi: typeof api = useCallback(
    (path, init) =>
      api(path, {
        ...init,
        headers: {
          ...Object.fromEntries(new Headers(init?.headers)),
          ...(managerId ? { [MANAGER_HEADER]: managerId } : {}),
        },
      }),
    [managerId],
  );

  useEffect(() => {
    const controller = new AbortController();
    setLoading(true);
    setError("");
    setProfile(null);
    scopedApi<AssistantTimelineBehaviorProfile>("/assistant", { signal: controller.signal }).then(
      (res) => {
        if (controller.signal.aborted) return;
        setProfile(res);
        setLoading(false);
      },
      (err) => {
        if (controller.signal.aborted) return;
        setError(errorText(err));
        setLoading(false);
      },
    );
    return () => controller.abort();
  }, [scopedApi]);

  const patchProfile = useCallback(
    async <K extends keyof AssistantTimelineBehaviorProfile>(
      field: K,
      value: AssistantTimelineBehaviorProfile[K],
      opts?: { confirm?: boolean; refresh?: boolean; unconfirmedKey?: string },
    ) => {
      if (readOnlySession || busyField || !profile) return;
      const before = profile;
      setBusyField(field);
      if (!opts?.confirm) {
        setProfile((cur) => (cur ? { ...cur, [field]: value } : cur));
      }
      try {
        const res = await scopedApi<AssistantTimelineBehaviorProfile>("/assistant", {
          method: "PUT",
          json: { [field]: value },
        });
        if (opts?.confirm) {
          if ((managerId && res.manager && res.manager !== managerId) || res[field] !== value) {
            throw new Error(t(opts.unconfirmedKey ?? "settings-ui-layout.tl_behavior_save_failed"));
          }
        }
        setProfile((cur) => (cur ? { ...cur, ...res } : res));
        if (opts?.refresh) {
          void Promise.resolve(refreshAssistant()).catch(() => {});
        }
      } catch (err) {
        setProfile(before);
        toast(t("settings-ui-layout.tl_behavior_save_failed_detail", { error: errorText(err) }), "error");
      } finally {
        setBusyField(null);
      }
    },
    [busyField, managerId, profile, readOnlySession, scopedApi],
  );

  const hasDeliveryToggle = typeof profile?.main_background_to_notifications === "boolean";
  const hasQuietToggle = typeof profile?.main_tasks_quiet === "boolean";
  const hasFollowUpMode = typeof profile?.interject_background === "boolean";

  return (
    <section
      className="uil-tl-card uil-tl-behavior-card"
      data-testid="uil-timeline-behavior-section"
      data-assistant-manager={managerId}
      aria-label={t("settings-ui-layout.tl_behavior_title", { assistant: assistantName })}
    >
      <div className="uil-tl-card-head">
        <div className="uil-tl-card-title-group">
          <Icon name="spark" size={14} stroke={1.9} className="shrink-0 text-accent-ink" />
          <div className="min-w-0">
            <h3 className="uil-tl-card-title">
              {t("settings-ui-layout.tl_behavior_title", { assistant: assistantName })}
            </h3>
            <p className="uil-tl-card-desc">{t("settings-ui-layout.tl_behavior_desc")}</p>
          </div>
        </div>
        <span className="uil-tl-isolation-pill" data-testid="uil-timeline-behavior-isolation-badge">
          <Icon name="lock" size={10} />
          <span>{t("settings-ui-layout.tl_behavior_scope_badge")}</span>
        </span>
      </div>

      <div className="uil-tl-card-body">
        {loading ? (
          <div className="uil-tl-behavior-state">
            <Loading />
          </div>
        ) : error ? (
          <div className="uil-tl-behavior-state uil-tl-behavior-error" role="status">
            <Icon name="info" size={13} className="shrink-0" />
            <span>{t("settings-ui-layout.tl_behavior_unavailable", { assistant: assistantName })}</span>
          </div>
        ) : (
          <div className="uil-tl-behavior-rows">
            {hasDeliveryToggle && (
              <div className="uil-tl-behavior-row" data-testid="uil-tl-behavior-delivery-row">
                <div className="uil-tl-behavior-copy">
                  <span className="uil-tl-row-label">
                    {t("settings-ui-layout.tl_behavior_delivery_label")}
                  </span>
                  <span className="uil-tl-row-desc">
                    {t("settings-ui-layout.tl_behavior_delivery_desc")}
                  </span>
                </div>
                <Switch
                  on={Boolean(profile?.main_background_to_notifications)}
                  disabled={readOnlySession || busyField === "main_background_to_notifications"}
                  label={t("settings-ui-layout.tl_behavior_delivery_label")}
                  onChange={(on) =>
                    void patchProfile("main_background_to_notifications", on, {
                      confirm: true,
                      refresh: true,
                      unconfirmedKey: "settings-ui-layout.tl_behavior_save_failed",
                    })
                  }
                />
              </div>
            )}

            {hasQuietToggle && (
              <div className="uil-tl-behavior-row" data-testid="uil-tl-behavior-quiet-row">
                <div className="uil-tl-behavior-copy">
                  <span className="uil-tl-row-label">
                    {t("settings-ui-layout.tl_behavior_quiet_label")}
                  </span>
                  <span className="uil-tl-row-desc">
                    {t("settings-ui-layout.tl_behavior_quiet_desc")}
                  </span>
                </div>
                <Switch
                  on={Boolean(profile?.main_tasks_quiet)}
                  disabled={readOnlySession || busyField === "main_tasks_quiet"}
                  label={t("settings-ui-layout.tl_behavior_quiet_label")}
                  onChange={(on) => void patchProfile("main_tasks_quiet", on)}
                />
              </div>
            )}

            {hasFollowUpMode && (
              <div className="uil-tl-behavior-row uil-tl-behavior-row-select" data-testid="uil-tl-behavior-rhythm-row">
                <div className="uil-tl-behavior-copy">
                  <label htmlFor="uil-tl-rhythm-select" className="uil-tl-row-label">
                    {t("settings-ui-layout.tl_behavior_rhythm_label")}
                  </label>
                  <span className="uil-tl-row-desc">
                    {t("settings-ui-layout.tl_behavior_rhythm_desc")}
                  </span>
                </div>
                <select
                  id="uil-tl-rhythm-select"
                  data-testid="uil-tl-rhythm-select"
                  aria-label={t("settings-ui-layout.tl_behavior_rhythm_label")}
                  value={profile?.interject_background ? "immediate" : "queue"}
                  disabled={readOnlySession || busyField === "interject_background"}
                  className={cx(settingsFieldClass, "uil-tl-behavior-select")}
                  onChange={(e) => {
                    const nextVal = e.target.value === "immediate";
                    if (nextVal !== profile?.interject_background) {
                      void patchProfile("interject_background", nextVal, {
                        confirm: true,
                        refresh: true,
                        unconfirmedKey: "settings-ui-layout.tl_behavior_save_failed",
                      });
                    }
                  }}
                >
                  <option value="queue">{t("settings-ui-layout.tl_behavior_rhythm_queue")}</option>
                  <option value="immediate">{t("settings-ui-layout.tl_behavior_rhythm_immediate")}</option>
                </select>
              </div>
            )}

            {!hasDeliveryToggle && !hasQuietToggle && !hasFollowUpMode && (
              <div className="uil-tl-behavior-state">
                <span>{t("settings-ui-layout.tl_behavior_empty")}</span>
              </div>
            )}
          </div>
        )}

        {onJumpToAutomation && (
          <div className="uil-tl-behavior-foot">
            <button
              type="button"
              className="uil-setting-link"
              data-testid="uil-tl-open-automation"
              onClick={() =>
                onJumpToAutomation(
                  AUTOMATION_FLOW_LINK,
                  t("settings-ui-layout.scene_timeline"),
                )
              }
            >
              <span>{t("settings-ui-layout.tl_behavior_open_automation")}</span>
              <Icon name="arrowUpRight" size={11} stroke={2} />
            </button>
          </div>
        )}
      </div>
    </section>
  );
}
