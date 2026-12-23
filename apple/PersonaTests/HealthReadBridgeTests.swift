import Foundation
import Testing
@testable import Persona

struct HealthReadBridgeTests {
    private func read(_ request: HealthReadRequest, bridge: HealthReadBridge,
                      origin: DeviceRelayOrigin = relayOrigin(), approved: Bool = true) async -> HealthReadResult {
        await bridge.read(request, origin: origin, installationApproved: approved)
    }

    private func object(_ result: HealthReadResult) throws -> [String: DeviceRelayJSON] {
        try #require(result.result)
    }

    private func ids(_ response: [String: DeviceRelayJSON]) -> [String] {
        response["items"]?.array?.compactMap { $0.object?["id"]?.string } ?? []
    }

    @Test func capabilitiesBeforeInstallationApprovalExposesNoHealthData() async throws {
        let gateway = StubHealthGateway()
        let bridge = HealthReadBridge(gateway: gateway, deviceID: "paired-device", now: { relayTestNow })
        let result = await read(relayRequest(.capabilities, types: nil), bridge: bridge, approved: false)
        let response = try object(result)
        #expect(response["permission"]?.string == "unknown")
        #expect(response["availability"]?.string == "permission_required")
        #expect(response["read_only"]?.bool == true)
        #expect(response["types"]?.array?.count == 6)
        #expect(gateway.recordsCalls == 0)
    }

    @Test func summariesPaginateAcrossTypesAndRepeatingACursorReplaysTheSamePage() async throws {
        let gateway = StubHealthGateway()
        let bridge = HealthReadBridge(gateway: gateway, deviceID: "paired-device", now: { relayTestNow })
        gateway.summaries = [.steps: 123, .heartRate: 70]
        let first = try object(await read(relayRequest(.summaries, types: [.steps, .heartRate], limit: 1), bridge: bridge))
        #expect(first["items"]?.array?.count == 1)
        #expect(first["has_more"]?.bool == true)
        let cursor = try #require(first["next_cursor"]?.string)

        let secondRequest = relayRequest(.summaries, types: [.steps, .heartRate], limit: 1, cursor: cursor)
        let second = try object(await read(secondRequest, bridge: bridge))
        #expect(second["items"]?.array?.first?.object?["type"]?.string == "heart_rate")
        #expect(second["has_more"]?.bool == false)
        #expect(second["next_cursor"] == nil)

        let replay = try object(await read(secondRequest, bridge: bridge))
        #expect(replay == second)
        #expect(gateway.summariesCalls == 2)
    }

    @Test func recordsUseTimestampThenIDAndDoNotDropSameTimestampRows() async throws {
        let gateway = StubHealthGateway()
        let bridge = HealthReadBridge(gateway: gateway, deviceID: "paired-device", now: { relayTestNow })
        let timestamp = relayTestNow.addingTimeInterval(-60)
        gateway.recordPages[.steps] = [
            HealthRecordPage(items: [
                relayRecord("c", start: timestamp.addingTimeInterval(30)),
                relayRecord("b", start: timestamp),
                relayRecord("a", start: timestamp),
            ], nextToken: nil)
        ]
        let first = try object(await read(relayRequest(limit: 2), bridge: bridge))
        #expect(ids(first) == ["a", "b"])
        let cursor = try #require(first["next_cursor"]?.string)
        let continuation = relayRequest(limit: 2, cursor: cursor)
        let second = try object(await read(continuation, bridge: bridge))
        #expect(ids(second) == ["c"])
        #expect(second["has_more"]?.bool == false)

        let replay = try object(await read(continuation, bridge: bridge))
        #expect(replay == second)
        #expect(gateway.recordsCalls == 1)
    }

    @Test func duplicateIDsReturnedByAHealthKitPageAreSuppressedAcrossPages() async throws {
        let gateway = StubHealthGateway()
        let bridge = HealthReadBridge(gateway: gateway, deviceID: "paired-device", now: { relayTestNow })
        gateway.recordPages[.steps] = [
            HealthRecordPage(items: [relayRecord("a")], nextToken: "t1"),
            HealthRecordPage(items: [relayRecord("a"), relayRecord("b")], nextToken: nil),
        ]
        let first = try object(await read(relayRequest(limit: 1), bridge: bridge))
        let cursor = try #require(first["next_cursor"]?.string)
        let second = try object(await read(relayRequest(limit: 10, cursor: cursor), bridge: bridge))
        #expect(ids(second) == ["b"])
        #expect(gateway.recordsCalls == 2)
    }

    @Test func multipleTypesShareTheTotalPageLimit() async throws {
        let gateway = StubHealthGateway()
        let bridge = HealthReadBridge(gateway: gateway, deviceID: "paired-device", now: { relayTestNow })
        let base = relayTestNow.addingTimeInterval(-120)
        gateway.recordPages[.steps] = [HealthRecordPage(items: [relayRecord("step", start: base)], nextToken: nil)]
        gateway.recordPages[.heartRate] = [HealthRecordPage(items: [relayRecord("heart", type: .heartRate,
                                                                                start: base.addingTimeInterval(1))], nextToken: nil)]
        let first = try object(await read(relayRequest(types: [.steps, .heartRate], limit: 1), bridge: bridge))
        #expect(ids(first) == ["step"])
        let cursor = try #require(first["next_cursor"]?.string)
        let second = try object(await read(relayRequest(types: [.steps, .heartRate], limit: 1, cursor: cursor), bridge: bridge))
        #expect(ids(second) == ["heart"])
    }

    @Test func changesBaselineThenUpsertAndTombstoneKeepMovingOnlyTheAnchor() async throws {
        let gateway = StubHealthGateway()
        let bridge = HealthReadBridge(gateway: gateway, deviceID: "paired-device", now: { relayTestNow })
        let record = relayRecord("sample-1")
        let deletion = HealthReadChange(type: .steps, op: "delete", record: nil, deletedID: "deleted-1", changedAt: nil)
        gateway.changePages[.steps] = [
            HealthChangePage(items: [
                HealthReadChange(type: .steps, op: "upsert", record: record, deletedID: nil, changedAt: relayTestNow),
                deletion,
            ], nextToken: "anchor-1", hasMore: false)
        ]
        let baseline = try object(await read(relayRequest(.changes, limit: 2), bridge: bridge))
        #expect(baseline["baseline"]?.bool == true)
        #expect(baseline["items"]?.array?.isEmpty == true)
        let firstCursor = try #require(baseline["next_cursor"]?.string)

        let pollRequest = relayRequest(.changes, limit: 2, cursor: firstCursor)
        let poll = try object(await read(pollRequest, bridge: bridge))
        #expect(poll["baseline"] == nil)
        #expect(poll["items"]?.array?.count == 2)
        #expect(poll["next_cursor"]?.string != nil)
        let tombstone = poll["items"]?.array?.first(where: { $0.object?["op"]?.string == "delete" })?.object
        #expect(tombstone?["record"]?.object?["id"]?.string == "deleted-1")
        #expect(tombstone?["record"]?.object?["start"]?.string == "0001-01-01T00:00:00Z")

        let replay = try object(await read(pollRequest, bridge: bridge))
        #expect(replay == poll)
        #expect(gateway.observedChangeTokens == ["anchor-0"])

        let next = try #require(poll["next_cursor"]?.string)
        _ = try object(await read(relayRequest(.changes, limit: 2, cursor: next), bridge: bridge))
        #expect(gateway.observedChangeTokens == ["anchor-0", "anchor-1"])
    }

    @Test func cursorCannotBeReusedByAnotherInstallationGeneration() async throws {
        let gateway = StubHealthGateway()
        let bridge = HealthReadBridge(gateway: gateway, deviceID: "paired-device", now: { relayTestNow })
        gateway.summaries = [.steps: 1, .heartRate: 70]
        let first = try object(await read(relayRequest(.summaries, types: [.steps, .heartRate], limit: 1), bridge: bridge))
        let cursor = try #require(first["next_cursor"]?.string)
        let other = relayOrigin(generation: 43)
        let result = await read(relayRequest(.summaries, types: [.steps, .heartRate], limit: 1, cursor: cursor),
                                bridge: bridge, origin: other)
        #expect(result.failure?.code == .cursorExpired)
    }

    @Test func workoutOperationRejectsAnotherTypeAndMappingsExposeOnlyAggregates() async throws {
        let gateway = StubHealthGateway()
        let bridge = HealthReadBridge(gateway: gateway, deviceID: "paired-device", now: { relayTestNow })
        let result = await read(relayRequest(.workouts, types: [.steps]), bridge: bridge)
        #expect(result.failure?.code == .invalidQuery)

        gateway.workoutPages = [HealthWorkoutPage(items: [
            HealthReadWorkout(id: "w1", title: "Morning run", activity: "Running", start: relayTestNow,
                              end: relayTestNow.addingTimeInterval(1800), duration: 1800, distance: 5000,
                              energy: 250, elevationGain: 20, heartRateAverage: 140, heartRateMaximum: 170,
                              timezone: "Asia/Shanghai")
        ], nextToken: nil)]
        let response = try object(await read(relayRequest(.workouts, types: nil), bridge: bridge))
        let workout = try #require(response["items"]?.array?.first?.object)
        #expect(workout["duration"]?.string == nil)
        #expect(workout["distance"]?.string == nil)
        #expect(workout["heart_rate_avg"] != nil)
        #expect(workout["heart_rate_max"] != nil)
        #expect(workout["route"] == nil)
        #expect(workout["series"] == nil)
        #expect(workout["splits"] == nil)
        #expect(workout["metadata"] == nil)
    }

    @Test func androidAndHarmonyStyleRequestsAndFullPageMetadataAreAccepted() throws {
        let android: [String: Any] = [
            "protocol_version": 1, "op": "records", "types": ["steps"],
            "start": "2026-12-23T00:00:00Z", "end": "2026-12-23T01:00:00Z",
            "limit": 0, "device_id": "paired-device",
        ]
        let androidData = try JSONSerialization.data(withJSONObject: android)
        let androidFields = try DeviceRelayJSON.parseObject(androidData)
        let androidRequest = try HealthReadRequest.parse(androidFields)
        #expect(androidRequest.limit == 20)
        #expect(androidRequest.deviceID == "paired-device")

        let harmony: [String: Any] = [
            "protocol_version": 1, "op": "changes", "types": [],
            "start": "2026-12-23T00:00:00Z", "end": "2026-12-23T01:00:00Z",
        ]
        let harmonyData = try JSONSerialization.data(withJSONObject: harmony)
        let request = try HealthReadRequest.parse(try DeviceRelayJSON.parseObject(harmonyData))
        #expect(request.op == .changes)
        #expect(request.types?.isEmpty == true)
    }

    @Test func invalidQueriesAndWriteFieldsFailBeforeGatewayWork() async throws {
        let cases: [[String: Any]] = [
            ["protocol_version": 1, "op": "records", "types": ["steps", "steps"]],
            ["protocol_version": 1, "op": "records", "types": ["unknown"]],
            ["protocol_version": 1, "op": "records", "limit": 101],
            ["protocol_version": 1, "op": "records", "limit": "20"],
            ["protocol_version": 1, "op": "records", "start": "not-a-date"],
            ["protocol_version": 1, "op": "records", "start": "2026-12-23T00:00:00Z", "end": "2026-12-22T00:00:00Z"],
            ["protocol_version": 1, "op": "records", "unknown": true],
            ["protocol_version": 1, "op": "write", "samples": []],
            ["protocol_version": 1, "op": "records", "samples": []],
        ]
        for payload in cases {
            let data = try JSONSerialization.data(withJSONObject: payload)
            let fields = try DeviceRelayJSON.parseObject(data)
            do {
                _ = try HealthReadRequest.parse(fields)
                Issue.record("Accepted invalid query: \(payload)")
            } catch let failure as HealthReadFailure {
                #expect(failure.code == .invalidQuery || failure.code == .writeDenied || failure.code == .unsupported)
            }
        }
    }
}
