import Foundation
import PersonaWire
import UserNotifications

/// Fixed built-in reminder buttons; the amount remains text so the hub applies its localized input rules.
nonisolated enum WaterReminderActions {
    static let category = "HEALTH_WATER"
    static let drink = "HEALTH_WATER_DRINK"
    static let snooze = "HEALTH_WATER_SNOOZE"
    static let log = "HEALTH_WATER_LOG"

    static var notificationCategory: UNNotificationCategory {
        UNNotificationCategory(identifier: category, actions: [
            UNNotificationAction(identifier: drink, title: String(localized: "Drank a Glass"), options: []),
            UNNotificationAction(identifier: snooze, title: String(localized: "Later"), options: []),
            UNTextInputNotificationAction(identifier: log, title: String(localized: "Log Another Amount"), options: [],
                                          textInputButtonTitle: String(localized: "Log Water"),
                                          textInputPlaceholder: String(localized: "Millilitres, for example 300")),
        ], intentIdentifiers: [], options: [])
    }

    struct Request: Encodable, Sendable, Hashable {
        var reminder: String
        var action: String
        var amount: String?
        var occurrenceRef: String?
        var hasOccurrenceRefKey: Bool

        enum CodingKeys: String, CodingKey { case reminder, action, amount }

        init(reminder: String, action: String, amount: String? = nil, occurrenceRef: String? = nil,
             hasOccurrenceRefKey: Bool? = nil) {
            self.reminder = reminder
            self.action = action
            self.amount = amount
            self.occurrenceRef = occurrenceRef
            self.hasOccurrenceRefKey = hasOccurrenceRefKey ?? (occurrenceRef != nil)
        }
    }

    static func request(category: String, action: String, info: [AnyHashable: Any], text: String?) -> Request? {
        // A restricted extension payload owns its action routing; never let the built-in legacy path consume it first.
        guard info["extension_notification"] == nil, category == self.category,
              let reminder = reminderID(info) else { return nil }
        let occurrence = occurrenceRef(info)
        let health = info["health"] as? [String: Any]
        let hasOccurrenceRefKey = health?.keys.contains("occurrence_ref") == true
        switch action {
        case drink: return Request(reminder: reminder, action: "drink", occurrenceRef: occurrence,
                                   hasOccurrenceRefKey: hasOccurrenceRefKey)
        case snooze: return Request(reminder: reminder, action: "snooze", occurrenceRef: occurrence,
                                    hasOccurrenceRefKey: hasOccurrenceRefKey)
        case log: return Request(reminder: reminder, action: "log", amount: text ?? "", occurrenceRef: occurrence,
                                 hasOccurrenceRefKey: hasOccurrenceRefKey)
        default: return nil
        }
    }

    /// The quick wire takes whole millilitres. Accept the same common unit suffixes as the text prompt, but never
    /// send an unparsed localized string through the typed integer boundary.
    static func quickAmount(_ text: String?) -> Int? {
        guard let text,
              let match = try? NSRegularExpression(pattern: #"^\s*([0-9]+(?:[.,][0-9]+)?)\s*(?:ml|毫升|ミリリットル)?\s*$"#, // i18n-ignore
                                                   options: .caseInsensitive)
                .firstMatch(in: text, range: NSRange(text.startIndex..., in: text)),
              let range = Range(match.range(at: 1), in: text) else { return nil }
        var raw = String(text[range])
        if raw.contains(",") {
            let parts = raw.split(separator: ",")
            if parts.count == 2, parts[1].count == 3 { raw.removeAll { $0 == "," } }
            else { raw = raw.replacingOccurrences(of: ",", with: ".") }
        }
        guard let value = Double(raw), value.rounded() == value, (1.0...3000.0).contains(value) else { return nil }
        return Int(value)
    }

    static func occurrenceRef(_ info: [AnyHashable: Any]) -> String? {
        guard let health = info["health"] as? [String: Any],
              let ref = health["occurrence_ref"] as? String, (8...192).contains(ref.utf8.count),
              ref.allSatisfy({ $0.isLetter || $0.isNumber || "._:-".contains($0) }) else { return nil }
        return ref
    }

    static func reminderID(_ info: [AnyHashable: Any]) -> String? {
        guard let health = info["health"] as? [String: Any],
              let reminder = health["reminder"] as? String, !reminder.isEmpty, reminder.utf8.count <= 128,
              reminder == reminder.trimmingCharacters(in: .whitespacesAndNewlines),
              !reminder.contains(where: { $0 == "\0" || $0 == "\r" || $0 == "\n" }) else { return nil }
        return reminder
    }

    static func run(_ request: Request, group: String) async {
        do {
            let (api, state) = try await Task.detached {
                let api = try HubStore.client(group: group)
                guard let state = ExtensionSurfaceStore.shared.read().groups[group],
                      state.credential.serverConfig == api.config else { throw ExtensionSurfaceCapabilitiesUnknown() }
                return (api, state)
            }.value
            let features = try await ExtensionSurfaceClient(credential: state.credential,
                                                            managerID: api.managerID ?? api.shownManager).features()
            let toast = try await execute(request, group: group, api: api, state: state, features: features)
            if let toast {
                await LogWaterRefresh.run(group: group)
                await show(toast, id: request.reminder)
            }
        } catch {
            let message: String
            if let quick = error as? ExtensionQuickError {
                message = quick.errorDescription ?? error.localizedDescription
            } else if error is ExtensionSurfaceHTTPError {
                message = ExtensionQuickActionClient.error(error, fallback: .unavailable).errorDescription ?? error.localizedDescription
            } else {
                message = (error as? APIError)?.status == 404
                    ? LogWaterFlow.failure(error) : IntentFailure.sentence(for: error)
            }
            await show(message, id: request.reminder)
        }
    }

    static func execute(_ request: Request, group: String, api: APIClient, state: ExtensionSurfaceGroup,
                        features: Set<String>, surfaces: ExtensionSurfaceStore = .shared,
                        store: ExtensionQuickActionStore = .shared,
                        delivery: WaterReminderDelivery = .shared,
                        transport: ExtensionSurfaceClient.Transport? = nil) async throws -> String? {
        guard features.loadsHealth else { throw LogWaterFailure(message: String(localized: "Health is switched off.")) }
        guard request.hasOccurrenceRefKey else {
            // Only the original built-in payload without occurrence_ref uses the legacy write API, even when this
            // Manager also advertises quick actions.
            return try await delivery.send(request, api: api)
        }
        guard let occurrence = request.occurrenceRef else { throw ExtensionQuickError(kind: .invalid) }
        guard features.contains("quick_actions") else { throw ExtensionQuickError(kind: .denied) }
        let shortcut: String
        var input: ExtensionQuickInput?
        switch request.action {
        case "drink": shortcut = "reminder_drink"
        case "snooze": shortcut = "reminder_snooze"
        case "log":
            shortcut = "reminder_log"
            guard let amount = quickAmount(request.amount), (1...3000).contains(amount) else {
                throw ExtensionQuickError(kind: .invalid)
            }
            input = .init(integer: Int64(amount))
        default: throw ExtensionQuickError(kind: .invalid)
        }
        let manager = api.managerID ?? api.shownManager ?? ""
        // There is deliberately no legacy fallback after a quick prepare, execute or receipt failure.
        return try await runQuick(extension: "health", shortcut: shortcut, occurrence: occurrence,
                                  input: input, group: group, state: state, manager: manager,
                                  surfaces: surfaces, store: store, transport: transport)
    }

    /// Generic restricted notification buttons. There is deliberately no page or legacy API fallback after an error.
    static func runQuick(extension extensionID: String, shortcut: String, occurrence: String,
                         input: ExtensionQuickInput? = nil, group: String, state: ExtensionSurfaceGroup,
                         manager: String = "", surfaces: ExtensionSurfaceStore = .shared,
                         store: ExtensionQuickActionStore = .shared,
                         transport: ExtensionSurfaceClient.Transport? = nil) async throws -> String {
        let client = ExtensionQuickActionClient(group: group, state: state, manager: manager,
                                                surfaces: surfaces, store: store, transport: transport)
        let receipt = try await client.perform(extension: extensionID, shortcut: shortcut, input: input,
                                               occurrenceRef: occurrence)
        if extensionID == "health" { await LogWaterRefresh.run(group: group) }
        return receipt.healthConfirmation
    }

    static func show(_ text: String, id: String) async {
        let content = UNMutableNotificationContent()
        content.title = String(localized: "Water")
        content.body = text
        try? await UNUserNotificationCenter.current().add(UNNotificationRequest(identifier: "health-water-result-" + id,
                                                                              content: content, trigger: nil))
    }
}

/// Suppress concurrent/repeated callbacks for recent successful buttons. Failed requests remain retryable with the same id.
actor WaterReminderDelivery {
    static let shared = WaterReminderDelivery()
    private nonisolated struct Key: Hashable { var group: String; var reminder: String; var action: String }
    private var pending: Set<Key> = []
    private var completed: [Key] = []

    func send(_ request: WaterReminderActions.Request, api: APIClient) async throws -> String? {
        let key = Key(group: api.group, reminder: request.reminder, action: request.action)
        guard !pending.contains(key), !completed.contains(key) else { return nil }
        pending.insert(key)
        defer { pending.remove(key) }
        let toast = try await api.waterReminder(request)
        completed.append(key)
        if completed.count > 256 { completed.removeFirst(completed.count - 256) }
        return toast
    }
}

nonisolated extension APIClient {
    func waterReminder(_ request: WaterReminderActions.Request) async throws -> String {
        nonisolated struct Answer: Decodable { var toast: String }
        let data = try await manager(nil).request("POST", "/api/v1/assistant/health/water/reminder",
                                                query: ["space": "health"], body: request)
        return try JSON.decoder.decode(Answer.self, from: data).toast
    }
}

/// Origin is copied on the system callback queue; an unknown source never falls back to the selected hub.
nonisolated struct WaterReminderOrigin: Sendable {
    var hubID: String?
    var sealedGroup: String?
    init(_ info: [AnyHashable: Any]) {
        hubID = info["hub_id"] as? String
        sealedGroup = info[PushCrypto.groupKey] as? String
    }

    func group(hubGroups: [String: String], groups: [String]) -> String? {
        if let hubID {
            guard let group = hubGroups[hubID], groups.contains(group), sealedGroup == nil || sealedGroup == group else { return nil }
            return group
        }
        if let sealedGroup { return groups.contains(sealedGroup) ? sealedGroup : nil }
        return groups.count == 1 ? groups.first : nil
    }

    @MainActor func group(_ model: AppModel) -> String? {
        var mapping: [String: String] = [:]
        if let hubID, let group = model.registry.group(hubID: hubID) { mapping[hubID] = group }
        return group(hubGroups: mapping, groups: model.groupIDs)
    }
}
