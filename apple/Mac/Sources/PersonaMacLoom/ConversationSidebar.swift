import Foundation
import LoomCore
import PersonaMacKit

/// The small projection the Loom sidebar draws. The hub assigns work to its single home. Only the
/// Recent window, presentation details and navigation are resolved here.
public enum ConversationSidebar {
    public static func treePath(expandingConversations: Bool) -> String {
        let path = "/api/v1/assistant/directions/tree"
        return expandingConversations ? path + "?conversation_homes=1" : path
    }

    public static func isTree(_ value: Value) -> Bool { value.sidebarFields["directions"]?.asList != nil }

    @concurrent
    public static func decode(_ data: Data) async throws -> sending Value { try ValueJSON.value(data: data) }

    public static let directionBadgeUnavailableReasonKey = "Layout.DirectionBadgeUnavailable"

    /// The manager's roster also includes idle logical chats absent from the machine's kept list,
    /// plus ordinary conversation pins and direction leader identities (#31269).
    public struct AssistantRoster {
        fileprivate let chats: [String: LoomRecord]?
        fileprivate let main: String?
        fileprivate let backgroundSupervisor: String?
        fileprivate let manager: String?
        private let interjectBackground: Value?
        fileprivate let leaders: [String]
        /// Every unarchived chat, counted by the manager (#26180); nil from a hub that does not send it.
        fileprivate let unarchivedChatCount: Int?
        fileprivate let conversationPinsSupported: Bool
        fileprivate let conversationPinsOrthogonal: Bool
        fileprivate let pinnedConversations: [(id: String, machineID: String?)]

        public var supportsOrthogonalConversationPins: Bool { conversationPinsOrthogonal }

        public init(_ value: Value) {
            let fields = value.sidebarFields
            let machine = ConversationSidebar.nonblank(fields["machine_id"])
            main = ConversationSidebar.nonblank(fields["main"])
            backgroundSupervisor = ConversationSidebar.nonblank(fields["background_supervisor"])
            manager = ConversationSidebar.nonblank(fields["manager"])
            interjectBackground = fields["interject_background"]
            unarchivedChatCount = fields["sidebar"]?.sidebarFields["unarchived_chat_count"]?.asInt
            var seenLeaders = Set<String>()
            leaders = (fields["leaders"]?.asList ?? []).compactMap { entry in
                guard let id = ConversationSidebar.nonblank(entry), seenLeaders.insert(id).inserted else { return nil }
                return id
            }
            conversationPinsSupported = fields["conversation_pins_supported"] == .bool(true)
            conversationPinsOrthogonal = conversationPinsSupported && fields["conversation_pins_orthogonal"] == .bool(true)
            var seenPins = Set<String>()
            pinnedConversations = (fields["pinned_conversations"]?.asList ?? []).compactMap { entry in
                let record = entry.sidebarFields
                guard let id = ConversationSidebar.nonblank(record["conversation_id"]),
                      seenPins.insert(id).inserted else { return nil }
                return (id, ConversationSidebar.nonblank(record["machine_id"]))
            }
            chats = fields["conversations"]?.asList.map { rows in
                let conversations = rows.compactMap { value -> (String, LoomRecord)? in
                    var row = value.sidebarFields
                    guard let id = ConversationSidebar.nonblank(row["session_id"]), ConversationSidebar.available(row) else { return nil }
                    if ConversationSidebar.nonblank(row["machine_id"]) == nil, let machine { row["machine_id"] = .string(machine) }
                    return (id, row)
                }
                return Dictionary(conversations, uniquingKeysWith: { first, _ in first })
            }
        }

        /// Use the same live rows and manager settings as the sidebar. Only the hub can choose a runtime strategy.
        public func followUpSteer(machine: String, session: String, text: String, sessions: [Value], cardWaits: Bool) -> Value {
            guard text != "/clear", text != "/compact", case .bool(let preference) = interjectBackground else { return .null }
            let row = sessions.first {
                $0.sidebarFields["machine_id"] == .string(machine) && $0.sidebarFields["session_id"] == .string(session)
            }?.sidebarFields
            guard let row, row["capabilities"]?.sidebarFields["send"] != .bool(false) else { return .null }
            if row["assistant"] == .bool(true), let owner = row["manager"]?.asString, owner != manager { return .null }
            if cardWaits || row["state"] == .string("needs_you") || row["status"] == .string("blocked") ||
                (row["pending_interactions"]?.asInt ?? 0) > 0 || row["pending_switch"]?.isNull == false ||
                row["switching"] == .bool(true) || row["bypass_pending"] == .bool(true) ||
                row["compaction"]?.sidebarFields["state"] == .string("running") ||
                row["undelivered"]?.asList?.contains(where: {
                    $0.sidebarFields["state"] == .string("waiting") && $0.sidebarFields["blocker"] == .string("background_tasks")
                }) == true { return .bool(false) }
            guard row["state"] == .string("working"), row["background_working"] != .bool(true),
                  row["background_waiting"] != .bool(true), row["guest"] != .bool(true), row["origin"] != .string("inbox"),
                  (row["queued"]?.asList?.count ?? 0) <= (row["queued_relayed"]?.asInt ?? 0) else { return .null }
            return .bool(preference)
        }

        public func conversation(_ id: String) -> Value? {
            guard let row = chats?[id], ConversationSidebar.nonblank(row["machine_id"]) != nil else { return nil }
            return .record(row)
        }
    }

    public static func project(
        classic: Value?, expanded: Value?, enabled: Bool, sessions: [Value],
        current: String?, assistant: AssistantRoster?
    ) -> Value {
        let unified = enabled ? expanded : nil
        let tree = (unified ?? classic ?? expanded)?.sidebarFields ?? [:]
        let agents = listedAgents(sessions)
        let views = Dictionary(agents.filter(\.hasView).map { ($0.path, $0) }, uniquingKeysWith: { first, _ in first })
        let directions = tree["directions"]?.asList?.map { viewed($0.sidebarFields, by: views) } ?? []
        let main = directions.first { $0["secretary"] == .bool(true) }
        let directionHomes = directions.filter { $0["secretary"] != .bool(true) }
        let chatByID = sidebarChats(sessions, assistant: assistant)
        let mainID = nonblank(main?["id"]) ?? assistant?.main
        let mainRow = unified.flatMap { _ in
            main.flatMap { home in
                row(home, chat: mainID.flatMap { chatByID[$0] }, kind: .main)
            }
        }
        let orthogonal = assistant?.conversationPinsOrthogonal == true
        let directionHomeByID = Dictionary(directionHomes.compactMap { home in home["id"]?.asString.map { ($0, home) } },
                                           uniquingKeysWith: { first, _ in first })
        let directionRows: [Value] = orthogonal ? [] : directionHomes.compactMap { home in
            row(home, chat: home["id"]?.asString.flatMap { chatByID[$0] }, kind: .direction, isDirection: true)
        }
        let groups = unified != nil ? (tree["conversations"]?.asList?.map { viewed($0.sidebarFields, by: views) } ?? []) : []
        let groupByID = Dictionary(groups.compactMap { group in group["id"]?.asString.map { ($0, group) } },
                                   uniquingKeysWith: { first, _ in first })
        let directionIDs = Set(directionHomes.compactMap { $0["id"]?.asString }).union(assistant?.leaders ?? [])
        var pinnedRows: [Value] = []
        var pinnedIDs = Set<String>()
        if let assistant, assistant.conversationPinsSupported {
            for pin in assistant.pinnedConversations {
                guard pin.id != mainID, pin.id != assistant.backgroundSupervisor,
                      orthogonal || !directionIDs.contains(pin.id),
                      let chat = chatByID[pin.id], pinnedIDs.insert(pin.id).inserted else { continue }
                let isDirection = orthogonal && directionIDs.contains(pin.id)
                let home = (isDirection ? directionHomeByID[pin.id] : nil) ?? groupByID[pin.id] ?? ["id": .string(pin.id)]
                if let value = row(home, chat: chat, kind: .pinned, isDirection: isDirection) { pinnedRows.append(value) }
            }
        }
        if orthogonal {
            for home in directionHomes {
                guard let id = home["id"]?.asString, id != mainID, chatByID[id] == nil,
                      home["external"] == .bool(true), pinnedIDs.insert(id).inserted,
                      let value = row(home, chat: nil, kind: .pinned, isDirection: true) else { continue }
                pinnedRows.append(value)
            }
        }
        var recentRows: [Value] = []
        if unified != nil {
            let recent = chatByID.compactMap { id, chat -> (id: String, chat: Fields, updated: Date)? in
                guard id != mainID, id != assistant?.backgroundSupervisor,
                      orthogonal || !directionIDs.contains(id),
                      !pinnedIDs.contains(id), chat["origin"]?.asString != "task" else { return nil }
                return (id, chat, activityDate(chat))
            }.sorted { lhs, rhs in
                lhs.updated == rhs.updated ? lhs.id < rhs.id : lhs.updated > rhs.updated
            }
            for (index, item) in recent.enumerated() {
                let isDirection = orthogonal && directionIDs.contains(item.id)
                let group = (isDirection ? directionHomeByID[item.id] : nil) ?? groupByID[item.id] ?? ["id": .string(item.id)]
                // The Agents tree and its counts read these rows, so a chat with work that needs the user, or that
                // waits for their check, stays.
                let attention = userChecks(group) > 0
                    || requests(group, agents: isDirection ? [] : sessionAgents(group), isDirection: isDirection) > 0
                if index < 5 || item.id == current || running(group) || attention || item.chat["state"]?.asString == "working" {
                    if let value = row(group, chat: item.chat, kind: .recent, isDirection: isDirection) { recentRows.append(value) }
                }
            }
        } else if orthogonal {
            // Classic tree off in orthogonal mode: keep unpinned conversation-backed directions visible in Recent.
            for id in assistant?.leaders ?? [] {
                guard id != mainID, id != assistant?.backgroundSupervisor, !pinnedIDs.contains(id),
                      let chat = chatByID[id] else { continue }
                let home = directionHomeByID[id] ?? ["id": .string(id)]
                if let value = row(home, chat: chat, kind: .recent, isDirection: true) { recentRows.append(value) }
            }
        }
        return .record([
            "main": mainRow ?? .null,
            "directions": .list(directionRows),
            "pinned": .list(pinnedRows),
            "recent": .list(recentRows),
            "agents": .list(ownAgents(agents, besides: [mainRow].compactMap { $0 } + directionRows + pinnedRows + recentRows)),
            "chatTotal": assistant?.unarchivedChatCount.map { Value.int($0) } ?? .null,
        ])
    }

    private typealias Fields = LoomRecord
    private enum Kind { case main, direction, pinned, recent }

    private static func available(_ chat: Fields) -> Bool {
        chat["assistant"] == .bool(true) && chat["deleted"] != .bool(true) && chat["archived"] != .bool(true) &&
            chat["agent_introduced"] != .bool(true) && chat["is_subagent"] != .bool(true) &&
            nonblank(chat["space"]) == nil && chat["origin"]?.asString != "aside"
    }

    private static func sidebarChats(_ sessions: [Value], assistant: AssistantRoster?) -> [String: Fields] {
        let live = sessions.map(\.sidebarFields).filter(available)
        guard let assistant, let roster = assistant.chats else {
            return Dictionary(live.compactMap { row in nonblank(row["session_id"]).map { ($0, row) } },
                              uniquingKeysWith: { first, _ in first })
        }
        let liveByID = Dictionary(grouping: live, by: { $0["session_id"]?.asString ?? "" })
        return roster.mapValues { authoritative in
            var chat = authoritative
            let machine = nonblank(chat["machine_id"])
            let manager = nonblank(chat["manager"]) ?? assistant.manager
            if let match = liveByID[chat["session_id"]?.asString ?? ""]?.first(where: { row in
                nonblank(row["machine_id"]) == machine && (nonblank(row["manager"]) ?? manager) == manager
            }) {
                if let state = match["state"] { chat["state"] = state }
                if let pending = match["pending_interactions"] { chat["pending_interactions"] = pending }
                if activityDate(match) > activityDate(chat) { chat["updated_at"] = match["updated_at"] }
            }
            return chat
        }
    }

    private static func activityDate(_ fields: Fields) -> Date {
        (try? Date(fields["updated_at"]?.asString ?? "", strategy: .iso8601)) ?? .distantPast
    }

    private static func row(_ home: Fields, chat: Fields?, kind: Kind, isDirection: Bool = false) -> Value? {
        guard let id = home["id"]?.asString, !id.isEmpty else { return nil }
        let external = home["external"] == .bool(true)
        let path = external ? agentPath(home) : "/persona/\(AppRoute.segment(id))"
        let tasks = (home["tasks"]?.asList ?? []).compactMap { task($0.sidebarFields) }
        let agents = sessionAgents(home)
        let counts = home["counts"]?.sidebarFields ?? [:]
        let directionRow = isDirection || kind == .direction
        let treeNeedsYou = requests(home, agents: agents, isDirection: directionRow)
        let direct = count(chat?["pending_interactions"])
        // Session metadata exposes only a scalar. Its anonymous requests may already be counted in the tree.
        let needsYou = kind == .main ? max(treeNeedsYou, direct) : treeNeedsYou
        let review = count(counts["review"])
        let userCheck = userChecks(home)
        let chatTitle = nonblank(chat?["title"])
        let treeTitle = nonblank(home["name"])
        let title = directionRow ? (treeTitle ?? chatTitle) : ((kind == .recent || kind == .pinned) ? chatTitle ?? treeTitle : treeTitle ?? chatTitle)
        return .record([
            "id": .string(id), "path": .string(path),
            "title": .string(title ?? ""),
            "isDirection": .bool(directionRow), "external": .bool(external),
            "running": .bool(running(home) || chat?["state"]?.asString == "working"),
            "needsYou": .int(needsYou), "stuck": .int(count(counts["stuck"])),
            "review": .int(max(0, review - userCheck)), "userCheck": .int(userCheck),
            "tasks": .list(tasks), "agents": .list(agents), "updated": .int(unixSeconds(chat ?? home)),
        ])
    }

    /// The fleet's Agents the rows given do not carry, whatever the work setting is: as on the web, the Agents section is
    /// about every Agent. The same sessions as the Agents page, in the manager's order. Every Agent in a state the section
    /// counts is here; the quiet ones stop at 30. A session the manager folds under another one listed here is part of that
    /// row, and one the owner's folder rules hide (`hidden_by_directory`) is in no list or count.
    private static func ownAgents(_ agents: [ListedAgent], besides rows: [Value]) -> [Value] {
        var seen = Set<String>()
        for row in rows.map(\.sidebarFields) {
            let underTasks: [Value] = (row["tasks"]?.asList ?? []).flatMap { $0.sidebarFields["agents"]?.asList ?? [] }
            for agent in (row["agents"]?.asList ?? []) + underTasks {
                if let id = agent.sidebarFields["id"]?.asString { seen.insert(id) }
            }
        }
        let listed = agents.filter { $0.fields["hidden_by_directory"] != .bool(true) }
        let own = Set(listed.map(\.path)).subtracting(seen)
        var shown: [ListedAgent] = []
        for agent in listed {
            let fields = agent.fields
            if let parent = nonblank(fields["folded_under"]), let machine = nonblank(fields["folded_under_machine_id"]) ?? nonblank(fields["machine_id"]),
               own.contains(AppRoute.sessionPath(machineID: machine, sessionID: parent)) { continue }
            if seen.insert(agent.path).inserted { shown.append(agent) }
        }
        shown.sort { $0.goesBefore($1) }
        return shown.enumerated().filter { $0.offset < 30 || $0.element.state != "idle" }.compactMap { agentRows($0.element.drawn, depth: 0).first }
    }

    private static func listedAgents(_ sessions: [Value]) -> [ListedAgent] {
        sessions.map(\.sidebarFields).filter { $0["assistant"] != .bool(true) && $0["deleted"] != .bool(true) }.map { ListedAgent($0) }
    }

    /// A home whose Agents are drawn by their sessions' views: the tree sends a state alone, which cannot say that a muted
    /// or quiet Agent waits without being counted. One without a listed view keeps the tree's state.
    private static func viewed(_ home: Fields, by views: [String: ListedAgent]) -> Fields {
        guard !views.isEmpty else { return home }
        func agents(_ value: Value?) -> Value? {
            guard let list = value?.asList else { return value }
            return .list(list.map { entry in
                var agent = entry.sidebarFields
                agent["children"] = agents(agent["children"])
                // The tree has a session at work while all it asks waits on a supervisor or the assistant.
                if agent["assistant"] != .bool(true), let own = views[agentPath(agent)],
                   own.state != "needs_you" || own.counted || agent["state"] != .string("working") {
                    own.draw(on: &agent)
                }
                return .record(agent)
            })
        }
        var home = home
        home["sessions"] = agents(home["sessions"])
        if let tasks = home["tasks"]?.asList {
            home["tasks"] = .list(tasks.map { entry in
                var task = entry.sidebarFields
                task["agents"] = agents(task["agents"])
                return .record(task)
            })
        }
        return home
    }

    /// One session as the Agents lists draw it: the manager's `view` as it is (docs/protocol/agent-states.md "Five
    /// phases"), its phase, rank and whether it counts in Needs you. Only a hub without views has them worked out here.
    private struct ListedAgent {
        let fields: Fields
        let path: String
        let hasView: Bool
        let state: String
        let counted: Bool
        private let rank: Int
        private let since: Date

        init(_ session: Fields) {
            fields = session
            path = agentPath(session)
            hasView = session["view"]?.sidebarFields["phase"]?.asString != nil
            if let view = session["view"]?.sidebarFields, let phase = view["phase"]?.asString {
                let reason = view["reason"]?.sidebarFields ?? [:]
                let unseen = reason["kind"] == .string("unseen") || reason["kind"] == .string("asks") && reason["unseen"] == .bool(true)
                state = switch phase {
                case "needs_you", "working", "error": phase
                case "done" where unseen: "unread"
                default: "idle"
                }
                rank = view["rank"]?.asInt ?? 40
                counted = view["counted"] == .bool(true)
            } else {
                let folded = foldedState(session)
                state = ["needs_you", "working", "unread"].contains(folded) ? folded : "idle"
                rank = ["needs_you": 10, "unread": 20, "working": 30][state] ?? 40
                counted = state == "needs_you"
            }
            // A working session's updated_at moves with every step.
            since = state == "working" && nonblank(session["state_since"]) != nil
                ? activityDate(["updated_at": session["state_since"] ?? .null]) : activityDate(session)
        }

        /// The order every client shares: rank, newest first, then session and machine id.
        func goesBefore(_ other: ListedAgent) -> Bool {
            if rank != other.rank { return rank < other.rank }
            if since != other.since { return since > other.since }
            let ids = (fields["session_id"]?.asString ?? "", fields["machine_id"]?.asString ?? "")
            return ids < (other.fields["session_id"]?.asString ?? "", other.fields["machine_id"]?.asString ?? "")
        }

        func draw(on row: inout Fields) {
            row["state"] = .string(state)
            row["rank"] = .int(rank)
            row["counted"] = .bool(counted)
        }

        var drawn: Fields {
            var row = fields
            draw(on: &row)
            return row
        }
    }

    /// One state for a session and the ones folded under it (docs/protocol/protocol.md "Session hierarchy", Folded state).
    private static func foldedState(_ session: Fields) -> String {
        let state = session["state"]?.asString ?? ""
        let children = session["children"]?.sidebarFields ?? [:]
        if state == "needs_you" || count(children["needs_you"]) > 0 { return "needs_you" }
        let ownResultFirst = state == "unread" || state == "idle" && session["awaits_reply"] == .bool(true)
        if count(children["working"]) > 0, !ownResultFirst { return "working" }
        return count(children["sides_unread"]) > 0 && state != "working" ? "unread" : state
    }

    private static func sessionAgents(_ home: Fields) -> [Value] {
        (home["sessions"]?.asList ?? []).flatMap { agentRows($0.sidebarFields, depth: 0) }
    }

    /// Work the supervisor accepted that waits for the user's own check; the hub counts it in `review` too.
    private static func userChecks(_ home: Fields) -> Int { count(home["counts"]?.sidebarFields["user_check"]) }

    /// What needs the user in a home: its to-dos, and for a chat also the Agents under it outside any to-do.
    private static func requests(_ home: Fields, agents: [Value], isDirection: Bool) -> Int {
        let tasks = count(home["counts"]?.sidebarFields["needs_you"])
        guard !isDirection else { return tasks }
        return tasks + Set(agents.compactMap { agent -> String? in
            let record = agent.sidebarFields
            return record["state"]?.asString == "needs_you" && record["counted"] != .bool(false) ? record["id"]?.asString : nil
        }).count
    }

    /// Last activity as Unix seconds (0 when unknown), for the sidebar's relative times.
    private static func unixSeconds(_ fields: Fields) -> Int {
        let date = activityDate(fields)
        return date == .distantPast ? 0 : Int(date.timeIntervalSince1970)
    }

    private static func running(_ home: Fields) -> Bool {
        let counts = home["counts"]?.sidebarFields ?? [:]
        return home["running"].map { $0 == .bool(true) } ?? (count(counts["working"]) > 0)
    }

    private static func task(_ fields: Fields) -> Value? {
        guard let id = fields["id"]?.asString, !id.isEmpty else { return nil }
        let agents = (fields["agents"]?.asList ?? []).flatMap { agentRows($0.sidebarFields, depth: 0) }
        return .record([
            "id": .string(id), "path": .string("/todos/\(AppRoute.segment(id))"),
            "title": .string(nonblank(fields["title"]) ?? ""), "state": .string(fields["state"]?.asString ?? ""),
            "agents": .list(agents),
        ])
    }

    private static func agentRows(_ fields: Fields, depth: Int) -> [Value] {
        let identity = agentPath(fields)
        guard !identity.isEmpty else { return [] }
        let path: String
        if fields["assistant"] == .bool(true), let id = fields["session_id"]?.asString {
            path = "/persona/\(AppRoute.segment(id))"
        } else {
            path = identity
        }
        // The tree gives an Agent no last activity, so its row shows no time: `at` is when a session was opened or filed
        // here, which the web never shows as activity.
        let row = Value.record([
            "id": .string(identity), "path": .string(path), "title": .string(nonblank(fields["title"]) ?? ""),
            "state": .string(fields["state"]?.asString ?? ""), "depth": .int(depth), "updated": .int(unixSeconds(fields)),
            "agent": .string(nonblank(fields["agent"]) ?? nonblank(fields["launcher"]) ?? ""),
            "rank": fields["rank"] ?? .null, "counted": fields["counted"] ?? .null,
        ])
        return [row] + (fields["children"]?.asList ?? []).flatMap { agentRows($0.sidebarFields, depth: depth + 1) }
    }

    private static func agentPath(_ fields: Fields) -> String {
        guard let machine = nonblank(fields["machine_id"]), let session = nonblank(fields["session_id"]) else { return "" }
        return AppRoute.sessionPath(machineID: machine, sessionID: session)
    }

    private static func count(_ value: Value?) -> Int { max(0, value?.asInt ?? 0) }

    private static func nonblank(_ value: Value?) -> String? {
        guard let text = value?.asString?.trimmingCharacters(in: .whitespacesAndNewlines), !text.isEmpty else { return nil }
        return text
    }
}

private extension Value {
    var sidebarFields: LoomRecord {
        guard case .record(let fields) = self else { return [:] }
        return fields
    }
}
