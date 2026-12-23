// What the Split Stage's session picker finds for what is typed (#39365): every session, not only the sidebar's loaded
// page. It is ⌘K's search (views/shell/overlays/Palette.tsx): the loaded rows ranked at once by ⌘K's own match, then the
// hub's ranked search (`sessions_search`, lib/runtime-search.ts) for Agents and the manager's chat search
// (`assistant_search`, lib/assistant-search.ts) for Persona chats, both asked 200 ms after the last key and cancelled by
// the next one or by closing the picker. A hub without `sessions_search` is searched through the complete list
// (lib/sessions.ts useFullAgentSessions), never the loaded page alone. Unlike ⌘K, nothing shown moves or goes when the
// hub answers: its finds are added below what is shown, so the highlighted row and Enter stay on what the person sees.
// A search that fails is asked again by itself, after 5, 10 and 20 seconds and then every 30 (the main session's choice
// of 2026-12-23: no Retry button in the picker), never while the tab is in the background or once the picker is closed;
// another query asks at once. The loaded matches stay to pick meanwhile.
import { useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../../i18n";
import type { EvidenceSnippet } from "../../../lib/agent-chatlist-filter";
import { agentSearchHit } from "../../../lib/agent-search";
import { credentialOwner, subscribeCredentialOwner } from "../../../lib/api";
import { ASSISTANT_SEARCH_FEATURE, useAssistantSearch } from "../../../lib/assistant-search";
import { isBackgroundSupervisor } from "../../../lib/background-supervisor";
import { personaChatMatch } from "../../../lib/chat-match";
import { conversationDeleted } from "../../../lib/conversation-deleted";
import { activityOf } from "../../../lib/format";
import { agentKey } from "../../../lib/pins";
import { runtimeOrder } from "../../../lib/runtime-list";
import { RUNTIME_SEARCH_FEATURE } from "../../../lib/runtime-search";
import { SESSIONS_LIST_FEATURE } from "../../../lib/session-list";
import { useFullAgentSessions } from "../../../lib/sessions";
import { searchHitSide } from "../../../lib/side-fold";
import type { SplitSessionTarget } from "../../../lib/split-stage";
import { useStore } from "../../../lib/store";
import { byTime } from "../../../lib/times";
import type { Interaction, Machine, Session } from "../../../lib/types";
import { runtimeSearchKey, useRuntimeSearch } from "../../palette/RuntimeSearch";
import { mergeRuntimeSession } from "../../palette/RuntimeSearchResults";
import * as searchSupport from "../../palette/SearchSupport";

/** Rows per group drawn from the loaded rows; the hub's finds come on top of these. */
export const PICKER_GROUP_LIMIT = 60;

/** One row of the picker: the session it shows, and what its pane opens (a hit in a side session folded under the
 *  row opens that side, as ⌘K does, lib/side-fold.ts searchHitSide). */
export interface PickerHit {
  key: string;
  s: Session;
  target: SplitSessionTarget;
  evidence?: EvidenceSnippet;
}

export interface PickerSearch {
  agents: PickerHit[];
  chats: PickerHit[];
  /** Typed, and the hub has not answered yet. */
  searching: boolean;
  /** Why everything could not be searched ("" when it was), from the first failure until a search succeeds: what is
   *  shown meanwhile is only what was loaded. */
  failed: string;
}

/** The waits before asking a failed search again, the last one repeating. */
export const PICKER_RETRY_MS = [5_000, 10_000, 20_000, 30_000] as const;

const onVisibility = (listener: () => void) => {
  document.addEventListener("visibilitychange", listener);
  return () => document.removeEventListener("visibilitychange", listener);
};
const pageShown = () => document.visibilityState !== "hidden";

const own = (s: Session, evidence?: EvidenceSnippet): PickerHit => ({ key: agentKey(s), s, target: { mid: s.machine_id, sid: s.session_id }, ...(evidence ? { evidence } : {}) });

/** Appends found rows not shown yet, after the ones that are. */
function appender(found: PickerHit[]) {
  const shown = new Map(found.map((hit, i) => [runtimeSearchKey(hit.s), i]));
  return {
    at: (s: Pick<Session, "machine_id" | "session_id">) => shown.get(runtimeSearchKey(s as Session)),
    add(hit: PickerHit) {
      const key = runtimeSearchKey(hit.s);
      if (shown.has(key)) return;
      shown.set(key, found.length);
      found.push(hit);
    },
  };
}

export function useSplitPickerSearch({ query, agents, chats, machines, preferTab }: {
  query: string;
  /** The Agents as the sidebar has them, in the order shown while nothing is typed. */
  agents: readonly Session[];
  /** The sidebar's Persona chats. */
  chats: readonly Session[];
  machines: readonly Machine[];
  preferTab: boolean;
}): PickerSearch {
  const text = query.trim();
  const features = useStore((s) => s.features);
  const pins = useStore((s) => s.pins);
  const interactions = useStore((s) => s.interactions);
  const assistant = useStore((s) => s.assistant);
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const runtime = useRuntimeSearch({
    open: true,
    jump: true,
    query: text,
    capable: features.includes(RUNTIME_SEARCH_FEATURE),
    bounded: features.includes(SESSIONS_LIST_FEATURE),
    module: searchSupport,
    loadError: "",
    owner,
  });
  const shown = useSyncExternalStore(onVisibility, pageShown, () => true);
  // a hub without the ranked search (or one that turned out not to have it): the complete list, read while typed and
  // shown (its own reads try again every few seconds after a failure, lib/sessions.ts; a hidden tab lets it go)
  const full = useFullAgentSessions(runtime.fallback && shown);
  const said = useAssistantSearch(text, features.includes(ASSISTANT_SEARCH_FEATURE) && Boolean(assistant));

  const agentHits = useMemo((): PickerHit[] => {
    if (!text) return agents.slice(0, PICKER_GROUP_LIMIT).map((s) => own(s));
    const ctx = { machines: machines as Machine[], pins, interactions: interactions as Interaction[], now: Date.now() };
    // ⌘K's rank: its match, 5 more for one not offline, then the hub's own order
    const rank = (rows: readonly Session[]) => rows
      .flatMap((s) => {
        const found = agentSearchHit(s, text, ctx, preferTab);
        return found.score ? [{ s, score: found.score + (activityOf(s) === "offline" ? 0 : 5), evidence: found.snippet }] : [];
      })
      .sort((a, b) => b.score - a.score || runtimeOrder(a.s, b.s))
      .slice(0, PICKER_GROUP_LIMIT)
      .map((hit) => own(hit.s, hit.evidence));
    const found = rank(agents);
    const rows = appender(found);
    if (runtime.fallback) for (const hit of rank(full.sessions)) rows.add(hit);
    const loaded = new Map(agents.map((s) => [runtimeSearchKey(s), s]));
    for (const hit of runtime.hits) {
      const side = searchHitSide(hit);
      const at = rows.at(hit.session);
      if (at !== undefined) {
        // shown already: it stays where it is, its pane opening the side the hub found the words in
        if (side) found[at] = { ...found[at], target: { mid: found[at].s.machine_id, sid: side }, evidence: hit.evidence ?? found[at].evidence };
        continue;
      }
      const s = mergeRuntimeSession(hit.session, loaded.get(runtimeSearchKey(hit.session)));
      rows.add({ key: agentKey(s), s, target: { mid: s.machine_id, sid: side ?? s.session_id }, ...(hit.evidence ? { evidence: hit.evidence } : {}) });
    }
    return found;
  }, [text, agents, machines, pins, interactions, preferTab, runtime.fallback, runtime.hits, full.sessions]);

  const chatHits = useMemo((): PickerHit[] => {
    if (!text) return chats.slice(0, PICKER_GROUP_LIMIT).map((s) => own(s));
    const q = text.toLowerCase();
    const found = chats
      .flatMap((s) => {
        const score = personaChatMatch(s, q, s.session_id === assistant?.main);
        return score ? [{ s, score }] : [];
      })
      .sort((a, b) => b.score - a.score || byTime(b.s.updated_at, a.s.updated_at))
      .slice(0, PICKER_GROUP_LIMIT)
      .map((hit) => own(hit.s));
    const rows = appender(found);
    // what the manager found by what was said: one not in the sidebar (archived) is the result's own row, as in ⌘K
    const known = new Map([...(assistant?.conversations ?? []), ...chats].map((c) => [c.session_id, c]));
    for (const r of said.answer?.results ?? []) {
      if (conversationDeleted(r.machine_id, r.session_id) || isBackgroundSupervisor(assistant, r.session_id)) continue;
      rows.add(own(known.get(r.session_id)
        ?? ({ machine_id: r.machine_id, session_id: r.session_id, title: r.title, cwd: "", status: "idle", assistant: true, archived: r.archived, updated_at: r.updated_at } as Session)));
    }
    return found;
  }, [text, chats, assistant, said.answer]);

  // The ranked search's own error, unless the complete list stands in for it (a hub without the search says so).
  const runtimeError = runtime.fallback ? "" : runtime.error;
  const fullError = runtime.fallback ? full.error : "";
  const failed = Boolean(text) && Boolean(runtimeError || fullError || said.failed);
  const searching = Boolean(text) && !failed && (runtime.loading || said.searching || (runtime.fallback && !full.loaded));
  // Failures in a row for this query: each waits longer before asking again; another query starts again at none.
  const [tries, setTries] = useState({ text, count: 0 });
  const count = tries.text === text ? tries.count : 0;
  const again = useRef<() => void>(() => {});
  again.current = () => {
    if (runtimeError && runtime.retryable) runtime.retry();
    if (said.failed) said.retry();
  };
  // the complete list asks again by itself; a query too long to search is not asked again
  const waiting = failed && Boolean(runtimeError && runtime.retryable || said.failed);
  useEffect(() => {
    if (!waiting || !shown) return;
    const id = setTimeout(() => {
      setTries({ text, count: count + 1 });
      again.current();
    }, PICKER_RETRY_MS[Math.min(count, PICKER_RETRY_MS.length - 1)]);
    return () => clearTimeout(id);
  }, [waiting, shown, text, count]);
  const stuck = runtimeError && !runtime.retryable ? runtimeError : "";
  return {
    agents: agentHits,
    chats: chatHits,
    searching: searching && count === 0,
    // from the first failure until an answer: asking again shows no "searching" in between
    failed: stuck || (failed || (searching && count > 0) ? t("split-stage.search_retrying") : ""),
  };
}
