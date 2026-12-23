import Foundation
import Observation
import PersonaWire
import SwiftUI

/// A review's page asked for by a push (`persona://app/reviews/<id>`, #19126; `PushLink`): Settings › Weekly Review
/// opens and presents the review once it is on screen (`WeeklyReviewSettingsView`).
@MainActor @Observable
final class WeeklyReviewLinks {
    static let shared = WeeklyReviewLinks()

    /// The review asked for and not presented yet.
    private(set) var pending: WeeklyReviewID?
    private var source: String?
    @ObservationIgnored private(set) var lookup: Task<Void, Never>?

    /// A delayed presentation must never follow a switch to another hub.
    func consume(_ id: WeeklyReviewID, group: String?) -> Bool {
        guard id == pending else { return false }
        pending = nil
        return source == group
    }

    /// The review a URL names (`persona://app/reviews/2026-W49`), or nil.
    nonisolated static func review(_ url: URL) -> WeeklyReviewID? {
        guard url.scheme == "persona", url.host == "app" else { return nil }
        let parts = url.path.split(separator: "/")
        guard parts.count == 2, parts[0] == "reviews", parts[1].wholeMatch(of: /[0-9]{4}-W[0-9]{2}/) != nil else { return nil }
        return WeeklyReviewID(String(parts[1]))
    }

    /// Claims a review's URL: Settings › Weekly Review opens and presents it. False for any other URL.
    func open(_ url: URL, in model: AppModel = .shared) -> Bool {
        guard let id = Self.review(url), let hub = model.hub, !hub.isDemo else { return false }
        lookup?.cancel()
        if !WeeklyReviewModule.isActive(in: model) {
            // Claim only the history route. A stale push must not surface an empty Settings page.
            lookup = Task {
                guard let review = try? await hub.api.weeklyReview(id), review.id == id, review.state == .ready,
                      !Task.isCancelled, model.hub === hub else { return }
                present(id, group: hub.group, in: model)
            }
        } else {
            present(id, group: hub.group, in: model)
        }
        return true
    }

    private func present(_ id: WeeklyReviewID, group: String, in model: AppModel) {
        source = group
        pending = id
        model.settingsPath = NavigationPath([SettingsPage.module(WeeklyReviewModule.page)])
        model.showSettings()
    }
}
