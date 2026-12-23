package persona.platform.shortcuts

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.TimeoutException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.isActive
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.FleetState
import persona.core.contracts.Interaction
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantRepository
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.PairingRequest
import persona.core.contracts.api.PairingService
import persona.core.contracts.api.SessionsRepository
import persona.platform.notify.FleetFeed
import persona.platform.notify.FleetSource

@OptIn(ExperimentalCoroutinesApi::class)
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class SurfacesRuntimeWidgetDedupTest {
    private val context: Context get() = ApplicationProvider.getApplicationContext()
    private val mainKey = SessionKey("hub", "main-chat")
    private val pairingScope = "https://hub.example.test::node-1"

    @After
    fun tearDown() {
        MainChatWidgetStore.clear(context)
        ConversationWidgetPrefs.clearAll(context)
        context.getSharedPreferences("fleet", Context.MODE_PRIVATE).edit().clear().apply()
    }

    private class Harness(
        context: Context,
        pairingScope: String,
        val runtimeScope: CoroutineScope,
        initialPaired: Boolean = true,
        val hooks: WidgetRefreshHooks,
    ) {
        val pairedFlow = MutableStateFlow(initialPaired)
        val connectionState = MutableStateFlow(ConnectionState.Online)
        val sessionsFlow = MutableStateFlow<List<Session>>(emptyList())
        val assistantFlow = MutableStateFlow(AssistantSnapshot())
        val interactionsFlow = MutableStateFlow<List<Interaction>>(emptyList())

        private val pairing = object : PairingService {
            override val isPaired = pairedFlow
            override suspend fun restore() = Unit
            override suspend fun pair(request: PairingRequest) = Unit
            override suspend fun unpair() { pairedFlow.value = false }
        }
        private val connection = object : HubConnection {
            override val state = connectionState
            override val events = MutableSharedFlow<ServerEvent>()
            override fun reconnect() = Unit
            override fun send(message: JsonObject) = true
        }
        val feed = FleetFeed(context, connection, pairing, object : FleetSource {
            override fun pairing(): String? = if (pairedFlow.value) pairingScope else null
            override suspend fun fetch() = FleetState()
        })
        private val sessions = object : SessionsRepository {
            override val machines = MutableStateFlow<List<Machine>>(emptyList())
            override val sessions = sessionsFlow
            override suspend fun refresh() = Unit
        }
        private val assistant = object : AssistantRepository {
            override val assistant = assistantFlow
            override suspend fun refresh() = Unit
        }
        private val interactions = object : InteractionCenter {
            override val pending = interactionsFlow
            override suspend fun refresh() = Unit
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
        }

        val runtime = SurfacesRuntime(
            context = context,
            fleet = feed,
            sessions = sessions,
            assistant = assistant,
            interactions = interactions,
            onlineWarmupGraceMillis = 100L,
            redrawDebounceMillis = SurfacesRuntime.REDRAW_DEBOUNCE_MILLIS,
            scope = runtimeScope,
            refreshHooks = hooks,
        )

        fun close() {
            runtime.stop()
            runtimeScope.cancel()
        }
    }

    @Test
    fun stopCancelsCollectionAndWarmupAndAllowsRestart() = runTest {
        val calls = mutableListOf<String>()
        val hooks = WidgetRefreshHooks(
            saveMainChatSnapshot = { _, _, _, _ -> calls.add("save") },
            clearMainChatSnapshots = { calls.add("clear") },
            refreshMainChat = { calls.add("main chat") },
            refreshPersona = { calls.add("persona") },
            refreshAskPersona = { calls.add("ask persona") },
            refreshTile = { calls.add("tile") },
        )
        val harness = Harness(context, pairingScope, backgroundScope, initialPaired = false, hooks = hooks)
        val redrawTime = SurfacesRuntime.REDRAW_DEBOUNCE_MILLIS + 1
        fun assertInitialRedraw() {
            assertEquals(2, calls.count { it == "clear" })
            assertEquals(1, calls.count { it == "main chat" })
            assertEquals(1, calls.count { it == "persona" })
            assertEquals(1, calls.count { it == "tile" })
            assertEquals(5, calls.size)
        }
        try {
            harness.runtime.start()
            advanceTimeBy(redrawTime)
            assertInitialRedraw()

            harness.pairedFlow.value = true
            runCurrent()
            harness.runtime.stop()
            calls.clear()
            advanceTimeBy(redrawTime)
            assertNull(harness.runtime.mainChatLivePairing.value)

            harness.pairedFlow.value = false
            advanceTimeBy(redrawTime)
            assertTrue(calls.isEmpty())
            assertTrue(backgroundScope.isActive)

            harness.runtime.start()
            advanceTimeBy(redrawTime)
            assertInitialRedraw()
            calls.clear()
            harness.pairedFlow.value = true
            advanceTimeBy(redrawTime)
            assertEquals(1, calls.count { it == "ask persona" })
        } finally {
            harness.runtime.stop()
        }
    }

    @Test
    fun stopAndAwaitWaitsForAnInFlightConfiguredWidgetRefresh() {
        val entered = CountDownLatch(1)
        val release = CountDownLatch(1)
        val stopping = CountDownLatch(1)
        val executor = Executors.newSingleThreadExecutor()
        val hooks = WidgetRefreshHooks(
            resolveWidgetProviderClass = { _, _ -> MainChatWidgetReceiver::class.java.name },
            updateMainChatWidget = { _, _ ->
                entered.countDown()
                check(release.await(5, TimeUnit.SECONDS))
            },
        )
        val harness = Harness(context, pairingScope, CoroutineScope(SupervisorJob() + Dispatchers.Default), hooks = hooks)
        try {
            val refresh = harness.runtime.refreshConfiguredWidget(1)
            assertTrue(entered.await(5, TimeUnit.SECONDS))
            val stopped = executor.submit {
                stopping.countDown()
                harness.runtime.stopAndAwait()
            }
            assertTrue(stopping.await(5, TimeUnit.SECONDS))
            assertThrows(TimeoutException::class.java) { stopped.get(200, TimeUnit.MILLISECONDS) }
            assertTrue(refresh.isCancelled)

            release.countDown()
            stopped.get(5, TimeUnit.SECONDS)
            assertTrue(refresh.isCompleted)
        } finally {
            release.countDown()
            executor.shutdownNow()
            harness.close()
        }
    }

    @Test
    fun deduplicatesUnchangedMainChatSnapshotAcrossFiftySessionUpdates() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val runtimeScope = CoroutineScope(SupervisorJob() + dispatcher)
        var saveCount = 0
        var mainRefreshCount = 0
        var askRefreshCount = 0
        val lookRevBefore = WidgetLook.revision.value
        val mainLookRevBefore = MainChatWidget.currentLookRevision()

        val hooks = WidgetRefreshHooks(
            saveMainChatSnapshot = { ctx, pairing, snapshot, key ->
                saveCount += 1
                MainChatWidgetStore.save(ctx, pairing, snapshot, key)
            },
            refreshMainChat = {
                mainRefreshCount += 1
                MainChatWidget.refreshDataInternal(it, hasPlaced = { false })
            },
            refreshPersona = { PersonaWidget.refreshDataInternal(it, hasPlaced = { false }) },
            refreshAskPersona = {
                askRefreshCount += 1
                AskPersonaWidget.refreshDataInternal(it, hasPlaced = { false })
            },
            refreshTile = {},
        )

        val harness = Harness(context, pairingScope, runtimeScope, hooks = hooks)
        try {
            val mainSession = Session(
                machineId = mainKey.machineId,
                sessionId = mainKey.sessionId,
                assistant = true,
                status = "idle",
                lastText = "All clear in main chat.",
                updatedAt = "2026-11-29T00:00:00Z",
            )
            harness.assistantFlow.value = AssistantSnapshot(
                mainSession = mainKey,
                conversations = listOf(mainSession),
            )
            harness.sessionsFlow.value = listOf(mainSession)

            harness.runtime.start()
            runCurrent()
            advanceTimeBy(SurfacesRuntime.REDRAW_DEBOUNCE_MILLIS + 500L)
            runCurrent()

            assertEquals(1, saveCount)
            assertEquals(1, mainRefreshCount)
            assertEquals(0, askRefreshCount)
            assertEquals(lookRevBefore, WidgetLook.revision.value)
            assertEquals(mainLookRevBefore, MainChatWidget.currentLookRevision())

            // Inject 50 background agent session heartbeats that do not alter MainChatWidgetSnapshot.
            repeat(50) { tick ->
                val unrelatedAgent = Session(
                    machineId = "worker-host",
                    sessionId = "bg-agent-1",
                    assistant = false,
                    status = "working",
                    lastText = "Heartbeat tick #$tick",
                    updatedAt = "2026-11-29T00:01:${(tick % 60).toString().padStart(2, '0')}Z",
                )
                harness.sessionsFlow.value = listOf(mainSession, unrelatedAgent)
                runCurrent()
                advanceTimeBy(SurfacesRuntime.REDRAW_DEBOUNCE_MILLIS + 200L)
                runCurrent()
            }

            assertEquals("Unchanged render snapshot must not re-save", 1, saveCount)
            assertEquals("Unchanged render snapshot must not re-refresh MainChatWidget", 1, mainRefreshCount)
            assertEquals("MainChatObservation churn must never refresh AskPersonaWidget", 0, askRefreshCount)
            assertEquals("Data updates must not invalidate shared WidgetLook", lookRevBefore, WidgetLook.revision.value)
            assertEquals("Data updates must not bump MainChatWidget lookRevision", mainLookRevBefore, MainChatWidget.currentLookRevision())

            // A genuine visible change to the main session summary triggers exactly one more save + refresh.
            val updatedMain = mainSession.copy(lastText = "Deployment check passed.")
            harness.assistantFlow.value = AssistantSnapshot(
                mainSession = mainKey,
                conversations = listOf(updatedMain),
            )
            harness.sessionsFlow.value = listOf(updatedMain)
            runCurrent()
            advanceTimeBy(SurfacesRuntime.REDRAW_DEBOUNCE_MILLIS + 200L)
            runCurrent()

            assertEquals(2, saveCount)
            assertEquals(2, mainRefreshCount)
            assertEquals(0, askRefreshCount)
            assertEquals("Deployment check passed.", MainChatWidgetStore.read(context, pairingScope)?.summary)
            assertEquals(lookRevBefore, WidgetLook.revision.value)
            assertEquals(mainLookRevBefore, MainChatWidget.currentLookRevision())
        } finally {
            harness.close()
        }
    }

    @Test
    fun askPersonaRefreshesOnlyOnPairingChangeAndAppearanceRefreshDecouplesFromData() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val runtimeScope = CoroutineScope(SupervisorJob() + dispatcher)
        var askRefreshCount = 0

        val hooks = WidgetRefreshHooks(
            refreshMainChat = {},
            refreshPersona = {},
            refreshAskPersona = { askRefreshCount += 1 },
            refreshTile = {},
        )

        val harness = Harness(context, pairingScope, runtimeScope, hooks = hooks)
        try {
            harness.runtime.start()
            runCurrent()
            advanceTimeBy(SurfacesRuntime.REDRAW_DEBOUNCE_MILLIS + 500L)
            runCurrent()
            assertEquals(0, askRefreshCount)

            harness.pairedFlow.value = false
            runCurrent()
            advanceTimeBy(SurfacesRuntime.REDRAW_DEBOUNCE_MILLIS + 200L)
            runCurrent()
            assertEquals(1, askRefreshCount)

            val lookBefore = WidgetLook.revision.value
            val mainLookBefore = MainChatWidget.currentLookRevision()

            // Data refreshes must never invalidate appearance revisions.
            PersonaWidget.refreshDataInternal(context, hasPlaced = { false })
            AskPersonaWidget.refreshDataInternal(context, hasPlaced = { false })
            MainChatWidget.refreshDataInternal(context, hasPlaced = { false })
            assertEquals(lookBefore, WidgetLook.revision.value)
            assertEquals(mainLookBefore, MainChatWidget.currentLookRevision())

            // Appearance refreshes explicitly bump their respective revisions.
            PersonaWidget.refreshAppearanceInternal(context, hasPlaced = { false })
            assertTrue(WidgetLook.revision.value > lookBefore)
            MainChatWidget.refreshAppearanceInternal(context, hasPlaced = { false })
            assertTrue(MainChatWidget.currentLookRevision() > mainLookBefore)
        } finally {
            harness.close()
        }
    }
}
