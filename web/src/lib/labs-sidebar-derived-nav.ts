// Settings › Labs: 3-tab Assistant sidebar, inline derived work popover, and session lineage (#25221).
// Stored on the selected Assistant when supported so server-side/remote toggles sync across clients, falling back to
// this browser's localStorage for older managers.
import { t } from "../i18n";
import { api, ApiError } from "./api";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource, type ConfigurationUpdate } from "./configuration/contract";
import { publicPlacementsSnapshot, subscribePublicUIPlacements } from "./ui-placements-client";
import { localSidebarDerivedNavChoice, sidebarNavChoice, subscribeSidebarDerivedNav, writeSidebarDerivedNav } from "./labs";
import { MANAGER_HEADER, sameManager, shownManager } from "./manager-choice";
import { assistantReadRevision, onHubEvent, patchAssistant, refreshAssistant } from "./store";
import type { FeatureDecision } from "./types";
import { mediaMatches, NARROW, subscribeMedia } from "./viewport";

export { SIDEBAR_DERIVED_NAV_KEY, sidebarDerivedNav, useSidebarDerivedNav } from "./labs";
export const SIDEBAR_DERIVED_NAV_ID = "sidebar-derived-nav";
const FIELD = "derived_nav";
type Settings = { manager?: string; sidebar_derived_nav?: boolean; features?: FeatureDecision[] };

function snapshot(settings?: Settings, saved = false) {
  const server = settings?.sidebar_derived_nav;
  const local = localSidebarDerivedNavChoice();
  const { active, fixed } = sidebarNavChoice(publicPlacementsSnapshot(), mediaMatches(NARROW), local, server, settings?.features);
  const doc: ConfigurationDocument = {
    schema_version: CONFIGURATION_VERSION,
    id: SIDEBAR_DERIVED_NAV_ID,
    revision: `${server === undefined ? "local" : "server"}:${server ?? local}:${active}:${fixed}`,
    title: t("settings-labs.area_sidebar"),
    groups: [{
      id: "sidebar",
      title: t("settings-labs.trial"),
      fields: [{
        id: FIELD,
        kind: "toggle",
        default: false,
        ...(fixed && { read_only: true, disabled_reason: t("settings-labs.sidebar_derived_nav_layout") }),
        title: t("settings-labs.sidebar_derived_nav_title"),
        description: t("settings-labs.sidebar_derived_nav_hint"),
        details: [
          {
            title: t("settings-labs.scope"),
            description: server !== undefined ? t("settings-labs.sidebar_derived_nav_scope") : t("settings-labs.scope_browser"),
          },
          { title: t("settings-labs.activation"), description: t("settings-labs.sidebar_derived_nav_activation") },
          { title: t("settings-labs.rollback"), description: t("settings-labs.sidebar_derived_nav_rollback") },
        ],
      }],
    }],
    values: { [FIELD]: active },
    ...(saved && { notices: { [FIELD]: { kind: "info", message: t("settings-labs.sidebar_derived_nav_saved") } } }),
  };
  return { doc, settings };
}

export function sidebarDerivedNavLabsSource(manager = ""): ConfigurationSource {
  const headers = manager ? { [MANAGER_HEADER]: manager } : undefined;
  let accepted: ReturnType<typeof snapshot> | undefined;
  let readSeq = 0;
  let writing = false;
  return {
    key: manager ? `labs:${SIDEBAR_DERIVED_NAV_ID}:${manager}` : `labs:${SIDEBAR_DERIVED_NAV_ID}`,
    read: async (signal) => {
      const seq = ++readSeq;
      const state = manager ? await api<Settings>("/assistant", { headers, signal, dedupe: false }) : undefined;
      const next = snapshot(state?.manager === manager && typeof state.sidebar_derived_nav === "boolean" ? state : undefined);
      // Match the form's read ordering. Discarded reads must never change where a later edit is saved.
      if (seq === readSeq && !writing && !signal?.aborted) accepted = next;
      return next.doc;
    },
    update: async (u: ConfigurationUpdate, signal) => {
      if (!accepted || writing) throw new ConfigurationError("configuration_conflict");
      const refused = checkUpdate(accepted.doc, u);
      if (refused) throw refused;
      if (snapshot(accepted.settings).doc.revision !== u.revision) throw new ConfigurationError("configuration_conflict");
      const expected = accepted.settings?.sidebar_derived_nav;
      const reset = u.reset?.includes(FIELD);
      const value = !reset && u.changes?.[FIELD] === true;
      readSeq++;
      if (expected === undefined) {
        if (!writeSidebarDerivedNav(reset ? null : value)) throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
        accepted = snapshot();
        return accepted.doc;
      }
      const before = assistantReadRevision();
      writing = true;
      try {
        const state = await api<Settings>("/assistant", {
          method: "PUT", headers, signal,
          json: { sidebar_derived_nav: value, expected_sidebar_derived_nav: expected },
        });
        if (state.sidebar_derived_nav !== value || (state.manager && state.manager !== manager)) throw new ConfigurationError("configuration_unavailable");
        let confirmed = state;
        if (sameManager(manager, shownManager())) {
          if (before !== assistantReadRevision()) {
            // A newer GET may already include a subsequent edit. A 304 would keep the locally patched view.
            const ok = await refreshAssistant({ reconcile: {
              manager, current: () => !signal?.aborted && manager === shownManager(),
              accept: (profile) => { confirmed = profile; },
            } });
            if (!ok) throw new ConfigurationError("configuration_unavailable");
            if (confirmed.sidebar_derived_nav !== value) throw new ConfigurationError("configuration_conflict");
          } else {
            patchAssistant({ sidebar_derived_nav: value, ...(state.features && { features: state.features }) });
          }
          const local = localSidebarDerivedNavChoice();
          if (local !== null && local !== value) writeSidebarDerivedNav(value);
        }
        accepted = snapshot(confirmed, true);
        return accepted.doc;
      } catch (e) {
        if (e instanceof ApiError) throw ConfigurationError.fromBody(e.body, e.status);
        throw e;
      } finally {
        writing = false;
        readSeq++;
      }
    },
    subscribe: (changed) => {
      const offLocal = subscribeSidebarDerivedNav(changed);
      const offPlacements = subscribePublicUIPlacements(changed);
      const offMedia = subscribeMedia(NARROW, changed);
      const offHub = manager
        ? onHubEvent("assistant_settings", (event) => {
          if (event.manager === manager) changed();
        })
        : undefined;
      return () => {
        offLocal();
        offPlacements();
        offMedia();
        offHub?.();
      };
    },
  };
}
