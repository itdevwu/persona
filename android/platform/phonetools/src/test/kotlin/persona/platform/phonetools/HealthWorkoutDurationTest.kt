package persona.platform.phonetools

import androidx.health.connect.client.aggregate.AggregationResult
import androidx.health.connect.client.records.ExerciseSessionRecord
import androidx.health.connect.client.records.metadata.DataOrigin
import androidx.health.connect.client.records.metadata.Metadata
import kotlinx.serialization.json.double
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Test
import java.time.Duration
import java.time.Instant

/** Workout summary/record durations use minutes; only the independent workout report uses seconds. */
class HealthWorkoutDurationTest {
    private val start = Instant.parse("2026-12-23T00:00:00Z")
    private val session = ExerciseSessionRecord(
        startTime = start,
        startZoneOffset = null,
        endTime = start.plus(Duration.ofMinutes(30)),
        endZoneOffset = null,
        exerciseType = ExerciseSessionRecord.EXERCISE_TYPE_RUNNING,
        metadata = Metadata(id = "workout-30", dataOrigin = DataOrigin("com.example.health")),
    )
    private val gateway = HealthConnectReadGateway(null)

    @Test fun summaryAndRecordAreMinutesWhileWorkoutReportStaysSeconds() {
        val aggregate = AggregationResult(
            mapOf(ExerciseSessionRecord.EXERCISE_DURATION_TOTAL.metricKey to 1_800_000L),
            emptyMap(),
            emptySet(),
        )
        assertEquals(30.0, gateway.summaryValue(HealthReadType.WORKOUT, aggregate)!!, 0.001)

        val record = requireNotNull(gateway.mapRecord(HealthReadType.WORKOUT, session))
        assertEquals(30.0, record.value, 0.001)

        val report = gateway.workoutJson(session)
        assertEquals(1_800.0, report.getValue("duration").jsonPrimitive.double, 0.001)
    }
}
