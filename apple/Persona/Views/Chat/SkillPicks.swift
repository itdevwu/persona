import Foundation
import Observation

// The skills a chat can use, picked from its "/" and @ lists (#6171), as the web picks them
// (`web/src/views/chat/useSkillCatalog.ts`, `web/src/lib/composer-commands.ts`, `web/src/lib/skill-mentions.ts`):
// the catalog is read when a list opens, never per keystroke; a pick puts a removable skill over the box, which the
// message carries as `<persona-context kind="skill" title="…" url="" ref="…">` before its words, the same reference the
// web sends and the hub checks again on send (docs/assistant/assistant.md "Explicit skill mentions").

/// Where a chat's skills come from: the execution environment the hub resolves them in. Two that are equal read the
/// same catalog; a change (another conversation, another launcher picked on the new conversation page) reads another.
nonisolated struct SkillSource: Hashable, Sendable {
    enum Route: Hashable, Sendable {
        /// An ordinary Agent's session: `GET /api/v1/sessions/{mid}/{sid}/skills`.
        case session(SessionKey)
        /// Persona's conversation (`session` set) or a new one: `GET /api/v1/assistant/skills`, on `launcher` when one
        /// is picked (nil: the one the hub would start or send with).
        case assistant(machine: MachineRef, session: String?, launcher: String?)
    }

    var route: Route
    /// The manager the request names (`X-Persona-Manager`); nil: the default one.
    var manager: String?

    var group: String {
        switch route {
        case .session(let key): key.group
        case .assistant(let machine, _, _): machine.group
        }
    }
}

nonisolated extension APIClient {
    /// The catalog `source` names, routed to its manager.
    func skillCatalog(_ source: SkillSource) async throws -> CLISkillCatalog {
        let client = manager(source.manager)
        switch source.route {
        case .session(let key):
            return try await client.getDecodedOffMain("/api/v1/sessions/\(Self.skillPathPart(key.machineID))/\(Self.skillPathPart(key.sessionID))/skills")
        case .assistant(let machine, let session, let launcher):
            var query = ["machine_id": machine.id]
            if let session, !session.isEmpty { query["session_id"] = session }
            if let launcher, !launcher.isEmpty { query["launcher"] = launcher }
            return try await client.getDecodedOffMain("/api/v1/assistant/skills", query: query)
        }
    }

    private static func skillPathPart(_ s: String) -> String {
        s.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed.subtracting(CharacterSet(charactersIn: "/"))) ?? s
    }
}

/// One hub group's last good catalogs, in memory only: a later opening lists them at once while it reads again. Held by
/// the group's `HubLink`, so removing the group drops them; a few environments at most, the oldest going first.
@MainActor
final class SkillCatalogCache {
    private var entries: [(source: SkillSource, skills: [CLISkill], complete: Bool)] = []
    static let capacity = 6

    func skills(for source: SkillSource) -> [CLISkill]? {
        entries.first { $0.source == source }?.skills
    }

    /// Whether the catalog read for `source` said it lists everything (`complete`); nil when none is kept.
    func complete(for source: SkillSource) -> Bool? {
        entries.first { $0.source == source }?.complete
    }

    func put(_ skills: [CLISkill], complete: Bool, for source: SkillSource) {
        entries.removeAll { $0.source == source }
        entries.append((source, skills, complete))
        if entries.count > Self.capacity { entries.removeFirst(entries.count - Self.capacity) }
    }

    func drop(_ source: SkillSource) {
        entries.removeAll { $0.source == source }
    }
}

/// A composer's skills while its "/" or @ list is open: what the last read gave, and whether one is under way. Its
/// ranking is kept for the word typed, so the body asking again for the same word costs nothing.
@MainActor @Observable
final class SkillPicks {
    enum Phase: Equatable, Sendable {
        /// No read yet for the current source: as good as `loading`.
        case idle
        case loading
        /// The catalog read; `skills` may be empty.
        case ready
        /// The hub answered that this chat has none to offer: an older hub or computer, a runtime without a catalog,
        /// a guest conversation. Said as "no skills", never as an error.
        case unavailable
        /// The read did not get through (the computer is offline, a timeout) and nothing was read before.
        case failed
    }

    private(set) var phase: Phase = .idle
    private(set) var skills: [CLISkill] = []
    /// The read said it lists every skill there is (`catalog.complete`). Claude's and Antigravity's catalogs list only
    /// the local skill folders and say false: an empty one then means none were found, not that there are none.
    private(set) var complete = true
    /// Bumped whenever `skills` changes, for lists that rank them again.
    private(set) var revision = 0
    @ObservationIgnored private var source: SkillSource?
    @ObservationIgnored private var memo: (query: String, revision: Int, ranked: [CLISkill])?

    /// Reads `source`'s catalog: a cached one shows at once, the answer replaces it. An answer for a source that is no
    /// longer this composer's, or one that comes after the list closed, changes nothing.
    func load(_ source: SkillSource?, api: APIClient?, cache: SkillCatalogCache?) async {
        guard let source else { return }
        if self.source != source {
            self.source = source
            if let cached = cache?.skills(for: source) {
                set(cached, phase: .ready, complete: cache?.complete(for: source) ?? true)
            } else {
                set([], phase: .loading)
            }
        } else if phase != .ready {
            phase = .loading
        }
        guard let api else {
            if phase != .ready { phase = .failed }
            return
        }
        do {
            let catalog = try await api.skillCatalog(source)
            guard !Task.isCancelled, self.source == source else { return }
            guard catalog.version == 1 else {
                cache?.drop(source)
                set([], phase: .unavailable)
                return
            }
            cache?.put(catalog.skills, complete: catalog.complete, for: source)
            set(catalog.skills, phase: .ready, complete: catalog.complete)
        } catch {
            guard !Task.isCancelled, self.source == source, !error.isCancellation else { return }
            if Self.isTransient(error) {
                // A catalog read before stays listed: the hub checks a pick again when the message goes.
                if phase != .ready { phase = .failed }
            } else {
                cache?.drop(source)
                set([], phase: .unavailable)
            }
        }
    }

    /// The skills for the word after "/" or "@" (without it), in the web's order (`rankSkills`).
    func ranked(_ query: String) -> [CLISkill] {
        if let memo, memo.query == query, memo.revision == revision { return memo.ranked }
        let ranked = Self.rankSkills(skills, query: query)
        memo = (query, revision, ranked)
        return ranked
    }

    private func set(_ skills: [CLISkill], phase: Phase, complete: Bool = true) {
        if self.skills != skills {
            self.skills = skills
            revision += 1
        }
        if self.phase != phase { self.phase = phase }
        if self.complete != complete { self.complete = complete }
    }

    /// A failure that says nothing about the chat's skills: no answer from the hub, or the hub could not reach the
    /// computer in time. Any other answer means there are none to offer here (`apierr.Call`: an offline or reconnecting
    /// computer is 503, a transport failure on the way 502 / 504 with its code; a runtime without a catalog answers
    /// 502 / 409 with none of these codes).
    nonisolated static func isTransient(_ error: Error) -> Bool {
        if error is URLError { return true }
        guard let api = error as? APIError else { return false }
        if api.status == 503 || api.status == 408 { return true }
        guard api.status == 502 || api.status == 504 else { return false }
        return ["timeout", "deadline", "node_unreachable", "node_reconnecting"].contains(api.fields["code"] ?? "")
    }

    /// The web's `rankSlashSkills` (`rankCommands`): the name equal to the word, then starting with it, then containing
    /// it, then a description containing it, each in the catalog's order. An empty word keeps them all, in that order.
    nonisolated static func rankSkills(_ skills: [CLISkill], query: String) -> [CLISkill] {
        let q = query.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !q.isEmpty else { return skills }
        func rank(_ s: CLISkill) -> Int {
            let name = s.name.lowercased()
            if name == q { return 0 }
            if name.hasPrefix(q) { return 1 }
            if name.contains(q) { return 2 }
            return (s.description ?? "").lowercased().contains(q) ? 3 : -1
        }
        return skills.enumerated()
            .map { (skill: $0.element, index: $0.offset, rank: rank($0.element)) }
            .filter { $0.rank >= 0 }
            .sorted { ($0.rank, $0.index) < ($1.rank, $1.index) }
            .map(\.skill)
    }
}

nonisolated extension ContextRef {
    /// A picked skill as it goes with the message: the web's `skillContext` (`web/src/lib/skill-mentions.ts`). The
    /// hub takes only `kind`, `title`, `url` and `ref` on a skill block and refuses any other attribute.
    static func skill(_ s: CLISkill) -> ContextRef {
        ContextRef(kind: skillKind, title: s.name, url: "",
                   text: [s.source, s.description ?? ""].filter { !$0.isEmpty }.joined(separator: "\n"),
                   extra: ["ref": s.id])
    }

    static let skillKind = "skill"

    /// The skill's reference when this is a picked skill.
    var skillRef: String? {
        guard kind == Self.skillKind, let ref = extra?["ref"], !ref.isEmpty else { return nil }
        return ref
    }

    /// A message as it goes carries a picked skill: it must reach Persona, which resolves it, never a task's Agent
    /// straight (the web's `skills_route`).
    static func carriesSkill(_ message: String) -> Bool {
        parse(message).refs.contains { $0.kind == skillKind }
    }

    /// What Send says when a picked skill would go straight to `task`; the words, the skill and the route stay. It names
    /// the task's chip, whose × hands the message to Persona, apart from the picked skill's own ×; a long title is cut
    /// (`noticeTitle`) so a long title adds no lines (the notice is three lines on a 390-point-wide phone).
    static func skillRouteNotice(task: String) -> String {
        let title = noticeTitle(task)
        return String(localized: "Skills only work with Persona. Tap × next to “\(title)” to send this to Persona, or remove the skills.",
                      comment: "Persona conversation: Send refused because a picked skill would go straight to a task; the argument is the task's title as its chip over the box shows it")
    }

    /// A task's title as the notice names it: at most `noticeTitleLimit` columns wide (a Chinese or Japanese character
    /// counts two), a longer one cut with "…" (no space left before it). The chip itself cuts by its width; this keeps
    /// the notice short whatever the screen and the language.
    static func noticeTitle(_ title: String) -> String {
        let trimmed = title.trimmingCharacters(in: .whitespacesAndNewlines)
        guard columns(trimmed) > noticeTitleLimit else { return trimmed }
        var kept = "", width = 0
        for ch in trimmed {
            let w = columns(String(ch))
            if width + w > noticeTitleLimit - 1 { break }
            kept.append(ch)
            width += w
        }
        return kept.trimmingCharacters(in: .whitespaces) + "…"
    }

    static let noticeTitleLimit = 16

    /// How many columns `text` takes: two for a wide character (CJK, kana, Hangul, full-width forms, emoji, including
    /// the older ones such as ✅ and ⭐ and a symbol drawn as an emoji, `U+FE0F`), one else.
    static func columns(_ text: String) -> Int {
        text.reduce(0) { sum, ch in
            let scalars = ch.unicodeScalars
            let first = scalars.first
            let wide = (first?.value ?? 0) >= 0x2E80 || first?.properties.isEmojiPresentation == true
                || scalars.contains("\u{FE0F}")
            return sum + (wide ? 2 : 1)
        }
    }
}
