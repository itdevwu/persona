import Foundation
import UserNotifications

/// What the activity's buttons do (FleetIntents.swift), in the app process: resolve through the hub, take the request
/// off the activity at once, and say so in a notification when it did not work (nobody is looking at the app).
nonisolated enum FleetActions {
    enum Action { case allow, deny, approvePlan }

    static func resolution(_ action: Action) -> Resolution {
        switch action {
        case .allow: NotificationActions.resolution(action: NotificationActions.allow)!
        case .deny: NotificationActions.resolution(action: NotificationActions.deny)!
        case .approvePlan: NotificationActions.resolution(action: NotificationActions.approvePlan)!
        }
    }

    /// The notification button an action stands for: they answer and fail with the same words.
    static func button(_ action: Action) -> String {
        switch action {
        case .allow: NotificationActions.allow
        case .deny: NotificationActions.deny
        case .approvePlan: NotificationActions.approvePlan
        }
    }

    /// What a list of cards says about the occurrence a button shows.
    enum Verdict: Equatable {
        case answerable
        /// Its task's supervisor holds it (`Interaction.supervisorHeld`).
        case held
        /// Allow on a card with something to fill in or choose first (`Interaction.requiresInput`).
        case needsInput
        /// No such occurrence in that group: not loaded, or settled when the list is the hub's own answer.
        case absent
    }

    /// Stricter than the notification buttons' `NotificationActions.answerable`, which leaves an unknown card to the hub:
    /// here it is `absent`, and only a card of `group` counts (two hubs may use one id).
    static func verdict(_ action: Action, _ id: String, group: String, occurrence: String?,
                        among cards: some Sequence<Interaction>) -> Verdict {
        guard let card = cards.first(where: { $0.id == id && $0.group == group }),
              occurrence == nil || card.createdAtWire == occurrence else { return .absent }
        if NotificationActions.answerable(id, occurrence: occurrence, action: button(action), among: [card]) { return .answerable }
        return card.answerableHere ? .needsInput : .held
    }

    /// A card its task's supervisor still holds; the words the card itself shows.
    struct SupervisorHolds: LocalizedError, Equatable {
        var errorDescription: String? { String(localized: "The Supervisor Is Handling This Request [Supervisor Held]") }
    }

    /// The hub a request came from, as one button press uses it.
    struct Hub: Sendable {
        var cards: @Sendable () async throws -> [Interaction]
        var resolve: @Sendable (Resolution) async throws -> Void
    }

    /// Sends an answer only for a card known to wait for the user. A loaded card that does is answered at once. One
    /// `loaded` lacks, or shows as held or as another occurrence, is read from its hub first: the button often runs in an
    /// app just launched in the background, whose cards are none yet or the last run's. `reach` finds the way to that
    /// hub once for both requests. Throws when the hub cannot say, and a 410, as the hub's own, when the card is gone.
    static func settle(_ action: Action, _ id: String, group: String, occurrence: String?, loaded: [Interaction],
                       reach: (@escaping @Sendable (Hub) async throws -> Void) async throws -> Void) async throws {
        let known = verdict(action, id, group: group, occurrence: occurrence, among: loaded)
        if known == .needsInput { throw OutboundSenderError.needsInAppConfirmation }
        try await reach { hub in
            if known != .answerable {
                switch verdict(action, id, group: group, occurrence: occurrence, among: try await hub.cards()) {
                case .answerable: break
                case .held: throw SupervisorHolds()
                case .needsInput: throw OutboundSenderError.needsInAppConfirmation
                case .absent: throw APIError(status: 410, message: "interaction no longer pending")
                }
            }
            try await hub.resolve(resolution(action))
        }
    }

    /// `interactionID` as the activity has it: "group|id" for another group's request (FleetMerge), the hub's id alone
    /// for the default group's or one the hub pushed (the hub the activity's token went to: the first group).
    static func run(_ action: Action, _ interactionID: String, occurrence: String? = nil) async {
        do {
            let (named, id) = FleetMerge.split(interactionID)
            let client = try HubStore.client(group: named)
            // A group no longer paired falls back to the first one, whose cards are not this request's.
            if let named, client.group != named { throw HubStore.NotPaired() }
            let loaded = await MainActor.run { AppModel.shared.pendingInteractions }
            try await settle(action, id, group: client.group, occurrence: occurrence, loaded: loaded) { work in
                try await AppModel.shared.outside(client) { api in
                    try await work(Hub(cards: { try await api.interactions() },
                                       resolve: { try await api.resolve(id, $0, occurrence: occurrence) }))
                }
            }
            await LiveActivityController.shared.resolvedLocally(interactionID, occurrence: occurrence)
        } catch {
            if (error as? APIError)?.status == 410 { // already settled elsewhere: just drop that occurrence from the activity
                await LiveActivityController.shared.resolvedLocally(interactionID, occurrence: occurrence)
            }
            await NotificationActions.reportFailure(id: interactionID, title: NotificationActions.failureTitle(action: button(action)), error: error)
        }
    }
}
