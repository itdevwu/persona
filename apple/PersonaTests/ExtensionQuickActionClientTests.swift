import Foundation
import Testing
import PersonaWire
@testable import Persona

@MainActor struct ExtensionQuickActionClientTests {
    private let now = Date(timeIntervalSince1970: 1_767_240_000) // 2026-01-01 12:00 UTC

    private struct Fixture {
        var root: URL
        var surfaces: ExtensionSurfaceStore
        var store: ExtensionQuickActionStore
        var client: ExtensionQuickActionClient
    }

    private func fixture(hub: QuickHub) throws -> Fixture {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        let surfaces = ExtensionSurfaceStore(root: root.appendingPathComponent("Extensions"))
        let credential = ExtensionSurfaceCredential(url: URL(string: "https://hub.example.com")!,
                                                    token: "fixture-token", deviceID: "watch-device", name: "Watch",
                                                    answerOnly: true,
                                                    capabilities: ["modules", "module.health", "quick_actions"])
        try surfaces.replaceCredentials(["": credential])
        let state = try #require(surfaces.read().groups[""])
        let store = ExtensionQuickActionStore(root: root.appendingPathComponent("Quick"))
        let client = ExtensionQuickActionClient(group: "", state: state, surfaces: surfaces, store: store,
                                                transport: { request in try await hub.handle(request) },
                                                clock: { now })
        return Fixture(root: root, surfaces: surfaces, store: store, client: client)
    }

    private func operation(_ id: String, updatedAt: Date, text: String? = nil) -> ExtensionQuickOperation {
        let credential = ExtensionSurfaceCredential(url: URL(string: "https://hub.example.com")!,
                                                    token: "fixture-token", deviceID: "watch-device", name: "Watch")
        let receipt = ExtensionQuickReceipt(operationId: .init(id), receiptId: "receipt-\(id)",
                                            status: ExtensionQuickReceiptStatus.executed,
                                            confirmedAt: ISO8601DateFormatter().string(from: updatedAt))
        return ExtensionQuickOperation(
            operationID: id,
            scope: ExtensionQuickScope(group: "", credential: credential, generation: UUID()),
            extensionID: "health", shortcutID: "health_tell", source: "shortcut", occurrenceRef: nil,
            input: text.map { .init(text: $0) }, declaration: "declaration",
            createdAt: updatedAt, updatedAt: updatedAt, phase: .confirmed,
            ticket: nil, ticketExpiresAt: nil, receipt: receipt, failure: nil, retriedNotFound: false)
    }

    @Test func lostExecuteQueriesTheSameOperationAndOccurrenceWithoutANewPrepare() async throws {
        let hub = QuickHub(now: now)
        let fixture = try fixture(hub: hub)
        defer { try? FileManager.default.removeItem(at: fixture.root) }
        let occurrence = "water-occurrence-123456"

        let receipt = try await fixture.client.perform(extension: "health", shortcut: "reminder_drink",
                                                      input: nil, occurrenceRef: occurrence, now: now)
        #expect(receipt.receiptId == "receipt-1")
        let snapshot = await hub.snapshot()
        #expect(snapshot.modes == ["discovery", "prepare", "execute", "receipt"])
        #expect(Set(snapshot.operationIDs).count == 1)
        #expect(snapshot.occurrenceRefs == [occurrence, occurrence, occurrence])
        #expect(snapshot.tickets.compactMap { $0 }.count == 1)
        #expect(snapshot.valuesAreAbsent)
        let operationID = try #require(snapshot.operationIDs.first)
        let saved = try #require(fixture.store.record(operationID))
        #expect(saved.phase == .confirmed && saved.receipt?.receiptId == "receipt-1")
    }

    @Test func missingReceiptAndValidAuthorizationRetryTheOriginalExecuteAndTicket() async throws {
        let hub = QuickHub(now: now)
        await hub.setReceiptNotFoundOnce()
        let fixture = try fixture(hub: hub)
        defer { try? FileManager.default.removeItem(at: fixture.root) }

        _ = try await fixture.client.perform(extension: "health", shortcut: "health_tell",
                                             input: .init(text: "Strength training started"), now: now)
        let snapshot = await hub.snapshot()
        #expect(snapshot.modes == ["discovery", "prepare", "execute", "receipt", "discovery", "execute"])
        #expect(Set(snapshot.operationIDs).count == 1)
        #expect(snapshot.executeCalls == 2)
        #expect(Set(snapshot.tickets.compactMap { $0 }).count == 1)
        #expect(snapshot.prepareCalls == 1)
    }

    @Test func unknownReceiptStaysPendingAndALaterInvocationRecoversTheSameOperation() async throws {
        let hub = QuickHub(now: now)
        await hub.setReceiptTimeouts(1)
        let fixture = try fixture(hub: hub)
        defer { try? FileManager.default.removeItem(at: fixture.root) }
        let input = ExtensionQuickInput(text: "A sentence for Health")

        await #expect(throws: ExtensionQuickError.self) {
            _ = try await fixture.client.perform(extension: "health", shortcut: "health_tell",
                                                 input: input, now: now)
        }
        let first = await hub.snapshot()
        let operationID = try #require(first.operationIDs.first)
        let pending = try #require(fixture.store.record(operationID))
        #expect(pending.phase == .uncertain && pending.input == input)

        let recovered = try await fixture.client.perform(extension: "health", shortcut: "health_tell",
                                                         input: input, operationID: operationID, now: now)
        #expect(recovered.operationId.rawValue == operationID)
        let second = await hub.snapshot()
        #expect(second.modes.suffix(2) == ["discovery", "receipt"])
        #expect(second.executeCalls == 1 && second.prepareCalls == 1)
        #expect(Set(second.operationIDs).count == 1)
    }

    @Test func forbiddenExecuteFailsClosedWithoutReceiptRetryOrReplacement() async throws {
        let hub = QuickHub(now: now)
        await hub.setExecuteStatus(403)
        let fixture = try fixture(hub: hub)
        defer { try? FileManager.default.removeItem(at: fixture.root) }

        await #expect(throws: ExtensionQuickError.self) {
            _ = try await fixture.client.perform(extension: "health", shortcut: "water_drink",
                                                 input: .init(optionId: "cup"), now: now)
        }
        let snapshot = await hub.snapshot()
        #expect(snapshot.modes == ["discovery", "prepare", "execute"])
        #expect(snapshot.receiptCalls == 0 && snapshot.prepareCalls == 1)
        let operationID = try #require(snapshot.operationIDs.first)
        #expect(fixture.store.record(operationID)?.phase == .blocked)
    }

    @Test func notFoundRetriesExecuteOnlyOnceForTheLifeOfTheOperation() async throws {
        let hub = QuickHub(now: now)
        await hub.setAlwaysLoseExecute(true)
        await hub.setReceiptNotFoundAlways(true)
        let fixture = try fixture(hub: hub)
        defer { try? FileManager.default.removeItem(at: fixture.root) }
        let input = ExtensionQuickInput(text: "Same text")

        await #expect(throws: ExtensionQuickError.self) {
            _ = try await fixture.client.perform(extension: "health", shortcut: "health_tell",
                                                 input: input, now: now)
        }
        let operationID = try #require(await hub.snapshot().operationIDs.first)
        await #expect(throws: ExtensionQuickError.self) {
            _ = try await fixture.client.perform(extension: "health", shortcut: "health_tell", input: input,
                                                 operationID: operationID, now: now)
        }
        let sent = await hub.snapshot()
        #expect(sent.executeCalls == 2)
        #expect(sent.receiptCalls == 3)
        #expect(fixture.store.record(operationID)?.retriedNotFound == true)
    }

    @Test func uncertainPrepareWithoutATicketCanNeverExecuteThroughReceiptRecovery() async throws {
        let hub = QuickHub(now: now)
        await hub.setPrepareStatus(500)
        let fixture = try fixture(hub: hub)
        defer { try? FileManager.default.removeItem(at: fixture.root) }
        let input = ExtensionQuickInput(text: "Same text")
        await #expect(throws: ExtensionQuickError.self) {
            _ = try await fixture.client.perform(extension: "health", shortcut: "health_tell",
                                                 input: input, now: now)
        }
        let operationID = try #require(await hub.snapshot().operationIDs.first)
        var pending = try #require(fixture.store.record(operationID))
        pending.phase = .uncertain
        pending.failure = nil
        try fixture.store.save(pending)

        await #expect(throws: ExtensionQuickError.self) {
            _ = try await fixture.client.perform(extension: "health", shortcut: "health_tell", input: input,
                                                 operationID: operationID, now: now)
        }
        let sent = await hub.snapshot()
        #expect(sent.prepareCalls == 1 && sent.executeCalls == 0 && sent.receiptCalls == 0)
    }

    @Test func receiptBudgetEvictsTheOldestConfirmedOperationFirst() throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        let store = ExtensionQuickActionStore(root: root)
        let old = operation("old-receipt", updatedAt: now.addingTimeInterval(-2_000),
                            text: String(repeating: "o", count: 470_000))
        let newest = operation("new-receipt", updatedAt: now.addingTimeInterval(-1_000),
                               text: String(repeating: "n", count: 470_000))
        let seed = ["old-receipt": old, "new-receipt": newest]
        try JSONEncoder().encode(seed).write(to: root.appendingPathComponent("operations.json"))

        try store.save(operation("trigger", updatedAt: now))

        #expect(store.record("old-receipt") == nil)
        let retained = try #require(store.record("new-receipt"))
        #expect(retained.phase == .confirmed && retained.receipt?.receiptId == "receipt-new-receipt")
    }

    @Test func deterministicNotificationIDsAreStableOnlyForTheSameOccurrenceAndDevice() throws {
        let credential = ExtensionSurfaceCredential(url: URL(string: "https://hub.example.com")!, token: "token",
                                                    deviceID: "device-a", name: "Watch")
        let scope = ExtensionQuickScope(group: "", credential: credential, generation: UUID())
        let first = ExtensionQuickActionClient.deterministicOperation(
            scope: scope, extensionID: "health", shortcutID: "reminder_drink", source: "notification",
            occurrenceRef: "occurrence-123456", input: nil)
        let repeated = ExtensionQuickActionClient.deterministicOperation(
            scope: scope, extensionID: "health", shortcutID: "reminder_drink", source: "notification",
            occurrenceRef: "occurrence-123456", input: nil)
        let other = ExtensionQuickActionClient.deterministicOperation(
            scope: scope, extensionID: "health", shortcutID: "reminder_snooze", source: "notification",
            occurrenceRef: "occurrence-123456", input: nil)
        #expect(first == repeated && first != other)
        #expect(ExtensionQuickActionClient.validOperation(first))
    }
}

actor QuickHub {
    struct Snapshot {
        var modes: [String]
        var operationIDs: [String]
        var occurrenceRefs: [String?]
        var tickets: [String?]
        var inputs: [ExtensionQuickInput?]
        var valuesAreAbsent: Bool
        var executeCalls: Int
        var prepareCalls: Int
        var receiptCalls: Int
    }

    let now: Date
    var modes: [String] = []
    var operationIDs: [String] = []
    var occurrenceRefs: [String?] = []
    var tickets: [String?] = []
    var inputs: [ExtensionQuickInput?] = []
    var valuesAreAbsent = true
    var executeCalls = 0
    var prepareCalls = 0
    var receiptCalls = 0
    var receiptNotFoundOnce = false
    var receiptTimeouts = 0
    var executeStatus: Int?
    var prepareStatus: Int?
    var receiptStatus = "received"
    var alwaysLoseExecute = false
    var receiptNotFoundAlways = false

    init(now: Date) { self.now = now }

    func snapshot() -> Snapshot {
        .init(modes: modes, operationIDs: operationIDs, occurrenceRefs: occurrenceRefs, tickets: tickets,
              inputs: inputs, valuesAreAbsent: valuesAreAbsent, executeCalls: executeCalls, prepareCalls: prepareCalls,
              receiptCalls: receiptCalls)
    }

    func setReceiptNotFoundOnce() { receiptNotFoundOnce = true }
    func setReceiptTimeouts(_ count: Int) { receiptTimeouts = count }
    func setExecuteStatus(_ status: Int) { executeStatus = status }
    func setPrepareStatus(_ status: Int) { prepareStatus = status }
    func setAlwaysLoseExecute(_ value: Bool) { alwaysLoseExecute = value }
    func setReceiptNotFoundAlways(_ value: Bool) { receiptNotFoundAlways = value }
    func setReceiptStatus(_ status: String) { receiptStatus = status }

    func handle(_ request: URLRequest) throws -> (Data, HTTPURLResponse) {
        let url = try #require(request.url)
        let response = HTTPURLResponse(url: url, statusCode: 200, httpVersion: nil, headerFields: nil)!
        if url.path.hasSuffix("/shortcuts") {
            modes.append("discovery")
            let place = ExtensionShortcutPlace(extension: "health", id: "reminder_drink", title: "Drink",
                                               quick: spec(input: "none", requiresOccurrence: true))
            let tell = ExtensionShortcutPlace(extension: "health", id: "health_tell", title: "Tell",
                                              quick: spec(input: "text", maxText: 8192))
            let drink = ExtensionShortcutPlace(extension: "health", id: "water_drink", title: "Drink",
                                               quick: spec(input: "option"))
            let amount = ExtensionShortcutPlace(extension: "health", id: "water_amount", title: "Amount",
                                                quick: spec(input: "integer", min: 1, max: 3000))
            let today = ExtensionShortcutPlace(extension: "health", id: "water_today", title: "Today",
                                               quick: spec(input: "none", requiresOccurrence: false))
            let answer = ExtensionShortcutPlaces(shortcuts: [place, tell, drink, amount, today])
            return (try JSONEncoder().encode(answer), response)
        }
        let body = try #require(request.httpBody)
        let decoded = try JSONDecoder().decode(ExtensionShortcutRequest.self, from: body)
        let quick = try #require(decoded.quick)
        modes.append(quick.mode)
        operationIDs.append(quick.operationId?.rawValue ?? "")
        occurrenceRefs.append(quick.occurrenceRef)
        tickets.append(quick.ticket)
        inputs.append(quick.input)
        valuesAreAbsent = valuesAreAbsent && decoded.values == nil && quick.caller == nil

        switch quick.mode {
        case ExtensionQuickMode.snapshot:
            let snapshot = ExtensionQuickSnapshot(
                observedAt: ISO8601DateFormatter().string(from: now),
                validUntil: ISO8601DateFormatter().string(from: now.addingTimeInterval(300)),
                dayEnd: ISO8601DateFormatter().string(from: now.addingTimeInterval(3600)), timezone: "UTC",
                metrics: [.init(id: "water_today", value: 7500, scale: 1, goal: 20000, unit: "ml")],
                options: [.init(id: "cup", label: "250 ml")])
            return (try JSONEncoder().encode(ExtensionShortcutResult(quick: .init(snapshot: snapshot))), response)
        case ExtensionQuickMode.prepare:
            prepareCalls += 1
            if let prepareStatus {
                let data = Data("{\"code\":\"unavailable\",\"error\":\"no\"}".utf8)
                let response = HTTPURLResponse(url: url, statusCode: prepareStatus, httpVersion: nil, headerFields: nil)!
                return (data, response)
            }
            let ticket = ExtensionQuickTicket(token: "original-ticket",
                                              expiresAt: ISO8601DateFormatter().string(from: now.addingTimeInterval(300)))
            return (try JSONEncoder().encode(ExtensionShortcutResult(quick: .init(ticket: ticket))), response)
        case ExtensionQuickMode.execute:
            executeCalls += 1
            if let executeStatus {
                let data = Data("{\"code\":\"forbidden\",\"error\":\"no\"}".utf8)
                let denied = HTTPURLResponse(url: url, statusCode: executeStatus, httpVersion: nil, headerFields: nil)!
                return (data, denied)
            }
            if alwaysLoseExecute || executeCalls == 1 { throw URLError(.networkConnectionLost) }
            let receipt = receipt(operation: quick.operationId!.rawValue)
            return (try JSONEncoder().encode(ExtensionShortcutResult(quick: .init(receipt: receipt))), response)
        case ExtensionQuickMode.receipt:
            receiptCalls += 1
            if receiptTimeouts > 0 {
                receiptTimeouts -= 1
                throw URLError(.timedOut)
            }
            if receiptNotFoundAlways || receiptNotFoundOnce {
                receiptNotFoundOnce = false
                let data = Data("{\"code\":\"receipt_not_found\",\"error\":\"missing\"}".utf8)
                let missing = HTTPURLResponse(url: url, statusCode: 404, httpVersion: nil, headerFields: nil)!
                return (data, missing)
            }
            let receipt = receipt(operation: quick.operationId!.rawValue)
            return (try JSONEncoder().encode(ExtensionShortcutResult(quick: .init(receipt: receipt))), response)
        default:
            throw URLError(.cannotParseResponse)
        }
    }

    private func spec(input: String, maxText: Int? = nil, min: Int? = nil, max: Int? = nil,
                      requiresOccurrence: Bool? = nil) -> ExtensionQuickActionSpec {
        .init(inputKind: input, audience: "answer", sources: ["watch", "shortcut", "notification"],
              min: min, max: max, maxTextBytes: maxText, requiresOccurrence: requiresOccurrence)
    }

    private func receipt(operation: String) -> ExtensionQuickReceipt {
        .init(operationId: .init(operation), receiptId: "receipt-1", status: receiptStatus,
              confirmedAt: ISO8601DateFormatter().string(from: now))
    }
}
