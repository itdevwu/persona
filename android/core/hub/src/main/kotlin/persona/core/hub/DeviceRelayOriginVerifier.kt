package persona.core.hub

import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.longOrNull
import persona.core.contracts.api.DeviceRelayDeviceID
import persona.core.contracts.api.DeviceRelayInstallationID
import persona.core.contracts.api.DeviceRelayManagerID
import persona.core.contracts.api.DeviceRelayOriginBinding
import java.time.Instant
import java.time.OffsetDateTime

/**
 * Parses the host-verified origin object forwarded by the hub and checks every claim against the exact frame. The
 * phone never treats the opaque payload as identity and never derives trust from a package name in it.
 */
internal class DeviceRelayOriginVerifier(
    private val clock: () -> Instant,
    private val activeManagerIds: () -> Set<String>?,
) {
    sealed interface Outcome {
        data class Valid(val origin: DeviceRelayOriginBinding?) : Outcome
        data class Rejected(val code: String, val message: String) : Outcome
    }

    fun verify(
        raw: JsonObject?,
        required: Boolean,
        channel: String,
        operation: String,
        expectedDeviceId: String?,
    ): Outcome {
        if (raw == null) {
            return if (required) {
                Outcome.Rejected("origin_binding_required", "A verified origin binding is required for this relay channel")
            } else {
                Outcome.Valid(null)
            }
        }
        if (raw.keys != FIELDS) {
            return invalid("origin_binding must contain exactly the host origin fields")
        }

        val version = raw.int("version") ?: return invalid("origin_binding.version must be the integer 1")
        if (version != 1L) return invalid("unsupported origin_binding version")
        val managerId = raw.text("manager_id") ?: return invalid("origin_binding.manager_id is missing or invalid")
        if (managerId.length !in 1..64) return invalid("origin_binding.manager_id is invalid")
        val installationId = raw.text("installation_id") ?: return invalid("origin_binding.installation_id is missing or invalid")
        if (installationId.length !in 32..64) return invalid("origin_binding.installation_id is invalid")
        val generation = raw.int("installation_generation") ?: return invalid("origin_binding.installation_generation must be an integer")
        if (generation <= 0L) return invalid("origin_binding.installation_generation must be positive")
        val originChannel = raw.text("channel") ?: return invalid("origin_binding.channel is missing or invalid")
        val deviceId = raw.text("device_id") ?: return invalid("origin_binding.device_id is missing or invalid")
        if (deviceId.length !in 1..128) return invalid("origin_binding.device_id is invalid")
        val originOperation = raw.text("operation") ?: return invalid("origin_binding.operation is missing or invalid")
        val scope = raw.text("scope") ?: return invalid("origin_binding.scope is missing or invalid")
        val issuedAt = raw.time("issued_at") ?: return invalid("origin_binding.issued_at is not RFC3339")
        val expiresAt = raw.time("expires_at") ?: return invalid("origin_binding.expires_at is not RFC3339")

        if (originChannel != channel) return invalid("origin_binding.channel does not match the frame")
        if (originOperation != operation) return invalid("origin_binding.operation does not match the frame type")
        if (scope != "device.relay:$channel") return invalid("origin_binding.scope does not match the frame channel")
        if (expectedDeviceId.isNullOrBlank() || deviceId != expectedDeviceId.trim()) {
            return invalid("origin_binding.device_id does not match this device")
        }
        val managers = activeManagerIds()
        if (managers != null && managerId !in managers) {
            return invalid("origin_binding.manager_id is not an active manager")
        }
        if (issuedAt <= Instant.EPOCH || expiresAt <= Instant.EPOCH || issuedAt.isAfter(expiresAt)) {
            return invalid("origin_binding validity window is invalid")
        }
        if (!expiresAt.isAfter(clock())) {
            return Outcome.Rejected("origin_binding_expired", "The host origin binding has expired")
        }

        return Outcome.Valid(
            DeviceRelayOriginBinding(
                version = version.toInt(),
                managerId = DeviceRelayManagerID(managerId),
                installationId = DeviceRelayInstallationID(installationId),
                installationGeneration = generation,
                channel = originChannel,
                deviceId = DeviceRelayDeviceID(deviceId),
                operation = originOperation,
                scope = scope,
                issuedAt = issuedAt,
                expiresAt = expiresAt,
            ),
        )
    }

    private fun invalid(message: String) = Outcome.Rejected("origin_binding_invalid", message)

    private fun JsonObject.text(name: String): String? =
        (this[name] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull?.takeIf { it.isNotEmpty() }

    private fun JsonObject.int(name: String): Long? {
        val primitive = this[name] as? JsonPrimitive ?: return null
        if (primitive.isString) return null
        return primitive.longOrNull
    }

    private fun JsonObject.time(name: String): Instant? =
        text(name)?.let { raw ->
            runCatching { Instant.parse(raw) }
                .recoverCatching { OffsetDateTime.parse(raw).toInstant() }
                .getOrNull()
        }

    private companion object {
        val FIELDS = setOf(
            "version", "manager_id", "installation_id", "installation_generation", "channel", "device_id",
            "operation", "scope", "issued_at", "expires_at",
        )
    }
}
