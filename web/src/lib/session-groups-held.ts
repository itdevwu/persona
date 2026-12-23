// The session-grouping names read before the groupings load: the hub's session-list features, the Just finished key
// and the zero-count group for a held row. Moved unchanged from session-groups.ts, which re-exports them; the groupings
// themselves load with the lists that draw them.
import { t } from "../i18n";
import { baseName } from "./format";
import { listPair } from "./session-list";
import type { GroupDimension, SessionGroup, SessionPlace } from "./session-groups";

export const SESSIONS_CATALOG_FEATURE = "sessions_catalog";
/** The hub lists and counts sessions by open to-do (`todo=<id>` / `todo=none`, docs/protocol/protocol.md "Sessions by
 *  to-do", #6662). */
export const SESSIONS_TODO_FEATURE = "sessions_todo";
/** The hub selects the sidebar's quick filters on the paged list: `waiting=0|1` and `exclude_pane_source=<origin>`
 *  (docs/protocol/protocol.md "Quick filters", #6662). */
export const SESSIONS_QUICK_FILTERS_FEATURE = "sessions_quick_filters";
/** The hub lists the Just finished rows apart: `just_finished=0|1` and the counts' `just_finished`
 *  (docs/protocol/protocol.md "Just finished rows", #9751). */
export const SESSIONS_JUST_FINISHED_FEATURE = "sessions_just_finished";
/** The hub marks agent-introduced sessions, filters with `agent_introduced=0|1`, and reports `agent_introduced_unread`. */
export const SESSIONS_AGENT_INTRODUCED_FEATURE = "sessions_agent_introduced";

// A key no id, path or pair can be: the group of the rows without the attribute.
export const REST_KEY = "\u0000rest";

/** The key of a list by state's Just finished section: what a Just finished session's place says it is in. */
export const JUST_FINISHED_KEY = "just_finished";

/** Synthesize a zero-count group for a held seen row whose section left the hub's Unread groups (#19618). */
export function heldGroupForSession(
  dimension: GroupDimension,
  place: SessionPlace,
  names: { spaceName?: string; todoTitle?: string; catalog?: boolean } = {},
): SessionGroup | undefined {
  if (dimension === "machine") {
    if (!place.machine) return undefined;
    return { key: place.machine, name: place.machine, count: 0, needs: 0, places: [], filters: { machine_id: place.machine } };
  }
  if (dimension === "todo") {
    if (place.todo) {
      return { key: place.todo, name: names.todoTitle || t("lib-agent-groups.seg_todo"), count: 0, needs: 0, places: [], filters: { todo: place.todo } };
    }
    return { key: REST_KEY, name: t("lib-todos.unassigned"), count: 0, needs: 0, places: [], rest: true, filters: { todo: "none" } };
  }
  if (dimension === "group") {
    if (names.catalog) {
      const pair = listPair(place.machine, place.group);
      return {
        key: pair,
        name: place.group ? (names.spaceName || place.group) : t("paged-agents.no_space"),
        count: 0,
        needs: 0,
        rest: !place.group || undefined,
        spaceId: place.group || undefined,
        members: [pair],
        filters: { space: [pair] },
        places: [{ machine: place.machine, path: place.group ? place.project : "", count: 0 }],
      };
    }
    if (!place.group) return undefined;
    return {
      key: place.group,
      name: names.spaceName || place.group,
      count: 0,
      needs: 0,
      places: place.machine ? [{ machine: place.machine, path: place.project, count: 0 }] : [],
      filters: { group: place.group, ...(place.machine ? { machine_id: place.machine } : {}) },
    };
  }
  if (dimension === "project") {
    if (names.catalog) {
      const pair = listPair(place.machine, place.project);
      return {
        key: place.project ? pair : REST_KEY,
        name: place.project ? (baseName(place.project) || place.project) : t("paged-agents.no_folder"),
        count: 0,
        needs: 0,
        rest: !place.project || undefined,
        members: [pair],
        filters: { place: [pair] },
        places: place.project ? [{ machine: place.machine, path: place.project, count: 0 }] : [],
      };
    }
    if (!place.project) return undefined;
    return {
      key: place.project,
      name: baseName(place.project) || place.project,
      count: 0,
      needs: 0,
      places: baseName(place.project) !== place.project ? [{ machine: place.machine, path: place.project, count: 0 }] : [],
      filters: { project: place.project },
    };
  }
  return undefined;
}
