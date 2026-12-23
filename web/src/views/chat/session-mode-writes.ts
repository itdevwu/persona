// The session mode writes (POST …/modes): permission mode, model, effort, launcher switch and Codex speed, with their
// per-session ordering and drawn-ahead state. Loaded when a picker opens or at the first change, and with the model
// panels that import it, not on the first screen (SessionDialogs.tsx keeps the hook and the wrappers the composer draws).
import { api, errorText, HubTimeoutError, pastHub, sessionPath } from "../../lib/api";
import { BYPASS_MODE } from "../../lib/session-actions";
import { bypassRestarts } from "../../lib/header-mode";
import { sessionLauncher, stoppedClaudeModes } from "../../lib/model-switch";
import type { QueueStep } from "../../lib/session-panel";
import { getSession, upsertSession } from "../../lib/store";
import type { Session } from "../../lib/types";
import { toast } from "../../ui/atoms";
import { t } from "../../i18n";
import { writeScope } from "./SessionDialogs";

/** The hub gives a mode call 90 seconds. Five more lets its own refusal arrive first; a lost response still ends Apply. */
const MODE_CONFIRM_MS = pastHub(90_000);

function modeChangeError(e: unknown) {
  toast(e instanceof HubTimeoutError ? t("chat-sessiondialogs.change_unconfirmed") : t("chat-sessiondialogs.change_failed", { error: errorText(e) }), "error");
}

// A second picker can open while the first request is on the wire. Serialize writes for this session only,
// including the time between unmounting a panel and opening another one. Never carry a write into a new owner.
const writes = new Map<string, Promise<unknown>>();
const permissionIntents = new Map<string, object>();
const writeKey = (s: Session, scope = writeScope(s)) => JSON.stringify([scope, s.machine_id, s.session_id]);
/** `scope`: the write's server scope as it was when the change was made (SessionDialogs.tsx reads it at the click). */
export function sessionWrite<T>(s: Session, write: (current: Session) => Promise<T>, scope = writeScope(s)): Promise<T | false> {
  const { machine_id: mid, session_id: sid } = s;
  const key = writeKey(s, scope);
  const run = () => scope === writeScope(s) ? write(getSession(mid, sid) ?? s) : Promise.resolve(false as const);
  const previous = writes.get(key);
  const result = previous ? previous.then<T | false, T | false>(run, run) : run();
  writes.set(key, result);
  const clear = () => { if (writes.get(key) === result) writes.delete(key); };
  void result.then(clear, clear);
  return result;
}

type ModePatch = { permission_mode?: string; effort?: string; model?: string } | QueueStep;
/** `scope`: as in sessionWrite. */
export function applyModes(latest: () => Session, patch: ModePatch, scope?: string): Promise<boolean> {
  const session = latest();
  const at = scope ?? writeScope(session);
  // Discard an unsent elevation if a newer permission choice is already waiting behind the same request.
  const intent = "permission_mode" in patch && patch.permission_mode ? writeKey(session, at) : undefined;
  if (intent) permissionIntents.set(intent, patch);
  return sessionWrite(session, async (base) => {
    if (intent && permissionIntents.get(intent) !== patch) return false;
    const current = () => getSession(base.machine_id, base.session_id) ?? base;
    if ("queue" in patch || "cancel_queued_model" in patch) return queueModel(current, patch);
    const mode = patch.permission_mode;
    const queueEffort = patch.effort && !patch.model && !base.assistant && base.agent === "claude" && base.pane_id && !stoppedClaudeModes(base);
    const restart = mode === BYPASS_MODE && bypassRestarts(base);
    const direct = !mode && !queueEffort;
    // A selection is not an effective permission. In particular, keep showing Full access during a downgrade.
    const drawn: Partial<Session> = mode ? {
      pending_permission_mode: restart ? undefined : mode, permission_change_failed: undefined, bypass_pending: restart,
    } : queueEffort ? { pending_effort: patch.effort, effort_change_failed: undefined } : {};
    const scope = writeScope(base);
    if (!direct) upsertSession({ ...base, ...drawn });
    try {
      const res = await api<{ applied?: string; permission_mode?: string; pending_effort?: string; queued?: boolean } | undefined>(`${sessionPath(base.machine_id, base.session_id)}/modes`, {
        method: "POST", json: queueEffort ? { ...patch, queue_effort: true } : patch, timeout: MODE_CONFIRM_MS,
      });
      if (scope !== writeScope(base)) return false;
      const now = current();
      if (res?.applied === "resume") {
        upsertSession({ ...now, ...patch, ...(patch.model !== undefined ? { requested_model: patch.model === "default" ? "" : patch.model } : {}),
          ...(mode ? { bypass_pending: undefined, pending_permission_mode: undefined } : {}) });
        toast(t("chat-sessiondialogs.saved_next_start"));
      } else if (mode && (now.pending_permission_mode === mode || (restart && now.bypass_pending))) {
        const waiting = res?.applied === "queued";
        const restarting = res?.applied === "restart" || (restart && !res?.applied);
        upsertSession({ ...now, pending_permission_mode: waiting ? mode : undefined, bypass_pending: restarting,
          permission_mode: waiting || restarting ? now.permission_mode : res?.permission_mode || (res?.applied === "now" ? mode : now.permission_mode) });
      } else if (direct) {
        // A pending reply belongs to a later turn, not the current one. A newer snapshot wins over a late reply.
        const queued = res?.queued || res?.applied === "queued";
        if (now.model !== base.model || now.effort !== base.effort || now.pending_model !== base.pending_model || now.pending_effort !== base.pending_effort) return true;
        if (queued && patch.model) {
          upsertSession({ ...now, pending_model: { model: patch.model, effort: res?.pending_effort ?? patch.effort }, pending_effort: undefined });
        } else if (res?.pending_effort || queued) {
          upsertSession({ ...now, pending_effort: res?.pending_effort ?? patch.effort });
        } else {
          upsertSession({ ...now, ...patch, ...(patch.model ? { pending_model: undefined } : {}), ...(patch.effort ? { pending_effort: undefined } : {}),
            ...(patch.model && base.requested_model !== undefined ? { requested_model: patch.model === "default" ? "" : patch.model } : {}) });
        }
      } else if (queueEffort && now.pending_effort === patch.effort) {
        const pending = res?.pending_effort || (res?.applied === "queued" || res?.queued ? patch.effort : undefined);
        upsertSession({ ...now, pending_effort: pending, effort: pending ? now.effort : patch.effort });
      }
      return true;
    } catch (e) {
      if (scope !== writeScope(base)) return false;
      const now = current();
      if (!direct && !(e instanceof HubTimeoutError)) {
        const unchanged = Object.keys(drawn).every((k) => now[k as keyof Session] === drawn[k as keyof Session]);
        if (unchanged) upsertSession({ ...now, ...Object.fromEntries(Object.keys(drawn).map((k) => [k, base[k as keyof Session]])) });
      }
      modeChangeError(e);
      return false;
    }
  }, at).finally(() => {
    if (intent && permissionIntents.get(intent) === patch) permissionIntents.delete(intent);
  });
}

/** A model picked while the session works, kept for after its turn, or the one that waits dropped (#38181, docs/protocol/
 *  protocol.md "Queuing a model change"): drawn as pending_model at once, put back if it is refused. A session that came
 *  to rest meanwhile takes the pick at once (no `queued` in the answer): drawn as its model then. */
async function queueModel(latest: () => Session, step: QueueStep): Promise<boolean> {
  const base = latest();
  const scope = writeScope(base);
  const before = base.pending_model;
  const queued = "queue" in step ? { model: step.model, ...(step.effort ? { effort: step.effort } : {}), at: new Date().toISOString() } : undefined;
  upsertSession({ ...base, pending_model: queued });
  try {
    const res = await api<{ queued?: boolean } | undefined>(`${sessionPath(base.machine_id, base.session_id)}/modes`, { method: "POST", json: step, timeout: MODE_CONFIRM_MS });
    if (scope !== writeScope(base)) return false;
    if (queued && !res?.queued && latest().pending_model === queued) upsertSession({ ...latest(), pending_model: undefined, model: queued.model, ...(queued.effort ? { effort: queued.effort } : {}) });
    return true;
  } catch (e) {
    if (scope !== writeScope(base)) return false;
    if (!(e instanceof HubTimeoutError) && latest().pending_model === queued) upsertSession({ ...latest(), pending_model: before });
    modeChangeError(e);
    return false;
  }
}

/** POST …/modes {launcher, from, model?, effort?} (#5035): another launcher records a switch that the user's next
   *  message carries out, the session's own drops one; `from` is the launcher the pick was made against, so one made on
   *  a session that switched meanwhile is refused (`switch_stale`). The pending switch shows at once (the pill's clock)
   *  and goes back to what it was if the hub says no, with its words. `agent`: the engine a launcher of the other engine
   *  runs (#5054), drawn as the node will record it (`pending_switch.agent`); it is not sent. */
/** `at`: the session the switch was made on (SessionDialogs.tsx reads it at the click). The hook's ref builds on it
 *  only while it still shows that session; a hook that moved on to another session is left alone. */
export async function switchLauncher(latest: { current: Session }, step: { launcher: string; from?: string; model?: string; effort?: string }, agent?: string, at?: Session): Promise<boolean> {
  const same = (s: Session) => Boolean(at) && s.machine_id === at!.machine_id && s.session_id === at!.session_id;
  const shown = !at || same(latest.current);
  // a hook that moved on: the switch builds on the conversation's row as it is now, not on the click-time copy
  const base = shown ? latest.current : getSession(at!.machine_id, at!.session_id) ?? at!;
  const before = base.pending_switch;
  const pending = { launcher: step.launcher, model: step.model, effort: step.effort, ...(agent ? { agent } : {}), at: new Date().toISOString() };
  const next: Session = { ...base, pending_switch: step.launcher === sessionLauncher(base) ? undefined : pending };
  upsertSession(next);
  if (shown) latest.current = next; // a step after this one builds on it before the push draws it
  try {
    await api(`${sessionPath(base.machine_id, base.session_id)}/modes`, { method: "POST", json: step, timeout: MODE_CONFIRM_MS });
    return true;
  } catch (e) {
    if (!(e instanceof HubTimeoutError)) {
      const now = !at || same(latest.current) ? latest.current : getSession(at.machine_id, at.session_id) ?? next;
      upsertSession({ ...now, pending_switch: before });
    }
    modeChangeError(e);
    return false;
  }
}

/** POST …/modes {service_tier}: Codex's speed (the Speed submenu, the model pill). Nothing is drawn ahead of it: the
 *  session's push after the agent took it owns what is shown (DESIGN_SYSTEM.md "Codex speed controls"). */
export async function setServiceTier(s: Session, tier: string): Promise<boolean> {
  try {
    await api(`${sessionPath(s.machine_id, s.session_id)}/modes`, { method: "POST", json: { service_tier: tier }, timeout: MODE_CONFIRM_MS });
    return true;
  } catch (e) {
    modeChangeError(e);
    return false;
  }
}
