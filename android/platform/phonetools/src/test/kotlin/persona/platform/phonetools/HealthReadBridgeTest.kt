package persona.platform.phonetools

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Hello
import persona.core.contracts.ServerEvent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.DeviceRelayCall
import persona.core.contracts.api.DeviceRelayCancel
import persona.core.contracts.api.DeviceRelayDeviceID
import persona.core.contracts.api.DeviceRelayInstallationID
import persona.core.contracts.api.DeviceRelayManagerID
import persona.core.contracts.api.DeviceRelayChannelRegistration
import persona.core.contracts.api.DeviceRelayOriginBinding
import persona.core.contracts.api.DeviceRelayResult
import persona.core.contracts.api.DeviceRelayTransport
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.SocketHello
import java.time.Instant

class HealthReadBridgeTest {
    private val now = Instant.parse("2026-12-23T12:00:00Z")
    private val installation = "i".repeat(32)
    private val deviceId = "dev_phone"

    private class FakeConnection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>()
        override val currentHello = MutableStateFlow<SocketHello?>(SocketHello(1, Hello()))
        override fun reconnect() = Unit
        override fun send(message: JsonObject): Boolean = true
    }

    private class FakeTransport : DeviceRelayTransport {
        val calls = MutableSharedFlow<DeviceRelayCall>(extraBufferCapacity = 8)
        val cancels = MutableSharedFlow<DeviceRelayCancel>(extraBufferCapacity = 8)
        val registrations = mutableListOf<DeviceRelayChannelRegistration>()
        val results = mutableListOf<DeviceRelayResult>()
        val resultWaiters = mutableMapOf<String, CompletableDeferred<DeviceRelayResult>>()
        var protectedChannel: String? = null

        override fun callsFor(channel: String) = calls
        override fun cancelsFor(channel: String) = cancels
        override fun discardPending(channel: String) = Unit
        override fun register(registration: DeviceRelayChannelRegistration): Boolean {
            registrations += registration
            return true
        }
        override fun unregister(channel: String): Boolean = true
        override fun result(channel: String, callId: String, result: DeviceRelayResult): Boolean {
            results += result
            resultWaiters.remove(callId)?.complete(result)
            return true
        }
        override fun requireOriginBinding(channel: String) {
            protectedChannel = channel
        }
    }

    private class FakeGateway : HealthReadGateway {
        var service = HealthServiceState.AVAILABLE
        var granted: Set<String> = HealthReadType.all.map { it.readPermission }.toSet()
        var summaryValues: Map<HealthReadType, Double?> = HealthReadType.all.associateWith { 1.0 }
        var recordHandler: suspend (HealthReadType, Instant, Instant, Int, String?) -> HealthRecordBatch =
            { _, _, _, _, token -> HealthRecordBatch(emptyList(), token?.let { "next-$it" }) }
        var tokenHandler: suspend (HealthReadType) -> String = { "${it.wire}-token-1" }
        var changeHandler: suspend (HealthReadType, String) -> HealthChangeBatch =
            { type, token -> HealthChangeBatch(emptyList(), token, false) }
        var workoutHandler: suspend (Instant, Instant, Int, String?) -> HealthWorkoutBatch =
            { _, _, _, token -> HealthWorkoutBatch(emptyList(), token) }
        var summaryReads = 0

        override suspend fun serviceState() = service
        override suspend fun grantedPermissions() = granted
        override suspend fun summary(type: HealthReadType, start: Instant, end: Instant): Double? {
            summaryReads++
            return summaryValues[type]
        }
        override suspend fun readRecords(
            type: HealthReadType,
            start: Instant,
            end: Instant,
            limit: Int,
            pageToken: String?,
        ) = recordHandler(type, start, end, limit, pageToken)
        override suspend fun createChangesToken(type: HealthReadType) = tokenHandler(type)
        override suspend fun readChanges(type: HealthReadType, token: String) = changeHandler(type, token)
        override suspend fun readWorkouts(start: Instant, end: Instant, limit: Int, pageToken: String?) =
            workoutHandler(start, end, limit, pageToken)
    }

    private fun origin(
        manager: String = "mgr-a",
        installationId: String = installation,
        generation: Long = 42,
        device: String = deviceId,
        channel: String = "health-read",
    ) = DeviceRelayOriginBinding(
        version = 1,
        managerId = DeviceRelayManagerID(manager),
        installationId = DeviceRelayInstallationID(installationId),
        installationGeneration = generation,
        channel = channel,
        deviceId = DeviceRelayDeviceID(device),
        operation = "device.relay.call",
        scope = "device.relay:$channel",
        issuedAt = now.minusSeconds(5),
        expiresAt = now.plusSeconds(60),
    )

    private fun payload(
        op: String = "capabilities",
        protocolVersion: Int? = 1,
        types: List<String>? = null,
        limit: Int? = null,
        cursor: String? = null,
        start: String? = null,
        end: String? = null,
        device: String? = null,
        extra: Map<String, String> = emptyMap(),
    ): JsonObject = buildJsonObject {
        if (protocolVersion != null) put("protocol_version", protocolVersion)
        put("op", op)
        if (types != null) put("types", buildJsonArray { types.forEach { add(JsonPrimitive(it)) } })
        if (limit != null) put("limit", limit)
        if (cursor != null) put("cursor", cursor)
        if (start != null) put("start", start)
        if (end != null) put("end", end)
        if (device != null) put("device_id", device)
        extra.forEach { (key, value) -> put(key, value) }
    }

    private fun call(
        payload: JsonObject,
        id: String = "dr_1",
        origin: DeviceRelayOriginBinding? = origin(),
        deadlineMs: Long = 10_000,
    ) = DeviceRelayCall("health-read", id, deadlineMs, payload, origin)

    private fun bridge(
        transport: FakeTransport = FakeTransport(),
        connection: FakeConnection = FakeConnection(),
        gateway: FakeGateway = FakeGateway(),
        foreground: () -> Boolean = { true },
        online: () -> Boolean = { true },
        scope: CoroutineScope = CoroutineScope(SupervisorJob() + Dispatchers.Default),
    ): HealthReadBridge = HealthReadBridge(
        transport = transport,
        connection = connection,
        deviceId = deviceId,
        deviceName = "Test Phone",
        appVersion = "1.0",
        gateway = gateway,
        scope = scope,
        foreground = foreground,
        online = online,
        now = { now },
    )

    private fun DeviceRelayResult.code(): String? = error?.code
    private fun DeviceRelayResult.json(): JsonObject = requireNotNull(result)

    private fun record(
        id: String,
        type: HealthReadType,
        start: Instant,
        value: Double = 1.0,
    ) = HealthRecordItem(id, type, start, start.plusSeconds(60), value, "com.example.health")

    @Test fun capabilitiesAreExplicitAndReadOnly() = runBlocking {
        val gateway = FakeGateway()
        val bridge = bridge(gateway = gateway)
        val result = bridge.handleCall(call(payload()))
        assertTrue(result.ok)
        val json = result.json()
        assertEquals(1L, json.getValue("protocol_version").jsonPrimitive.content.toLong())
        assertEquals(listOf(1), json.getValue("protocol_versions").jsonArray.map { it.jsonPrimitive.content.toInt() })
        assertEquals("granted", json.getValue("permission").jsonPrimitive.content)
        assertEquals("ready", json.getValue("availability").jsonPrimitive.content)
        assertEquals(now.toString(), json.getValue("snapshot_at").jsonPrimitive.content)
        val types = json.getValue("types").jsonArray
        assertEquals(6, types.size)
        assertTrue(types.all { it.jsonObject.getValue("read").jsonPrimitive.content.toBooleanStrict() })
        assertTrue(types.all { !it.jsonObject.getValue("write").jsonPrimitive.content.toBooleanStrict() })
        bridge.close()
    }

    @Test fun deniedAndUnavailableStatesNeverBecomeEmptySuccess() = runBlocking {
        val gateway = FakeGateway().apply { granted = emptySet() }
        val bridge = bridge(gateway = gateway)
        val denied = bridge.handleCall(call(payload()))
        assertTrue(denied.ok)
        assertEquals("unknown", denied.json().getValue("permission").jsonPrimitive.content)
        assertEquals("permission_required", denied.json().getValue("availability").jsonPrimitive.content)

        gateway.granted = setOf(HealthReadType.STEPS.readPermission)
        val partial = bridge.handleCall(call(payload(), id = "partial-capabilities"))
        assertTrue(partial.ok)
        assertEquals("granted", partial.json().getValue("permission").jsonPrimitive.content)
        assertEquals("ready", partial.json().getValue("availability").jsonPrimitive.content)
        val types = partial.json().getValue("types").jsonArray.associateBy {
            it.jsonObject.getValue("type").jsonPrimitive.content
        }
        assertTrue(types.getValue("steps").jsonObject.getValue("read").jsonPrimitive.content.toBooleanStrict())
        assertFalse(types.getValue("workout").jsonObject.getValue("read").jsonPrimitive.content.toBooleanStrict())
        assertTrue("per-type permission belongs in read, not an undecoded extra",
            "granted" !in types.getValue("steps").jsonObject)
        val grantedRead = bridge.handleCall(call(payload("records", types = listOf("steps")), id = "partial-steps"))
        assertTrue("a granted type must not be blocked by other denied types", grantedRead.ok)

        val records = bridge.handleCall(call(payload("records", types = listOf("steps", "distance"))))
        assertEquals("permission_required", records.code())

        gateway.service = HealthServiceState.MISSING
        val missing = bridge.handleCall(call(payload("records", types = listOf("steps"))))
        assertEquals("unavailable", missing.code())
        bridge.close()

        val background = bridge(foreground = { false })
        assertEquals("unavailable", background.handleCall(call(payload("records"))).code())
        background.close()
        val offline = bridge(online = { false })
        assertEquals("unavailable", offline.handleCall(call(payload("records"))).code())
        offline.close()
    }

    @Test fun requestValidationRejectsWritesUnknownsAndExcessBounds() = runBlocking {
        val bridge = bridge()
        val cases = listOf(
            payload(protocolVersion = null) to "unsupported",
            payload(protocolVersion = 2) to "unsupported",
            payload(op = "delete_everything") to "write_denied",
            payload(op = "summaries", extra = mapOf("samples" to "[]")) to "write_denied",
            payload(op = "unknown") to "unsupported",
            payload(limit = 101) to "invalid_query",
            payload(limit = -1) to "invalid_query",
            payload(types = listOf("blood_pressure")) to "invalid_query",
            payload(types = listOf("steps", "steps")) to "invalid_query",
            payload(extra = mapOf("manager_id" to "spoof")) to "invalid_query",
            payload(start = now.toString(), end = now.minusSeconds(1).toString()) to "invalid_query",
            payload(start = now.minusSeconds(367 * 86400).toString(), end = now.toString()) to "invalid_query",
            payload(device = "dev_other") to "invalid_query",
        )
        for ((index, case) in cases.withIndex()) {
            val result = bridge.handleCall(call(case.first, id = "dr_$index"))
            assertEquals("case $index", case.second, result.code())
        }
        bridge.close()
    }

    @Test fun missingOrExpiredOriginIsRejectedBeforeTheGateway() = runBlocking {
        val gateway = FakeGateway()
        val bridge = bridge(gateway = gateway)
        assertEquals("origin_binding_required", bridge.handleCall(call(payload(), origin = null)).code())
        assertEquals(
            "origin_binding_invalid",
            bridge.handleCall(call(payload(), origin = origin(generation = 0))).code(),
        )
        assertEquals(
            "origin_binding_invalid",
            bridge.handleCall(call(payload(), origin = origin(device = "other"))).code(),
        )
        val expired = origin().copy(expiresAt = now.minusSeconds(1))
        assertEquals("origin_binding_expired", bridge.handleCall(call(payload(), origin = expired)).code())
        bridge.close()
    }

    @Test fun summariesAreBoundedAndCursorPagedWithoutReaggregating() = runBlocking {
        val gateway = FakeGateway()
        gateway.summaryValues = HealthReadType.all.associateWith { 1.0 }
        val bridge = bridge(gateway = gateway)
        val first = bridge.handleCall(call(payload("summaries", limit = 2), id = "s1"))
        assertTrue(first.ok)
        assertEquals(2, first.json().getValue("items").jsonArray.size)
        assertTrue(first.json().getValue("has_more").jsonPrimitive.content.toBooleanStrict())
        val cursor = first.json().getValue("next_cursor").jsonPrimitive.content
        assertEquals(6, gateway.summaryReads)

        // Go normalizeQuery sends fresh default start/end on a cursor-only continuation. They differ from the
        // first page's frozen window by a few seconds and must not be treated as an illegal window change.
        val normalizedStart = now.minusSeconds(30L * 86400L - 5L).toString()
        val normalizedEnd = now.plusSeconds(5).toString()
        val second = bridge.handleCall(call(payload("summaries", limit = 2, cursor = cursor,
            start = normalizedStart, end = normalizedEnd), id = "s2"))
        assertTrue(second.ok)
        assertEquals(2, second.json().getValue("items").jsonArray.size)
        assertTrue(second.json().getValue("has_more").jsonPrimitive.content.toBooleanStrict())
        assertEquals(cursor, second.json().getValue("next_cursor").jsonPrimitive.content)
        assertEquals("the remaining summary page comes from the frozen first snapshot", 6, gateway.summaryReads)

        val third = bridge.handleCall(call(payload("summaries", limit = 2, cursor = cursor), id = "s3"))
        assertEquals(2, third.json().getValue("items").jsonArray.size)
        assertFalse(third.json().getValue("has_more").jsonPrimitive.content.toBooleanStrict())
        assertNull(third.json()["next_cursor"])
        bridge.close()
    }

    @Test fun recordsMergeTypesStablyAndHonorLimit() = runBlocking {
        val gateway = FakeGateway()
        val t = now.minusSeconds(3600)
        gateway.recordHandler = { type, _, _, _, _ ->
            val items = when (type) {
                HealthReadType.STEPS -> listOf(record("b", type, t), record("a", type, t.plusSeconds(10)))
                HealthReadType.DISTANCE -> listOf(record("c", type, t), record("d", type, t.plusSeconds(20)))
                else -> emptyList()
            }
            HealthRecordBatch(items, null)
        }
        val bridge = bridge(gateway = gateway)
        val request = payload("records", types = listOf("steps", "distance"), limit = 2)
        val first = bridge.handleCall(call(request, id = "r1"))
        assertTrue(first.ok)
        assertEquals(listOf("b", "c"), first.json().getValue("items").jsonArray.map {
            it.jsonObject.getValue("id").jsonPrimitive.content
        })
        val cursor = first.json().getValue("next_cursor").jsonPrimitive.content
        assertTrue(first.json().getValue("has_more").jsonPrimitive.content.toBooleanStrict())

        val second = bridge.handleCall(call(payload("records", types = listOf("steps", "distance"), limit = 2, cursor = cursor), id = "r2"))
        assertEquals(listOf("a", "d"), second.json().getValue("items").jsonArray.map {
            it.jsonObject.getValue("id").jsonPrimitive.content
        })
        assertFalse(second.json().getValue("has_more").jsonPrimitive.content.toBooleanStrict())
        bridge.close()
    }

    @Test fun changesEstablishBaselineThenReturnUpsertsAndTombstones() = runBlocking {
        val gateway = FakeGateway()
        val t = now.minusSeconds(3600)
        var token = "token-1"
        gateway.tokenHandler = { token }
        gateway.changeHandler = { type, requested ->
            assertEquals(token, requested)
            token = "token-2"
            HealthChangeBatch(
                items = listOf(
                    HealthChangeItem(type, "upsert", record("r1", type, t), null, t),
                    HealthChangeItem(type, "delete", null, "gone", null),
                ),
                nextChangesToken = token,
                hasMore = false,
            )
        }
        val bridge = bridge(gateway = gateway)
        val baseline = bridge.handleCall(call(payload("changes", types = listOf("steps")), id = "c1"))
        assertTrue(baseline.ok)
        assertEquals(0, baseline.json().getValue("items").jsonArray.size)
        assertTrue(baseline.json().getValue("baseline").jsonPrimitive.content.toBooleanStrict())
        val cursor = baseline.json().getValue("next_cursor").jsonPrimitive.content

        val changes = bridge.handleCall(call(payload("changes", types = listOf("steps"), cursor = cursor), id = "c2"))
        assertTrue(changes.ok)
        val items = changes.json().getValue("items").jsonArray
        assertEquals(listOf("upsert", "delete"), items.map { it.jsonObject.getValue("op").jsonPrimitive.content })
        assertEquals("gone", items[1].jsonObject.getValue("record").jsonObject.getValue("id").jsonPrimitive.content)
        assertNotNull(changes.json()["next_cursor"])
        bridge.close()
    }

    @Test fun changePollAcceptsUpsertsAfterTheOriginalQueryEnd() = runBlocking {
        val gateway = FakeGateway()
        val originalEnd = now
        val futureModifiedAt = originalEnd.plusSeconds(3_600)
        gateway.changeHandler = { type, _ ->
            HealthChangeBatch(
                items = listOf(
                    HealthChangeItem(
                        type = type,
                        op = "upsert",
                        record = record("later", type, futureModifiedAt),
                        deletedRecordId = null,
                        changedAt = futureModifiedAt,
                    ),
                ),
                nextChangesToken = "next-token",
                hasMore = false,
            )
        }
        val bridge = bridge(gateway = gateway)
        val baseline = bridge.handleCall(
            call(payload("changes", types = listOf("steps"), end = originalEnd.toString()), id = "cf1"),
        )
        val cursor = baseline.json().getValue("next_cursor").jsonPrimitive.content

        val polled = bridge.handleCall(
            call(payload("changes", types = listOf("steps"), cursor = cursor), id = "cf2"),
        )
        assertTrue(polled.ok)
        val items = polled.json().getValue("items").jsonArray
        assertEquals(1, items.size)
        assertEquals("later", items.single().jsonObject.getValue("record").jsonObject.getValue("id").jsonPrimitive.content)
        bridge.close()
    }

    @Test fun changesPagesAdvanceByChangeTokensWithoutRestartingTheSnapshot() = runBlocking {
        val gateway = FakeGateway()
        val t = now.minusSeconds(3600)
        var changeReads = 0
        gateway.changeHandler = { type, _ ->
            changeReads++
            HealthChangeBatch(
                items = listOf("c3", "c1", "c2").map { id ->
                    HealthChangeItem(type, "upsert", record(id, type, t), null, t)
                },
                nextChangesToken = "next-token",
                hasMore = false,
            )
        }
        val bridge = bridge(gateway = gateway)
        val baseline = bridge.handleCall(call(payload("changes", types = listOf("steps")), id = "c0"))
        var cursor = baseline.json().getValue("next_cursor").jsonPrimitive.content
        val ids = mutableListOf<String>()

        for (page in 1..3) {
            val response = bridge.handleCall(
                call(payload("changes", types = listOf("steps"), limit = 1, cursor = cursor), id = "c$page"),
            )
            assertTrue(response.ok)
            val items = response.json().getValue("items").jsonArray
            assertEquals(1, items.size)
            ids += items.single().jsonObject.getValue("record").jsonObject.getValue("id").jsonPrimitive.content
            cursor = response.json().getValue("next_cursor").jsonPrimitive.content
        }
        assertEquals(listOf("c1", "c2", "c3"), ids)
        assertEquals("one native change read fills the bounded pending buffer", 1, changeReads)
        bridge.close()
    }

    @Test fun expiredChangeTokenIsExplicitAndInvalidatesTheCursor() = runBlocking {
        val gateway = FakeGateway()
        val bridge = bridge(gateway = gateway)
        val baseline = bridge.handleCall(call(payload("changes", types = listOf("steps")), id = "c1"))
        val cursor = baseline.json().getValue("next_cursor").jsonPrimitive.content
        gateway.changeHandler = { _, _ -> throw HealthCursorExpiredException("expired") }

        val expired = bridge.handleCall(call(payload("changes", types = listOf("steps"), cursor = cursor), id = "c2"))
        assertEquals("cursor_expired", expired.code())
        assertTrue(expired.error?.message?.contains("restart") == true)

        val reused = bridge.handleCall(call(payload("changes", types = listOf("steps"), cursor = cursor), id = "c3"))
        assertEquals("cursor_expired", reused.code())
        bridge.close()
    }

    @Test fun cursorsAndAuthorizationAreIsolatedByInstallationEpoch() = runBlocking {
        val transport = FakeTransport()
        val bridge = bridge(transport = transport)
        val first = bridge.handleCall(call(payload("summaries", limit = 1), id = "i1"))
        val cursor = first.json().getValue("next_cursor").jsonPrimitive.content
        val key = origin().installationKey
        assertEquals("granted" to "ready", bridge.authorizationFor(key))

        val otherInstallation = bridge.handleCall(
            call(payload("summaries", limit = 1, cursor = cursor), id = "i2", origin = origin(installationId = "j".repeat(32))),
        )
        assertEquals("cursor_expired", otherInstallation.code())

        val reinstalled = bridge.handleCall(
            call(payload("summaries", limit = 1, cursor = cursor), id = "i3", origin = origin(generation = 43)),
        )
        assertEquals("cursor_expired", reinstalled.code())
        assertNull("old generation authorization state must be removed", bridge.authorizationFor(key))
        assertNotNull(bridge.authorizationFor(origin(generation = 43).installationKey))
        bridge.close()
    }

    @Test fun workoutsUseBoundedPagesAndRejectOtherTypes() = runBlocking {
        val gateway = FakeGateway()
        gateway.workoutHandler = { _, _, limit, token ->
            assertEquals(2, limit)
            val item = buildJsonObject {
                put("id", "w1")
                put("start", now.minusSeconds(60).toString())
                put("end", now.toString())
                put("duration", 60.0)
            }
            HealthWorkoutBatch(listOf(item), if (token == null) "page-2" else null)
        }
        val bridge = bridge(gateway = gateway)
        val first = bridge.handleCall(call(payload("workouts", types = listOf("workout"), limit = 2)))
        assertEquals(1, first.json().getValue("items").jsonArray.size)
        assertTrue(first.json().getValue("has_more").jsonPrimitive.content.toBooleanStrict())
        assertEquals("invalid_query", bridge.handleCall(call(payload("workouts", types = listOf("steps")))).code())
        bridge.close()
    }

    @Test fun manifestAddsNoWriteOrBackgroundHealthAccess() {
        val manifest = java.io.File("src/main/AndroidManifest.xml").readText()
        assertFalse(manifest.contains("android.permission.health.WRITE_"))
        assertFalse(manifest.contains("READ_HEALTH_DATA_IN_BACKGROUND"))
        assertFalse(manifest.contains("android.permission.health.READ_HEALTH_DATA_HISTORY"))
    }

    @Test fun localDeadlineReleasesTheReadAndAllowsTheNextCall() = runBlocking {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        val transport = FakeTransport()
        val entered = CompletableDeferred<Unit>()
        val gateway = FakeGateway().apply {
            recordHandler = { _, _, _, _, _ ->
                entered.complete(Unit)
                awaitCancellation()
            }
        }
        val bridge = bridge(transport = transport, gateway = gateway, scope = scope)
        bridge.start()
        withTimeout(2_000) { transport.calls.subscriptionCount.first { it > 0 } }

        val timedOutResult = CompletableDeferred<DeviceRelayResult>()
        transport.resultWaiters["dr_timeout"] = timedOutResult
        transport.calls.emit(
            call(payload("records", types = listOf("steps")), id = "dr_timeout", deadlineMs = 50),
        )
        withTimeout(2_000) { entered.await() }
        assertEquals("unavailable", withTimeout(2_000) { timedOutResult.await() }.code())

        gateway.recordHandler = { _, _, _, _, _ -> HealthRecordBatch(emptyList(), null) }
        val retryResult = CompletableDeferred<DeviceRelayResult>()
        transport.resultWaiters["dr_retry"] = retryResult
        transport.calls.emit(call(payload("records", types = listOf("steps")), id = "dr_retry"))
        assertTrue(withTimeout(2_000) { retryResult.await() }.ok)

        bridge.close()
        scope.cancel()
    }

    @Test fun cancelAndDisconnectCancelInFlightReadsAndClearState() = runBlocking {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        val transport = FakeTransport()
        val connection = FakeConnection()
        val entered = CompletableDeferred<Unit>()
        val gateway = FakeGateway().apply {
            recordHandler = { _, _, _, _, _ ->
                entered.complete(Unit)
                awaitCancellation()
            }
        }
        val bridge = bridge(transport = transport, connection = connection, gateway = gateway, scope = scope)
        bridge.start()
        withTimeout(2_000) { transport.calls.subscriptionCount.first { it > 0 } }
        assertEquals("health-read", transport.protectedChannel)
        assertEquals(true, transport.registrations.single().originBinding?.required)

        val result = CompletableDeferred<DeviceRelayResult>()
        transport.resultWaiters["dr_cancel"] = result
        transport.calls.emit(call(payload("records", types = listOf("steps")), id = "dr_cancel"))
        withTimeout(2_000) { entered.await() }
        bridge.cancelCall("dr_cancel", "caller_cancelled")
        val cancelled = withTimeout(2_000) { result.await() }
        assertEquals("cancelled", cancelled.code())

        // Populate per-installation state, then drop the socket: all state is cleared.
        val capResult = CompletableDeferred<DeviceRelayResult>()
        transport.resultWaiters["dr_cap"] = capResult
        transport.calls.emit(call(payload(), id = "dr_cap"))
        withTimeout(2_000) { capResult.await() }
        assertNotNull(bridge.authorizationFor(origin().installationKey))
        connection.currentHello.value = null
        withTimeout(2_000) {
            while (bridge.authorizationFor(origin().installationKey) != null) kotlinx.coroutines.delay(10)
        }
        bridge.close()
        scope.cancel()
    }
}
