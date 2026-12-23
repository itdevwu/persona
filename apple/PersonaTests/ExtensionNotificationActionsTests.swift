import Foundation
import Testing
import UserNotifications
@testable import Persona
import PersonaWire

@MainActor struct ExtensionNotificationActionsTests {
    @Test func aCategoryKeepsTextInputAndDestructiveForegroundOptions() throws {
        let payload = ExtensionNotification(extension: "sample", ui: "home", state: "range=day", actions: [
            .init(id: "reply", title: "回复", input: .init(placeholder: "说点什么")),
            .init(id: "stop", title: "停用", role: "destructive", foreground: true)])
        let category = try #require(ExtensionNotificationActions.category(identifier: "ext.sample.hash", payload: payload))
        #expect(category.actions.count == 2)
        let input = try #require(category.actions.first as? UNTextInputNotificationAction)
        #expect(input.textInputPlaceholder == "说点什么" && input.textInputButtonTitle == "发送")
        #expect(category.actions[1].options.contains(.destructive))
        #expect(category.actions[1].options.contains(.foreground) && category.actions[1].options.contains(.authenticationRequired))
        #expect(ExtensionNotificationActions.category(identifier: "INTERACTION_PERMISSION", payload: payload) == nil)
    }

    @Test func invalidCategoriesAndReservedSystemActionIDsAreRejected() {
        let repeated = ExtensionNotification(extension: "sample", actions: [.init(id: "same", title: "一"), .init(id: "same", title: "二")])
        #expect(ExtensionNotificationActions.category(identifier: "ext.sample.hash", payload: repeated) == nil)
        let reserved = ExtensionNotification(extension: "sample", actions: [.init(id: UNNotificationDefaultActionIdentifier, title: "执行")])
        #expect(ExtensionNotificationActions.category(identifier: "ext.sample.hash", payload: reserved) == nil)
        let unknown = ExtensionNotification(extension: "sample", actions: [.init(id: "run", title: "执行", role: "unknown")])
        #expect(ExtensionNotificationActions.category(identifier: "ext.sample.hash", payload: unknown) == nil)
    }

    @Test func malformedExecutionFlagsAreNotDecodedAsBackgroundButtons() {
        let malformed: [AnyHashable: Any] = ["extension_notification": ["extension": "sample", "ui": "home", "actions": [
            ["id": "run", "title": "执行", "foreground": "true"]]]]
        #expect(ExtensionNotificationActions.payload(malformed) == nil)
    }

    @Test func registrationAndAppStartupPreserveExistingCategories() async throws {
        let center = UNUserNotificationCenter.current()
        let identifier = "ext.sample." + UUID().uuidString
        let content = UNMutableNotificationContent()
        content.categoryIdentifier = identifier
        content.userInfo = ["extension_notification": ["extension": "sample", "ui": "home", "actions": [["id": "reply", "title": "回复"]]]]
        nonisolated(unsafe) let ready = content.copy() as! UNNotificationContent
        await ExtensionNotificationActions.register(content: ready)
        await ExtensionNotificationActions.preserveAndRegister { NotificationActions.categories }
        let categories = await center.notificationCategories()
        #expect(categories.contains { $0.identifier == identifier && $0.actions.first?.identifier == "reply" })
        #expect(NotificationActions.categories.allSatisfy { item in categories.contains { $0.identifier == item.identifier } })
    }

    @Test func quickOnlyButtonsAreValidWithoutUIButOtherUIlessButtonsRemainRejected() throws {
        let quick: [String: Any] = ["shortcut": "reminder_drink", "occurrence_ref": "water-occurrence-123456"]
        let info: [AnyHashable: Any] = ["extension_notification": [
            "extension": "health",
            "actions": [["id": "drink", "title": "Drink", "quick": quick]]
        ]]
        let payload = try #require(ExtensionNotificationActions.payload(info))
        let category = try #require(ExtensionNotificationActions.category(identifier: "ext.health.hash", payload: payload))
        #expect(category.actions.first is UNNotificationAction)
        #expect(!(category.actions.first is UNTextInputNotificationAction))
        let event = try #require(ExtensionNotificationEvent(id: "notice", info: info, category: "ext.health.hash",
                                                            actionID: "drink", text: nil))
        #expect(event.valid && event.action?.quick?.shortcut == "reminder_drink")

        let traditional: [AnyHashable: Any] = ["extension_notification": [
            "extension": "sample", "actions": [["id": "run", "title": "Run"]]]]
        let oldEvent = ExtensionNotificationEvent(id: "old", info: traditional, category: "ext.sample.hash",
                                                   actionID: "run", text: nil)
        #expect(oldEvent?.valid == false)

        var mixed = info
        mixed["extension_notification"] = ["extension": "health", "ui": "home", "actions": [
            ["id": "drink", "title": "Drink", "quick": quick],
            ["id": "open", "title": "Open"]]]
        #expect(ExtensionNotificationActions.payload(mixed) == nil)

        var legacyInput = info
        legacyInput["extension_notification"] = ["extension": "health", "actions": [
            ["id": "drink", "title": "Drink", "quick": quick, "input": ["placeholder": "Amount"]]]]
        #expect(ExtensionNotificationActions.payload(legacyInput) == nil)

        var badOccurrence = info
        badOccurrence["extension_notification"] = ["extension": "health", "actions": [
            ["id": "drink", "title": "Drink", "quick": ["shortcut": "reminder_drink", "occurrence_ref": "bad"]]]]
        #expect(ExtensionNotificationActions.payload(badOccurrence) == nil)
    }

    @Test func quickShortcutIDsMatchTheManifestGrammar() {
        func payload(_ shortcut: String) -> ExtensionNotification? {
            ExtensionNotificationActions.payload(["extension_notification": [
                "extension": "health",
                "actions": [["id": "drink", "title": "Drink",
                             "quick": ["shortcut": shortcut,
                                       "occurrence_ref": "water-occurrence-123456"]]]
            ]])
        }

        for valid in ["reminder_drink", "1drink", "9", "1-2_3", String(repeating: "a", count: 32)] {
            #expect(payload(valid) != nil)
        }
        for invalid in ["", "-drink", "_drink", "Drink", "1 drink", "drink!", "é-drink",
                        String(repeating: "a", count: 33)] {
            #expect(payload(invalid) == nil)
        }
    }

    @Test func payloadDoesNotAllowPathSegmentsToEscapeTheirExtension() {
        #expect(ExtensionNotificationActions.payload(["extension_notification": ["extension": "sample", "ui": "home"]])?.ui == "home")
        #expect(ExtensionNotificationActions.payload(["extension_notification": ["extension": "../../admin", "ui": "home"]]) == nil)
        #expect(ExtensionNotificationActions.payload(["extension_notification": ["extension": "sample", "ui": "../settings"]]) == nil)
    }
}
