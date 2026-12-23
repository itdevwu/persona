import Foundation

nonisolated enum HealthReadType: String, CaseIterable, Sendable {
    case steps
    case heartRate = "heart_rate"
    case activeEnergy = "active_energy"
    case distance
    case sleep
    case workout

    var unit: String {
        switch self {
        case .steps: "steps"
        case .heartRate: "bpm"
        case .activeEnergy: "kcal"
        case .distance: "m"
        case .sleep: "min"
        case .workout: ""
        }
    }
}

nonisolated enum HealthReadOp: String, Sendable {
    case capabilities, summaries, records, changes, workouts
}

nonisolated struct HealthReadWindow: Sendable, Equatable {
    let start: Date
    let end: Date

    func validate() throws {
        guard end > start, end.timeIntervalSince(start) <= 366 * 86_400 else {
            throw HealthReadFailure(.invalidQuery, "The query window must be non-empty and at most 366 days")
        }
    }

    func containsStart(_ date: Date) -> Bool { date >= start && date < end }
}

nonisolated struct HealthReadFailure: Error, Sendable {
    let code: DeviceRelayError
    let message: String

    init(_ code: DeviceRelayError, _ message: String) {
        self.code = code
        self.message = message
    }
}

nonisolated struct HealthReadRequest: Sendable {
    let op: HealthReadOp
    /// nil: omitted; empty: explicitly all types.
    let types: [HealthReadType]?
    let start: Date?
    let end: Date?
    let limit: Int
    let cursor: String?
    let deviceID: String?

    static func parse(_ payload: [String: DeviceRelayJSON]) throws -> Self {
        if let opText = payload["op"]?.string,
           ["write", "delete", "update", "remove", "create", "insert", "save"].contains(where: { opText.lowercased().contains($0) }) {
            throw HealthReadFailure(.writeDenied, "This channel is foreground read-only; writes are not allowed")
        }
        let writeFields: Set<String> = ["samples", "consent_id", "request_id", "client_record_id", "write", "writes", "origin"]
        if payload.keys.contains(where: writeFields.contains) {
            throw HealthReadFailure(.writeDenied, "Write and consent fields are not accepted on this read-only channel")
        }
        guard let version = payload["protocol_version"]?.int64(), version == 1 else {
            throw HealthReadFailure(.unsupported, "protocol_version must be the integer 1")
        }
        guard let opText = payload["op"]?.string, let op = HealthReadOp(rawValue: opText) else {
            throw HealthReadFailure(.unsupported, "Unsupported health-read operation")
        }
        let allowed: Set<String> = ["protocol_version", "op", "types", "start", "end", "limit", "cursor", "device_id"]
        guard Set(payload.keys).isSubset(of: allowed) else {
            throw HealthReadFailure(.invalidQuery, "Unknown health-read request fields")
        }

        var limit = 20
        if let raw = payload["limit"] {
            guard let value = raw.int64(), (0...100).contains(value) else {
                throw HealthReadFailure(.invalidQuery, "limit must be an integer in 0...100")
            }
            limit = value == 0 ? 20 : Int(value)
        }

        var types: [HealthReadType]?
        if let rawTypes = payload["types"] {
            guard case .array(let values) = rawTypes else {
                throw HealthReadFailure(.invalidQuery, "types must be an array of strings")
            }
            let names = try values.map { value -> HealthReadType in
                guard let name = value.string, let type = HealthReadType(rawValue: name) else {
                    throw HealthReadFailure(.invalidQuery, "Unknown health data type")
                }
                return type
            }
            guard Set(names).count == names.count, names.count <= 32 else {
                throw HealthReadFailure(.invalidQuery, "types must not contain duplicates")
            }
            types = names
        }

        var start: Date?
        var end: Date?
        if let raw = payload["start"] {
            guard let text = raw.string, let date = DeviceRelayTime.parse(text) else {
                throw HealthReadFailure(.invalidQuery, "start must be an RFC3339 timestamp")
            }
            start = date
        }
        if let raw = payload["end"] {
            guard let text = raw.string, let date = DeviceRelayTime.parse(text) else {
                throw HealthReadFailure(.invalidQuery, "end must be an RFC3339 timestamp")
            }
            end = date
        }
        if let start, let end { try HealthReadWindow(start: start, end: end).validate() }

        var cursor: String?
        if let raw = payload["cursor"] {
            guard let text = raw.string, !text.isEmpty, text.utf8.count <= 1024 else {
                throw HealthReadFailure(.invalidQuery, "cursor must be a non-empty string of at most 1024 bytes")
            }
            cursor = text
        }
        if let raw = payload["device_id"] {
            guard raw.string != nil else {
                throw HealthReadFailure(.invalidQuery, "device_id must be a string")
            }
        }
        return Self(op: op, types: types, start: start, end: end, limit: limit, cursor: cursor,
                    deviceID: payload["device_id"]?.string)
    }

    func window(now: Date) throws -> HealthReadWindow {
        let normalizedEnd = end ?? now
        let normalizedStart = start ?? normalizedEnd.addingTimeInterval(-30 * 86_400)
        let window = HealthReadWindow(start: normalizedStart, end: normalizedEnd)
        try window.validate()
        return window
    }
}

nonisolated struct HealthReadRecord: Sendable, Equatable {
    let id: String
    let type: HealthReadType
    let start: Date
    let end: Date
    let value: Double
    let label: String?

    func json(deviceID: String, snapshotAt: Date) -> [String: DeviceRelayJSON] {
        var fields: [String: DeviceRelayJSON] = [
            "id": .string(id),
            "device_id": .string(deviceID),
            "type": .string(type.rawValue),
            "unit": .string(type.unit),
            "value": .number(Self.number(value)),
            "start": .string(DeviceRelayTime.string(start)),
            "end": .string(DeviceRelayTime.string(end)),
            "source": .string("healthkit"),
            "snapshot_at": .string(DeviceRelayTime.string(snapshotAt)),
        ]
        if let label { fields["label"] = .string(label) }
        return fields
    }

    static func number(_ value: Double) -> String {
        value.isFinite ? String(value) : "0"
    }
}

nonisolated struct HealthReadChange: Sendable, Equatable {
    let type: HealthReadType
    let op: String
    let record: HealthReadRecord?
    let deletedID: String?
    let changedAt: Date?

    func json(deviceID: String, snapshotAt: Date) -> [String: DeviceRelayJSON] {
        let id = record?.id ?? deletedID ?? ""
        let changed = changedAt.map(DeviceRelayTime.string) ?? "0001-01-01T00:00:00Z"
        let recordJSON: [String: DeviceRelayJSON]
        if let record {
            recordJSON = record.json(deviceID: deviceID, snapshotAt: snapshotAt)
        } else {
            recordJSON = [
                "id": .string(id),
                "device_id": .string(deviceID),
                "type": .string(type.rawValue),
                "unit": .string(type.unit),
                "value": .number("0"),
                "start": .string("0001-01-01T00:00:00Z"),
                "end": .string("0001-01-01T00:00:00Z"),
                "source": .string("healthkit"),
                "snapshot_at": .string(DeviceRelayTime.string(snapshotAt)),
            ]
        }
        return [
            "cursor": .string("\(type.rawValue):\(id):\(Int64((changedAt?.timeIntervalSince1970 ?? 0) * 1000))"),
            "op": .string(op),
            "record": .object(recordJSON),
            "changed_at": .string(changed),
        ]
    }

    var dedupeKey: String {
        "\(type.rawValue)\u{0}\(op)\u{0}\(record?.id ?? deletedID ?? "")\u{0}\(changedAt?.timeIntervalSince1970 ?? 0)"
    }
}

nonisolated struct HealthReadWorkout: Sendable, Equatable {
    let id: String
    let title: String?
    let activity: String?
    let start: Date
    let end: Date
    let duration: Double
    let distance: Double?
    let energy: Double?
    let elevationGain: Double?
    let heartRateAverage: Double?
    let heartRateMaximum: Double?
    let timezone: String?

    func json(snapshotAt: Date) -> [String: DeviceRelayJSON] {
        var fields: [String: DeviceRelayJSON] = [
            "id": .string(id),
            "start": .string(DeviceRelayTime.string(start)),
            "end": .string(DeviceRelayTime.string(end)),
            "duration": .number(HealthReadRecord.number(duration)),
        ]
        if let title { fields["title"] = .string(title) }
        if let activity { fields["activity"] = .string(activity) }
        fields["source"] = .string("healthkit")
        if let distance { fields["distance"] = .number(HealthReadRecord.number(distance)) }
        if let energy { fields["energy"] = .number(HealthReadRecord.number(energy)) }
        if let elevationGain { fields["elevation_gain"] = .number(HealthReadRecord.number(elevationGain)) }
        if let heartRateAverage { fields["heart_rate_avg"] = .number(HealthReadRecord.number(heartRateAverage)) }
        if let heartRateMaximum { fields["heart_rate_max"] = .number(HealthReadRecord.number(heartRateMaximum)) }
        if let timezone { fields["timezone"] = .string(timezone) }
        return fields
    }
}

nonisolated struct HealthRecordPage: Sendable {
    let items: [HealthReadRecord]
    let nextToken: String?
}

nonisolated struct HealthChangePage: Sendable {
    let items: [HealthReadChange]
    let nextToken: String
    let hasMore: Bool
}

nonisolated struct HealthWorkoutPage: Sendable {
    let items: [HealthReadWorkout]
    let nextToken: String?
}

nonisolated enum HealthBridgePermission: String, Sendable {
    case granted, denied, unknown, unavailable

    var availability: String {
        switch self {
        case .granted: "ready"
        case .denied: "permission_denied"
        case .unknown: "permission_required"
        case .unavailable: "unavailable"
        }
    }
}

/// The only object allowed to execute HealthKit reads is the concrete gateway. Tests inject a fake here.
nonisolated protocol HealthReadGateway: Sendable {
    func permission() async -> HealthBridgePermission
    func summary(_ type: HealthReadType, start: Date, end: Date) async throws -> Double?
    func records(_ type: HealthReadType, start: Date, end: Date, limit: Int, token: String?) async throws -> HealthRecordPage
    func changesBaseline(_ type: HealthReadType, start: Date, end: Date, limit: Int) async throws -> HealthChangePage
    func changes(_ type: HealthReadType, token: String, limit: Int) async throws -> HealthChangePage
    func workouts(start: Date, end: Date, limit: Int, token: String?) async throws -> HealthWorkoutPage
}

nonisolated struct HealthReadResult: Sendable {
    let result: [String: DeviceRelayJSON]?
    let failure: HealthReadFailure?

    static func success(_ value: [String: DeviceRelayJSON]) -> Self { Self(result: value, failure: nil) }
    static func failure(_ failure: HealthReadFailure) -> Self { Self(result: nil, failure: failure) }
}

nonisolated private struct RecordTypeState: Sendable {
    var token: String?
    var initialized = false
    var seen = Set<String>()
}

nonisolated private struct ChangeTypeState: Sendable {
    var token: String
    var lastHasMore = false
}

nonisolated private struct CursorState: Sendable {
    var summaryItems: [HealthReadSummary]?
    var offset = 0
    var recordTypes: [HealthReadType: RecordTypeState] = [:]
    var pendingRecords: [HealthReadRecord] = []
    var recordsInitialized = false
    var changeTypes: [HealthReadType: ChangeTypeState] = [:]
    var pendingChanges: [HealthReadChange] = []
    var seenChanges = Set<String>()
    var baseline = true
    var workoutToken: String?
}

nonisolated private struct HealthReadSummary: Sendable {
    let type: HealthReadType
    let value: Double

    func json(window: HealthReadWindow, snapshotAt: Date) -> [String: DeviceRelayJSON] {
        [
            "type": .string(type.rawValue),
            "unit": .string(type.unit),
            "value": .number(HealthReadRecord.number(value)),
            "start": .string(DeviceRelayTime.string(window.start)),
            "end": .string(DeviceRelayTime.string(window.end)),
            "source": .string("healthkit"),
            "snapshot_at": .string(DeviceRelayTime.string(snapshotAt)),
        ]
    }
}

nonisolated private struct CursorEntry: Sendable {
    let op: HealthReadOp
    let types: [HealthReadType]
    let window: HealthReadWindow
    var state: CursorState
    var cachedResponse: [String: DeviceRelayJSON]?
}

nonisolated private struct InstallationCursorState: Sendable {
    var entries: [String: CursorEntry] = [:]
    var order: [String] = []
}

nonisolated private struct InstallationKey: Hashable, Sendable {
    let manager: String
    let installation: String
    let generation: Int64
}

actor HealthReadBridge {
    private let gateway: any HealthReadGateway
    private let deviceID: String
    private let deviceName: String
    private let now: @Sendable () -> Date
    private var installations: [InstallationKey: InstallationCursorState] = [:]
    private var installationOrder: [InstallationKey] = []

    init(gateway: any HealthReadGateway, deviceID: String, deviceName: String = "iPhone",
         now: @escaping @Sendable () -> Date = Date.init) {
        self.gateway = gateway
        self.deviceID = deviceID
        self.deviceName = deviceName
        self.now = now
    }

    func read(_ request: HealthReadRequest, origin: DeviceRelayOrigin, installationApproved: Bool) async -> HealthReadResult {
        if let target = request.deviceID, target != origin.deviceID {
            return .failure(HealthReadFailure(.invalidQuery, "device_id does not match this phone"))
        }
        let permission = await gateway.permission()
        if request.op == .capabilities {
            return .success(capabilities(permission: permission, approved: installationApproved, at: now()))
        }
        guard installationApproved else {
            return .failure(HealthReadFailure(.permissionRequired, "Confirm this Manager installation in Persona settings before reading Health data"))
        }
        switch permission {
        case .granted: break
        case .denied:
            return .failure(HealthReadFailure(.permissionDenied, "Health access is turned off or was revoked"))
        case .unknown:
            return .failure(HealthReadFailure(.permissionRequired, "Allow Persona to read Apple Health in Settings first"))
        case .unavailable:
            return .failure(HealthReadFailure(.unavailable, "Apple Health is unavailable or locked"))
        }

        let key = InstallationKey(manager: origin.managerID, installation: origin.installationID,
                                  generation: origin.installationGeneration)
        var installation = state(for: key)
        defer { save(installation, for: key) }
        let snapshotAt = now()
        if request.op == .workouts, let requested = request.types, requested.contains(where: { $0 != .workout }) {
            return .failure(HealthReadFailure(.invalidQuery, "workouts accepts only the workout data type"))
        }
        do {
            let existing = try findCursor(request, op: request.op, in: installation)
            if let cached = existing?.cachedResponse { return .success(cached) }
            let window = try window(for: request, existing: existing, at: snapshotAt)
            let types = effectiveTypes(request, existing: existing)
            var state = existing?.state ?? CursorState()
            let response: [String: DeviceRelayJSON]
            switch request.op {
            case .capabilities:
                return .success(capabilities(permission: permission, approved: installationApproved, at: snapshotAt))
            case .summaries:
                response = try await summaries(request: request, types: types, window: window, state: &state,
                                              snapshotAt: snapshotAt, existing: existing, installation: &installation)
            case .records:
                response = try await records(request: request, types: types, window: window, state: &state,
                                             snapshotAt: snapshotAt, existing: existing, installation: &installation)
            case .changes:
                response = try await changes(request: request, types: types, window: window, state: &state,
                                             snapshotAt: snapshotAt, existing: existing, installation: &installation)
            case .workouts:
                response = try await workouts(request: request, types: types, window: window, state: &state,
                                              snapshotAt: snapshotAt, existing: existing, installation: &installation)
            }
            cache(response, for: request, installation: &installation)
            return .success(response)
        } catch let failure as HealthReadFailure {
            if failure.code == .cursorExpired, let cursor = request.cursor {
                installation.entries.removeValue(forKey: cursor)
                installation.order.removeAll { $0 == cursor }
            }
            return .failure(failure)
        } catch is CancellationError {
            return .failure(HealthReadFailure(.cancelled, "Health read cancelled"))
        } catch {
            return .failure(HealthReadFailure(.unavailable, "Apple Health could not complete the read"))
        }
    }

    func clearCursors(manager: String? = nil, installation: String? = nil) {
        for key in installations.keys where (manager == nil || key.manager == manager) &&
            (installation == nil || key.installation == installation) {
            installations.removeValue(forKey: key)
            installationOrder.removeAll { $0 == key }
        }
    }

    // MARK: Capabilities and permissions

    private func capabilities(permission: HealthBridgePermission, approved: Bool, at: Date) -> [String: DeviceRelayJSON] {
        let effective: HealthBridgePermission = approved && permission == .granted ? .granted :
            (approved ? permission : .unknown)
        var types: [DeviceRelayJSON] = []
        for type in HealthReadType.allCases {
            types.append(.object([
                "type": .string(type.rawValue),
                "unit": .string(type.unit),
                // HealthKit intentionally hides per-type read grants. `read` means this bridge may attempt the type,
                // not that iOS has proven every individual sample category is readable.
                "read": .bool(effective == .granted),
                "write": .bool(false),
            ]))
        }
        return [
            "protocol_version": .number("1"),
            "protocol_versions": .array([.number("1")]),
            "id": .string(deviceID),
            "device_id": .string(deviceID),
            "name": .string(deviceName),
            "online": .bool(true),
            "permission": .string(effective.rawValue),
            "availability": .string(approved ? effective.availability : "permission_required"),
            "read_only": .bool(true),
            "types": .array(types),
            "snapshot_at": .string(DeviceRelayTime.string(at)),
        ]
    }

    // MARK: Summaries

    private func summaries(request: HealthReadRequest, types: [HealthReadType], window: HealthReadWindow,
                           state: inout CursorState, snapshotAt: Date, existing: CursorEntry?,
                           installation: inout InstallationCursorState) async throws -> [String: DeviceRelayJSON] {
        let all: [HealthReadSummary]
        if let cached = state.summaryItems {
            all = cached
        } else {
            var computed: [HealthReadSummary] = []
            for type in types {
                if let value = try await gateway.summary(type, start: window.start, end: window.end) {
                    computed.append(HealthReadSummary(type: type, value: value))
                }
            }
            all = computed
            state.summaryItems = computed
            state.offset = 0
        }
        let start = state.offset
        let end = min(all.count, start + request.limit)
        let page = start < end ? Array(all[start..<end]) : []
        state.offset = end
        let hasMore = end < all.count
        let next = hasMore ? issueCursor(request: request, existing: existing, op: .summaries, types: types,
                                         window: window, state: state, installation: &installation) : nil
        return pageJSON(window: window, items: page.map { .object($0.json(window: window, snapshotAt: snapshotAt)) },
                        next: next, hasMore: hasMore, snapshotAt: snapshotAt)
    }

    // MARK: Records

    private func records(request: HealthReadRequest, types: [HealthReadType], window: HealthReadWindow,
                         state: inout CursorState, snapshotAt: Date, existing: CursorEntry?,
                         installation: inout InstallationCursorState) async throws -> [String: DeviceRelayJSON] {
        if !state.recordsInitialized {
            for type in types {
                let batch = try await gateway.records(type, start: window.start, end: window.end,
                                                      limit: request.limit, token: nil)
                try addRecords(batch.items, type: type, state: &state, window: window)
                var typeState = state.recordTypes[type] ?? RecordTypeState()
                typeState.token = batch.nextToken
                typeState.initialized = true
                state.recordTypes[type] = typeState
            }
            state.recordsInitialized = true
        }
        var rounds = 0
        while rounds < 4 {
            var fetched = false
            for type in types {
                if state.pendingRecords.contains(where: { $0.type == type }) { continue }
                guard var typeState = state.recordTypes[type], let token = typeState.token else { continue }
                let batch = try await gateway.records(type, start: window.start, end: window.end,
                                                      limit: request.limit, token: token)
                try addRecords(batch.items, type: type, state: &state, window: window)
                var updated = state.recordTypes[type] ?? typeState
                updated.token = batch.nextToken
                state.recordTypes[type] = updated
                fetched = true
            }
            if !fetched || state.pendingRecords.count >= request.limit { break }
            rounds += 1
        }
        let sorted = state.pendingRecords.sorted {
            if $0.start != $1.start { return $0.start < $1.start }
            if $0.id != $1.id { return $0.id < $1.id }
            return $0.type.rawValue < $1.type.rawValue
        }
        let count = min(request.limit, sorted.count)
        let page = Array(sorted.prefix(count))
        state.pendingRecords = Array(sorted.dropFirst(count))
        let hasMore = !state.pendingRecords.isEmpty || state.recordTypes.values.contains { $0.token != nil }
        let next = hasMore ? issueCursor(request: request, existing: existing, op: .records, types: types,
                                         window: window, state: state, installation: &installation) : nil
        return pageJSON(window: window, items: page.map { .object($0.json(deviceID: deviceID, snapshotAt: snapshotAt)) },
                        next: next, hasMore: hasMore, snapshotAt: snapshotAt)
    }

    private func addRecords(_ records: [HealthReadRecord], type: HealthReadType, state: inout CursorState,
                            window: HealthReadWindow) throws {
        var seen = state.recordTypes[type]?.seen ?? Set<String>()
        for record in records where record.type == type && window.containsStart(record.start) {
            guard seen.insert(record.id).inserted else { continue }
            state.pendingRecords.append(record)
        }
        if seen.count > 20_000 {
            throw HealthReadFailure(.cursorExpired, "This cursor covered too many records; restart with a narrower time window")
        }
        var typeState = state.recordTypes[type] ?? RecordTypeState()
        typeState.seen = seen
        state.recordTypes[type] = typeState
    }

    // MARK: Changes

    private func changes(request: HealthReadRequest, types: [HealthReadType], window: HealthReadWindow,
                         state: inout CursorState, snapshotAt: Date, existing: CursorEntry?,
                         installation: inout InstallationCursorState) async throws -> [String: DeviceRelayJSON] {
        var baseline = false
        if state.baseline && state.changeTypes.isEmpty {
            for type in types {
                let batch = try await gateway.changesBaseline(type, start: window.start, end: window.end,
                                                             limit: request.limit)
                state.changeTypes[type] = ChangeTypeState(token: batch.nextToken, lastHasMore: batch.hasMore)
                try addChanges(batch.items, state: &state)
            }
            state.baseline = false
            baseline = true
        } else {
            for type in types {
                if state.pendingChanges.contains(where: { $0.type == type }) { continue }
                guard var typeState = state.changeTypes[type] else { continue }
                let batch = try await gateway.changes(type, token: typeState.token, limit: request.limit)
                typeState.token = batch.nextToken
                typeState.lastHasMore = batch.hasMore
                state.changeTypes[type] = typeState
                try addChanges(batch.items, state: &state)
            }
        }
        let sorted = state.pendingChanges.sorted {
            let left = $0.changedAt ?? .distantFuture
            let right = $1.changedAt ?? .distantFuture
            if left != right { return left < right }
            let leftID = $0.record?.id ?? $0.deletedID ?? ""
            let rightID = $1.record?.id ?? $1.deletedID ?? ""
            if leftID != rightID { return leftID < rightID }
            return $0.type.rawValue < $1.type.rawValue
        }
        let count = min(request.limit, sorted.count)
        let page = baseline ? [] : Array(sorted.prefix(count))
        if baseline {
            // Baseline still establishes a checkpoint; any initial observations remain for the next poll.
            state.pendingChanges = sorted
        } else {
            state.pendingChanges = Array(sorted.dropFirst(count))
        }
        let hasMore = !baseline && (!state.pendingChanges.isEmpty || state.changeTypes.values.contains { $0.lastHasMore })
        let next = issueCursor(request: request, existing: existing, op: .changes, types: types,
                               window: window, state: state, installation: &installation)
        var response = pageJSON(window: window,
                               items: page.map { .object($0.json(deviceID: deviceID, snapshotAt: snapshotAt)) },
                               next: next, hasMore: baseline ? false : hasMore, snapshotAt: snapshotAt)
        if baseline { response["baseline"] = .bool(true) }
        return response
    }

    private func addChanges(_ changes: [HealthReadChange], state: inout CursorState) throws {
        for change in changes where state.seenChanges.insert(change.dedupeKey).inserted {
            state.pendingChanges.append(change)
        }
        if state.seenChanges.count > 20_000 {
            throw HealthReadFailure(.cursorExpired, "This change cursor covered too many records; restart the change stream")
        }
    }

    // MARK: Workouts

    private func workouts(request: HealthReadRequest, types: [HealthReadType], window: HealthReadWindow,
                          state: inout CursorState, snapshotAt: Date, existing: CursorEntry?,
                          installation: inout InstallationCursorState) async throws -> [String: DeviceRelayJSON] {
        let batch = try await gateway.workouts(start: window.start, end: window.end, limit: request.limit,
                                               token: state.workoutToken)
        state.workoutToken = batch.nextToken
        let hasMore = batch.nextToken != nil
        let next = hasMore ? issueCursor(request: request, existing: existing, op: .workouts, types: types,
                                         window: window, state: state, installation: &installation) : nil
        return pageJSON(window: window, items: batch.items.map { .object($0.json(snapshotAt: snapshotAt)) },
                        next: next, hasMore: hasMore, snapshotAt: snapshotAt)
    }

    // MARK: Cursor scope and pages

    private func state(for key: InstallationKey) -> InstallationCursorState {
        if let index = Array(installations.keys).firstIndex(where: { $0.manager == key.manager &&
            $0.installation == key.installation && $0.generation != key.generation }) {
            let old = Array(installations.keys)[index]
            installations.removeValue(forKey: old)
            installationOrder.removeAll { $0 == old }
        }
        if installationOrder.contains(key) {
            installationOrder.removeAll { $0 == key }
            installationOrder.append(key)
        } else {
            installationOrder.append(key)
        }
        while installationOrder.count > 32 {
            let eldest = installationOrder.removeFirst()
            installations.removeValue(forKey: eldest)
        }
        return installations[key] ?? InstallationCursorState()
    }

    private func save(_ state: InstallationCursorState, for key: InstallationKey) {
        installations[key] = state
    }

    private func findCursor(_ request: HealthReadRequest, op: HealthReadOp,
                            in installation: InstallationCursorState) throws -> CursorEntry? {
        guard let token = request.cursor else { return nil }
        guard let entry = installation.entries[token] else {
            throw HealthReadFailure(.cursorExpired, "The cursor is unknown, expired, or belongs to another installation")
        }
        guard entry.op == op else {
            throw HealthReadFailure(.invalidQuery, "cursor belongs to a different operation")
        }
        if let requested = request.types, !requested.isEmpty, Set(requested) != Set(entry.types) {
            throw HealthReadFailure(.invalidQuery, "cursor belongs to different health data types")
        }
        return entry
    }

    private func effectiveTypes(_ request: HealthReadRequest, existing: CursorEntry?) -> [HealthReadType] {
        if let requested = request.types, !requested.isEmpty { return requested }
        if let existing { return existing.types }
        if request.op == .workouts { return [.workout] }
        return HealthReadType.allCases
    }

    private func window(for request: HealthReadRequest, existing: CursorEntry?, at: Date) throws -> HealthReadWindow {
        guard let existing else { return try request.window(now: at) }
        if let start = request.start, start != existing.window.start {
            throw HealthReadFailure(.invalidQuery, "cursor cannot change the fixed query start")
        }
        if let end = request.end, end != existing.window.end {
            throw HealthReadFailure(.invalidQuery, "cursor cannot change the fixed query end")
        }
        return existing.window
    }

    private func issueCursor(request: HealthReadRequest, existing: CursorEntry?, op: HealthReadOp,
                             types: [HealthReadType], window: HealthReadWindow, state: CursorState,
                             installation: inout InstallationCursorState) -> String {
        let token = "hca1_\(UUID().uuidString.replacingOccurrences(of: "-", with: ""))"
        if existing != nil {
            // The old token remains an immutable, replayable page. Its successor is a fresh handle.
            installation.entries[token] = CursorEntry(op: op, types: types, window: window, state: state)
            installation.order.append(token)
            trim(&installation)
            return token
        }
        installation.entries[token] = CursorEntry(op: op, types: types, window: window, state: state)
        installation.order.append(token)
        trim(&installation)
        return token
    }

    private func cache(_ response: [String: DeviceRelayJSON], for request: HealthReadRequest,
                       installation: inout InstallationCursorState) {
        if let token = request.cursor, var entry = installation.entries[token] {
            entry.cachedResponse = response
            installation.entries[token] = entry
        }
    }

    private func trim(_ installation: inout InstallationCursorState) {
        while installation.order.count > 8 {
            let eldest = installation.order.removeFirst()
            installation.entries.removeValue(forKey: eldest)
        }
    }

    private func pageJSON(window: HealthReadWindow, items: [DeviceRelayJSON], next: String?, hasMore: Bool,
                          snapshotAt: Date) -> [String: DeviceRelayJSON] {
        var fields: [String: DeviceRelayJSON] = [
            "protocol_version": .number("1"),
            "version": .number("1"),
            "device_id": .string(deviceID),
            "availability": .string("ready"),
            "items": .array(items),
            "start": .string(DeviceRelayTime.string(window.start)),
            "end": .string(DeviceRelayTime.string(window.end)),
            "has_more": .bool(hasMore),
            "source": .string("healthkit"),
            "snapshot_at": .string(DeviceRelayTime.string(snapshotAt)),
        ]
        if let next { fields["next_cursor"] = .string(next) }
        return fields
    }
}
