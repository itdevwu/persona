import Foundation
import PersonaWire
import Testing
import UserNotifications
@testable import Persona

struct WaterReminderActionsTests {
    private let path = "/api/v1/assistant/health/water/reminder"

    private func surfaceFixture() throws -> (URL, ExtensionSurfaceStore, ExtensionSurfaceGroup) {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        let surfaces = ExtensionSurfaceStore(root: root)
        let credential = ExtensionSurfaceCredential(url: URL(string: "https://hub.example.com")!,
                                                    token: "fixture-token", deviceID: "watch-device", name: "Watch",
                                                    answerOnly: true,
                                                    capabilities: ["modules", "module.health", "quick_actions"])
        try surfaces.replaceCredentials(["": credential])
        return (root, surfaces, try #require(surfaces.read().groups[""]))
    }

    @Test func categoryRegistersThreeBackgroundButtonsAndTextInput() throws {
        let category = try #require(NotificationActions.categories.first { $0.identifier == "HEALTH_WATER" })
        #expect(category.actions.map(\.identifier) == ["HEALTH_WATER_DRINK", "HEALTH_WATER_SNOOZE", "HEALTH_WATER_LOG"])
        #expect(category.actions.allSatisfy { !$0.options.contains(.foreground) })
        let input = try #require(category.actions.last as? UNTextInputNotificationAction)
        #expect(input.textInputPlaceholder == String(localized: "Millilitres, for example 300"))
        #expect(!input.textInputButtonTitle.isEmpty)
    }

    @Test(arguments: [("HEALTH_WATER_DRINK", "drink"), ("HEALTH_WATER_SNOOZE", "snooze"), ("HEALTH_WATER_LOG", "log")])
    func eachButtonSendsItsExactRequest(identifier: String, action: String) async throws {
        let hub = FakeHub()
        hub.on("POST", path, json: #"{"toast":"Sample result"}"#)
        let request = try #require(WaterReminderActions.request(category: "HEALTH_WATER", action: identifier,
                                  info: ["health": ["reminder": "sample-reminder"]], text: "300 ml"))
        let answer = try await WaterReminderDelivery().send(request, api: hub.client.showing("another-manager"))
        #expect(answer == "Sample result")
        let sent = try #require(hub.sent("POST", path).first)
        let body = try JSON.decoder.decode(JSONValue.self, from: #require(sent.body))
        #expect(body["reminder"]?.string == "sample-reminder")
        #expect(body["action"]?.string == action)
        #expect(body["amount"]?.string == (action == "log" ? "300 ml" : nil))
        #expect(sent.query == ["space": "health"])
        #expect(sent.headers[APIClient.managerHeader] == nil)
    }

    @Test func duplicateCallbacksAndChangedTextSendOnceButOtherButtonsStillWork() async throws {
        let hub = FakeHub()
        hub.on("POST", path, json: #"{"toast":"Recorded"}"#)
        let delivery = WaterReminderDelivery()
        let request = WaterReminderActions.Request(reminder: "sample", action: "log", amount: "300")
        async let a = delivery.send(request, api: hub.client)
        async let b = delivery.send(request, api: hub.client)
        let results = try await [a, b]
        #expect(results.compactMap { $0 }.count == 1)
        #expect(try await delivery.send(.init(reminder: "sample", action: "log", amount: "400"), api: hub.client) == nil)
        #expect(hub.sent("POST", path).count == 1)
        _ = try await delivery.send(.init(reminder: "sample", action: "drink"), api: hub.client)
        var other = hub.client
        other.group = "other"
        _ = try await delivery.send(request, api: other)
        #expect(hub.sent("POST", path).count == 3)
    }

    @Test func failedInputDoesNotConsumeTheButton() async throws {
        let hub = FakeHub()
        let delivery = WaterReminderDelivery()
        hub.on("POST", path) { _ in throw APIError(status: 400, message: "Sample invalid amount") }
        do { _ = try await delivery.send(.init(reminder: "sample", action: "log", amount: "invalid"), api: hub.client) }
        catch { #expect((error as? APIError)?.status == 400) }
        hub.on("POST", path, json: #"{"toast":"Recorded"}"#)
        #expect(try await delivery.send(.init(reminder: "sample", action: "log", amount: "300"), api: hub.client) == "Recorded")
        #expect(hub.sent("POST", path).count == 2)
    }

    @Test func malformedPushAndOrdinaryTapsNeverBecomeWrites() {
        for action in [UNNotificationDefaultActionIdentifier, UNNotificationDismissActionIdentifier, "OTHER"] {
            #expect(WaterReminderActions.request(category: "HEALTH_WATER", action: action, info: ["health": ["reminder": "sample"]], text: nil) == nil)
        }
        for reminder in ["", " padded", "bad\nvalue", String(repeating: "a", count: 129)] {
            #expect(WaterReminderActions.request(category: "HEALTH_WATER", action: WaterReminderActions.drink, info: ["health": ["reminder": reminder]], text: nil) == nil)
        }
        #expect(WaterReminderActions.request(category: "OTHER", action: WaterReminderActions.drink, info: ["health": ["reminder": "sample"]], text: nil) == nil)
    }

    @Test func extensionQuickPayloadIsNeverClaimedByTheLegacyWaterRoute() {
        let info: [AnyHashable: Any] = [
            "health": ["reminder": "sample-reminder"],
            "extension_notification": ["extension": "health", "actions": []]
        ]
        #expect(WaterReminderActions.request(category: "HEALTH_WATER", action: WaterReminderActions.drink,
                                             info: info, text: nil) == nil)
    }

    @Test func validOccurrenceIsRetainedForTypedQuickExecution() throws {
        let info: [AnyHashable: Any] = ["health": [
            "reminder": "sample-reminder", "occurrence_ref": "water-occurrence-123456"]]
        let request = try #require(WaterReminderActions.request(category: "HEALTH_WATER",
                                                                action: WaterReminderActions.drink,
                                                                info: info, text: nil))
        #expect(request.occurrenceRef == "water-occurrence-123456")
    }

    @Test func malformedOccurrenceKeyIsRejectedBeforeEitherRoute() async throws {
        let hub = FakeHub()
        hub.on("POST", path, json: #"{"toast":"Unexpected legacy write"}"#)
        let (root, surfaces, state) = try surfaceFixture()
        defer { try? FileManager.default.removeItem(at: root) }
        let invalid: [Any] = ["bad", 42, NSNull(), String(repeating: "a", count: 193), "bad/ref"]
        for value in invalid {
            let info: [AnyHashable: Any] = ["health": ["reminder": "sample", "occurrence_ref": value]]
            let request = try #require(WaterReminderActions.request(category: "HEALTH_WATER",
                                                                     action: WaterReminderActions.drink,
                                                                     info: info, text: nil))
            #expect(request.hasOccurrenceRefKey && request.occurrenceRef == nil)
            do {
                _ = try await WaterReminderActions.execute(
                    request, group: "", api: hub.client, state: state,
                    features: ["modules", "module.health", "quick_actions"], surfaces: surfaces,
                    delivery: WaterReminderDelivery(), transport: { _ in throw URLError(.badURL) })
                Issue.record("A malformed occurrence unexpectedly used a write route")
            } catch {
                #expect((error as? ExtensionQuickError)?.kind == .invalid)
            }
        }
        #expect(hub.sent("POST", path).isEmpty)
    }

    @Test func legacyNotificationWithoutOccurrenceUsesOldRouteEvenWithQuickActions() async throws {
        let hub = FakeHub()
        hub.on("POST", path, json: #"{"toast":"Legacy recorded"}"#)
        let (root, surfaces, state) = try surfaceFixture()
        defer { try? FileManager.default.removeItem(at: root) }
        let request = try #require(WaterReminderActions.request(
            category: "HEALTH_WATER", action: WaterReminderActions.drink,
            info: ["health": ["reminder": "sample-reminder"]], text: nil))

        let toast = try await WaterReminderActions.execute(
            request, group: "", api: hub.client, state: state,
            features: ["modules", "module.health", "quick_actions"], surfaces: surfaces,
            delivery: WaterReminderDelivery(), transport: { _ in throw URLError(.badURL) })

        #expect(toast == "Legacy recorded")
        #expect(hub.sent("POST", path).count == 1)
    }

    @Test func quickFailureNeverFallsBackToLegacyWaterRoute() async throws {
        let hub = FakeHub()
        let (root, surfaces, state) = try surfaceFixture()
        defer { try? FileManager.default.removeItem(at: root) }
        let request = try #require(WaterReminderActions.request(
            category: "HEALTH_WATER", action: WaterReminderActions.drink,
            info: ["health": ["reminder": "sample-reminder",
                              "occurrence_ref": "water-occurrence-123456"]], text: nil))

        do {
            _ = try await WaterReminderActions.execute(
                request, group: "", api: hub.client, state: state,
                features: ["modules", "module.health", "quick_actions"], surfaces: surfaces,
                delivery: WaterReminderDelivery(),
                transport: { urlRequest in
                    let response = HTTPURLResponse(url: urlRequest.url!, statusCode: 403,
                                                   httpVersion: nil, headerFields: nil)!
                    return (Data(#"{"code":"forbidden","error":"no"}"#.utf8), response)
                })
            Issue.record("The quick action unexpectedly succeeded")
        } catch {
            #expect((error as? ExtensionSurfaceHTTPError)?.status == 403)
        }
        #expect(hub.sent("POST", path).isEmpty)
    }

    @Test func runQuickUsesInjectedSurfacesAndStore() async throws {
        let hub = QuickHub(now: Date())
        let (root, surfaces, state) = try surfaceFixture()
        defer { try? FileManager.default.removeItem(at: root) }
        let store = ExtensionQuickActionStore(root: nil)

        let toast = try await WaterReminderActions.runQuick(
            extension: "health", shortcut: "reminder_drink", occurrence: "water-occurrence-123456",
            group: "", state: state, surfaces: surfaces, store: store,
            transport: { request in try await hub.handle(request) })

        #expect(!toast.isEmpty)
        let operationID = try #require(await hub.snapshot().operationIDs.first)
        #expect(store.record(operationID)?.phase == .confirmed)
    }

    @Test func typedQuickAmountsAcceptCommonLocalizedUnitsButNotFractionsOrJunk() {
        #expect(WaterReminderActions.quickAmount("300") == 300)
        #expect(WaterReminderActions.quickAmount(" 300 ml ") == 300)
        #expect(WaterReminderActions.quickAmount("300毫升") == 300)
        #expect(WaterReminderActions.quickAmount("1,000") == 1000)
        #expect(WaterReminderActions.quickAmount("300.5") == nil)
        #expect(WaterReminderActions.quickAmount("lots") == nil)
    }

    @Test func originNeverFallsBackAcrossHubs() {
        #expect(WaterReminderOrigin([:]).group(hubGroups: [:], groups: ["one"]) == "one")
        #expect(WaterReminderOrigin([:]).group(hubGroups: [:], groups: ["one", "two"]) == nil)
        #expect(WaterReminderOrigin(["hub_id": "unknown"]).group(hubGroups: [:], groups: ["one"]) == nil)
        #expect(WaterReminderOrigin(["hub_id": "hub", PushCrypto.groupKey: "two"]).group(hubGroups: ["hub": "one"], groups: ["one", "two"]) == nil)
        #expect(WaterReminderOrigin(["hub_id": "hub"]).group(hubGroups: ["hub": "one"], groups: ["one", "two"]) == "one")
    }
}
