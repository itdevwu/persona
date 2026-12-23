#if !WIDGET_EXTENSION
import AppIntents
import Foundation
import WidgetKit
import PersonaWire

/// A background action shared by the phone, the wrist and Vision Pro; it uses this device's App Group credential.
struct LogWaterIntent: AppIntent {
    nonisolated static let title: LocalizedStringResource = "Log Water"
    nonisolated static let description = IntentDescription("Log water in Persona. Leave the amount empty to record one glass.")
    nonisolated static var openAppWhenRun: Bool { false }
    @available(iOS 26.0, watchOS 26.0, visionOS 26.0, *)
    nonisolated static var supportedModes: IntentModes { .background }

    @Parameter(title: "Amount (ml)") var amount: Int?
    nonisolated init() {}
    nonisolated init(amount: Int?) { self.amount = amount }
    nonisolated static var parameterSummary: some ParameterSummary {
        Summary("Log water") { \.$amount }
    }

    nonisolated func perform() async throws -> some IntentResult & ReturnsValue<String> & ProvidesDialog {
        // Reading the shared file and the selected-group default never blocks the app's main actor (P1/P2).
        let (api, state) = try await Task.detached {
            let snapshot = ExtensionSurfaceStore.shared.read()
            let api = try LogWaterFlow.client(snapshot: snapshot,
                                    selectedGroup: UserDefaults.standard.string(forKey: "hub.group"))
            guard let state = snapshot.groups[api.group] else { throw ExtensionSurfaceCapabilitiesUnknown() }
            return (api, state)
        }.value
        let features = try await ExtensionSurfaceClient(credential: state.credential, clientMetadata: .init(surface: .intent)).features()
        let quick = features.contains("quick_actions")
            ? ExtensionQuickActionClient(group: api.group, state: state, manager: api.managerID ?? api.shownManager ?? "")
            : nil
        let text = try await LogWaterFlow.log(api, amount: amount, features: features, quick: quick)
        await LogWaterRefresh.run(group: api.group)
        return .result(value: text, dialog: IntentDialog("\(text)"))
    }
}

nonisolated enum LogWaterFlow {
    static func client(snapshot: ExtensionSurfaceSnapshot, selectedGroup: String?) throws -> APIClient {
        let group: String
        if let selectedGroup { group = selectedGroup }
        else if snapshot.groups[""] != nil { group = "" }
        else if snapshot.groups.count == 1, let only = snapshot.groups.keys.first { group = only }
        else { throw LogWaterFailure(message: String(localized: "Open Persona to select and sync a hub before logging water.")) }
        guard let credential = snapshot.groups[group]?.credential else {
            throw LogWaterFailure(message: String(localized: "Open Persona to select and sync a hub before logging water."))
        }
        var api = APIClient(config: credential.serverConfig, group: group)
        api.clientMetadata = RequestClientMetadata(surface: .intent)
        return api
    }

    static let quickExtension = "health"
    static let quickToday = "water_today"
    static let quickDrink = "water_drink"
    static let quickAmount = "water_amount"

    static func log(_ api: APIClient, amount: Int?, features: Set<String>,
                    quick: ExtensionQuickActionClient? = nil, operationID: String? = nil,
                    now: Date = .now) async throws -> String {
        guard features.loadsHealth else { throw LogWaterFailure(message: String(localized: "Health is switched off.")) }
        if let amount, !(1...3000).contains(amount) {
            throw LogWaterFailure(message: String(localized: "Enter an amount from 1 to 3000 ml."))
        }
        do {
            // Only an explicitly negotiated legacy manager takes the old write path. Every runtime failure stays here.
            if features.contains("quick_actions") {
                guard let quick else { throw ExtensionQuickError(kind: .unavailable) }
                return try await logQuick(amount, api: api, client: quick, operationID: operationID, now: now)
            }
            return try await logLegacy(api, amount: amount)
        } catch { throw LogWaterFailure(message: failure(error)) }
    }

    private static func logLegacy(_ api: APIClient, amount: Int?) async throws -> String {
        // Read the goal before writing: a failed progress read must never turn a successful write into a retry.
        let before = try await api.healthIntake()
        guard before.contains(.water) else {
            throw LogWaterFailure(message: String(localized: "First add Water in Health"))
        }
        let change = try await api.recordHealthIntake(.init(kind: .water, amount: amount.map(Double.init)))
        guard let entry = change.entry else { throw LogWaterFailure(message: String(localized: "The hub returned no water record.")) }
        let logged = Int(entry.amount), today = Int(change.today.water), goal = before.water.goal
        return String(localized: "Logged \(logged) ml, today \(today) / \(goal) ml")
    }

    private static func logQuick(_ amount: Int?, api: APIClient, client: ExtensionQuickActionClient,
                                 operationID: String?, now: Date) async throws -> String {
        // The quick snapshot intentionally carries progress/options, not the enabled Health item list.
        let items = try await api.healthIntake()
        guard items.contains(.water) else {
            throw LogWaterFailure(message: String(localized: "First add Water in Health"))
        }
        let before = try await client.snapshot(extension: quickExtension, shortcut: quickToday)
        let beforeWater = waterMetric(before, id: "water_today")
        let goal = beforeWater?.goal
        let option = before.options.first { $0.id == "cup" }
        if amount == nil, option == nil { throw ExtensionQuickError(kind: .denied) }
        let input: ExtensionQuickInput
        let shortcut: String
        if let amount {
            shortcut = quickAmount
            input = .init(integer: Int64(amount))
        } else {
            shortcut = quickDrink
            input = .init(optionId: option!.id)
        }
        let receipt = try await client.perform(extension: quickExtension, shortcut: shortcut, input: input,
                                               operationID: operationID, now: now)
        guard receipt.status == ExtensionQuickReceiptStatus.committed else { return receipt.healthConfirmation }
        // Never infer the original cup amount from today's possibly changed option label.
        let logged = amount
        // Progress reconciliation is read-only and never changes the confirmed write or triggers another operation.
        let after = try? await client.snapshot(extension: quickExtension, shortcut: quickToday)
        if let after, let afterWater = waterMetric(after, id: "water_today"),
           let goal = afterWater.goal ?? goal {
            let today = afterWater.value
            if let logged {
                return String(localized: "Logged \(logged) ml, today \(Int(today)) / \(Int(goal)) ml")
            }
            return String(localized: "Logged a glass, today \(Int(today)) / \(Int(goal)) ml")
        }
        if let logged { return String(localized: "Logged \(logged) ml") }
        return receipt.healthConfirmation
    }

    private static func waterMetric(_ snapshot: ExtensionQuickSnapshot, id: String) -> (value: Double, goal: Double?)? {
        guard let metric = snapshot.metrics.first(where: { $0.id == id }) else { return nil }
        let divisor = pow(10.0, Double(metric.scale))
        guard divisor > 0 else { return nil }
        let value = Double(metric.value) / divisor
        let goal = metric.goal.map { Double($0) / divisor }
        return (value, goal)
    }

    static func failure(_ error: Error) -> String {
        if let quick = error as? ExtensionQuickError { return quick.errorDescription ?? error.localizedDescription }
        if error is ExtensionSurfaceHTTPError {
            return ExtensionQuickActionClient.error(error, fallback: .unavailable).errorDescription ?? error.localizedDescription
        }
        if let api = error as? APIError, [403, 404].contains(api.status) {
            return String(localized: "This hub doesn't support logging water yet. Update the hub first.")
        }
        if let api = error as? APIError, api.status == 401 {
            return String(localized: "The pairing has expired. Open Persona to pair again.")
        }
        return error.localizedDescription
    }
}

nonisolated struct LogWaterFailure: LocalizedError {
    var message: String
    var errorDescription: String? { message }
}

/// The containing app installs its snapshot writer; Shortcuts and the watch still reload their widget timelines.
@MainActor enum LogWaterRefresh {
    static var writeSnapshot: (@MainActor @Sendable (String) async -> Void)?
    static func run(group: String) async {
        await writeSnapshot?(group)
        WidgetCenter.shared.reloadAllTimelines()
    }
}
#endif
