// The wire shape of a message the composer sends: the text and inline images plus the delivery/quote/edit overrides
// the shell and the start flow share. Kept free of the Composer implementation so business pages and the start
// conversation can name the type without importing the heavy composer host.

/** Reverse-delivery override from Ctrl/⌘+Enter ("immediate" steers, "queue" queues instead of steering). */
export type FollowUpOverride = "immediate" | "queue";

export interface Outgoing {
  text: string;
  images: { mime: string; data: string }[];
  /** Ctrl/⌘+Enter hands the message over immediately through the queue's Send now action. */
  sendNow?: boolean;
  /** Single-message reverse delivery override from Ctrl/⌘+Enter. */
  followUpOverride?: FollowUpOverride;
  /** A real Quote action, not typed Markdown, a comment or an edit's restored quote (#10346): keep an earlier reader's
   *  place; already at the end, the send follows as usual. UI-only, never part of the hub's wire body. */
  quoteReply?: boolean;
  /** A confirmed refusal restores comments that target or carry an image to the composer. UI-only. */
  restoreCommentDraft?: boolean;
  /** An edit of the last message, sent after its rewind (#4605): the old prompt, which Claude may have put back in its
   *  box, cleared exactly before typing. A refusal leaves the edit in the box unsent, not as a failed bubble. */
  edit?: { clearDraft: string };
}

const composerOwnedDraftRecovery = new WeakSet<Outgoing>();
const edgeAuthRejected = new WeakSet<Outgoing>();

/** Mark an Outgoing payload created by Composer.submit so the host lets the composer own plain-draft recovery
 *  when onSend returns false, preventing duplicate writes without altering the payload's enumerable shape. */
export function markComposerDraftRecovery<T extends Outgoing>(out: T): T {
  composerOwnedDraftRecovery.add(out);
  return out;
}

export function isComposerDraftRecovery(out: Outgoing): boolean {
  return composerOwnedDraftRecovery.has(out);
}

/** Record that the host rejected this payload specifically due to edge sign-in expiry so Composer.submit can
 *  persist in-memory pasted blocks into localStorage immediately without waiting for pagehide. */
export function markEdgeAuthRejected(out: Outgoing): void {
  edgeAuthRejected.add(out);
}

export function wasEdgeAuthRejected(out: Outgoing): boolean {
  return edgeAuthRejected.has(out);
}
