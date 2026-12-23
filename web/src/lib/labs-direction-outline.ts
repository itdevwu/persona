// Settings › Labs › Direction question outline (#38708). Kept in this browser: off, Overview, conversations, direction
// pages and the message bar look as they did before the outline, and nothing about it is read from the hub.
import { t } from "../i18n";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource, type ConfigurationUpdate } from "./configuration/contract";
import { directionOutlineLab, subscribeDirectionOutlineLab, writeDirectionOutlineLab } from "./labs";

export const DIRECTION_OUTLINE_ID = "direction-outline";
const FIELD = "direction_outline";

function document_(): ConfigurationDocument {
  const enabled = directionOutlineLab();
  return {
    schema_version: CONFIGURATION_VERSION,
    id: DIRECTION_OUTLINE_ID,
    revision: String(enabled),
    title: t("settings-labs.area_direction_outline"),
    groups: [{ id: "direction-outline", title: t("settings-labs.trial"), fields: [{
      id: FIELD, kind: "toggle", default: false,
      title: t("settings-labs.direction_outline_title"), description: t("settings-labs.direction_outline_hint"),
      details: [
        { title: t("settings-labs.scope"), description: t("settings-labs.scope_browser") },
        { title: t("settings-labs.activation"), description: t("settings-labs.direction_outline_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.direction_outline_rollback") },
      ],
    }] }],
    values: { [FIELD]: enabled },
  };
}

export function directionOutlineLabsSource(): ConfigurationSource {
  return {
    key: `labs:${DIRECTION_OUTLINE_ID}`,
    read: async () => document_(),
    update: async (u: ConfigurationUpdate) => {
      const refused = checkUpdate(document_(), u);
      if (refused) throw refused;
      const next = u.reset?.includes(FIELD) ? false : u.changes?.[FIELD] === true;
      if (!writeDirectionOutlineLab(next)) throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
      return document_();
    },
    subscribe: subscribeDirectionOutlineLab,
  };
}
