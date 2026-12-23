import { credentialOwner, onCredentialChange } from "./api";

/**
 * Conversation memberships proved by an authoritative `related_conversation_id` read, indexed per conversation.
 * This never rewrites `Todo.conversation_id`: a task can belong to several conversations at once, and a global
 * `/tasks` refresh replaces the wire row. The relation panels union these IDs with the row's own fields.
 */
const taskIdsByConversation = new Map<string, ReadonlySet<string>>();
const membershipListeners = new Set<() => void>();
let membershipOwner = credentialOwner();

function publishMemberships() {
  for (const listener of membershipListeners) listener();
}

/** Clear lazily too: another tab can change the stored credential before this tab's listener runs. */
function syncMembershipOwner(): void {
  const current = credentialOwner();
  if (current === membershipOwner) return;
  membershipOwner = current;
  taskIdsByConversation.clear();
}

onCredentialChange((owner) => {
  membershipOwner = owner;
  if (!taskIdsByConversation.size) return;
  taskIdsByConversation.clear();
  publishMemberships();
});

/** The task IDs scoped history proved for this conversation, if any. */
export function scopedTaskIdsForConversation(conversationId: string): ReadonlySet<string> | undefined {
  if (!conversationId) return undefined;
  syncMembershipOwner();
  return taskIdsByConversation.get(conversationId);
}

function sameIds(previous: ReadonlySet<string>, next: ReadonlySet<string>): boolean {
  if (previous.size !== next.size) return false;
  for (const id of next) if (!previous.has(id)) return false;
  return true;
}

export function noteScopedConversationTasks(conversationId: string, taskIds: Iterable<string>): void {
  if (!conversationId) return;
  syncMembershipOwner();
  const ids = [...taskIds].filter(Boolean);
  if (!ids.length) return;
  const previous = taskIdsByConversation.get(conversationId);
  if (previous && ids.every((id) => previous.has(id))) return;
  const next = new Set(previous);
  for (const id of ids) next.add(id);
  // Replace the set so useSyncExternalStore observes a new snapshot.
  taskIdsByConversation.set(conversationId, next);
  publishMemberships();
}

/**
 * Replace one conversation's proved membership with the complete ID set from a finished authoritative read.
 * An empty set removes the conversation key so the snapshot changes back to `undefined`.
 */
export function reconcileScopedConversationTasks(conversationId: string, completeIds: Iterable<string>): void {
  if (!conversationId) return;
  syncMembershipOwner();
  const next = new Set([...completeIds].filter(Boolean));
  const previous = taskIdsByConversation.get(conversationId);
  if (previous ? sameIds(previous, next) : next.size === 0) return;
  if (next.size) taskIdsByConversation.set(conversationId, next);
  else taskIdsByConversation.delete(conversationId);
  publishMemberships();
}

/**
 * Drop one task from every proved conversation except `keepConversationIds`. Use after an explicit relation
 * update whose current direct conversations are known. Deletion should normally call `forgetScopedTaskMembership`.
 */
export function invalidateScopedTaskMembership(taskId: string, keepConversationIds?: Iterable<string>): void {
  if (!taskId) return;
  const keep = keepConversationIds ? new Set([...keepConversationIds].filter(Boolean)) : undefined;
  removeFromConversations(taskId, keep, true);
}

/**
 * Forget one task's proved memberships. With `conversationIds`, only those stale conversation keys are cleared;
 * this is used when a row update removes one direct relation but leaves other conversations untouched.
 */
export function forgetScopedTaskMembership(taskId: string, conversationIds?: Iterable<string>): void {
  if (!taskId) return;
  const only = conversationIds ? new Set([...conversationIds].filter(Boolean)) : undefined;
  removeFromConversations(taskId, only, false);
}

function removeFromConversations(taskId: string, ids: ReadonlySet<string> | undefined, keep: boolean): void {
  syncMembershipOwner();
  let changed = false;
  for (const [conversationId, previous] of taskIdsByConversation) {
    if (!previous.has(taskId)) continue;
    if (ids && (keep ? ids.has(conversationId) : !ids.has(conversationId))) continue;
    const next = new Set(previous);
    next.delete(taskId);
    if (next.size) taskIdsByConversation.set(conversationId, next);
    else taskIdsByConversation.delete(conversationId);
    changed = true;
  }
  if (changed) publishMemberships();
}

export function subscribeScopedConversationMemberships(listener: () => void): () => void {
  membershipListeners.add(listener);
  return () => { membershipListeners.delete(listener); };
}

/** Test isolation: forget every proved membership without touching the credential. */
export function resetScopedConversationMemberships(): void {
  if (!taskIdsByConversation.size) return;
  taskIdsByConversation.clear();
  publishMemberships();
}
