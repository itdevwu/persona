// Optimistic serialized writer for pinned Persona chat (direction leader) order (#25389).
// Mirrors lib/conversation-order-save.ts: rapid drags execute in order, older responses never
// overwrite newer optimistic moves, and failures roll back and reconcile with the hub.
import { t } from "../i18n";
import { toast } from "../ui/atoms";
import { api, errorText } from "./api";
import { sameManager, shownManager, stampedHeaders } from "./manager-choice";
import { PINNED_ORDER_EVENT, pinnedOrderKey } from "./sidebar-directions";
import { getState, patchAssistant, refreshAssistant } from "./store";
import type { AssistantInfo } from "./types";

const queues = new Map<string, { tail: Promise<void>; confirmed?: string[] }>();

const same = (a: readonly string[] | undefined, b: readonly string[]) =>
  !!a && a.length === b.length && a.every((id, i) => id === b[i]);

/** Appends any saved leader IDs not present in `visibleIds` in their original relative order. */
export function mergeHiddenLeaders(visibleIds: readonly string[], saved: readonly string[] | undefined): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const id of visibleIds) {
    if (id && !seen.has(id)) {
      seen.add(id);
      out.push(id);
    }
  }
  for (const id of saved ?? []) {
    if (id && !seen.has(id)) {
      seen.add(id);
      out.push(id);
    }
  }
  return out;
}

/** Computes the complete leader ID order after moving `fromId` before (`after=false`) or after (`after=true`) `targetId`. */
export function leaderOrderAfterDrop(
  visibleIds: readonly string[],
  saved: readonly string[] | undefined,
  fromId: string,
  targetId: string,
  after: boolean,
): string[] {
  const ids = [...visibleIds];
  const fromIndex = ids.indexOf(fromId);
  const targetIndex = ids.indexOf(targetId);
  if (fromIndex < 0 || targetIndex < 0 || fromIndex === targetIndex) {
    return mergeHiddenLeaders(ids, saved);
  }
  ids.splice(fromIndex, 1);
  const nextTargetIndex = ids.indexOf(targetId);
  ids.splice(after ? nextTargetIndex + 1 : nextTargetIndex, 0, fromId);
  return mergeHiddenLeaders(ids, saved);
}

/** Computes the complete leader ID order after stepping `id` up (`-1`) or down (`1`) by one slot. */
export function leaderOrderAfterStep(
  visibleIds: readonly string[],
  saved: readonly string[] | undefined,
  id: string,
  by: -1 | 1,
): string[] {
  const at = visibleIds.indexOf(id);
  const to = at + by;
  if (at < 0 || to < 0 || to >= visibleIds.length) {
    return mergeHiddenLeaders(visibleIds, saved);
  }
  return leaderOrderAfterDrop(visibleIds, saved, id, visibleIds[to], by > 0);
}

/** Persists mixed Pinned section drag-and-drop order locally (off first screen, #32533). */
export function savePinnedOrder(manager: string | undefined, order: readonly string[]): void {
  const k = pinnedOrderKey(manager);
  const clean = [...new Set(order.map((id) => id.trim()).filter(Boolean))];
  try {
    if (clean.length) localStorage.setItem(k, JSON.stringify(clean));
    else localStorage.removeItem(k);
  } catch {}
  if (typeof window !== "undefined") window.dispatchEvent(new Event(PINNED_ORDER_EVENT));
}

export async function saveLeaderOrder(visibleOrder: string[], origin?: string): Promise<void> {
  const assistant = getState().assistant;
  const manager = origin ?? assistant?.manager ?? shownManager();
  if (!assistant || !manager || !sameManager(assistant.manager, manager)) return;
  const order = mergeHiddenLeaders(visibleOrder, assistant.leaders);
  const queue = queues.get(manager) ?? { tail: Promise.resolve(), confirmed: assistant.leaders };
  queues.set(manager, queue);
  patchAssistant({ leaders: order });
  // Keep rapid drags in invocation order. An older response must not overwrite a newer optimistic move.
  const write = queue.tail.then(async () => {
    try {
      const answer = await api<AssistantInfo>("/assistant", { method: "PUT", headers: stampedHeaders(manager), json: { leader_order: order } });
      // Calibrate with the server's authoritative leaders (handles older hubs and concurrent pin/unpin changes).
      const saved = answer.leaders ?? [];
      queue.confirmed = saved;
      const cur = getState().assistant;
      if (queue.tail === tail && cur && sameManager(cur.manager, manager) && same(cur.leaders, order)) {
        patchAssistant({ leaders: saved });
      }
    } catch (error) {
      const cur = getState().assistant;
      if (queue.tail === tail && cur && sameManager(cur.manager, manager)) {
        if (same(cur.leaders, order)) {
          patchAssistant({ leaders: queue.confirmed });
          await refreshAssistant().catch(() => {});
        }
        toast(t("conversation-order.leader_order_save_failed", { error: errorText(error) }), "error");
      }
      throw error;
    } finally {
      if (queue.tail === tail) queues.delete(manager);
    }
  });
  const tail = write.catch(() => {});
  queue.tail = tail;
  return write;
}
