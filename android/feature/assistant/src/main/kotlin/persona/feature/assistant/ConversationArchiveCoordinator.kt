package persona.feature.assistant

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.drop
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlin.coroutines.CoroutineContext
import kotlin.coroutines.EmptyCoroutineContext
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantRepository
import persona.core.contracts.api.AssistantSnapshot
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.FeedbackAction
import persona.core.designsystem.FeedbackNotice
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.Haptic
import persona.core.designsystem.JToastState
import persona.core.designsystem.UndoToastMillis

/**
 * The archive/undo state machine shared by every Android archive entry point (#33698).
 *
 * The row hides and the tap haptic fire before the hub call, and an Undo notice is shown immediately. Undo is race
 * proof: it restores the row and selection at once and, when the archive is still in flight, waits for it to settle
 * before deciding whether an unarchive call is needed. The repository's own archive fencing orders the matching
 * `beginConversationArchive` intents, so an undo that lands while the archive POST is pending replaces that intent.
 *
 * Every gesture for one [SessionKey] carries a monotonic [Handle.generation]. A newer archive supersedes older
 * handles: stale coroutines stop touching masks, navigation and errors. Write phases for the same key are serialized
 * through [Handle.archiveWriteDone] / [Handle.undoWriteDone] so archive and unarchive POSTs can never overtake each
 * other. A failed unarchive reconciles against the authoritative snapshot instead of waiting on a convergence that
 * can never become true when the hub already restored the conversation.
 *
 * The class is free of Android `Resources` and Compose state: the host supplies the words, the masks and the navigation,
 * which lets the state machine run in a plain coroutine test.
 */
internal class ConversationArchiveCoordinator(
    private val scope: CoroutineScope,
    private val repository: AssistantRepository,
    private val management: AssistantManagement?,
    private val haptics: (Haptic) -> Unit,
    private val feedback: AppFeedback?,
    private val toast: JToastState,
    private val presentError: (Exception) -> Unit,
    /**
     * The context every view interaction and error callback resumes on. Production passes the main dispatcher because
     * [scope] is the hub-backed multi-thread IO scope; plain coroutine tests leave [EmptyCoroutineContext] so the
     * callbacks stay on the test scheduler.
     */
    private val uiContext: CoroutineContext = EmptyCoroutineContext,
) {
    /** The view-mask and navigation effects one archive gesture asks its host to perform. */
    internal class Interaction(
        /** Add the optimistic hidden mask and cancel any restoring mask. */
        val hide: () -> Unit,
        /** Remove the optimistic hidden mask immediately (undo or a failed archive). */
        val reveal: () -> Unit,
        /** Release the optimistic mask once the hub snapshot has converged on the archive. */
        val commit: () -> Unit,
        /** Whether the archived conversation is the one currently open. */
        val isActive: () -> Boolean,
        /**
         * Move the open pane to the adjacent conversation, or to Main / the blank new-chat page when there is no next
         * one. Returns the automatic landing key (null when the host opens the blank new-chat page).
         */
        val moveAway: () -> SessionKey?,
        /** Move the open pane back to the archived conversation (undo or failed archive). */
        val moveBack: () -> Unit,
        /**
         * Whether the pane is still on the automatic [moveAway] landing [Handle.movedTo]. A user who navigated away
         * manually must not be pulled back by a late failure rollback. Defaults to `true` for simple fakes.
         */
        val isShowing: (SessionKey?) -> Boolean = { true },
    )

    internal inner class Handle(
        val key: SessionKey,
        val generation: Long,
        val interaction: Interaction,
    ) {
        /** Completes once the archive's `beginConversationArchive(key, true)` has registered its fence. */
        val beginRegistered = CompletableDeferred<Unit>()
        /** `true` once the archive hub call and its finisher settled successfully; `false` on failure/cancellation. */
        val archiveSettled = CompletableDeferred<Boolean>()
        /**
         * Completes when the archive write phase (fence + archive POST + finisher) settled. It deliberately excludes
         * the refresh and convergence wait so a successor can order its write behind this one without waiting on UI
         * convergence.
         */
        val archiveWriteDone = CompletableDeferred<Unit>()

        /** Completes when the undo write/fence phase settled; created synchronously by [ConversationArchiveCoordinator.undo]. */
        @Volatile var undoWriteDone: CompletableDeferred<Unit>? = null

        /** Completed synchronously by undo to wake an in-flight archive convergence wait immediately. */
        val undoSignal = CompletableDeferred<Unit>()
        /** Completed when a newer archive for the same key supersedes this handle. */
        val supersededSignal = CompletableDeferred<Unit>()

        @Volatile var undoRequested: Boolean = false
        @Volatile var undoStarted: Boolean = false
        @Volatile var navigatedAway: Boolean = false
        /** The key [Interaction.moveAway] landed on, used to detect whether the user later navigated elsewhere. */
        @Volatile var movedTo: SessionKey? = null

        /** Wait for this handle's archive write and, when an undo started, its undo write phase. */
        suspend fun awaitWritesSettled() {
            archiveWriteDone.await()
            val undoDone = synchronized(stateLock) { undoWriteDone }
            undoDone?.await()
        }
    }

    private val stateLock = Any()
    private var nextGeneration: Long = 0L
    private val latestGeneration = HashMap<SessionKey, Long>()
    private val activeHandles = HashMap<SessionKey, Handle>()

    private fun isCurrent(handle: Handle): Boolean = synchronized(stateLock) {
        latestGeneration[handle.key] == handle.generation
    }

    private fun isCurrentAndNotUndone(handle: Handle): Boolean = synchronized(stateLock) {
        latestGeneration[handle.key] == handle.generation && !handle.undoRequested
    }

    private fun completeUndoWriteDone(handle: Handle) {
        synchronized(stateLock) { handle.undoWriteDone?.complete(Unit) }
    }

    /** True when the snapshot has no live (present and unarchived) row for [key]: absent means archived. */
    private fun isArchivedIn(snapshot: AssistantSnapshot, key: SessionKey): Boolean =
        snapshot.conversations.none { it.key == key && !it.archived }

    /** Start one optimistic archive. Returns the handle the Undo action closes over. */
    fun archive(
        key: SessionKey,
        archivedWord: String,
        undoWord: String,
        interaction: Interaction,
    ): Handle {
        // The coordinator scope may be multi-threaded (Dispatchers.IO), so the generation map and active-handle map
        // are updated atomically with the handle registration. The supersede signal is completed after the lock is
        // released so a woken coroutine can never re-enter the lock while this thread still holds it.
        val (handle, previous) = synchronized(stateLock) {
            val generation = ++nextGeneration
            latestGeneration[key] = generation
            val created = Handle(key, generation, interaction)
            val prior = activeHandles.put(key, created)
            created to prior
        }
        previous?.supersededSignal?.complete(Unit)
        interaction.hide()
        haptics(Haptic.Tap)
        if (interaction.isActive()) {
            handle.navigatedAway = true
            handle.movedTo = interaction.moveAway()
        }
        showUndoNotice(handle, archivedWord, undoWord)
        scope.launch { runArchive(handle, previous) }
        return handle
    }

    /** Undo the archive represented by [handle]; stale or repeated calls are no-ops. */
    fun undo(handle: Handle) {
        // The check-and-register must be one atomic step against a finishing archive's finally cleanup; otherwise the
        // cleanup could remove the undo's freshly re-registered handle and break same-key write serialization.
        val accepted = synchronized(stateLock) {
            if (handle.undoStarted || latestGeneration[handle.key] != handle.generation) {
                false
            } else {
                handle.undoStarted = true
                handle.undoRequested = true
                handle.undoWriteDone = CompletableDeferred()
                // Re-register even when runArchive already finished and removed itself, so an archive that starts while
                // this undo is in flight finds this handle as `previous` and serializes behind undoWriteDone.
                activeHandles[handle.key] = handle
                true
            }
        }
        if (!accepted) return
        handle.undoSignal.complete(Unit)
        // Restore the row and, when the archive moved the open pane, bring the conversation back immediately. These
        // run on the caller's (main) thread; async coordinator callbacks resume on [uiContext].
        handle.interaction.reveal()
        if (handle.navigatedAway) handle.interaction.moveBack()
        scope.launch { runUndo(handle) }
    }

    private fun showUndoNotice(handle: Handle, archivedWord: String, undoWord: String) {
        val action = FeedbackAction(undoWord) { undo(handle) }
        // The shell's feedback gate owns presentation when it accepts the styled action notice. Otherwise the page's own
        // toast host renders it; an action keeps the notice for at least [UndoToastMillis].
        val presentedByShell = feedback?.notice(archivedWord, action, FeedbackStyle.Success) == true
        if (!presentedByShell) {
            toast.show(FeedbackNotice(
                message = archivedWord,
                action = action,
                style = FeedbackStyle.Success,
                durationMillis = UndoToastMillis,
            ))
        }
    }

    private suspend fun runArchive(handle: Handle, previous: Handle?) {
        // The outer finally settles every waiter signal no matter where cancellation or an exception lands, including
        // cancellation while waiting on the predecessor's writes, so a successor or a paired undo can never hang.
        try {
            val api = management
            if (api == null) {
                // No hub write is possible: settle the waits and roll the optimistic mask back. The production caller
                // guards this, but keeping the state machine sound on its own avoids a stuck row if it is ever reused.
                handle.beginRegistered.complete(Unit)
                handle.archiveSettled.complete(false)
                handle.archiveWriteDone.complete(Unit)
                withContext(uiContext) {
                    if (isCurrentAndNotUndone(handle)) rollbackAfterFailure(handle, null)
                }
                return
            }
            // Order same-key writes: a successor must not POST its archive before the predecessor's undo/fence write
            // settled. Only write phases are awaited, so convergence waits cannot deadlock the successor.
            previous?.awaitWritesSettled()
            if (!isCurrent(handle)) {
                handle.beginRegistered.complete(Unit)
                handle.archiveSettled.complete(false)
                handle.archiveWriteDone.complete(Unit)
                return
            }
            var finishArchive: suspend (Boolean) -> Unit = {}
            var archiveError: Exception? = null
            try {
                finishArchive = repository.beginConversationArchive(handle.key, archived = true)
                handle.beginRegistered.complete(Unit)
                api.archiveConversation(handle.key)
                finishArchive(true)
                handle.archiveSettled.complete(true)
            } catch (cancelled: CancellationException) {
                withContext(NonCancellable) { finishArchive(false) }
                handle.archiveSettled.complete(false)
                // The rollback must itself be non-cancellable: the enclosing coroutine is already cancelled, so a
                // plain withContext(uiContext) would throw before the mask is restored.
                withContext(NonCancellable + uiContext) {
                    if (isCurrentAndNotUndone(handle)) rollbackAfterFailure(handle, null)
                }
                throw cancelled
            } catch (error: Exception) {
                finishArchive(false)
                handle.archiveSettled.complete(false)
                archiveError = error
            } finally {
                handle.beginRegistered.complete(Unit)
                // Release the successor's write-ordering lock before the UI rollback and convergence wait.
                handle.archiveWriteDone.complete(Unit)
            }
            if (archiveError != null) {
                withContext(uiContext) {
                    if (isCurrentAndNotUndone(handle)) rollbackAfterFailure(handle, archiveError)
                }
                return
            }
            // Undo or a newer archive took ownership of the row; this archive must not refresh or commit the mask.
            if (!isCurrentAndNotUndone(handle)) return
            assistantAttempt { repository.refresh() }
            awaitArchivedOrSuperseded(handle)
            withContext(uiContext) {
                if (isCurrentAndNotUndone(handle)) handle.interaction.commit()
            }
        } finally {
            handle.beginRegistered.complete(Unit)
            handle.archiveSettled.complete(false)
            handle.archiveWriteDone.complete(Unit)
            synchronized(stateLock) {
                if (!handle.undoRequested && activeHandles[handle.key] === handle) {
                    activeHandles.remove(handle.key)
                }
            }
        }
    }

    private fun rollbackAfterFailure(handle: Handle, error: Exception?) {
        handle.interaction.reveal()
        // A late archive failure must not yank the pane back if the user already opened another conversation.
        if (handle.navigatedAway && handle.interaction.isShowing(handle.movedTo)) {
            handle.interaction.moveBack()
        }
        if (error != null) presentError(error)
    }

    /**
     * Wait until the authoritative snapshot shows [key] archived, undo is requested, or a newer archive supersedes
     * this handle. The three waits race; whichever settles first wakes the caller and the sibling coroutines are
     * cancelled. No experimental `select` API is used.
     */
    private suspend fun awaitArchivedOrSuperseded(handle: Handle) = coroutineScope {
        val settled = CompletableDeferred<Unit>()
        val archivedJob = launch {
            repository.assistant.first { snapshot -> isArchivedIn(snapshot, handle.key) }
            settled.complete(Unit)
        }
        val undoJob = launch {
            handle.undoSignal.await()
            settled.complete(Unit)
        }
        val supersededJob = launch {
            handle.supersededSignal.await()
            settled.complete(Unit)
        }
        try {
            settled.await()
        } finally {
            archivedJob.cancel()
            undoJob.cancel()
            supersededJob.cancel()
        }
    }

    private suspend fun runUndo(handle: Handle) {
        try {
            val api = management
            if (api == null) {
                completeUndoWriteDone(handle)
                return
            }
            var undoError: Exception? = null
            var archiveSucceeded = false
            var fenceRegistered = false
            try {
                // Let the archive's optimistic fence register first so this unarchive intent supersedes it in order.
                handle.beginRegistered.await()
                var finishUnarchive: suspend (Boolean) -> Unit = {}
                try {
                    finishUnarchive = repository.beginConversationArchive(handle.key, archived = false)
                    fenceRegistered = true
                } catch (cancelled: CancellationException) {
                    throw cancelled
                } catch (_: Exception) {
                    // The row is already revealed by the immediate undo; without a fence there is nothing to roll back.
                    return
                }
                archiveSucceeded = handle.archiveSettled.await()
                if (!archiveSucceeded) {
                    // The archive never landed on the hub, so the conversation is still open: settle the replacement
                    // fence quietly. The task requires no error toast in this race.
                    if (fenceRegistered) finishUnarchive(true)
                } else {
                    try {
                        api.unarchiveConversation(handle.key)
                        finishUnarchive(true)
                    } catch (cancelled: CancellationException) {
                        withContext(NonCancellable) {
                            finishUnarchive(false)
                            assistantAttempt { repository.refresh() }
                        }
                        throw cancelled
                    } catch (error: Exception) {
                        finishUnarchive(false)
                        undoError = error
                    }
                }
            } finally {
                completeUndoWriteDone(handle)
            }

            // A newer archive owns the key now: never touch masks, navigation or errors from this stale undo.
            if (!isCurrent(handle)) return
            if (undoError == null) {
                assistantAttempt { repository.refresh() }
                return
            }

            // The unarchive POST failed. Re-apply the mask and move off it, then reconcile against the authoritative
            // snapshot instead of waiting on a convergence that may never arrive (the hub can already be restored).
            // Every view/navigator/toast side effect resumes on the main thread; re-check currency inside the block
            // because a supersede can land while the dispatch is queued.
            withContext(uiContext) {
                if (!isCurrent(handle)) return@withContext
                handle.interaction.hide()
                if (handle.navigatedAway && handle.interaction.isActive()) {
                    handle.movedTo = handle.interaction.moveAway()
                }
                presentError(undoError)
            }
            if (!isCurrent(handle)) return
            val refreshed = assistantAttempt { repository.refresh() }
            if (!isCurrent(handle)) return
            val current = repository.assistant.value
            when {
                isArchivedIn(current, handle.key) -> withContext(uiContext) {
                    if (isCurrent(handle)) handle.interaction.commit()
                }
                refreshed.isSuccess -> withContext(uiContext) {
                    if (isCurrent(handle)) handle.interaction.reveal()
                }
                else -> {
                    // Offline and the local snapshot still shows the row live: wait for the next snapshot or for a
                    // re-archive to supersede this handle.
                    val next = awaitNextSnapshotOrSuperseded(handle)
                    if (next != null && isCurrent(handle)) {
                        withContext(uiContext) {
                            if (!isCurrent(handle)) return@withContext
                            if (isArchivedIn(next, handle.key)) handle.interaction.commit()
                            else handle.interaction.reveal()
                        }
                    }
                }
            }
        } finally {
            completeUndoWriteDone(handle)
            synchronized(stateLock) {
                if (activeHandles[handle.key] === handle) activeHandles.remove(handle.key)
            }
        }
    }

    /**
     * Wait for the next repository snapshot emission or supersession. Returns the new snapshot, or null when the
     * handle was superseded first.
     */
    private suspend fun awaitNextSnapshotOrSuperseded(handle: Handle): AssistantSnapshot? = coroutineScope {
        val next = CompletableDeferred<AssistantSnapshot?>()
        val snapshotJob = launch {
            next.complete(repository.assistant.drop(1).first())
        }
        val supersededJob = launch {
            handle.supersededSignal.await()
            next.complete(null)
        }
        try {
            next.await()
        } finally {
            snapshotJob.cancel()
            supersededJob.cancel()
        }
    }
}

/**
 * The next open conversation to show after archiving [archivedKey]: the row immediately after it in the canonical open
 * order, else [mainKey] (the caller opens Main when that is null too). The archived key itself is never returned.
 */
internal fun nextArchiveTargetKey(
    orderedKeys: List<SessionKey>,
    archivedKey: SessionKey,
    mainKey: SessionKey?,
): SessionKey? {
    val index = orderedKeys.indexOf(archivedKey)
    if (index >= 0 && index + 1 < orderedKeys.size) return orderedKeys[index + 1]
    return mainKey?.takeIf { it != archivedKey }
}

/** The canonical open order the archive navigation uses: live, non-archived, non-deleted conversations. */
internal fun archiveOrderedKeys(conversations: List<Session>): List<SessionKey> =
    conversations.filter { !it.archived && !it.deleted }.map { it.key }

/**
 * The sidebar's real visual order for archive navigation (#33698 P0-2): Directions, Pinned, browser-style sidebar
 * groups, Recent, then Others/All chats. The raw hub array is neither sorted nor filtered, so routing through
 * [orthogonalConversationGroups] matches what the user actually sees.
 *
 * [archivedKey] itself is retained in the result so [nextArchiveTargetKey] can locate its position and pick the row
 * after it; every other key in [excludedKeys] (other optimistic masks and tombstones) is dropped. The main session,
 * the built-in background supervisor and synthetic external-direction rows are never navigation targets.
 */
internal fun archiveVisibleOrderKeys(
    snapshot: AssistantSnapshot,
    words: ConversationWords,
    archivedKey: SessionKey,
    excludedKeys: Set<SessionKey> = emptySet(),
    conversationTreeEnabled: Boolean = false,
    activeTag: String? = null,
): List<SessionKey> {
    val background = snapshot.backgroundSupervisor?.takeIf(String::isNotBlank)
    val hiddenOthers = excludedKeys - archivedKey
    val cleaned = snapshot.copy(
        conversations = snapshot.conversations.filter {
            !it.deleted && !it.archived && it.key !in hiddenOthers
        },
    )
    val groups = orthogonalConversationGroups(
        cleaned,
        query = "",
        words = words,
        activeTag = activeTag,
        conversationTreeEnabled = conversationTreeEnabled,
    )
    val externalIds = groups.externalDirections.keys
    val ordered = ArrayList<SessionKey>()
    val seen = HashSet<SessionKey>()
    fun add(session: Session) {
        if (session.key == snapshot.mainSession) return
        if (background != null && session.sessionId == background) return
        if (session.sessionId in externalIds) return
        if (seen.add(session.key)) ordered += session.key
    }
    groups.directions.forEach(::add)
    groups.pinned.forEach(::add)
    groups.sidebarGroups.forEach { section -> section.items.forEach(::add) }
    // Recent is rendered before the folded All-chats Others section; adding it first also deduplicates those rows
    // when the broader `others` list is walked below.
    groups.recent.forEach(::add)
    groups.others.forEach(::add)
    return ordered
}
