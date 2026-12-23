package persona.platform.phonetools

import androidx.health.connect.client.permission.HealthPermission
import androidx.health.connect.client.records.ActiveCaloriesBurnedRecord
import androidx.health.connect.client.records.DistanceRecord
import androidx.health.connect.client.records.ExerciseSessionRecord
import androidx.health.connect.client.records.HeartRateRecord
import androidx.health.connect.client.records.Record
import androidx.health.connect.client.records.SleepSessionRecord
import androidx.health.connect.client.records.StepsRecord
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.put
import java.time.Duration
import java.time.Instant
import java.time.OffsetDateTime
import kotlin.reflect.KClass

/** The six closed data types in the Health devices protocol v1, mapped to Health Connect read permissions. */
internal enum class HealthReadType(
    val wire: String,
    val unit: String,
    val recordClass: KClass<out Record>,
) {
    STEPS("steps", "steps", StepsRecord::class),
    HEART_RATE("heart_rate", "bpm", HeartRateRecord::class),
    ACTIVE_ENERGY("active_energy", "kcal", ActiveCaloriesBurnedRecord::class),
    DISTANCE("distance", "m", DistanceRecord::class),
    SLEEP("sleep", "min", SleepSessionRecord::class),
    WORKOUT("workout", "", ExerciseSessionRecord::class),
    ;

    val readPermission: String get() = HealthPermission.getReadPermission(recordClass)

    @Suppress("UNCHECKED_CAST")
    val readableClass: KClass<Record> get() = recordClass as KClass<Record>

    companion object {
        val all: List<HealthReadType> = entries
        fun fromWire(value: String): HealthReadType? = entries.firstOrNull { it.wire == value }
    }
}

internal enum class HealthReadOp(val wire: String) {
    CAPABILITIES("capabilities"),
    SUMMARIES("summaries"),
    RECORDS("records"),
    CHANGES("changes"),
    WORKOUTS("workouts"),
}

internal class HealthReadFailure(val code: String, message: String) : Exception(message)

internal class HealthCursorExpiredException(message: String) : Exception(message)

internal data class HealthReadRequest(
    val op: HealthReadOp,
    /** Null when the field was absent; an empty array means every type the protocol offers. */
    val types: List<HealthReadType>?,
    val start: Instant?,
    val end: Instant?,
    val limit: Int,
    val cursor: String?,
    val deviceId: String?,
) {
    companion object {
        const val PROTOCOL_VERSION = 1
        const val DEFAULT_LIMIT = 20
        const val MAX_LIMIT = 100
        val DEFAULT_WINDOW: Duration = Duration.ofDays(30)
        val MAX_WINDOW: Duration = Duration.ofDays(366)
        const val ZERO_TIME = "0001-01-01T00:00:00Z"

        fun parse(payload: JsonObject): HealthReadRequest {
            val version = payload.intField("protocol_version")
                ?: throw HealthReadFailure("unsupported", "protocol_version must be the integer 1")
            if (version != PROTOCOL_VERSION) {
                throw HealthReadFailure("unsupported", "Health relay protocol_version $version is not supported")
            }

            val opText = payload.stringField("op")
            if (opText != null && isWriteOp(opText)) {
                throw HealthReadFailure("write_denied", "This channel is foreground read-only; writes are not allowed")
            }
            if (payload.keys.any { it in WRITE_FIELDS }) {
                throw HealthReadFailure("write_denied", "Write samples and consent fields are not accepted on this read-only channel")
            }
            val op = HealthReadOp.entries.firstOrNull { it.wire == opText }
                ?: throw HealthReadFailure("unsupported", "Unsupported health-read op: ${opText.orEmpty()}")

            val unknown = payload.keys - ALLOWED_FIELDS
            if (unknown.isNotEmpty()) {
                throw HealthReadFailure("invalid_query", "Unknown request fields: ${unknown.sorted().joinToString(",")}")
            }

            val limit = when (val raw = payload["limit"]) {
                null -> DEFAULT_LIMIT
                is JsonPrimitive -> {
                    if (raw.isString) throw HealthReadFailure("invalid_query", "limit must be an integer")
                    val value = raw.intOrNull
                        ?: throw HealthReadFailure("invalid_query", "limit must be an integer in 0..100")
                    if (value < 0 || value > MAX_LIMIT) {
                        throw HealthReadFailure("invalid_query", "limit must be in 0..100")
                    }
                    if (value == 0) DEFAULT_LIMIT else value
                }
                else -> throw HealthReadFailure("invalid_query", "limit must be an integer")
            }

            val types = payload["types"]?.let { raw ->
                if (raw !is JsonArray) throw HealthReadFailure("invalid_query", "types must be an array of strings")
                val names = raw.map { element ->
                    val name = (element as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull
                        ?: throw HealthReadFailure("invalid_query", "types must contain only strings")
                    HealthReadType.fromWire(name)
                        ?: throw HealthReadFailure("invalid_query", "Unknown health data type: $name")
                }
                if (names.distinct().size != names.size) {
                    throw HealthReadFailure("invalid_query", "types must not contain duplicates")
                }
                names
            }

            val start = payload.timeField("start")
            val end = payload.timeField("end")
            if (payload["start"] != null && start == null) {
                throw HealthReadFailure("invalid_query", "start must be an RFC3339 timestamp")
            }
            if (payload["end"] != null && end == null) {
                throw HealthReadFailure("invalid_query", "end must be an RFC3339 timestamp")
            }
            val cursor = payload.stringField("cursor")?.also {
                if (it.length > 1024) throw HealthReadFailure("invalid_query", "cursor is too long")
            }
            if (payload["cursor"] != null && cursor == null) {
                throw HealthReadFailure("invalid_query", "cursor must be a string")
            }
            val deviceId = payload.stringField("device_id")
            if (payload["device_id"] != null && deviceId == null) {
                throw HealthReadFailure("invalid_query", "device_id must be a string")
            }
            if (start != null && end != null) {
                HealthWindow(start, end).validate()
            }
            return HealthReadRequest(op, types, start, end, limit, cursor, deviceId)
        }

        private fun isWriteOp(op: String): Boolean {
            val lower = op.lowercase()
            return listOf("write", "delete", "update", "remove", "create", "insert", "save")
                .any { it in lower }
        }

        private val ALLOWED_FIELDS = setOf(
            "protocol_version", "op", "types", "start", "end", "limit", "cursor", "device_id",
        )
        private val WRITE_FIELDS = setOf(
            "samples", "consent_id", "request_id", "client_record_id", "write", "writes", "origin",
        )
    }
}

internal data class HealthWindow(val start: Instant, val end: Instant) {
    fun validate(): HealthWindow {
        if (!end.isAfter(start) || Duration.between(start, end) > HealthReadRequest.MAX_WINDOW) {
            throw HealthReadFailure("invalid_query", "The query window must be non-empty and at most 366 days")
        }
        return this
    }

    fun containsStart(value: Instant): Boolean = !value.isBefore(start) && value.isBefore(end)
}

internal fun normalizeWindow(start: Instant?, end: Instant?, now: Instant): HealthWindow {
    val normalizedEnd = end ?: now
    val normalizedStart = start ?: normalizedEnd.minus(HealthReadRequest.DEFAULT_WINDOW)
    return HealthWindow(normalizedStart, normalizedEnd).validate()
}

internal data class HealthRecordItem(
    val id: String,
    val type: HealthReadType,
    val start: Instant,
    val end: Instant,
    val value: Double,
    val source: String,
    val label: String? = null,
) {
    fun toJson(deviceId: String, snapshotAt: Instant): JsonObject = buildJsonObject {
        put("id", id)
        put("device_id", deviceId)
        put("type", type.wire)
        put("unit", type.unit)
        put("value", if (value.isFinite()) value else 0.0)
        label?.let { put("label", it) }
        put("start", start.toString())
        put("end", end.toString())
        put("source", source)
        put("snapshot_at", snapshotAt.toString())
    }
}

internal data class HealthChangeItem(
    val type: HealthReadType,
    val op: String,
    val record: HealthRecordItem?,
    val deletedRecordId: String?,
    val changedAt: Instant?,
) {
    fun toJson(deviceId: String, snapshotAt: Instant): JsonObject = buildJsonObject {
        val id = record?.id ?: deletedRecordId.orEmpty()
        put("cursor", "$type:$id:${changedAt?.toEpochMilli() ?: 0}")
        put("op", op)
        put("record", record?.toJson(deviceId, snapshotAt) ?: deletedRecordJson(id, deviceId, type, snapshotAt))
        put("changed_at", changedAt?.toString() ?: HealthReadRequest.ZERO_TIME)
    }

    private fun deletedRecordJson(id: String, deviceId: String, type: HealthReadType, snapshotAt: Instant): JsonObject =
        buildJsonObject {
            put("id", id)
            put("device_id", deviceId)
            put("type", type.wire)
            put("unit", type.unit)
            put("value", 0.0)
            put("start", HealthReadRequest.ZERO_TIME)
            put("end", HealthReadRequest.ZERO_TIME)
            put("source", "health_connect")
            put("snapshot_at", snapshotAt.toString())
        }
}

internal data class HealthRecordBatch(
    val items: List<HealthRecordItem>,
    val nextPageToken: String?,
)

internal data class HealthChangeBatch(
    val items: List<HealthChangeItem>,
    val nextChangesToken: String,
    val hasMore: Boolean,
)

internal data class HealthWorkoutBatch(
    val items: List<JsonObject>,
    val nextPageToken: String?,
)

internal fun capabilitiesJson(
    deviceId: String,
    deviceName: String,
    permission: String,
    availability: String,
    granted: Set<String>,
    snapshotAt: Instant,
): JsonObject = buildJsonObject {
    put("protocol_version", HealthReadRequest.PROTOCOL_VERSION)
    put("protocol_versions", buildJsonArray { add(JsonPrimitive(HealthReadRequest.PROTOCOL_VERSION)) })
    // Device's typed JSON identity is `id`; device_id keeps the relay page convention explicit.
    put("id", deviceId)
    put("device_id", deviceId)
    if (deviceName.isNotBlank()) put("name", deviceName.take(128))
    put("online", true)
    put("permission", permission)
    put("availability", availability)
    put("read_only", true)
    put("types", buildJsonArray {
        for (type in HealthReadType.all) {
            add(buildJsonObject {
                put("type", type.wire)
                put("unit", type.unit)
                put("read", type.readPermission in granted)
                put("write", false)
            })
        }
    })
    put("snapshot_at", snapshotAt.toString())
}

internal fun pageJson(
    deviceId: String,
    window: HealthWindow,
    items: JsonArray,
    nextCursor: String?,
    hasMore: Boolean,
    snapshotAt: Instant,
    extra: Map<String, JsonPrimitive> = emptyMap(),
): JsonObject = buildJsonObject {
    // protocol_version is the request/response envelope; version is the same value in devices.Page's JSON tag.
    put("protocol_version", HealthReadRequest.PROTOCOL_VERSION)
    put("version", HealthReadRequest.PROTOCOL_VERSION)
    put("device_id", deviceId)
    put("availability", "ready")
    put("items", items)
    put("start", window.start.toString())
    put("end", window.end.toString())
    nextCursor?.let { put("next_cursor", it) }
    put("has_more", hasMore)
    put("source", "health_connect")
    put("snapshot_at", snapshotAt.toString())
    for ((key, value) in extra) put(key, value)
}

private fun JsonObject.stringField(name: String): String? =
    (this[name] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull?.takeIf { it.isNotEmpty() }

private fun JsonObject.intField(name: String): Int? {
    val primitive = this[name] as? JsonPrimitive ?: return null
    if (primitive.isString) return null
    return primitive.intOrNull
}

private fun JsonObject.timeField(name: String): Instant? {
    val raw = stringField(name) ?: return null
    return runCatching { Instant.parse(raw) }
        .recoverCatching { OffsetDateTime.parse(raw).toInstant() }
        .getOrNull()
}
