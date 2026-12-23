package persona.core.hub

import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.ServerEvent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.DeviceRelayChannelRegistration
import persona.core.contracts.api.DeviceRelayDeviceID
import persona.core.contracts.api.DeviceRelayInstallationID
import persona.core.contracts.api.DeviceRelayManagerID
import persona.core.contracts.api.DeviceRelayOriginSupport
import persona.core.contracts.api.HubConnection
import java.time.Instant

class HubDeviceRelayOriginBindingTest {
    private val now = Instant.parse("2026-12-23T00:00:00Z")
    private val installation = "i".repeat(32)

    private class FakeSocket : HubConnection {
        val sent = mutableListOf<JsonObject>()
        override val state = MutableStateFlow(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject): Boolean {
            sent += message
            return true
        }
    }

    private fun origin(
        channel: String = "health-read",
        operation: String = "device.relay.call",
        manager: String = "mgr-a",
        installationId: String = installation,
        generation: Long = 42L,
        device: String = "dev_phone",
        scope: String = "device.relay:$channel",
        issued: Instant = now.minusSeconds(5),
        expires: Instant = now.plusSeconds(30),
    ): JsonObject = buildJsonObject {
        put("version", 1)
        put("manager_id", manager)
        put("installation_id", installationId)
        put("installation_generation", generation)
        put("channel", channel)
        put("device_id", device)
        put("operation", operation)
        put("scope", scope)
        put("issued_at", issued.toString())
        put("expires_at", expires.toString())
    }

    private fun frame(
        type: String = "device_relay_call",
        channel: String = "health-read",
        callId: String = "dr_1",
        origin: JsonObject? = origin(
            channel = channel,
            operation = if (type == "device_relay_call") "device.relay.call" else "device.relay.cancel",
        ),
        payload: JsonObject? = null,
    ): JsonObject = buildJsonObject {
        put("type", type)
        put("channel", channel)
        put("call_id", callId)
        if (type == "device_relay_call") put("deadline_ms", 5_000)
        if (origin != null) put("origin_binding", origin)
        if (payload != null) put("payload", payload)
    }

    private fun transport(
        socket: FakeSocket,
        managers: Set<String>? = null,
    ): HubDeviceRelayTransport = HubDeviceRelayTransport(
        connection = socket,
        expectedDeviceId = "dev_phone",
        clock = { now },
        activeManagerIds = { managers },
    ).also { it.requireOriginBinding("health-read") }

    private fun errorCode(socket: FakeSocket): String {
        val reply = socket.sent.last()
        assertEquals("device_relay_result", reply.getValue("type").jsonPrimitive.content)
        assertEquals(false, reply.getValue("ok").jsonPrimitive.content.toBooleanStrict())
        return reply.getValue("error").jsonObject.getValue("code").jsonPrimitive.content
    }

    @Test fun registrationAdvertisesRequiredVersionOneBinding() {
        val socket = FakeSocket()
        val transport = HubDeviceRelayTransport(socket, expectedDeviceId = "dev_phone")
        assertTrue(
            transport.register(
                DeviceRelayChannelRegistration(
                    channel = "health-read",
                    deviceId = "dev_phone",
                    deviceName = "Phone",
                    originBinding = DeviceRelayOriginSupport(version = 1, required = true),
                ),
            ),
        )
        val wire = socket.sent.single()
        assertEquals("device_relay_register", wire.getValue("type").jsonPrimitive.content)
        assertEquals(1L, wire.getValue("protocol_version").jsonPrimitive.content.toLong())
        val binding = wire.getValue("origin_binding").jsonObject
        assertEquals(1L, binding.getValue("version").jsonPrimitive.content.toLong())
        assertTrue(binding.getValue("required").jsonPrimitive.content.toBooleanStrict())

        assertTrue(
            transport.register(
                DeviceRelayChannelRegistration(
                    channel = "phone_control",
                    deviceId = "dev_phone",
                    deviceName = "Phone",
                ),
            ),
        )
        assertTrue("legacy channels omit origin_binding", "origin_binding" !in socket.sent.last())
    }

    @Test fun validCallPassesEveryVerifiedFieldAndIgnoresPayloadIdentity() = runBlocking {
        val socket = FakeSocket()
        val transport = transport(socket)
        val payload = buildJsonObject {
            put("protocol_version", 1)
            put("op", "capabilities")
            put("manager_id", "payload-spoof")
        }
        assertTrue(transport.accept(frame(payload = payload)))
        val call = withTimeout(1_000) { transport.callsFor("health-read").first() }
        assertEquals(payload, call.payload)
        val origin = requireNotNull(call.origin)
        assertEquals("mgr-a", origin.managerId.raw)
        assertEquals(installation, origin.installationId.raw)
        assertEquals(42L, origin.installationGeneration)
        assertEquals("health-read", origin.channel)
        assertEquals("dev_phone", origin.deviceId.raw)
        assertEquals("device.relay.call", origin.operation)
        assertEquals("device.relay:health-read", origin.scope)
        assertEquals(now.minusSeconds(5), origin.issuedAt)
        assertEquals(now.plusSeconds(30), origin.expiresAt)
        assertTrue(socket.sent.isEmpty())
        transport.close()
    }

    @Test fun rfc3339NumericOffsetsAreAccepted() = runBlocking {
        val socket = FakeSocket()
        val transport = transport(socket)
        val offset = java.time.ZoneOffset.ofHours(8)
        val withOffset = origin()
            .with("issued_at", now.minusSeconds(5).atOffset(offset).toString())
            .with("expires_at", now.plusSeconds(30).atOffset(offset).toString())
        assertTrue(transport.accept(frame(origin = withOffset)))
        val call = withTimeout(1_000) { transport.callsFor("health-read").first() }
        assertEquals(now.minusSeconds(5), call.origin?.issuedAt)
        assertEquals(now.plusSeconds(30), call.origin?.expiresAt)
        transport.close()
    }

    @Test fun missingOriginIsRequiredAndNeverReachesTheHandler() = runBlocking {
        val socket = FakeSocket()
        val transport = transport(socket)
        assertTrue(transport.accept(frame(origin = null)))
        assertEquals("origin_binding_required", errorCode(socket))
        val delivered = runCatching {
            withTimeout(50) { transport.callsFor("health-read").first() }
        }
        assertTrue("a rejected call must not be queued", delivered.exceptionOrNull() is kotlinx.coroutines.TimeoutCancellationException)
        transport.close()
    }

    @Test fun malformedClaimsAndTargetMismatchesAreInvalid() {
        val cases = listOf<(JsonObject) -> JsonObject>(
            { origin -> origin.with("version", 2) },
            { origin -> origin.without("manager_id") },
            { origin -> origin.with("manager_id", "") },
            { origin -> origin.with("installation_id", "short") },
            { origin -> origin.with("installation_generation", 0) },
            { origin -> origin.with("installation_generation", "42") },
            { origin -> origin.with("channel", "other") },
            { origin -> origin.with("operation", "device.relay.cancel") },
            { origin -> origin.with("scope", "device.relay:other") },
            { origin -> origin.with("device_id", "dev_other") },
            { origin -> origin.with("issued_at", "not-a-time") },
            { origin -> origin.with("issued_at", now.plusSeconds(40).toString()) },
            { origin -> origin.with("unexpected", "identity") },
        )
        for ((index, mutate) in cases.withIndex()) {
            val socket = FakeSocket()
            val transport = transport(socket)
            val raw = mutate(origin())
            assertTrue("case $index", transport.accept(frame(origin = raw)))
            assertEquals("case $index", "origin_binding_invalid", errorCode(socket))
            transport.close()
        }
    }

    @Test fun expiredBindingHasItsOwnCode() {
        val socket = FakeSocket()
        val transport = transport(socket)
        val expired = origin(issued = now.minusSeconds(60), expires = now.minusSeconds(1))
        assertTrue(transport.accept(frame(origin = expired)))
        assertEquals("origin_binding_expired", errorCode(socket))
    }

    @Test fun inactiveManagerIsRejected() {
        val socket = FakeSocket()
        val transport = transport(socket, managers = setOf("mgr-active"))
        assertTrue(transport.accept(frame()))
        assertEquals("origin_binding_invalid", errorCode(socket))
    }

    @Test fun validManagerIsAllowed() = runBlocking {
        val socket = FakeSocket()
        val transport = transport(socket, managers = setOf("mgr-a"))
        assertTrue(transport.accept(frame()))
        assertEquals("dr_1", withTimeout(1_000) { transport.callsFor("health-read").first() }.callId)
        assertTrue(socket.sent.isEmpty())
        transport.close()
    }

    @Test fun cancelMustMatchTheActiveCallInstallationEpoch() = runBlocking {
        val socket = FakeSocket()
        val transport = transport(socket)
        assertTrue(transport.accept(frame()))
        val call = withTimeout(1_000) { transport.callsFor("health-read").first() }
        assertEquals(42L, call.origin?.installationGeneration)

        val otherGeneration = origin(
            operation = "device.relay.cancel",
            generation = 43L,
        )
        assertTrue(transport.accept(frame(type = "device_relay_cancel", origin = otherGeneration)))
        assertTrue("a rejected cancel must not send a call result", socket.sent.isEmpty())

        val otherInstallation = origin(
            operation = "device.relay.cancel",
            installationId = "j".repeat(32),
        )
        assertTrue(transport.accept(frame(type = "device_relay_cancel", origin = otherInstallation)))
        assertTrue("a rejected cancel must not send a call result", socket.sent.isEmpty())

        val sameOwner = origin(operation = "device.relay.cancel")
        assertTrue(transport.accept(frame(type = "device_relay_cancel", origin = sameOwner)))
        val cancel = withTimeout(1_000) { transport.cancelsFor("health-read").first() }
        assertEquals("dr_1", cancel.callId)
        assertEquals(42L, cancel.origin?.installationGeneration)
        transport.result("health-read", "dr_1", persona.core.contracts.api.DeviceRelayResult.ok(buildJsonObject { }))

        // Once the call finishes, an unknown cancel no longer inherits the old ownership.
        socket.sent.clear()
        assertTrue(transport.accept(frame(type = "device_relay_cancel", origin = otherGeneration)))
        assertTrue(socket.sent.isEmpty())
        transport.close()
    }

    @Test fun hubTimeoutCancelWithoutOriginDoesNotBypassRequiredBinding() = runBlocking {
        val socket = FakeSocket()
        val transport = transport(socket)
        assertTrue(transport.accept(frame()))
        withTimeout(1_000) { transport.callsFor("health-read").first() }

        // The hub's own deadline cancel is unbound. The phone relies on its shorter local deadline
        // instead of relaxing the protected channel's missing-origin rule. The rejected cancel is
        // silent so it cannot complete the still-active call on the hub.
        assertTrue(transport.accept(frame(type = "device_relay_cancel", origin = null)))
        assertTrue(socket.sent.isEmpty())

        // The original owner's valid cancel still works, proving the rejected frame did not clear
        // the active call's ownership or emit a terminal result for it.
        assertTrue(transport.accept(frame(type = "device_relay_cancel", origin = origin(operation = "device.relay.cancel"))))
        withTimeout(1_000) { transport.cancelsFor("health-read").first() }
        assertTrue(socket.sent.isEmpty())
        transport.close()
    }

    @Test fun optionalLegacyChannelStillAcceptsMissingOrigin() = runBlocking {
        val socket = FakeSocket()
        val transport = HubDeviceRelayTransport(socket, expectedDeviceId = "dev_phone", clock = { now })
        assertTrue(
            transport.register(
                DeviceRelayChannelRegistration("phone_control", deviceId = "dev_phone", deviceName = "Phone"),
            ),
        )
        assertTrue(transport.accept(frame(channel = "phone_control", origin = null)))
        val call = withTimeout(1_000) { transport.callsFor("phone_control").first() }
        assertNull(call.origin)
        assertTrue(socket.sent.size == 1) // registration only
        transport.close()
    }

    private fun JsonObject.with(key: String, value: Any?): JsonObject = buildJsonObject {
        for ((k, v) in this@with) if (k != key) put(k, v)
        when (value) {
            null -> Unit
            is Int -> put(key, value)
            is Long -> put(key, value)
            is String -> put(key, value)
            else -> error("unsupported test value")
        }
    }

    private fun JsonObject.without(key: String): JsonObject = buildJsonObject {
        for ((k, v) in this@without) if (k != key) put(k, v)
    }
}
