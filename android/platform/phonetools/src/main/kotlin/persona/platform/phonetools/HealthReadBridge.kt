package persona.platform.phonetools

import android.content.Context
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.TimeoutCancellationException
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.api.DeviceRelayCall
import persona.core.contracts.api.DeviceRelayCancel
import persona.core.contracts.api.DeviceRelayChannelRegistration
import persona.core.contracts.api.DeviceRelayOriginBinding
import persona.core.contracts.api.DeviceRelayOriginSupport
import persona.core.contracts.api.DeviceRelayResult
import persona.core.contracts.api.DeviceRelayTransport
import persona.core.contracts.api.HubConnection
import java.time.Instant
import java.util.UUID

/**
 * Foreground-only, read-only Health bridge on the protected `health-read` relay channel.
 *
 * Every cursor and authorization snapshot is held under the origin's manager/installation/generation key. A new
 * installation epoch starts with empty state, and disconnect/logout cancels reads and drops every cursor. Health
 * Connect failures stay explicit: no unavailable, revoked, offline or background state is ever returned as an empty
 * successful page.
 */
class HealthReadBridge internal constructor(
    private val transport: DeviceRelayTransport,
    private val connection: HubConnection,
    private val deviceId: String,
    private val deviceName: String,
    private val appVersion: String,
    private val gateway: HealthReadGateway,
    private val scope: CoroutineScope,
    private val foreground: () -> Boolean,
    private val online: () -> Boolean,
    private val now: () -> Instant,
) : AutoCloseable {
    private class InstallationState {
        var permission: String = "unknown"
        var availability: String = "unknown"
        var lastSnapshot: Instant = Instant.EPOCH
        val cursors = LinkedHashMap<String, CursorEntry>()
        // Cursor pages and permission snapshots for one installation advance in request order.
        val mutex = Mutex()
    }

    private class CursorEntry(
        val op: HealthReadOp,
        val types: List<HealthReadType>,
        val window: HealthWindow,
        val state: CursorState,
    )

    private sealed interface CursorState
    private class SummaryCursor(val items: List<JsonObject>, var offset: Int) : CursorState
    private class WorkoutCursor(var pageToken: String?) : CursorState
    private class RecordTypeState(var token: String? = null, var initialized: Boolean = false)
    private class RecordCursor(
        val types: List<HealthReadType>,
        val typeStates: MutableMap<HealthReadType, RecordTypeState> = mutableMapOf(),
        val pending: MutableList<HealthRecordItem> = mutableListOf(),
        var initialized: Boolean = false,
    ) : CursorState
    private class ChangeTypeState(var token: String, var lastHasMore: Boolean = false)
    private class ChangeCursor(
        val types: List<HealthReadType>,
        val typeStates: MutableMap<HealthReadType, ChangeTypeState> = mutableMapOf(),
        val pending: MutableList<HealthChangeItem> = mutableListOf(),
        var baseline: Boolean = true,
    ) : CursorState

    private val lock = Any()
    private val installations = LinkedHashMap<DeviceRelayOriginBinding.InstallationKey, InstallationState>()
    private val inFlight = HashMap<String, Job>()
    private var serveJob: Job? = null
    @Volatile private var closed = false

    fun start() {
        if (serveJob != null) return
        serveJob = scope.launch {
            connection.currentHello.collectLatest { hello ->
                resetForDisconnect()
                if (hello == null) return@collectLatest
                transport.requireOriginBinding(CHANNEL)
                register()
                try {
                    kotlinx.coroutines.coroutineScope {
                        launch {
                            transport.cancelsFor(CHANNEL).collect { cancel -> cancel(cancel) }
                        }
                        transport.callsFor(CHANNEL).collect { call ->
                            val job = launch {
                                val result = try {
                                    withTimeout(call.deadlineMs) { handleCall(call) }
                                } catch (_: TimeoutCancellationException) {
                                    DeviceRelayResult.error("unavailable", "Health read timed out")
                                } catch (cancelled: CancellationException) {
                                    val _ = transport.result(
                                        CHANNEL,
                                        call.callId,
                                        DeviceRelayResult.error("cancelled", "Health read cancelled"),
                                    )
                                    throw cancelled
                                }
                                val _ = transport.result(CHANNEL, call.callId, result)
                            }
                            synchronized(lock) { inFlight[call.callId] = job }
                            job.invokeOnCompletion {
                                synchronized(lock) { inFlight.remove(call.callId) }
                            }
                        }
                    }
                } finally {
                    cancelAllInFlight()
                }
            }
        }
    }

    private fun register() {
        val registration = DeviceRelayChannelRegistration(
            channel = CHANNEL,
            protocolVersion = 1,
            deviceId = deviceId,
            deviceName = deviceName,
            platform = "android",
            appVersion = appVersion,
            meta = buildJsonObject {
                put("read_only", true)
                put("foreground_only", true)
                put("protocol_versions", buildJsonArray { add(JsonPrimitive(1)) })
            },
            originBinding = DeviceRelayOriginSupport(version = 1, required = true),
        )
        transport.register(registration)
    }

    private fun cancel(cancel: DeviceRelayCancel) {
        val job = synchronized(lock) { inFlight[cancel.callId] }
        job?.cancel(CancellationException(cancel.reason.ifEmpty { "caller_cancelled" }))
    }

    internal fun cancelCall(callId: String, reason: String = "caller_cancelled") {
        synchronized(lock) { inFlight[callId] }?.cancel(CancellationException(reason))
    }

    private fun cancelAllInFlight() {
        val jobs = synchronized(lock) {
            inFlight.values.toList().also { inFlight.clear() }
        }
        jobs.forEach { it.cancel(CancellationException("disconnected")) }
    }

    private fun resetForDisconnect() {
        cancelAllInFlight()
        synchronized(lock) { installations.clear() }
        transport.discardPending(CHANNEL)
    }

    override fun close() {
        if (closed) return
        closed = true
        serveJob?.cancel(CancellationException("health bridge closed"))
        serveJob = null
        resetForDisconnect()
    }

    internal suspend fun handleCall(call: DeviceRelayCall): DeviceRelayResult {
        val origin = call.origin ?: return failure(
            "origin_binding_required",
            "A verified host origin is required for health-read",
        )
        val originFailure = validateOrigin(origin, call)
        if (originFailure != null) return originFailure
        if (!online()) return failure("unavailable", "The phone is offline; no Health read was attempted")
        if (!foreground()) {
            return failure("unavailable", "Persona is not in the foreground; open it on the phone to read Health data")
        }

        val request = try {
            HealthReadRequest.parse(call.payload)
        } catch (failure: HealthReadFailure) {
            return failure(failure.code, failure.message ?: "Invalid health query")
        }
        if (request.deviceId != null && request.deviceId != origin.deviceId.raw) {
            return failure("invalid_query", "device_id does not match this phone")
        }

        val installation = stateFor(origin.installationKey)
        val snapshotAt = now()
        return installation.mutex.withLock {
            try {
                when (request.op) {
                    HealthReadOp.CAPABILITIES -> capabilities(installation, snapshotAt)
                    HealthReadOp.SUMMARIES -> readSummaries(installation, request, snapshotAt)
                    HealthReadOp.RECORDS -> readRecords(installation, request, snapshotAt)
                    HealthReadOp.CHANGES -> readChanges(installation, request, snapshotAt)
                    HealthReadOp.WORKOUTS -> readWorkouts(installation, request, snapshotAt)
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: HealthCursorExpiredException) {
                request.cursor?.let { invalidateCursor(installation, it) }
                failure(
                    "cursor_expired",
                    "The Health Connect cursor or change token expired; restart the same query without a cursor. " +
                        "For incremental changes, the new cursor establishes a fresh checkpoint; use records to reread a time window.",
                )
            } catch (_: SecurityException) {
                failure("permission_denied", "Health Connect permission was revoked; grant read access in Persona's Health settings")
            } catch (failure: HealthReadFailure) {
                failure(failure.code, failure.message ?: "Health read failed")
            } catch (_: Exception) {
                failure("unavailable", "Health Connect could not complete the read")
            }
        }
    }

    private fun validateOrigin(origin: DeviceRelayOriginBinding, call: DeviceRelayCall): DeviceRelayResult? {
        val valid = origin.version == 1 &&
            origin.installationGeneration > 0 &&
            origin.managerId.raw.length in 1..64 &&
            origin.installationId.raw.length in 32..64 &&
            origin.channel == CHANNEL &&
            origin.deviceId.raw == deviceId &&
            origin.operation == "device.relay.call" &&
            origin.scope == "device.relay:$CHANNEL" &&
            origin.issuedAt > Instant.EPOCH &&
            !origin.issuedAt.isAfter(origin.expiresAt)
        if (!valid) return failure("origin_binding_invalid", "The health-read origin binding is invalid")
        if (!origin.expiresAt.isAfter(now())) {
            return failure("origin_binding_expired", "The health-read origin binding has expired")
        }
        return null
    }

    private suspend fun capabilities(installation: InstallationState, snapshotAt: Instant): DeviceRelayResult {
        val service = gateway.serviceState()
        if (service != HealthServiceState.AVAILABLE) {
            return failure("unavailable", "Health Connect is not available on this phone")
        }
        val granted = gateway.grantedPermissions()
        // Go's Device.Availability treats any non-granted overall permission as unusable, which would block
        // granted types when the person refused others. Keep the device usable whenever at least one type is
        // readable; each requested type is authorized separately below.
        val anyGranted = HealthReadType.all.any { it.readPermission in granted }
        val (permission, availability) = if (anyGranted) {
            "granted" to "ready"
        } else {
            "unknown" to "permission_required"
        }
        installation.permission = permission
        installation.availability = availability
        installation.lastSnapshot = snapshotAt
        return DeviceRelayResult.ok(
            capabilitiesJson(deviceId, deviceName, permission, availability, granted, snapshotAt),
        )
    }

    private suspend fun readGrants(): Set<String> {
        val service = gateway.serviceState()
        if (service != HealthServiceState.AVAILABLE) {
            throw HealthReadFailure("unavailable", "Health Connect is not available on this phone")
        }
        return gateway.grantedPermissions()
    }

    private fun authorizeTypes(
        installation: InstallationState,
        types: List<HealthReadType>,
        granted: Set<String>,
        snapshotAt: Instant,
    ) {
        val missing = types.filter { it.readPermission !in granted }
        installation.permission = when {
            missing.isEmpty() -> "granted"
            missing.size == types.size -> "denied"
            else -> "unknown"
        }
        installation.availability = when {
            missing.isEmpty() -> "ready"
            missing.size == types.size -> "permission_denied"
            else -> "permission_required"
        }
        installation.lastSnapshot = snapshotAt
        if (missing.isNotEmpty()) {
            val code = if (missing.size == types.size) "permission_denied" else "permission_required"
            throw HealthReadFailure(
                code,
                "Persona does not have the requested Health read permission: ${missing.joinToString { it.wire }}",
            )
        }
    }

    /** Empty `types` means every granted type; a cursor keeps the exact type set of its original page. */
    private fun effectiveTypes(
        request: HealthReadRequest,
        existing: CursorEntry?,
        granted: Set<String>,
    ): List<HealthReadType> {
        val requested = request.types.orEmpty()
        if (requested.isNotEmpty()) return requested
        if (existing != null) return existing.types
        val grantedTypes = HealthReadType.all.filter { it.readPermission in granted }
        return grantedTypes.ifEmpty { HealthReadType.all }
    }

    private suspend fun readSummaries(
        installation: InstallationState,
        request: HealthReadRequest,
        snapshotAt: Instant,
    ): DeviceRelayResult {
        val granted = readGrants()
        val existing = findCursor(installation, request, HealthReadOp.SUMMARIES)
        val types = effectiveTypes(request, existing, granted)
        authorizeTypes(installation, types, granted, snapshotAt)
        val window = windowFor(request, existing)
        val cursorState = existing?.state as? SummaryCursor
        val all = cursorState?.items ?: types.mapNotNull { type ->
            val value = gateway.summary(type, window.start, window.end) ?: return@mapNotNull null
            summaryJson(type, value, window, snapshotAt)
        }
        val offset = cursorState?.offset ?: 0
        val end = minOf(all.size, offset + request.limit)
        val pageItems = all.subList(offset, end)
        val hasMore = end < all.size
        val next = updateCursor(
            installation, request, existing, HealthReadOp.SUMMARIES, types, window,
            SummaryCursor(all, end), hasMore,
        )
        return DeviceRelayResult.ok(
            pageJson(deviceId, window, jsonArray(pageItems), next, hasMore, snapshotAt),
        )
    }

    private suspend fun readRecords(
        installation: InstallationState,
        request: HealthReadRequest,
        snapshotAt: Instant,
    ): DeviceRelayResult {
        val granted = readGrants()
        val existing = findCursor(installation, request, HealthReadOp.RECORDS)
        val types = effectiveTypes(request, existing, granted)
        authorizeTypes(installation, types, granted, snapshotAt)
        val window = windowFor(request, existing)
        val cursor = (existing?.state as? RecordCursor) ?: RecordCursor(types).also { cursor ->
            cursor.typeStates.putAll(types.associateWith { RecordTypeState() })
        }
        fillRecords(cursor, window, request.limit)
        val sorted = cursor.pending.sortedWith(
            compareBy<HealthRecordItem> { it.start }.thenBy { it.id }.thenBy { it.type.wire },
        )
        val count = minOf(request.limit, sorted.size)
        val page = sorted.take(count)
        cursor.pending.clear()
        cursor.pending.addAll(sorted.drop(count))
        val hasMore = cursor.pending.isNotEmpty() || cursor.typeStates.values.any { it.token != null }
        val next = updateCursor(
            installation, request, existing, HealthReadOp.RECORDS, types, window, cursor, hasMore,
        )
        val items = page.map { it.toJson(deviceId, snapshotAt) }
        return DeviceRelayResult.ok(
            pageJson(deviceId, window, jsonArray(items), next, hasMore, snapshotAt),
        )
    }

    private suspend fun fillRecords(cursor: RecordCursor, window: HealthWindow, limit: Int) {
        suspend fun fetch(type: HealthReadType, token: String?) {
            val batch = gateway.readRecords(type, window.start, window.end, limit, token)
            cursor.pending += batch.items.filter { window.containsStart(it.start) }
            cursor.typeStates[type]?.token = batch.nextPageToken
            cursor.typeStates[type]?.initialized = true
        }
        if (!cursor.initialized) {
            for (type in cursor.types) fetch(type, null)
            cursor.initialized = true
        }
        // Refill types that ran dry before taking a page, so records from another type's next page are not ordered
        // behind this page. Bound the loop by the number of types and the requested page size.
        var rounds = 0
        while (rounds < MAX_FILL_ROUNDS) {
            var fetched = false
            for (type in cursor.types) {
                val state = cursor.typeStates[type] ?: continue
                if (cursor.pending.any { it.type == type }) continue
                val token = state.token ?: continue
                fetch(type, token)
                fetched = true
            }
            if (!fetched || cursor.pending.size >= limit) break
            rounds++
        }
    }

    private suspend fun readChanges(
        installation: InstallationState,
        request: HealthReadRequest,
        snapshotAt: Instant,
    ): DeviceRelayResult {
        val granted = readGrants()
        val existing = findCursor(installation, request, HealthReadOp.CHANGES)
        val types = effectiveTypes(request, existing, granted)
        authorizeTypes(installation, types, granted, snapshotAt)
        val window = windowFor(request, existing)
        val cursor = (existing?.state as? ChangeCursor) ?: ChangeCursor(types)
        if (cursor.baseline && cursor.typeStates.isEmpty()) {
            for (type in types) {
                cursor.typeStates[type] = ChangeTypeState(gateway.createChangesToken(type))
            }
            cursor.baseline = false
            val next = updateCursor(
                installation, request, existing, HealthReadOp.CHANGES, types, window, cursor, true,
            )
            return DeviceRelayResult.ok(
                pageJson(
                    deviceId, window, buildJsonArray { }, next, false, snapshotAt,
                    extra = mapOf("baseline" to JsonPrimitive(true)),
                ),
            )
        }

        for (type in types) {
            if (cursor.pending.any { it.type == type }) continue
            val state = cursor.typeStates[type] ?: continue
            val batch = try {
                gateway.readChanges(type, state.token)
            } catch (expired: HealthCursorExpiredException) {
                throw expired
            }
            state.token = batch.nextChangesToken
            state.lastHasMore = batch.hasMore
            // This is an active change-token stream: the checkpoint only moves forward, so filtering later
            // upserts by the original page's fixed `end` would drop them forever. Tokens already bound the
            // stream's start; deletions have no modification timestamp and are included as well.
            cursor.pending += batch.items
        }
        val sorted = cursor.pending.sortedWith(
            compareBy<HealthChangeItem> { it.changedAt ?: Instant.MAX }
                .thenBy { it.record?.id ?: it.deletedRecordId.orEmpty() }
                .thenBy { it.type.wire },
        )
        val count = minOf(request.limit, sorted.size)
        val page = sorted.take(count)
        cursor.pending.clear()
        cursor.pending.addAll(sorted.drop(count))
        val hasMore = cursor.pending.isNotEmpty() || cursor.typeStates.values.any { it.lastHasMore }
        // Changes always return a cursor: even after an empty poll, the next request continues from these tokens.
        val next = updateCursor(
            installation, request, existing, HealthReadOp.CHANGES, types, window, cursor, true,
        )
        val items = page.map { it.toJson(deviceId, snapshotAt) }
        return DeviceRelayResult.ok(pageJson(deviceId, window, jsonArray(items), next, hasMore, snapshotAt))
    }

    private suspend fun readWorkouts(
        installation: InstallationState,
        request: HealthReadRequest,
        snapshotAt: Instant,
    ): DeviceRelayResult {
        val requested = request.types.orEmpty()
        if (requested.any { it != HealthReadType.WORKOUT }) {
            throw HealthReadFailure("invalid_query", "workouts accepts only the workout data type")
        }
        val types = listOf(HealthReadType.WORKOUT)
        val granted = readGrants()
        val existing = findCursor(installation, request, HealthReadOp.WORKOUTS)
        authorizeTypes(installation, types, granted, snapshotAt)
        val window = windowFor(request, existing)
        val cursor = existing?.state as? WorkoutCursor
        val batch = gateway.readWorkouts(window.start, window.end, request.limit, cursor?.pageToken)
        val hasMore = batch.nextPageToken != null
        val next = updateCursor(
            installation, request, existing, HealthReadOp.WORKOUTS, types, window,
            WorkoutCursor(batch.nextPageToken), hasMore,
        )
        return DeviceRelayResult.ok(
            pageJson(deviceId, window, jsonArray(batch.items), next, hasMore, snapshotAt),
        )
    }

    private fun findCursor(
        installation: InstallationState,
        request: HealthReadRequest,
        op: HealthReadOp,
    ): CursorEntry? {
        val cursorText = request.cursor ?: return null
        val entry = synchronized(installation) { installation.cursors[cursorText] }
            ?: throw HealthCursorExpiredException("The cursor is unknown, expired, or belongs to another installation")
        if (entry.op != op) throw HealthReadFailure("invalid_query", "cursor belongs to a different operation")
        if (!request.types.isNullOrEmpty() && request.types.toSet() != entry.types.toSet()) {
            throw HealthReadFailure("invalid_query", "cursor belongs to different health data types")
        }
        return entry
    }

    private fun windowFor(request: HealthReadRequest, existing: CursorEntry?): HealthWindow {
        if (existing == null) return normalizeWindow(request.start, request.end, now())
        // Go's normalizeQuery fills fresh default start/end on a cursor-only continuation. Those are not explicit
        // window changes: the cursor belongs to the first page's frozen window, which continues to bound reads.
        return existing.window
    }

    private fun updateCursor(
        installation: InstallationState,
        request: HealthReadRequest,
        existing: CursorEntry?,
        op: HealthReadOp,
        types: List<HealthReadType>,
        window: HealthWindow,
        state: CursorState,
        keep: Boolean,
    ): String? {
        synchronized(installation) {
            val token = existing?.let { entry ->
                // The entry is already stored under its original token; replace the mutable state in place.
                val found = installation.cursors.entries.firstOrNull { it.value === entry }
                if (found != null) {
                    if (keep) found.setValue(CursorEntry(op, types, window, state)) else installation.cursors.remove(found.key)
                    found.key
                } else {
                    null
                }
            }
            if (!keep) return null
            if (token != null && installation.cursors.containsKey(token)) return token
            val newToken = "hc1_${UUID.randomUUID().toString().replace("-", "")}"
            installation.cursors[newToken] = CursorEntry(op, types, window, state)
            while (installation.cursors.size > MAX_CURSORS_PER_INSTALLATION) {
                val eldest = installation.cursors.keys.firstOrNull() ?: break
                installation.cursors.remove(eldest)
            }
            return newToken
        }
    }

    private fun invalidateCursor(installation: InstallationState, cursor: String) {
        synchronized(installation) { installation.cursors.remove(cursor) }
    }

    private fun stateFor(key: DeviceRelayOriginBinding.InstallationKey): InstallationState = synchronized(lock) {
        // A reinstalled generation must never inherit the previous epoch's cursors or authorization snapshot.
        installations.keys.removeAll { old ->
            old.managerId == key.managerId &&
                old.installationId == key.installationId &&
                old.installationGeneration != key.installationGeneration
        }
        installations.getOrPut(key) { InstallationState() }.also { state ->
            while (installations.size > MAX_INSTALLATION_STATES) {
                val eldest = installations.keys.firstOrNull() ?: break
                installations.remove(eldest)
            }
        }
    }

    internal fun authorizationFor(key: DeviceRelayOriginBinding.InstallationKey): Pair<String, String>? =
        synchronized(lock) { installations[key]?.let { it.permission to it.availability } }

    private fun summaryJson(
        type: HealthReadType,
        value: Double,
        window: HealthWindow,
        snapshotAt: Instant,
    ): JsonObject = buildJsonObject {
        put("type", type.wire)
        put("unit", type.unit)
        put("value", if (value.isFinite()) value else 0.0)
        put("start", window.start.toString())
        put("end", window.end.toString())
        put("source", "health_connect")
        put("snapshot_at", snapshotAt.toString())
    }

    private fun failure(code: String, message: String): DeviceRelayResult =
        DeviceRelayResult.error(code, message)

    private fun jsonArray(items: List<JsonObject>): JsonArray = buildJsonArray {
        items.forEach { add(it) }
    }

    private companion object {
        const val CHANNEL = "health-read"
        const val MAX_CURSORS_PER_INSTALLATION = 16
        const val MAX_INSTALLATION_STATES = 32
        const val MAX_FILL_ROUNDS = 4
    }
}

/** Production factory: Health Connect reads plus the app's current foreground and socket state. */
fun createHealthReadBridge(
    context: Context,
    connection: HubConnection,
    transport: DeviceRelayTransport,
    scope: CoroutineScope,
    deviceId: String,
    deviceName: String,
    appVersion: String,
    foreground: () -> Boolean,
): HealthReadBridge = HealthReadBridge(
    transport = transport,
    connection = connection,
    deviceId = deviceId,
    deviceName = deviceName,
    appVersion = appVersion,
    gateway = HealthConnectReadGateway(context.applicationContext),
    scope = scope,
    foreground = foreground,
    online = { connection.currentHello.value != null },
    now = { Instant.now() },
)
