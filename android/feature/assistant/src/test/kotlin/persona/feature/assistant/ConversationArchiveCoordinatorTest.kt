package persona.feature.assistant

import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineExceptionHandler
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.asCoroutineDispatcher
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeout
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantNotes
import persona.core.contracts.api.AssistantRepository
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.MemoryFile
import persona.core.contracts.api.Run
import persona.core.contracts.api.ScheduledTask
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.Haptic
import persona.core.designsystem.JToastState
import java.io.IOException
import java.util.Collections
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.ConcurrentLinkedQueue
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference

/**
 * The archive/undo state machine's race and rollback guarantees (#33698). These run on a test scheduler with fakes so
 * the in-flight archive window is deterministic; the Compose/UI-level behavior is covered by the Robolectric screen tests.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class ConversationArchiveCoordinatorTest {
    private val key = SessionKey("hub", "a")
    private val mainKey = SessionKey("hub", "main")
    private val session = Session(machineId = "hub", sessionId = "a", title = "A", assistant = true)
    private val mainRow = Session(machineId = "hub", sessionId = "main", title = "Main", assistant = true)

    private class RecordingRepository(initial: AssistantSnapshot) : AssistantRepository {
        override val assistant = MutableStateFlow(initial)
        val begins = mutableListOf<Boolean>()
        val finished = mutableListOf<Boolean>()
        var refreshCount = 0

        override suspend fun refresh() {
            refreshCount++
            // The hub now reports the key archived: the open snapshot no longer contains it.
            assistant.value = assistant.value.copy(conversations = emptyList())
        }

        override suspend fun beginConversationArchive(
            session: SessionKey, archived: Boolean,
        ): suspend (Boolean) -> Unit {
            begins += archived
            return { succeeded -> finished += succeeded }
        }
    }

    /**
     * A repository whose fence finisher rolls the row back to its pre-archive projection on `false`, matching
     * `RealAssistantRepository`; refresh outcomes are scripted so the offline/authoritative-recovery branches are
     * deterministic.
     */
    private class ScriptedFenceRepository(
        initial: AssistantSnapshot,
        private val archivedKey: SessionKey,
    ) : AssistantRepository {
        override val assistant = MutableStateFlow(initial)
        val begins = mutableListOf<Boolean>()
        val finished = mutableListOf<Boolean>()
        var refreshCount = 0
        /** 1-based refresh call that throws [IOException]; -1 means refresh never fails. */
        var failRefreshOnCount: Int = -1
        /** Applied after a successful refresh; null leaves the snapshot untouched. */
        var onRefresh: ((Int) -> AssistantSnapshot?)? = null
        private var originalPrior: Session? = null

        override suspend fun refresh() {
            refreshCount++
            if (refreshCount == failRefreshOnCount) throw IOException("offline")
            onRefresh?.invoke(refreshCount)?.let { assistant.value = it }
        }

        override suspend fun beginConversationArchive(
            session: SessionKey, archived: Boolean,
        ): suspend (Boolean) -> Unit {
            begins += archived
            val current = assistant.value.conversations.firstOrNull { it.key == session }
            if (originalPrior == null) originalPrior = current?.copy(archived = false)
            assistant.value = assistant.value.copy(
                conversations = assistant.value.conversations.map {
                    if (it.key == session) it.copy(archived = archived) else it
                },
            )
            return { succeeded ->
                finished += succeeded
                if (!succeeded) {
                    val restore = originalPrior ?: current
                    if (restore != null) {
                        assistant.value = assistant.value.copy(
                            conversations = assistant.value.conversations.map {
                                if (it.key == session) restore else it
                            },
                        )
                    }
                }
            }
        }
    }

    private class RecordingManagement : AssistantManagement {
        val archives = mutableListOf<SessionKey>()
        val unarchives = mutableListOf<SessionKey>()
        /** Strict completion order of hub writes, used to prove same-key serialization. */
        val writeLog = mutableListOf<String>()
        var archiveError: Throwable? = null
        var unarchiveError: Throwable? = null
        var archiveGate: CompletableDeferred<Unit>? = null
        /** Completed immediately before [archiveGate] is awaited, so a test can wait until the POST is parked. */
        var archiveEntered: CompletableDeferred<Unit>? = null
        var unarchiveGate: CompletableDeferred<Unit>? = null

        override fun forManager(manager: String?): AssistantManagement = this
        override suspend fun warm() = Unit
        override suspend fun archiveConversation(session: SessionKey) {
            archiveEntered?.complete(Unit)
            archiveGate?.await()
            archiveError?.let { throw it }
            writeLog += "archive"
            archives += session
        }
        override suspend fun unarchiveConversation(session: SessionKey) {
            unarchiveGate?.await()
            writeLog += "unarchive"
            unarchives += session
            unarchiveError?.let { throw it }
        }
        override suspend fun archivedConversations(): List<Session> = emptyList()
        override suspend fun endConversation(session: SessionKey) = Unit
        override suspend fun renameConversation(session: SessionKey, title: String) = Unit
        override suspend fun tasks(): List<ScheduledTask> = emptyList()
        override suspend fun saveTask(task: ScheduledTask): ScheduledTask = task
        override suspend fun deleteTask(id: String) = Unit
        override suspend fun runTask(id: String): SessionKey = SessionKey("hub", "task")
        override suspend fun freshTask(id: String): ScheduledTask = error("Unexpected")
        override suspend fun runs(): List<Run> = emptyList()
        override suspend fun notes(): AssistantNotes = AssistantNotes()
        override suspend fun setNotes(text: String) = Unit
        override suspend fun memory(): List<MemoryFile> = emptyList()
        override suspend fun saveMemory(name: String, content: String) = Unit
        override suspend fun deleteMemory(name: String) = Unit
    }

    private class Ui {
        val events = mutableListOf<String>()
        var active = false
        var hideCount = 0
        var revealCount = 0
        var commitCount = 0
        var awayCount = 0
        var backCount = 0
        /** The key [moveAway] reports as its landing target. */
        var awayTarget: SessionKey? = null
        /** Configurable "still on the automatic landing" probe; calls are recorded in [showingCalls]. */
        var showing: (SessionKey?) -> Boolean = { true }
        val showingCalls = mutableListOf<SessionKey?>()
        fun interaction() = ConversationArchiveCoordinator.Interaction(
            hide = { hideCount++; events += "hide" },
            reveal = { revealCount++; events += "reveal" },
            commit = { commitCount++; events += "commit" },
            isActive = { active },
            moveAway = { awayCount++; events += "away"; awayTarget },
            moveBack = { backCount++; events += "back" },
            isShowing = { target -> showingCalls += target; showing(target) },
        )
    }

    private fun coordinator(
        scope: CoroutineScope,
        repo: AssistantRepository,
        management: RecordingManagement,
        toast: JToastState,
        feedback: AppFeedback? = null,
        errors: MutableList<Throwable> = mutableListOf(),
        haptics: MutableList<Haptic> = mutableListOf(),
    ) = ConversationArchiveCoordinator(
        scope = scope,
        repository = repo,
        management = management,
        haptics = { haptics += it },
        feedback = feedback,
        toast = toast,
        presentError = { errors += it },
    )

    private fun snapshotWithKey() = AssistantSnapshot(mainKey, listOf(session))

    @Test fun archiveHidesImmediatelyHapticsAndShowsUndoThenCommits() = runTest {
        val repo = RecordingRepository(snapshotWithKey())
        val management = RecordingManagement()
        val toast = JToastState()
        val haptics = mutableListOf<Haptic>()
        val ui = Ui()
        val coord = coordinator(this, repo, management, toast, haptics = haptics)

        coord.archive(key, "Archived", "Undo", ui.interaction())
        runCurrent()
        advanceUntilIdle()

        assertEquals(1, ui.hideCount)
        assertEquals(0, ui.revealCount)
        assertEquals(1, ui.commitCount)
        assertEquals(listOf(Haptic.Tap), haptics)
        assertEquals(listOf(key), management.archives)
        assertEquals(listOf(true), repo.begins)
        assertEquals(listOf(true), repo.finished)
        assertEquals("Archived", toast.current?.message)
        assertEquals("Undo", toast.current?.action?.label)
        // The notice is long-lived because it carries an action.
        assertEquals(8_000L, toast.current?.durationMillis)
    }

    @Test fun shellAcceptedActionNoticeSkipsToastFallback() = runTest {
        val repo = RecordingRepository(snapshotWithKey())
        val toast = JToastState()
        var presented = false
        val feedback = object : AppFeedback {
            override fun failure(error: Throwable, operation: Boolean): Boolean = false
            override fun notice(message: String): Boolean = false
            override fun notice(message: String, action: persona.core.designsystem.FeedbackAction, style: FeedbackStyle): Boolean {
                presented = true
                return true
            }
        }
        val coord = coordinator(this, repo, RecordingManagement(), toast, feedback = feedback)
        coord.archive(key, "Archived", "Undo", Ui().interaction())
        runCurrent()
        assertTrue(presented)
        assertEquals(null, toast.current)
    }

    @Test fun undoDuringFlightAfterSuccessfulArchiveUnarchivesAndMovesBack() = runTest {
        val gate = CompletableDeferred<Unit>()
        val management = RecordingManagement().apply { archiveGate = gate }
        val repo = RecordingRepository(snapshotWithKey())
        val ui = Ui().apply { active = true }
        val coord = coordinator(this, repo, management, JToastState())

        val handle = coord.archive(key, "Archived", "Undo", ui.interaction())
        runCurrent()
        assertEquals(listOf(true), repo.begins)
        assertTrue(ui.events.contains("away"))

        coord.undo(handle)
        runCurrent()
        // Undo restores immediately, navigates back, and stages the unarchive fence in order.
        assertEquals(1, ui.revealCount)
        assertTrue(ui.events.indexOf("reveal") < ui.events.indexOf("back"))
        assertEquals(listOf(true, false), repo.begins)
        assertTrue(management.unarchives.isEmpty())

        gate.complete(Unit)
        runCurrent()
        advanceUntilIdle()

        assertEquals(listOf(key), management.archives)
        assertEquals(listOf(key), management.unarchives)
        assertEquals(1, ui.moveBackCount())
        // The archive coroutine must not commit over the undo.
        assertEquals(0, ui.commitCount)
    }

    @Test fun undoDuringFlightAfterFailedArchiveStaysRestoredAndSilent() = runTest {
        val gate = CompletableDeferred<Unit>()
        val management = RecordingManagement().apply {
            archiveGate = gate
            archiveError = IOException("archive down")
        }
        val repo = RecordingRepository(snapshotWithKey())
        val errors = mutableListOf<Throwable>()
        val ui = Ui()
        val coord = coordinator(this, repo, management, JToastState(), errors = errors)

        val handle = coord.archive(key, "Archived", "Undo", ui.interaction())
        runCurrent()
        coord.undo(handle)
        runCurrent()

        gate.complete(Unit)
        runCurrent()
        advanceUntilIdle()

        assertTrue(management.unarchives.isEmpty())
        assertTrue(errors.isEmpty())
        assertEquals(1, ui.hideCount) // never re-hidden
        assertEquals(1, ui.revealCount)
    }

    @Test fun undoAfterSuccessWhenUnarchiveFailsReHidesAndReports() = runTest {
        val management = RecordingManagement().apply { unarchiveError = IOException("unarchive down") }
        val repo = RecordingRepository(snapshotWithKey())
        val errors = mutableListOf<Throwable>()
        val ui = Ui()
        val coord = coordinator(this, repo, management, JToastState(), errors = errors)

        val handle = coord.archive(key, "Archived", "Undo", ui.interaction())
        runCurrent()
        advanceUntilIdle()
        assertEquals(1, ui.commitCount)

        coord.undo(handle)
        runCurrent()
        advanceUntilIdle()

        assertEquals(listOf(key), management.unarchives)
        assertEquals(1, errors.size)
        // Initial hide plus the rollback hide after the failed unarchive.
        assertEquals(2, ui.hideCount)
    }

    @Test fun undoFailureWhileStillOnArchivedSessionMovesAwayAgainRefreshesAndCommits() = runTest {
        val management = RecordingManagement().apply { unarchiveError = IOException("unarchive down") }
        val repo = RecordingRepository(snapshotWithKey())
        val errors = mutableListOf<Throwable>()
        val ui = Ui().apply {
            active = true
            awayTarget = SessionKey("hub", "b")
        }
        val coord = coordinator(this, repo, management, JToastState(), errors = errors)

        val handle = coord.archive(key, "Archived", "Undo", ui.interaction())
        runCurrent()
        advanceUntilIdle()
        assertEquals(1, ui.commitCount)

        coord.undo(handle)
        runCurrent()
        advanceUntilIdle()

        assertEquals(listOf(key), management.unarchives)
        assertEquals(1, errors.size)
        // Initial hide plus the failure re-hide; initial moveAway plus the failure re-moveAway after undo moved back.
        assertEquals(2, ui.hideCount)
        assertEquals(2, ui.awayCount)
        // The archive committed once and the undo-failure convergence commits again: no mask leaks.
        assertEquals(2, ui.commitCount)
        // The failure path re-reads the hub so the repository cannot stay on the rolled-back archived=false row.
        assertEquals(2, repo.refreshCount)
        assertTrue(ui.events.indexOf("back") < ui.events.lastIndexOf("away"))
    }

    @Test fun inFlightUndoWithSuccessfulArchiveButFailedUnarchiveRefreshesHidesAndCommits() = runTest {
        val gate = CompletableDeferred<Unit>()
        val management = RecordingManagement().apply {
            archiveGate = gate
            unarchiveError = IOException("unarchive down")
        }
        val repo = RecordingRepository(snapshotWithKey())
        val errors = mutableListOf<Throwable>()
        val ui = Ui().apply { active = true }
        val coord = coordinator(this, repo, management, JToastState(), errors = errors)

        val handle = coord.archive(key, "Archived", "Undo", ui.interaction())
        runCurrent()
        coord.undo(handle)
        runCurrent()
        // Undo is parked waiting for the in-flight archive; the unarchive call has not happened yet.
        assertTrue(management.unarchives.isEmpty())

        gate.complete(Unit)
        runCurrent()
        advanceUntilIdle()

        assertEquals(listOf(key), management.archives)
        assertEquals(listOf(key), management.unarchives)
        assertEquals(1, errors.size)
        // The archive never committed because undo took ownership; the failure convergence commits exactly once.
        assertEquals(2, ui.hideCount)
        assertEquals(2, ui.awayCount)
        assertEquals(1, ui.commitCount)
        assertEquals(1, repo.refreshCount)
    }

    @Test fun failedSlowArchiveRollbackSkipsMoveBackWhenUserAlreadyMovedElsewhere() = runTest {
        val management = RecordingManagement().apply { archiveError = IOException("archive down") }
        val repo = RecordingRepository(snapshotWithKey())
        val errors = mutableListOf<Throwable>()
        val ui = Ui().apply {
            active = true
            awayTarget = SessionKey("hub", "b")
            showing = { false } // the user manually opened another conversation during the slow archive
        }
        val coord = coordinator(this, repo, management, JToastState(), errors = errors)

        coord.archive(key, "Archived", "Undo", ui.interaction())
        runCurrent()
        advanceUntilIdle()

        assertEquals(1, errors.size)
        assertEquals(1, ui.revealCount)
        assertEquals(0, ui.backCount)
        assertEquals(listOf(SessionKey("hub", "b")), ui.showingCalls)
    }

    @Test fun failedSlowArchiveRollbackMovesBackWhenPaneStillOnAutomaticTarget() = runTest {
        val management = RecordingManagement().apply { archiveError = IOException("archive down") }
        val repo = RecordingRepository(snapshotWithKey())
        val errors = mutableListOf<Throwable>()
        val ui = Ui().apply {
            active = true
            awayTarget = SessionKey("hub", "b")
        }
        val coord = coordinator(this, repo, management, JToastState(), errors = errors)

        coord.archive(key, "Archived", "Undo", ui.interaction())
        runCurrent()
        advanceUntilIdle()

        assertEquals(1, errors.size)
        assertEquals(1, ui.revealCount)
        assertEquals(1, ui.backCount)
        assertEquals(listOf(SessionKey("hub", "b")), ui.showingCalls)
    }

    @Test fun undoIsReentrant() = runTest {
        val management = RecordingManagement()
        val repo = RecordingRepository(snapshotWithKey())
        val coord = coordinator(this, repo, management, JToastState())
        val handle = coord.archive(key, "Archived", "Undo", Ui().interaction())
        runCurrent()
        advanceUntilIdle()

        coord.undo(handle)
        coord.undo(handle)
        runCurrent()
        advanceUntilIdle()

        assertEquals(1, management.unarchives.size)
    }

    @Test fun nextArchiveTargetPicksNextSiblingThenMain() {
        val ordered = listOf(mainKey, key, SessionKey("hub", "b"))
        assertEquals(SessionKey("hub", "b"), nextArchiveTargetKey(ordered, key, mainKey))
        // Last sibling falls back to Main.
        assertEquals(mainKey, nextArchiveTargetKey(listOf(key, SessionKey("hub", "b")), SessionKey("hub", "b"), mainKey))
        // No main either: null lets the host open the new-chat page.
        assertEquals(null, nextArchiveTargetKey(listOf(key), key, null))
        // The archived key is never its own target and a missing key falls back to Main.
        assertEquals(mainKey, nextArchiveTargetKey(listOf(key), key, mainKey))
        assertEquals(mainKey, nextArchiveTargetKey(listOf(SessionKey("hub", "x")), key, mainKey))
    }

    @Test fun archiveOrderedKeysDropsArchivedAndDeleted() {
        val open = Session(machineId = "hub", sessionId = "a")
        val archived = Session(machineId = "hub", sessionId = "b", archived = true)
        val deleted = Session(machineId = "hub", sessionId = "c", deleted = true)
        assertEquals(listOf(SessionKey("hub", "a")), archiveOrderedKeys(listOf(open, archived, deleted)))
    }

    @Test fun archiveVisibleOrderKeysUsesSidebarOrderAndSkipsMasksAndNonTargets() {
        val main = Session(machineId = "hub", sessionId = "main", title = "Main", assistant = true)
        val background = Session(machineId = "hub", sessionId = "bg", title = "Supervisor", assistant = true)
        val direction = Session(machineId = "hub", sessionId = "d", title = "Direction", assistant = true)
        val pinned = Session(machineId = "hub", sessionId = "p", title = "Pinned", assistant = true)
        // Deliberately shuffled raw hub order; updated times are newest-first within Recent.
        val newest = Session(machineId = "hub", sessionId = "b", title = "B", assistant = true, updatedAt = "2026-12-22T09:00:00Z")
        val archivedNow = Session(machineId = "hub", sessionId = "a", title = "A", assistant = true, updatedAt = "2026-12-21T09:00:00Z")
        val oldest = Session(machineId = "hub", sessionId = "c", title = "C", assistant = true, updatedAt = "2026-12-20T09:00:00Z")
        val deleted = Session(machineId = "hub", sessionId = "del", title = "Deleted", assistant = true, deleted = true)
        val external = persona.core.contracts.ExternalDirection(sessionId = "ext")
        val snapshot = AssistantSnapshot(
            mainSession = SessionKey("hub", "main"),
            conversations = listOf(oldest, archivedNow, newest, pinned, direction, main, background, deleted),
            leaders = listOf("d", "ext"),
            externalDirections = mapOf("ext" to external),
            conversationPins = listOf(persona.core.contracts.api.ConversationPin(conversationId = "p")),
            backgroundSupervisor = "bg",
        )
        val words = ConversationWords(untitled = "Untitled", handoff = "Handoff", handoffNamed = "Handoff")
        val aKey = SessionKey("hub", "a")
        val bKey = SessionKey("hub", "b")

        // The host passes the current mask set, which already contains the key being archived (hide runs first) and
        // the previous fast-archived B. The function keeps A to locate its position but drops every other mask.
        val ordered = archiveVisibleOrderKeys(
            snapshot = snapshot,
            words = words,
            archivedKey = aKey,
            excludedKeys = setOf(aKey, bKey),
        )

        assertEquals(
            listOf(
                SessionKey("hub", "d"), // Directions (external `ext` row skipped)
                SessionKey("hub", "p"), // Pinned
                aKey, // Recent, updated desc: A then C (B masked out)
                SessionKey("hub", "c"),
            ),
            ordered,
        )
        // The next row after the archived A is C, never the previously archived B.
        assertEquals(SessionKey("hub", "c"), nextArchiveTargetKey(ordered, aKey, SessionKey("hub", "main")))
        // Non-targets never appear.
        listOf(SessionKey("hub", "main"), SessionKey("hub", "bg"), SessionKey("", "ext"), bKey, SessionKey("hub", "del"))
            .forEach { assertFalse(it in ordered) }
    }

    @Test
    fun undoFailureWhenAuthoritativeRefreshShowsUnarchivedRevealsWithoutHanging() = runTest {
        // The unarchive POST fails (read timeout) even though the hub already restored the conversation. The fence
        // rollback projects archived=false and the authoritative refresh confirms the live row; the old code waited
        // forever for an "archived" convergence and leaked the mask.
        val repo = ScriptedFenceRepository(AssistantSnapshot(mainKey, listOf(mainRow, session)), key)
        repo.onRefresh = { count ->
            when (count) {
                1 -> AssistantSnapshot(mainKey, listOf(mainRow, session.copy(archived = true)))
                else -> AssistantSnapshot(mainKey, listOf(mainRow, session.copy(archived = false)))
            }
        }
        val management = RecordingManagement().apply {
            unarchiveError = IOException("read timeout after hub restore")
        }
        val errors = mutableListOf<Throwable>()
        val ui = Ui()
        val coord = coordinator(this, repo, management, JToastState(), errors = errors)

        val handle = coord.archive(key, "Archived", "Undo", ui.interaction())
        runCurrent()
        advanceUntilIdle()
        assertEquals(1, ui.commitCount)

        coord.undo(handle)
        runCurrent()
        advanceUntilIdle()

        assertEquals(listOf(key), management.unarchives)
        assertEquals(1, errors.size)
        // Initial hide plus the failure re-hide; the authoritative unarchived snapshot reveals again instead of
        // hanging or committing.
        assertEquals(2, ui.hideCount)
        assertEquals(2, ui.revealCount)
        assertEquals(1, ui.commitCount)
        assertEquals(2, repo.refreshCount)
    }

    @Test
    fun undoFailureWhileOfflineResolvesOnNextSnapshotOrSupersede() = runTest {
        // Phase A: refresh stays offline, then the next snapshot shows the row unarchived -> reveal and no hang.
        val repoA = ScriptedFenceRepository(AssistantSnapshot(mainKey, listOf(mainRow, session)), key)
        repoA.failRefreshOnCount = 2
        repoA.onRefresh = { count ->
            if (count == 1) AssistantSnapshot(mainKey, listOf(mainRow, session.copy(archived = true))) else null
        }
        val managementA = RecordingManagement().apply { unarchiveError = IOException("unarchive down") }
        val errorsA = mutableListOf<Throwable>()
        val uiA = Ui()
        val coordA = coordinator(this, repoA, managementA, JToastState(), errors = errorsA)

        val handleA = coordA.archive(key, "Archived", "Undo", uiA.interaction())
        runCurrent()
        advanceUntilIdle()
        coordA.undo(handleA)
        runCurrent()
        advanceUntilIdle()
        // Parked waiting for the next snapshot: the failure hid once more and reported, but no terminal reveal/commit.
        assertEquals(1, errorsA.size)
        assertEquals(2, uiA.hideCount)
        assertEquals(1, uiA.revealCount)
        assertEquals(1, uiA.commitCount)

        // The reconnect snapshot carries the hub's restored row with a fresh update time, so it is a genuine new
        // StateFlow emission rather than the structurally equal drifted projection the fence rollback produced.
        repoA.assistant.value = AssistantSnapshot(
            mainKey,
            listOf(mainRow, session.copy(archived = false, updatedAt = "2026-12-23T11:00:00Z")),
        )
        runCurrent()
        advanceUntilIdle()
        assertEquals(2, uiA.revealCount)
        assertEquals(1, uiA.commitCount)

        // Phase B: the next snapshot shows the conversation archived -> commit the mask.
        val repoB = ScriptedFenceRepository(AssistantSnapshot(mainKey, listOf(mainRow, session)), key)
        repoB.failRefreshOnCount = 2
        repoB.onRefresh = { count ->
            if (count == 1) AssistantSnapshot(mainKey, listOf(mainRow, session.copy(archived = true))) else null
        }
        val errorsB = mutableListOf<Throwable>()
        val uiB = Ui()
        val coordB = coordinator(this, repoB, RecordingManagement().apply {
            unarchiveError = IOException("unarchive down")
        }, JToastState(), errors = errorsB)

        val handleB = coordB.archive(key, "Archived", "Undo", uiB.interaction())
        runCurrent()
        advanceUntilIdle()
        coordB.undo(handleB)
        runCurrent()
        advanceUntilIdle()
        repoB.assistant.value = AssistantSnapshot(mainKey, listOf(mainRow))
        runCurrent()
        advanceUntilIdle()
        assertEquals(2, uiB.commitCount)
        assertEquals(1, uiB.revealCount)

        // Phase C: while the stale undo waits offline, re-archiving supersedes it; handle one exits silently and the
        // new handle owns its mask and commit.
        val repoC = ScriptedFenceRepository(AssistantSnapshot(mainKey, listOf(mainRow, session)), key)
        repoC.failRefreshOnCount = 2
        repoC.onRefresh = { count ->
            if (count == 1) AssistantSnapshot(mainKey, listOf(mainRow, session.copy(archived = true))) else null
        }
        val errorsC = mutableListOf<Throwable>()
        val uiC1 = Ui()
        val coordC = coordinator(this, repoC, RecordingManagement().apply {
            unarchiveError = IOException("unarchive down")
        }, JToastState(), errors = errorsC)

        val handleC1 = coordC.archive(key, "Archived", "Undo", uiC1.interaction())
        runCurrent()
        advanceUntilIdle()
        coordC.undo(handleC1)
        runCurrent()
        advanceUntilIdle()
        assertEquals(2, uiC1.hideCount)

        val uiC2 = Ui()
        coordC.archive(key, "Archived again", "Undo", uiC2.interaction())
        runCurrent()
        advanceUntilIdle()

        // The stale handle adds no further reveal/commit/hide and its error is not presented after supersession.
        assertEquals(2, uiC1.hideCount)
        assertEquals(1, uiC1.revealCount)
        assertEquals(1, uiC1.commitCount)
        // The new handle performs its own hide and converges its mask.
        assertEquals(1, uiC2.hideCount)
        assertEquals(1, uiC2.commitCount)
        assertEquals(0, uiC2.revealCount)
        assertEquals(1, errorsC.size)
    }

    @Test
    fun reArchiveDuringInFlightUndoSerializesWritesAndPreventsStaleCommitOrHide() = runTest {
        val gate = CompletableDeferred<Unit>()
        val management = RecordingManagement().apply {
            unarchiveGate = gate
            unarchiveError = IOException("unarchive down")
        }
        val repo = RecordingRepository(snapshotWithKey())
        val errors = mutableListOf<Throwable>()
        val ui1 = Ui()
        val coord = coordinator(this, repo, management, JToastState(), errors = errors)

        val handle1 = coord.archive(key, "Archived", "Undo", ui1.interaction())
        runCurrent()
        advanceUntilIdle()
        assertEquals(1, ui1.commitCount)

        // Undo reaches the gated unarchive POST and parks there.
        coord.undo(handle1)
        runCurrent()
        assertEquals(listOf(true, false), repo.begins)
        assertTrue(management.unarchives.isEmpty())

        // Re-archive while the undo write is still in flight.
        val ui2 = Ui()
        coord.archive(key, "Archived again", "Undo", ui2.interaction())
        runCurrent()

        // Handle two must not start its archive fence/POST until handle one's undo write settled.
        assertEquals(listOf(true, false), repo.begins)
        assertEquals(1, management.archives.size)
        assertEquals(0, ui2.commitCount)

        gate.complete(Unit)
        runCurrent()
        advanceUntilIdle()

        // Strict hub write order: archive(1), unarchive(1), archive(2).
        assertEquals(listOf("archive", "unarchive", "archive"), management.writeLog)
        assertEquals(listOf(key, key), management.archives)
        assertEquals(listOf(key), management.unarchives)

        // The failed stale undo never hides/moves/reports/commits over the new handle.
        assertTrue(errors.isEmpty())
        assertEquals(1, ui1.hideCount)
        assertEquals(1, ui1.revealCount)
        assertEquals(0, ui1.awayCount)
        assertEquals(1, ui1.commitCount)
        // The new handle completes its own archive and commit exactly once.
        assertEquals(1, ui2.hideCount)
        assertEquals(1, ui2.commitCount)
        assertEquals(0, ui2.revealCount)
        assertEquals(0, ui2.awayCount)
    }

    @Test
    fun archiveVisibleOrderKeysPrioritizesRecentOverFoldedTaskChatsAndRespectsActiveTag() {
        val main = Session(machineId = "hub", sessionId = "main", title = "Main", assistant = true)
        // Two ordinary Recent chats with a scheduled-task chat timestamped between them. The task chat is excluded
        // from Recent by default and sinks into the folded All-chats Others section.
        val recentNewest = Session(
            machineId = "hub", sessionId = "r1", title = "Recent one", assistant = true,
            updatedAt = "2026-12-23T10:00:00Z", tags = listOf("work"),
        )
        val taskMiddle = Session(
            machineId = "hub", sessionId = "task1", title = "Scheduled task", assistant = true,
            origin = "task", updatedAt = "2026-12-23T09:00:00Z", tags = listOf("home"),
        )
        val recentOldest = Session(
            machineId = "hub", sessionId = "r2", title = "Recent two", assistant = true,
            updatedAt = "2026-12-23T08:00:00Z", tags = listOf("work"),
        )
        val snapshot = AssistantSnapshot(
            mainSession = mainKey,
            conversations = listOf(recentOldest, taskMiddle, recentNewest, main),
        )
        val words = ConversationWords(untitled = "Untitled", handoff = "Handoff", handoffNamed = "Handoff")
        val r1Key = SessionKey("hub", "r1")
        val r2Key = SessionKey("hub", "r2")
        val taskKey = SessionKey("hub", "task1")

        val ordered = archiveVisibleOrderKeys(snapshot, words, r1Key)
        assertEquals(listOf(r1Key, r2Key, taskKey), ordered)
        // Archiving the newest Recent row lands on the other Recent row, never on the folded task chat.
        assertEquals(r2Key, nextArchiveTargetKey(ordered, r1Key, mainKey))
        assertEquals(taskKey, nextArchiveTargetKey(ordered, r2Key, mainKey))

        // With an active tag, navigation follows only the tag-filtered visible list.
        val taggedOrdered = archiveVisibleOrderKeys(snapshot, words, r1Key, activeTag = "work")
        assertEquals(listOf(r1Key, r2Key), taggedOrdered)
        assertEquals(r2Key, nextArchiveTargetKey(taggedOrdered, r1Key, mainKey))
        assertFalse(taskKey in taggedOrdered)
    }

    @Test
    fun cancellationWhileWaitingOnPredecessorSettlesHandleSignals() = runBlocking {
        // Handle one is parked inside its archive POST; handle two's runArchive waits on handle one's write phase.
        // Cancelling the coordinator scope must still complete every signal of handle two via the outer finally, so a
        // successor or paired undo can never hang on an unregistered/cancelled predecessor (#33698 third-round P0).
        val entered = CompletableDeferred<Unit>()
        val management = RecordingManagement().apply {
            archiveGate = CompletableDeferred()
            archiveEntered = entered
        }
        val repo = RecordingRepository(snapshotWithKey())
        val job = SupervisorJob()
        val coordScope = CoroutineScope(job + Dispatchers.Default)
        val coord = coordinator(coordScope, repo, management, JToastState())
        try {
            val handleOne = coord.archive(key, "Archived", "Undo", Ui().interaction())
            withTimeout(5_000) { entered.await() }

            val handleTwo = coord.archive(key, "Archived again", "Undo", Ui().interaction())
            // Give handle two a moment to reach the predecessor wait; its write signal cannot complete while handle
            // one's POST gate is closed.
            delay(100)
            assertFalse(handleTwo.archiveWriteDone.isCompleted)

            job.cancel()
            // Cancellation's NonCancellable cleanup runs on Dispatchers.Default threads, so wait for both handles'
            // write barriers before reading their settled values instead of racing the finally blocks.
            withTimeout(5_000) { handleTwo.archiveWriteDone.await() }
            withTimeout(5_000) { handleOne.archiveWriteDone.await() }
            val handleTwoSettled = withTimeout(5_000) { handleTwo.archiveSettled.await() }
            val handleOneSettled = withTimeout(5_000) { handleOne.archiveSettled.await() }

            assertTrue(handleTwo.beginRegistered.isCompleted)
            assertTrue(handleTwo.archiveSettled.isCompleted)
            assertFalse(handleTwoSettled)
            assertTrue(handleTwo.archiveWriteDone.isCompleted)
            assertTrue(handleOne.beginRegistered.isCompleted)
            assertTrue(handleOne.archiveSettled.isCompleted)
            assertFalse(handleOneSettled)
            assertTrue(handleOne.archiveWriteDone.isCompleted)
        } finally {
            job.cancel()
        }
    }

    @Test
    fun multiThreadedIoScopeSynchronizesStateAndDispatchesInteractionCallbacksToUiContext() = runBlocking {
        // Production topology: the coordinator scope is the hub-backed multi-thread Dispatchers.IO scope while the
        // view callbacks must run on a single main-like dispatcher. A dedicated single-thread executor names its
        // thread "archive-ui-test" so every callback's thread can be asserted exactly.
        val uiThread = AtomicReference<Thread>()
        val uiExecutor = Executors.newSingleThreadExecutor { runnable ->
            Thread(runnable, "archive-ui-test").also { created -> uiThread.set(created) }
        }
        val uiDispatcher = uiExecutor.asCoroutineDispatcher()
        val uncaught = ConcurrentLinkedQueue<Throwable>()
        val reportedErrors = ConcurrentLinkedQueue<Throwable>()
        val eventThreads = Collections.synchronizedList(ArrayList<Triple<String, Thread, String>>())
        val eventCount = AtomicInteger(0)
        val ioScope = CoroutineScope(
            SupervisorJob() + Dispatchers.Default +
                CoroutineExceptionHandler { _, error -> uncaught += error },
        )
        val failArchiveKey = SessionKey("hub", "fail-archive")
        val failUndoKey = SessionKey("hub", "fail-undo")
        val stressKeys = (0 until 5).map { index -> SessionKey("hub", "stress-$index") }
        val allKeys = stressKeys + failArchiveKey + failUndoKey
        val management = StressArchiveManagement().apply {
            failArchiveKeys.add(failArchiveKey)
            failUnarchiveKeys.add(failUndoKey)
        }
        val repository = StressArchiveRepository(
            AssistantSnapshot(mainKey, listOf(mainRow) + allKeys.map { k ->
                Session(machineId = k.machineId, sessionId = k.sessionId, title = k.sessionId, assistant = true)
            }),
        )
        val coordinator = ConversationArchiveCoordinator(
            scope = ioScope,
            repository = repository,
            management = management,
            haptics = {},
            feedback = null,
            toast = JToastState(),
            presentError = { error ->
                val currentThread = Thread.currentThread()
                eventThreads += Triple("presentError", currentThread, currentThread.name)
                eventCount.incrementAndGet()
                reportedErrors += error
            },
            uiContext = uiDispatcher,
        )

        fun record(event: String) {
            val currentThread = Thread.currentThread()
            eventThreads += Triple(event, currentThread, currentThread.name)
            eventCount.incrementAndGet()
        }

        fun interaction() = ConversationArchiveCoordinator.Interaction(
            hide = { record("hide") },
            reveal = { record("reveal") },
            commit = { record("commit") },
            isActive = { record("isActive"); true },
            moveAway = { record("moveAway"); SessionKey("hub", "stress-away") },
            moveBack = { record("moveBack") },
            isShowing = { _ -> record("isShowing"); true },
        )

        val allHandles = Collections.synchronizedList(ArrayList<ConversationArchiveCoordinator.Handle>())
        try {
            // Deterministic branch coverage under the real multithread topology: an archive failure rolls back with
            // isShowing/moveBack/presentError, and a failed unarchive re-hides/moves/presents on the UI dispatcher.
            withContext(uiDispatcher) {
                allHandles += coordinator.archive(failArchiveKey, "Archived", "Undo", interaction())
                val undoFailure = coordinator.archive(failUndoKey, "Archived", "Undo", interaction())
                allHandles += undoFailure
                coordinator.undo(undoFailure)
            }

            // Concurrent same-key archive -> undo -> re-archive bursts across several keys, with controlled write
            // delays and injected failure paths, hammering the generation/handle maps and their finally cleanup.
            withContext(uiDispatcher) {
                repeat(8) { round ->
                    allKeys.forEach { key ->
                        val handle = coordinator.archive(key, "Archived", "Undo", interaction())
                        allHandles += handle
                        delay(2)
                        if (round % 2 == 0) coordinator.undo(handle)
                        delay(2)
                    }
                }
            }

            withTimeout(5_000) {
                allHandles.forEach { it.awaitWritesSettled() }
                // Let refresh/convergence terminal branches finish their UI dispatches.
                var stableRounds = 0
                var previousCount = -1
                while (stableRounds < 4) {
                    delay(25)
                    val currentCount = eventCount.get()
                    if (currentCount == previousCount) stableRounds++ else {
                        stableRounds = 0
                        previousCount = currentCount
                    }
                }
            }

            // A final clean archive/undo cycle per key proves the maps stay consistent and no handle is stuck.
            val finalHandles = mutableListOf<ConversationArchiveCoordinator.Handle>()
            withContext(uiDispatcher) {
                allKeys.forEach { key ->
                    val handle = coordinator.archive(key, "Archived final", "Undo", interaction())
                    finalHandles += handle
                    coordinator.undo(handle)
                }
            }
            withTimeout(5_000) { finalHandles.forEach { it.awaitWritesSettled() } }
            delay(200)

            val records = synchronized(eventThreads) { eventThreads.toList() }
            val observed = records.map { it.first }.toSet()
            listOf(
                "hide", "reveal", "commit", "isActive", "moveAway", "moveBack", "isShowing", "presentError",
            ).forEach { event ->
                assertTrue("expected callback $event to run", event in observed)
            }
            val expectedUiThread = uiThread.get()
            assertTrue("ui executor thread was never started", expectedUiThread != null)
            // Coroutine debug decoration may rename the thread to "archive-ui-test @coroutine#<n>"; object identity
            // strictly proves every callback ran on the executor's single worker regardless of that suffix.
            val wrongThreads = records.filter { record ->
                record.second !== expectedUiThread ||
                    record.third.substringBefore(" @coroutine#") != "archive-ui-test"
            }
            assertTrue(
                "callbacks must run on the single UI thread, got: $wrongThreads",
                wrongThreads.isEmpty(),
            )
            assertTrue("unexpected coordinator exceptions: $uncaught", uncaught.isEmpty())
            assertTrue(
                "same-key writes must never overlap: ${management.violations}",
                management.violations.isEmpty(),
            )
            assertTrue("stress write log must contain hub operations", management.operations.isNotEmpty())
            // Injected failures are reported through presentError rather than escaping the state machine.
            assertTrue(reportedErrors.isNotEmpty())
        } finally {
            ioScope.cancel()
            uiDispatcher.close()
            uiExecutor.shutdown()
        }
    }

    private class StressArchiveRepository(initial: AssistantSnapshot) : AssistantRepository {
        override val assistant = MutableStateFlow(initial)
        override suspend fun refresh() {
            delay(2)
        }

        override suspend fun beginConversationArchive(
            session: SessionKey, archived: Boolean,
        ): suspend (Boolean) -> Unit {
            delay(1)
            assistant.value = assistant.value.copy(
                conversations = assistant.value.conversations.map { row ->
                    if (row.key == session) row.copy(archived = archived) else row
                },
            )
            return { _ -> }
        }
    }

    private class StressArchiveManagement : AssistantManagement {
        val failArchiveKeys = ConcurrentHashMap.newKeySet<SessionKey>()
        val failUnarchiveKeys = ConcurrentHashMap.newKeySet<SessionKey>()
        val violations = Collections.synchronizedList(mutableListOf<String>())
        val operations = Collections.synchronizedList(mutableListOf<SessionKey>())
        private val activeWrites = ConcurrentHashMap<SessionKey, AtomicInteger>()

        override fun forManager(manager: String?): AssistantManagement = this
        override suspend fun warm() = Unit
        override suspend fun archiveConversation(session: SessionKey) =
            write(session, "archive", failArchiveKeys.contains(session))
        override suspend fun unarchiveConversation(session: SessionKey) =
            write(session, "unarchive", failUnarchiveKeys.contains(session))
        override suspend fun archivedConversations(): List<Session> = emptyList()
        override suspend fun endConversation(session: SessionKey) = Unit
        override suspend fun renameConversation(session: SessionKey, title: String) = Unit
        override suspend fun tasks(): List<ScheduledTask> = emptyList()
        override suspend fun saveTask(task: ScheduledTask): ScheduledTask = task
        override suspend fun deleteTask(id: String) = Unit
        override suspend fun runTask(id: String): SessionKey = SessionKey("hub", "task")
        override suspend fun freshTask(id: String): ScheduledTask = error("Unexpected")
        override suspend fun runs(): List<Run> = emptyList()
        override suspend fun notes(): AssistantNotes = AssistantNotes()
        override suspend fun setNotes(text: String) = Unit
        override suspend fun memory(): List<MemoryFile> = emptyList()
        override suspend fun saveMemory(name: String, content: String) = Unit
        override suspend fun deleteMemory(name: String) = Unit

        private suspend fun write(session: SessionKey, operation: String, fail: Boolean) {
            val active = activeWrites.computeIfAbsent(session) { AtomicInteger(0) }
            val concurrent = active.incrementAndGet()
            if (concurrent > 1) violations += "$operation overlaps another write for $session"
            operations += session
            try {
                delay(4)
                if (fail) throw IOException("injected $operation failure for $session")
            } finally {
                active.decrementAndGet()
            }
        }
    }

    private fun Ui.moveBackCount(): Int = events.count { it == "back" }
}
