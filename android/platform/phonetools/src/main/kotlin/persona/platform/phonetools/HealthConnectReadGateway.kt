package persona.platform.phonetools

import android.content.Context
import androidx.health.connect.client.HealthConnectClient
import androidx.health.connect.client.changes.DeletionChange
import androidx.health.connect.client.changes.UpsertionChange
import androidx.health.connect.client.records.ExerciseSessionRecord
import androidx.health.connect.client.records.HeartRateRecord
import androidx.health.connect.client.records.Record
import androidx.health.connect.client.records.SleepSessionRecord
import androidx.health.connect.client.aggregate.AggregationResult
import androidx.health.connect.client.request.AggregateRequest
import androidx.health.connect.client.request.ChangesTokenRequest
import androidx.health.connect.client.request.ReadRecordsRequest
import androidx.health.connect.client.time.TimeRangeFilter
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import java.nio.charset.StandardCharsets
import java.security.MessageDigest
import java.time.Duration
import java.time.Instant

/** Android Health Connect access behind a small interface so the relay protocol can be tested without a device. */
internal interface HealthReadGateway {
    suspend fun serviceState(): HealthServiceState
    suspend fun grantedPermissions(): Set<String>
    suspend fun summary(type: HealthReadType, start: Instant, end: Instant): Double?
    suspend fun readRecords(
        type: HealthReadType,
        start: Instant,
        end: Instant,
        limit: Int,
        pageToken: String?,
    ): HealthRecordBatch

    suspend fun createChangesToken(type: HealthReadType): String
    suspend fun readChanges(type: HealthReadType, token: String): HealthChangeBatch
    suspend fun readWorkouts(start: Instant, end: Instant, limit: Int, pageToken: String?): HealthWorkoutBatch
}

internal enum class HealthServiceState { AVAILABLE, MISSING, UPDATE_REQUIRED }

internal class HealthConnectReadGateway(private val context: Context?) : HealthReadGateway {
    private suspend fun client(): HealthConnectClient =
        HealthConnectClient.getOrCreate(checkNotNull(context) { "Health Connect client requires a Context" })

    override suspend fun serviceState(): HealthServiceState = when (
        Health.status(requireNotNull(context) { "Health Connect status requires a Context" })
    ) {
        HealthConnectClient.SDK_AVAILABLE -> HealthServiceState.AVAILABLE
        HealthConnectClient.SDK_UNAVAILABLE_PROVIDER_UPDATE_REQUIRED -> HealthServiceState.UPDATE_REQUIRED
        else -> HealthServiceState.MISSING
    }

    override suspend fun grantedPermissions(): Set<String> =
        client().permissionController.getGrantedPermissions()

    override suspend fun summary(type: HealthReadType, start: Instant, end: Instant): Double? {
        val client = client()
        val filter = TimeRangeFilter.between(start, end)
        return when (type) {
            HealthReadType.STEPS -> summaryValue(type, client.aggregate(
                AggregateRequest(setOf(androidx.health.connect.client.records.StepsRecord.COUNT_TOTAL), filter),
            ))
            HealthReadType.HEART_RATE -> summaryValue(type, client.aggregate(
                AggregateRequest(setOf(HeartRateRecord.BPM_AVG), filter),
            ))
            HealthReadType.ACTIVE_ENERGY -> summaryValue(type, client.aggregate(
                AggregateRequest(setOf(androidx.health.connect.client.records.ActiveCaloriesBurnedRecord.ACTIVE_CALORIES_TOTAL), filter),
            ))
            HealthReadType.DISTANCE -> summaryValue(type, client.aggregate(
                AggregateRequest(setOf(androidx.health.connect.client.records.DistanceRecord.DISTANCE_TOTAL), filter),
            ))
            HealthReadType.SLEEP -> summaryValue(type, client.aggregate(
                AggregateRequest(setOf(SleepSessionRecord.SLEEP_DURATION_TOTAL), filter),
            ))
            HealthReadType.WORKOUT -> summaryValue(type, client.aggregate(
                AggregateRequest(setOf(ExerciseSessionRecord.EXERCISE_DURATION_TOTAL), filter),
            ))
        }
    }

    internal fun summaryValue(type: HealthReadType, result: AggregationResult): Double? = when (type) {
        HealthReadType.STEPS -> result[androidx.health.connect.client.records.StepsRecord.COUNT_TOTAL]?.toDouble()
        HealthReadType.HEART_RATE -> result[HeartRateRecord.BPM_AVG]?.toDouble()
        HealthReadType.ACTIVE_ENERGY ->
            result[androidx.health.connect.client.records.ActiveCaloriesBurnedRecord.ACTIVE_CALORIES_TOTAL]?.inKilocalories
        HealthReadType.DISTANCE ->
            result[androidx.health.connect.client.records.DistanceRecord.DISTANCE_TOTAL]?.inMeters
        HealthReadType.SLEEP -> result[SleepSessionRecord.SLEEP_DURATION_TOTAL]?.let { it.seconds / 60.0 }
        HealthReadType.WORKOUT -> result[ExerciseSessionRecord.EXERCISE_DURATION_TOTAL]?.let { exerciseMinutes(it) }
    }

    internal fun exerciseMinutes(duration: Duration): Double = duration.seconds / 60.0

    override suspend fun readRecords(
        type: HealthReadType,
        start: Instant,
        end: Instant,
        limit: Int,
        pageToken: String?,
    ): HealthRecordBatch {
        val request = ReadRecordsRequest(
            recordType = type.readableClass,
            timeRangeFilter = TimeRangeFilter.between(start, end),
            ascendingOrder = true,
            pageSize = limit.coerceIn(1, HealthReadRequest.MAX_LIMIT),
            pageToken = pageToken,
        )
        val response = client().readRecords(request)
        return HealthRecordBatch(
            items = response.records.mapNotNull { record -> mapRecord(type, record) },
            nextPageToken = response.pageToken?.takeIf { it.isNotEmpty() },
        )
    }

    override suspend fun createChangesToken(type: HealthReadType): String =
        client().getChangesToken(ChangesTokenRequest(setOf(type.recordClass)))

    override suspend fun readChanges(type: HealthReadType, token: String): HealthChangeBatch {
        val response = client().getChanges(token)
        if (response.changesTokenExpired) {
            throw HealthCursorExpiredException(
                "Health Connect's change token expired; restart the query without a cursor to establish a new checkpoint, " +
                    "or read the time window again through records",
            )
        }
        val items = response.changes.mapNotNull { change ->
            when (change) {
                is UpsertionChange -> {
                    val record = mapRecord(type, change.record) ?: return@mapNotNull null
                    HealthChangeItem(type, "upsert", record, null, change.record.metadata.lastModifiedTime)
                }
                is DeletionChange -> HealthChangeItem(type, "delete", null, change.recordId, null)
                else -> null
            }
        }
        return HealthChangeBatch(items, response.nextChangesToken, response.hasMore)
    }

    override suspend fun readWorkouts(
        start: Instant,
        end: Instant,
        limit: Int,
        pageToken: String?,
    ): HealthWorkoutBatch {
        val request = ReadRecordsRequest(
            recordType = ExerciseSessionRecord::class,
            timeRangeFilter = TimeRangeFilter.between(start, end),
            ascendingOrder = true,
            pageSize = limit.coerceIn(1, HealthReadRequest.MAX_LIMIT),
            pageToken = pageToken,
        )
        val response = client().readRecords(request)
        return HealthWorkoutBatch(
            items = response.records.map { workoutJson(it) },
            nextPageToken = response.pageToken?.takeIf { it.isNotEmpty() },
        )
    }

    internal fun mapRecord(type: HealthReadType, record: Record): HealthRecordItem? {
        if (!type.recordClass.isInstance(record)) return null
        val (start, end) = HealthRecords.timeOf(record)
        val value = when (record) {
            is androidx.health.connect.client.records.StepsRecord -> record.count.toDouble()
            is HeartRateRecord -> record.samples.map { it.beatsPerMinute }.takeIf { it.isNotEmpty() }
                ?.average() ?: 0.0
            is androidx.health.connect.client.records.ActiveCaloriesBurnedRecord -> record.energy.inKilocalories
            is androidx.health.connect.client.records.DistanceRecord -> record.distance.inMeters
            is SleepSessionRecord -> sleepMinutes(record)
            is ExerciseSessionRecord -> exerciseMinutes(Duration.between(record.startTime, record.endTime))
            else -> 0.0
        }
        val label = when (record) {
            is SleepSessionRecord -> record.title?.takeIf { it.isNotBlank() }?.take(200)
            is ExerciseSessionRecord -> record.title?.takeIf { it.isNotBlank() }?.take(200)
            else -> null
        }
        return HealthRecordItem(
            id = record.metadata.id,
            type = type,
            start = start,
            end = end,
            value = value,
            source = record.metadata.dataOrigin.packageName,
            label = label,
        )
    }

    private fun sleepMinutes(record: SleepSessionRecord): Double {
        val stages = record.stages.filter { it.stage in Health.asleepStages }
        val seconds = if (stages.isEmpty()) {
            Duration.between(record.startTime, record.endTime).seconds
        } else {
            stages.sumOf { Duration.between(it.startTime, it.endTime).seconds }
        }
        return seconds / 60.0
    }

    internal fun workoutJson(session: ExerciseSessionRecord): JsonObject {
        val (start, end) = HealthRecords.timeOf(session)
        val activityKey = Workouts.activities.entries.firstOrNull { (_, types) -> session.exerciseType in types }?.key
        return buildJsonObject {
            put("id", safeWorkoutId(session.metadata.id))
            session.title?.trim()?.takeIf { it.isNotEmpty() }?.let { put("title", it.take(200)) }
            put("activity", activityKey ?: "other")
            put("source", session.metadata.dataOrigin.packageName.take(256))
            put("start", start.toString())
            put("end", end.toString())
            put("duration", Duration.between(start, end).seconds.toDouble())
            session.startZoneOffset?.id?.takeIf { it.length <= 64 }?.let { put("timezone", it) }
        }
    }

    /** WorkoutReport accepts only letters, digits and ._-:; derive a stable opaque id if Health Connect differs. */
    private fun safeWorkoutId(raw: String): String {
        if (raw.length in 1..128 && raw.all { it.isLetterOrDigit() || it in "._-:" }) return raw
        val digest = MessageDigest.getInstance("SHA-256")
            .digest(raw.toByteArray(StandardCharsets.UTF_8))
            .joinToString("") { "%02x".format(it) }
        return "hc_${digest.take(64)}"
    }
}
