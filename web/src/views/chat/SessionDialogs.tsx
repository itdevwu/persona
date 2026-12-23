// The chat's ⋯ menu dialogs: session info, rename (the agent / its space), delete, close, and the header's permission mode.
// Session info and Rename / Rename space / Delete load as chunks of their own, with their worktree cleanup beside them;
// what stays here is what the first screen uses.
import { useEffect, useRef } from "react";
import { api, errorText, sessionPath } from "../../lib/api";
import { renameUnifiedBody } from "../../lib/session-actions";
import { agentCatalogScope, assistantCatalogScope } from "../../lib/session-models";
import type { QueueStep } from "../../lib/session-panel";
import { getSession, refreshAssistant, upsertSession } from "../../lib/store";
import type { Session } from "../../lib/types";
import { toast } from "../../ui/atoms";
import { t } from "../../i18n";
import { lazyDialog } from "../LazyOverlay";

// "Session info" (iOS SessionInfoSheet, SessionInfoDialog.tsx): its own chunk, loaded on the dialog's first open, so
// its fetch and rows are not the first screen's (#8261). The same component as before for the header that draws it.
export const SessionInfoDialog = lazyDialog(() => import("./SessionInfoDialog").then((m) => m.SessionInfoDialog));

// Rename, Rename space and Delete (SessionMenuDialogs.tsx): one chunk of their own, loaded on the first open or, sooner,
// when a menu that offers one opens (preloadSessionDialogs: the chat's ⋯ menu, an Agent row's, a space's), so the click
// draws the dialog at once. Off the first screen (#10382, docs/web/web.md "First screen").
const loadMenuDialogs = () => import("./SessionMenuDialogs");
export const RenameDialog = lazyDialog(() => loadMenuDialogs().then((m) => m.RenameDialog));
export const RenameSpaceDialog = lazyDialog(() => loadMenuDialogs().then((m) => m.RenameSpaceDialog));
export const DeleteSessionDialog = lazyDialog(() => loadMenuDialogs().then((m) => m.DeleteSessionDialog));
export const SideChatDialog = lazyDialog(() => loadMenuDialogs().then((m) => m.SideChatDialog));
/** Starts loading them, once (a failed load is asked again by the next menu or open). */
export function preloadSessionDialogs(): void {
  for (const d of [RenameDialog, RenameSpaceDialog, DeleteSessionDialog, SideChatDialog]) void d.preload().catch(() => {});
}

/** Saves a new name from an in-place rename (#5421, cindy's double-click on the title, which updates at once and puts
 *  the old title back if the save fails): the header's, and a sidebar row's (#36309). Like the Rename dialog (UX review
 *  G15), the one name syncs the engine tab too where the session has one; False when nothing changed or it failed (the
 *  error toasted). */
export async function renameTitle(session: Session, title: string): Promise<boolean> {
  const body = renameUnifiedBody(session, title);
  if (!body?.title) return false;
  // the header and the list show the new name at once; the hub's push confirms it. Drawn on the session as the store
  // has it, as the Rename dialog does: a sidebar row can hold a list's copy of it
  upsertSession({ ...(getSession(session.machine_id, session.session_id) ?? session), title: body.title, ...(body.tab_name ? { slot_name: body.tab_name } : {}) });
  try {
    await api(`${sessionPath(session.machine_id, session.session_id)}/rename`, { method: "POST", json: body });
    if (session.assistant) void refreshAssistant().catch(() => {});
    return true;
  } catch (e) {
    // back to the old title/tab, unless something renamed it meanwhile
    const now = getSession(session.machine_id, session.session_id);
    if (!now || now.title === body.title) upsertSession({ ...(now ?? session), title: session.title, slot_name: session.slot_name });
    toast(t("chat-sessiondialogs.change_failed", { error: errorText(e) }), "error");
    return false;
  }
}

/** What the title's in-place field does (#5421, cindy's SessionRenameInput), in the chat's top bar and on a sidebar row
 *  (#36309), each drawing its own field, naming it "Rename" and holding its text (`value`): it takes the focus with the
 *  title selected; Enter or leaving the field (`commit`) saves, Esc (`keys`) cancels and keeps Esc from stopping the
 *  Agent. An unchanged or empty title saves nothing. */
export function useTitleEditor(session: Session, title: string, value: string, onDone: () => void) {
  const done = useRef(false);
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => {
    input.current?.focus();
    input.current?.select();
  }, []);
  const commit = () => {
    if (done.current) return;
    done.current = true;
    onDone();
    if (value.trim() && value.trim() !== title) void renameTitle(session, value);
  };
  const keys = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (e.nativeEvent.isComposing || e.nativeEvent.keyCode === 229) return;
    if (e.key === "Enter") {
      e.preventDefault();
      commit();
    } else if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      done.current = true;
      onDone();
    }
  };
  return { input, commit, keys };
}

/** Where a session's mode writes go: the signed-in account and, for the Assistant, its manager. */
export const writeScope = (s: Session) => (s.assistant && assistantCatalogScope()) || agentCatalogScope();

// The mode writes (session-mode-writes.ts): a chunk of their own, loaded when the permission menu opens or with the
// model panels (they import it), else at the first change, which then waits for it. One promise for every caller, so
// changes made while it loads run in the order they were made; a failed load is asked again by the next one.
let modeWrites: Promise<typeof import("./session-mode-writes")> | undefined;
const loadModeWrites = () => modeWrites ??= import("./session-mode-writes").catch((e: unknown) => {
  modeWrites = undefined;
  throw e;
});
/** The account or the Assistant changed while the writes loaded: the change is not sent anywhere. */
function scopeMoved(): false {
  toast(t("chat-sessiondialogs.change_scope_moved"), "error");
  return false;
}
/** The scope a change made under `clicked` is written to now: the same one, or the same account whose Assistant list had
 *  not answered at the click (on a cold start the manager joins the scope once it does: not a move). Undefined: the
 *  account or the Assistant changed. */
function scopeNow(session: Session, clicked: string): string | undefined {
  const now = writeScope(session);
  if (now === clicked) return now;
  const was = JSON.parse(clicked) as { owner?: string; manager?: string | null };
  const is = JSON.parse(now) as { owner?: string; manager?: string | null };
  return was.owner === is.owner && !was.manager ? now : undefined;
}
/** A change chosen relative to the mode shown (the Plan toggle) whose session left that mode while the writes loaded. */
function modeMoved(): false {
  toast(t("chat-sessiondialogs.change_mode_moved"), "error");
  return false;
}
/** How long a change waits for its code. A load that ends later sends nothing: the change was already called off. */
const MODE_LOAD_MS = 15_000;
type ModeWrites = typeof import("./session-mode-writes");
function withModeWrites(write: (m: ModeWrites) => Promise<boolean>): Promise<boolean> {
  return new Promise((resolve) => {
    let done = false;
    const finish = (result: Promise<boolean> | boolean) => {
      done = true;
      clearTimeout(timer);
      resolve(result);
    };
    const timer = setTimeout(() => { if (!done) finish(notLoaded()); }, MODE_LOAD_MS);
    loadModeWrites().then((m) => { if (!done) finish(write(m)); }, () => { if (!done) finish(notLoaded()); });
  });
}
// The newest permission pick for each conversation. One made while the writes load and replaced by a later pick before
// they are in is dropped unsent, as the writes drop an unsent elevation behind a newer choice.
const picks = new Map<string, object>();
/** Their chunk did not load (offline, or a page from before an update): nothing was sent and nothing was drawn ahead,
 *  so the controls still show the session as it is. Say the change did not happen and what to do about it. */
function notLoaded(): false {
  toast(t("chat-sessiondialogs.change_not_loaded"), "error");
  return false;
}
/** Starts loading the mode writes, once (a failed load is asked again by the next open or change). */
export function preloadModeWrites(): void {
  void loadModeWrites().catch(() => {});
}
type ModePatch = { permission_mode?: string; effort?: string; model?: string } | QueueStep;
/** A change is aimed when it is made: the session and its scope are read at the call, as when the writes ran here, so a
 *  slow load cannot send it to the conversation or account shown by then. `from`: the permission mode a relative change
 *  (the Plan toggle) was chosen from; the change is dropped if the session left it before the write could start. */
export function applyModes(latest: () => Session, patch: ModePatch, from?: { permission_mode?: string }): Promise<boolean> {
  const session = latest();
  const scope = writeScope(session);
  const key = JSON.stringify([scope, session.machine_id, session.session_id]);
  const pick = "permission_mode" in patch && patch.permission_mode ? {} : undefined;
  if (pick) picks.set(key, pick);
  return withModeWrites(async (m) => {
    if (pick && picks.get(key) !== pick) return false;
    const at = scopeNow(session, scope);
    if (!at) return scopeMoved();
    if (from && (getSession(session.machine_id, session.session_id) ?? session).permission_mode !== from.permission_mode) return modeMoved();
    return m.applyModes(() => session, patch, at);
  }).finally(() => {
    if (pick && picks.get(key) === pick) picks.delete(key);
  });
}

/** applyModes for one session: the composer's permission picker and model pill, the header's mode. */
export function useModeSet(session: Session) {
  const latest = useRef(session);
  latest.current = session;
  const set = (patch: ModePatch): Promise<boolean> => applyModes(() => latest.current, patch);
  const switchLauncher = (step: { launcher: string; from?: string; model?: string; effort?: string }, agent?: string): Promise<boolean> => {
    const at = latest.current;
    const scope = writeScope(at);
    return withModeWrites(async (m) => scopeNow(at, scope) ? m.switchLauncher(latest, step, agent, at) : scopeMoved());
  };
  return { set, latest, switchLauncher };
}
