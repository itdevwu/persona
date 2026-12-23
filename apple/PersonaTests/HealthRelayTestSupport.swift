import Foundation
@testable import Persona

let relayTestNow = Date(timeIntervalSince1970: 1_798_009_200)
let relayTestInstallation = String(repeating: "a", count: 64)
let relayTestRoute = DeviceRelayRoute(accountID: "account-a", hubID: "hub-a", deviceID: "paired-device")

func relayOriginFields(operation: String = "device.relay.call") -> [String: Any] {
    [
        "version": 1,
        "manager_id": "manager-a",
        "installation_id": relayTestInstallation,
        "installation_generation": 42,
        "channel": "health-read",
        "device_id": "paired-device",
        "operation": operation,
        "scope": "device.relay:health-read",
        "issued_at": "2026-12-23T06:59:50Z",
        "expires_at": "2026-12-23T07:00:30Z",
    ]
}

func relayCallData(_ callID: String = "call-1", origin: [String: Any]? = nil, includeOrigin: Bool = true,
                   deadlineMS: Int64 = 13_000, payload: [String: Any]? = nil) throws -> Data {
    var frame: [String: Any] = [
        "type": "device_relay_call",
        "channel": "health-read",
        "call_id": callID,
        "deadline_ms": deadlineMS,
        "payload": payload as Any? ?? [
            "protocol_version": 1,
            "op": "records",
            "types": ["steps"],
        ],
    ]
    if includeOrigin { frame["origin_binding"] = origin ?? relayOriginFields() }
    return try JSONSerialization.data(withJSONObject: frame)
}

func relayCancelData(_ callID: String = "call-1", reason: String = "caller_cancelled",
                     origin: [String: Any]? = nil, includeOrigin: Bool = false) throws -> Data {
    var frame: [String: Any] = [
        "type": "device_relay_cancel",
        "channel": "health-read",
        "call_id": callID,
        "reason": reason,
    ]
    if includeOrigin { frame["origin_binding"] = origin ?? relayOriginFields(operation: "device.relay.cancel") }
    return try JSONSerialization.data(withJSONObject: frame)
}

func relayRecord(_ id: String, type: HealthReadType = .steps, start: Date = relayTestNow.addingTimeInterval(-60),
                 value: Double = 1) -> HealthReadRecord {
    HealthReadRecord(id: id, type: type, start: start, end: start.addingTimeInterval(60), value: value, label: nil)
}

func relayRequest(_ op: HealthReadOp = .records, types: [HealthReadType]? = [.steps],
                  limit: Int = 20, cursor: String? = nil) -> HealthReadRequest {
    HealthReadRequest(op: op, types: types, start: relayTestNow.addingTimeInterval(-3600),
                     end: relayTestNow, limit: limit, cursor: cursor, deviceID: nil)
}

func relayOrigin(manager: String = "manager-a", installation: String = relayTestInstallation,
                 generation: Int64 = 42) -> DeviceRelayOrigin {
    DeviceRelayOrigin(managerID: manager, installationID: installation, installationGeneration: generation,
                      channel: "health-read", deviceID: "paired-device", operation: .call,
                      scope: "device.relay:health-read",
                      issuedAt: relayTestNow.addingTimeInterval(-10), expiresAt: relayTestNow.addingTimeInterval(30))
}

final class RelayFrameSender: @unchecked Sendable {
    private let lock = NSLock()
    private var received: [[String: DeviceRelayJSON]] = []

    func send(_ data: Data) {
        guard let object = try? DeviceRelayJSON.parseObject(data) else { return }
        lock.withLock { received.append(object) }
    }

    var frames: [[String: DeviceRelayJSON]] { lock.withLock { received } }

    var results: [[String: DeviceRelayJSON]] {
        frames.filter { $0["type"]?.string == "device_relay_result" }
    }

    func reset() { lock.withLock { received.removeAll() } }
}

final class StubHealthGateway: HealthReadGateway, @unchecked Sendable {
    var permission: HealthBridgePermission = .granted
    var recordDelay: TimeInterval?
    var summaries: [HealthReadType: Double] = [:]
    var recordPages: [HealthReadType: [HealthRecordPage]] = [:]
    var changeBaselinePages: [HealthReadType: HealthChangePage] = [:]
    var changePages: [HealthReadType: [HealthChangePage]] = [:]
    var workoutPages: [HealthWorkoutPage] = []

    private let lock = NSLock()
    private var recordCallCount = 0
    private var summaryCallCount = 0
    private var changeTokens: [String] = []

    func permission() async -> HealthBridgePermission { permission }

    func summary(_ type: HealthReadType, start: Date, end: Date) async throws -> Double? {
        lock.withLock { summaryCallCount += 1 }
        return summaries[type]
    }

    func records(_ type: HealthReadType, start: Date, end: Date, limit: Int, token: String?) async throws -> HealthRecordPage {
        lock.withLock { recordCallCount += 1 }
        if let recordDelay { try await Task.sleep(for: .seconds(recordDelay)) }
        guard var pages = recordPages[type], !pages.isEmpty else {
            return HealthRecordPage(items: [], nextToken: nil)
        }
        let page = pages.removeFirst()
        recordPages[type] = pages
        return page
    }

    func changesBaseline(_ type: HealthReadType, start: Date, end: Date, limit: Int) async throws -> HealthChangePage {
        changeBaselinePages[type] ?? HealthChangePage(items: [], nextToken: "anchor-0", hasMore: false)
    }

    func changes(_ type: HealthReadType, token: String, limit: Int) async throws -> HealthChangePage {
        lock.withLock { changeTokens.append(token) }
        guard var pages = changePages[type], !pages.isEmpty else {
            return HealthChangePage(items: [], nextToken: "next-\(token)", hasMore: false)
        }
        let page = pages.removeFirst()
        changePages[type] = pages
        return page
    }

    func workouts(start: Date, end: Date, limit: Int, token: String?) async throws -> HealthWorkoutPage {
        guard !workoutPages.isEmpty else { return HealthWorkoutPage(items: [], nextToken: nil) }
        return workoutPages.removeFirst()
    }

    var recordsCalls: Int { lock.withLock { recordCallCount } }
    var summariesCalls: Int { lock.withLock { summaryCallCount } }
    var observedChangeTokens: [String] { lock.withLock { changeTokens } }
}

func waitUntil(timeout: TimeInterval = 5, _ condition: @escaping @Sendable () -> Bool) async {
    let deadline = Date().addingTimeInterval(timeout)
    while Date() < deadline && !condition() { await Task.yield() }
}
