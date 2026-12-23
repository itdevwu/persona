import Foundation
import Testing
@testable import Persona

/// An .html preview's read of the files beside the page: one cancelled meanwhile (a switch turned while it ran) gives
/// nothing to show, so it cannot replace the newer read that finishes before it.
struct HTMLFileReadInTests {
    /// Holds each read until it is let go, and says when one is waiting.
    private actor Gate {
        private var held: [CheckedContinuation<Void, Never>] = []
        private var waiters: [CheckedContinuation<Void, Never>] = []
        func hold() async {
            await withCheckedContinuation { held.append($0); waiters.forEach { $0.resume() }; waiters = [] }
        }
        func untilHeld() async {
            if !held.isEmpty { return }
            await withCheckedContinuation { waiters.append($0) }
        }
        func release() {
            held.forEach { $0.resume() }
            held = []
        }
    }

    private let page = #"<img src="rain.png">"#

    @Test func aCancelledReadGivesNothingToShow() async {
        let gate = Gate()
        let read = Task { await HTMLFileView.readIn(page, dir: "/w", scope: nil) { _ in await gate.hold(); return Data([1, 2, 3]) } }
        await gate.untilHeld()
        read.cancel()
        await gate.release()
        #expect(await read.value == nil)
    }

    @Test func aReadThatRunsToTheEndIsShown() async {
        let result = await HTMLFileView.readIn(page, dir: "/w", scope: nil) { _ in Data([1, 2, 3]) }
        #expect(result?.loaded == 1)
        #expect(result?.html.contains("data:image/png;base64,AQID") == true)
    }
}
