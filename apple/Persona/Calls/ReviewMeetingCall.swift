#if os(iOS)
import PersonaModuleAPI
import SwiftUI

/// A weekly review meeting's call (#19127, docs/assistant/weekly-review.md "The call") as the weekly-review module runs
/// it, through the registry (`ModuleSlot.capabilities`): once answered, Persona walks the review a page at a time with
/// the call's voice (`UrgentCallSession`), and the call's page shows the page it is on. Nil when that module is not
/// active: a review cannot fall back to an ordinary urgent call without its grant.
@MainActor protocol ReviewMeetingCall: AnyObject {
    /// Walks review `review` (`2026-W49`) on answered call `call` until the owner stops it, the pages end or the call
    /// does. False when the review could not be read: the call then talks as an urgent one.
    func walk(_ review: String, on call: UrgentCallSession) async -> Bool
    /// The page of `call` while it walks a review, in the urgent call page's place; nil while it has no review to show.
    func page(_ call: UrgentCallSession) -> AnyView?
}

extension AppModel {
    /// The review meeting's call when the weekly-review module is active.
    func reviewMeetingCall(in group: String) -> (any ReviewMeetingCall)? {
        guard let hub, hub.group == group, !hub.isDemo,
              Modules.registry.hub == HubModules(hello: hub.currentFeatures) else { return nil }
        return Modules.registry.capability((any ReviewMeetingCall).self)
    }
}
#endif
