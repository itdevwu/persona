import Foundation
import PersonaWire
import Synchronization
import Testing
@testable import Persona

/// The Live Activity's buttons answer only a card known to wait for the user (#38710): one its task's supervisor holds
/// goes nowhere, whatever the button, and one the app has not loaded is read from its own hub first. Made-up values.
@MainActor
struct FleetButtonCheckTests {
    nonisolated static let actions: [FleetActions.Action] = [.allow, .deny, .approvePlan]
    nonisolated static let drawn = "2026-11-10T08:00:00.000000001Z"

    private func card(_ action: FleetActions.Action, held: Bool = false, group: String = "", created: String = drawn,
                      extra: String = "") throws -> Interaction {
        let body = action == .approvePlan ? ##""kind":"plan","plan":"# Plan""## : #""kind":"permission","tool_name":"Bash","summary":"rmdir build""#
        var ix = try JSON.decoder.decode(Interaction.self, from: Data(
            #"{"id":"ix","machine_id":"studio","session_id":"s","created_at":"\#(created)","delegating":\#(held),\#(body)\#(extra)}"#.utf8))
        ix.group = group
        return ix
    }

    /// A hub that lists `cards` (nil: out of reach) and what was asked of it.
    private final class FakeHub: Sendable {
        let reads = Mutex(0)
        let answers = Mutex<[Resolution]>([])
        let cards: [Interaction]?
        init(_ cards: [Interaction]?) { self.cards = cards }

        var hub: FleetActions.Hub {
            FleetActions.Hub(cards: {
                self.reads.withLock { $0 += 1 }
                guard let cards = self.cards else { throw URLError(.timedOut) }
                return cards
            }, resolve: { r in self.answers.withLock { $0.append(r) } })
        }
        var readCount: Int { reads.withLock { $0 } }
        var answered: [Resolution] { answers.withLock { $0 } }
    }

    private func press(_ action: FleetActions.Action, group: String = "", occurrence: String? = drawn,
                       loaded: [Interaction], _ fake: FakeHub) async throws {
        let hub = fake.hub
        try await FleetActions.settle(action, "ix", group: group, occurrence: occurrence, loaded: loaded) { try await $0(hub) }
    }

    @Test(arguments: actions) func aHeldCardIsNotAnswered(_ action: FleetActions.Action) async throws {
        let held = try card(action, held: true), hub = FakeHub([held])
        await #expect(throws: FleetActions.SupervisorHolds()) { try await press(action, loaded: [held], hub) }
        #expect(hub.answered.isEmpty)
    }

    @Test(arguments: actions) func aLoadedCardOfTheUsersIsAnsweredWithoutAnotherRead(_ action: FleetActions.Action) async throws {
        let hub = FakeHub(nil)
        try await press(action, loaded: [card(action)], hub)
        #expect(hub.answered == [FleetActions.resolution(action)])
        #expect(hub.readCount == 0)
    }

    /// The app's cards are the last run's until its socket is back: the supervisor passed this one up meanwhile.
    @Test(arguments: actions) func aCardPassedUpSinceTheAppLastLookedIsAnswered(_ action: FleetActions.Action) async throws {
        let hub = FakeHub([try card(action)])
        try await press(action, loaded: [card(action, held: true)], hub)
        #expect(hub.answered == [FleetActions.resolution(action)])
        #expect(hub.readCount == 1)
    }

    @Test(arguments: actions) func aCardNotLoadedIsReadFirst(_ action: FleetActions.Action) async throws {
        let open = FakeHub([try card(action)])
        try await press(action, loaded: [], open)
        #expect(open.answered == [FleetActions.resolution(action)])
        #expect(open.readCount == 1)

        let held = FakeHub([try card(action, held: true)])
        await #expect(throws: FleetActions.SupervisorHolds()) { try await press(action, loaded: [], held) }
        #expect(held.answered.isEmpty)
    }

    @Test(arguments: actions) func aCardThatCannotBeCheckedIsNotAnswered(_ action: FleetActions.Action) async throws {
        for loaded in [[], [try card(action, held: true)]] {
            let hub = FakeHub(nil)
            await #expect(throws: URLError.self) { try await press(action, loaded: loaded, hub) }
            #expect(hub.answered.isEmpty)
        }
    }

    /// Settled elsewhere: the hub's own 410, so `run` takes that occurrence off the activity.
    @Test(arguments: actions) func aCardTheHubNoLongerListsIsGone(_ action: FleetActions.Action) async throws {
        let hub = FakeHub([])
        let error = await #expect(throws: APIError.self) { try await press(action, loaded: [], hub) }
        #expect(error?.status == 410)
        #expect(hub.answered.isEmpty)
    }

    @Test(arguments: actions) func aSameIDReplacementIsNotAnswered(_ action: FleetActions.Action) async throws {
        let replacement = try card(action, created: "2026-11-10T08:01:00Z")
        for loaded in [[], [replacement]] {
            let hub = FakeHub([replacement])
            let error = await #expect(throws: APIError.self) { try await press(action, loaded: loaded, hub) }
            #expect(error?.status == 410)
            #expect(hub.answered.isEmpty)
        }
        // A hub that sends no occurrence with the activity: by id alone, as before.
        let hub = FakeHub(nil)
        try await press(action, occurrence: nil, loaded: [replacement], hub)
        #expect(hub.answered.count == 1)
    }

    @Test(arguments: actions) func anotherGroupsCardWithTheSameIDDecidesNothing(_ action: FleetActions.Action) async throws {
        // Another group's open card does not vouch for this group's held one.
        let held = FakeHub([try card(action, held: true, group: "work")])
        await #expect(throws: FleetActions.SupervisorHolds()) {
            try await press(action, group: "work", loaded: [card(action)], held)
        }
        #expect(held.answered.isEmpty)
        // Nor does another group's held card stop this group's open one.
        let open = FakeHub(nil)
        try await press(action, group: "work", loaded: [card(action, held: true), card(action, group: "work")], open)
        #expect(open.answered.count == 1)
    }

    /// Only Allow needs what a card asks for filled in first; Deny goes through.
    @Test func aCardWithFieldsStopsOnlyAllow() async throws {
        let form = try card(.allow, extra: #","fields":[{"key":"password","label":"Password","secret":true}]"#)
        try #require(form.requiresInput)
        for loaded in [[form], []] {
            let allow = FakeHub([form])
            await #expect(throws: OutboundSenderError.needsInAppConfirmation) { try await press(.allow, loaded: loaded, allow) }
            #expect(allow.answered.isEmpty)
            let deny = FakeHub([form])
            try await press(.deny, loaded: loaded, deny)
            #expect(deny.answered == [FleetActions.resolution(.deny)])
        }
    }
}
