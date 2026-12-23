package persona.core.hub

import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.receiveAsFlow
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.longOrNull
import kotlinx.serialization.json.put
import persona.core.contracts.api.DeviceRelayCall
import persona.core.contracts.api.DeviceRelayCancel
import persona.core.contracts.api.DeviceRelayChannelRegistration
import persona.core.contracts.api.DeviceRelayOriginBinding
import persona.core.contracts.api.DeviceRelayResult
import persona.core.contracts.api.DeviceRelayTransport
import persona.core.contracts.api.HubConnection
import java.time.Instant

/**
 * Feeds `device_relay_call` and `device_relay_cancel` from the shared `/api/v1/ws` text hook,
 * routing each frame strictly by its `channel` without ever touching `register_phone.tools` or `tool_call`.
 *
 * A channel that advertises `origin_binding.required` (or is explicitly protected with [requireOriginBinding]) never
 * receives a call or cancel without a valid host-verified origin. Optional legacy channels keep the old unbound path.
 * Cancel ownership additionally pins the manager/installation/generation of the call it targets.
 */
class HubDeviceRelayTransport(
    private val connection: HubConnection,
    expectedDeviceId: String? = null,
    clock: () -> Instant = { Instant.now() },
    activeManagerIds: () -> Set<String>? = { null },
) : DeviceRelayTransport, AutoCloseable {
    private class ChannelQueues {
        val calls = Channel<DeviceRelayCall>(QUEUE_CAPACITY)
        val cancels = Channel<DeviceRelayCancel>(CANCEL_CAPACITY)
    }

    private data class CallKey(val channel: String, val callId: String)

    private val lock = Any()
    private val channels = LinkedHashMap<String, ChannelQueues>()
    private val registrations = HashMap<String, DeviceRelayChannelRegistration>()
    private val protectedChannels = mutableSetOf<String>()
    private val callBindings = HashMap<CallKey, DeviceRelayOriginBinding.InstallationKey>()
    private val expectedDeviceId = expectedDeviceId?.trim()?.takeIf { it.isNotEmpty() }
    private val originVerifier = DeviceRelayOriginVerifier(clock, activeManagerIds)
    private var closed = false

    private fun queuesFor(channel: String, createIfMissing: Boolean): ChannelQueues? = synchronized(lock) {
        if (closed) return null
        channels[channel]?.let { return it }
        if (!createIfMissing || channels.size >= MAX_CHANNELS) return null
        ChannelQueues().also { channels[channel] = it }
    }

    override fun callsFor(channel: String): Flow<DeviceRelayCall> {
        requireValidChannel(channel)
        return checkNotNull(queuesFor(channel, createIfMissing = true)) {
            "Cannot open relay channel queue for $channel"
        }.calls.receiveAsFlow()
    }

    override fun cancelsFor(channel: String): Flow<DeviceRelayCancel> {
        requireValidChannel(channel)
        return checkNotNull(queuesFor(channel, createIfMissing = true)) {
            "Cannot open relay cancel queue for $channel"
        }.cancels.receiveAsFlow()
    }

    /** Marks a channel protected even before its first registration frame is sent. */
    override fun requireOriginBinding(channel: String) {
        requireValidChannel(channel)
        synchronized(lock) {
            if (!closed) protectedChannels += channel
        }
    }

    fun accept(message: JsonObject): Boolean {
        val type = (message["type"] as? JsonPrimitive)?.takeIf { it.isString }?.content ?: return false
        return when (type) {
            "device_relay_call" -> {
                acceptCall(message)
                true
            }
            "device_relay_cancel" -> {
                acceptCancel(message)
                true
            }
            else -> false
        }
    }

    private fun acceptCall(message: JsonObject) {
        val channel = (message["channel"] as? JsonPrimitive)?.takeIf { it.isString }?.content ?: return
        if (!CHANNEL_PATTERN.matches(channel)) return
        val callId = (message["call_id"] as? JsonPrimitive)?.takeIf { it.isString }?.content
            ?.trim()?.takeIf { it.isNotEmpty() } ?: return

        val origin = when (val outcome = verifyOrigin(message, channel, CALL_OPERATION, activeCall = null)) {
            is DeviceRelayOriginVerifier.Outcome.Valid -> outcome.origin
            is DeviceRelayOriginVerifier.Outcome.Rejected -> {
                // A call frame still has a hub pending call, so a structured call result is the
                // correct way to finish it. Cancel rejections must not emit a result (below).
                sendError(channel, callId, outcome.code, outcome.message)
                return
            }
        }
        val deadlineMs = ((message["deadline_ms"] as? JsonPrimitive)?.longOrNull ?: DEFAULT_DEADLINE_MS)
            .coerceIn(MIN_DEADLINE_MS, MAX_DEADLINE_MS)
        val payload = when (val raw = message["payload"]) {
            null, JsonNull -> JsonObject(emptyMap())
            else -> raw as? JsonObject
        }
        if (payload == null) {
            sendError(channel, callId, "invalid_params", "payload must be a JSON object")
            return
        }
        val queues = queuesFor(channel, createIfMissing = true)
        if (queues == null) {
            sendError(channel, callId, "channel_unavailable", "Relay channel limit reached or transport closed")
            return
        }
        val call = DeviceRelayCall(
            channel = channel,
            callId = callId,
            deadlineMs = deadlineMs,
            payload = payload,
            origin = origin,
        )
        val callKey = CallKey(channel, callId)
        synchronized(lock) {
            if (origin == null) callBindings.remove(callKey) else callBindings[callKey] = origin.installationKey
        }
        if (!queues.calls.trySend(call).isSuccess) {
            synchronized(lock) { callBindings.remove(callKey) }
            sendError(channel, callId, "busy", "Device relay queue is full; retry shortly")
        }
    }

    private fun acceptCancel(message: JsonObject) {
        val channel = (message["channel"] as? JsonPrimitive)?.takeIf { it.isString }?.content ?: return
        if (!CHANNEL_PATTERN.matches(channel)) return
        val callId = (message["call_id"] as? JsonPrimitive)?.takeIf { it.isString }?.content
            ?.trim()?.takeIf { it.isNotEmpty() } ?: return
        val active = synchronized(lock) { callBindings[CallKey(channel, callId)] }
        val origin = when (val outcome = verifyOrigin(message, channel, CANCEL_OPERATION, activeCall = active)) {
            is DeviceRelayOriginVerifier.Outcome.Valid -> outcome.origin
            is DeviceRelayOriginVerifier.Outcome.Rejected -> return
        }
        if (active != null && origin?.installationKey != active) {
            // Never answer a rejected cancel with device_relay_result: the hub may still have a
            // pending call with this id, and its first result would complete the legitimate call.
            return
        }
        val reason = (message["reason"] as? JsonPrimitive)?.contentOrNull?.trim().orEmpty().ifEmpty { "caller_cancelled" }
        val queues = queuesFor(channel, createIfMissing = true) ?: return
        val _ = queues.cancels.trySend(
            DeviceRelayCancel(channel = channel, callId = callId, reason = reason, origin = origin),
        )
    }

    /** Rejections have already been sent as structured device results. */
    private fun verifyOrigin(
        message: JsonObject,
        channel: String,
        operation: String,
        activeCall: DeviceRelayOriginBinding.InstallationKey?,
    ): DeviceRelayOriginVerifier.Outcome {
        val rawElement = message["origin_binding"]
        val raw = when (rawElement) {
            null, JsonNull -> null
            is JsonObject -> rawElement
            else -> return DeviceRelayOriginVerifier.Outcome.Rejected(
                "origin_binding_invalid",
                "origin_binding must be a JSON object",
            )
        }
        val required = activeCall != null || originRequired(channel)
        val deviceId = expectedDeviceId ?: synchronized(lock) { registrations[channel]?.deviceId }
        val outcome = originVerifier.verify(raw, required, channel, operation, deviceId)
        return outcome
    }

    private fun originRequired(channel: String): Boolean = synchronized(lock) {
        channel in protectedChannels || registrations[channel]?.originBinding?.required == true
    }

    private fun sendError(channel: String, callId: String, code: String, message: String) {
        val _ = connection.send(
            buildJsonObject {
                put("type", "device_relay_result")
                put("channel", channel)
                put("call_id", callId)
                put("ok", false)
                put("result", JsonNull)
                put("error", buildJsonObject {
                    put("code", code)
                    put("message", message)
                })
            },
        )
    }

    override fun register(registration: DeviceRelayChannelRegistration): Boolean {
        requireValidChannel(registration.channel)
        require(registration.deviceId.isNotBlank())
        registration.originBinding?.let { support ->
            require(support.version == 1) { "Unsupported origin binding version" }
        }
        if (!connection.send(registration.toWire())) return false
        synchronized(lock) {
            if (!closed) registrations[registration.channel] = registration
        }
        return true
    }

    override fun unregister(channel: String): Boolean {
        requireValidChannel(channel)
        discardPending(channel)
        synchronized(lock) { registrations.remove(channel) }
        return connection.send(
            buildJsonObject {
                put("type", "device_relay_unregister")
                put("channel", channel)
            },
        )
    }

    override fun result(channel: String, callId: String, result: DeviceRelayResult): Boolean {
        requireValidChannel(channel)
        require(callId.isNotBlank())
        synchronized(lock) { callBindings.remove(CallKey(channel, callId)) }
        return connection.send(result.toWire(channel, callId))
    }

    override fun discardPending(channel: String) {
        requireValidChannel(channel)
        val queues = queuesFor(channel, createIfMissing = false) ?: return
        while (queues.calls.tryReceive().isSuccess) {
            // Discard queued calls from a previous socket generation.
        }
        while (queues.cancels.tryReceive().isSuccess) {
            // Discard stale cancel frames from a previous socket generation.
        }
        synchronized(lock) {
            callBindings.keys.removeAll { it.channel == channel }
        }
    }

    override fun close() {
        val snapshot = synchronized(lock) {
            closed = true
            registrations.clear()
            protectedChannels.clear()
            callBindings.clear()
            channels.values.toList().also { channels.clear() }
        }
        snapshot.forEach { queues ->
            val _ = queues.calls.close()
            val _ = queues.cancels.close()
        }
    }

    private companion object {
        const val CALL_OPERATION = "device.relay.call"
        const val CANCEL_OPERATION = "device.relay.cancel"
        val CHANNEL_PATTERN = Regex("^[a-z0-9][a-z0-9_-]{0,31}$")
        const val MAX_CHANNELS = 16
        const val QUEUE_CAPACITY = 8
        const val CANCEL_CAPACITY = 32
        const val DEFAULT_DEADLINE_MS = 15_000L
        const val MIN_DEADLINE_MS = 1_000L
        const val MAX_DEADLINE_MS = 60_000L

        fun requireValidChannel(channel: String) {
            require(CHANNEL_PATTERN.matches(channel)) { "Invalid device relay channel: $channel" }
        }
    }
}
