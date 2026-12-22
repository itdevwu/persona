import Foundation
import LoomCore
import XCTest
@testable import PersonaMacLoom

final class ConversationSidebarTests: XCTestCase {
    func testModeDeterminesRequestAndImmediatelyRestoresClassicProjection() throws {
        XCTAssertEqual(ConversationSidebar.treePath(expandingConversations: false), "/api/v1/assistant/directions/tree")
        XCTAssertEqual(ConversationSidebar.treePath(expandingConversations: true), "/api/v1/assistant/directions/tree?conversation_homes=1")
        let classic = try value(#"{"directions":[{"id":"main","secretary":true},{"id":"pinned","tasks":[{"id":"classic"}]}]}"#)
        let expanded = try value(#"{"directions":[{"id":"main","secretary":true,"running":true,"tasks":[{"id":"main-task"}]},{"id":"pinned","tasks":[{"id":"expanded"}]}],"conversations":[{"id":"ordinary","tasks":[{"id":"ordinary-task"}]}]}"#)
        let ordinary = try value(#"{"session_id":"ordinary","assistant":true}"#)
        let on = fields(project(classic: classic, expanded: expanded, enabled: true, sessions: [ordinary]))
        XCTAssertEqual(fields(on["main"])["running"], .bool(true))
        XCTAssertEqual(rows(fields(on["main"])["tasks"]).map { $0["id"] }, [.string("main-task")])
        XCTAssertEqual(rows(rows(on["recent"]).first?["tasks"]).map { $0["id"] }, [.string("ordinary-task")])
        XCTAssertEqual(rows(rows(on["directions"]).first?["tasks"]).map { $0["id"] }, [.string("expanded")])
        XCTAssertEqual(rows(on["pinned"]), [])
        let off = fields(project(classic: classic, expanded: expanded, enabled: false, sessions: [ordinary]))
        XCTAssertEqual(off["main"], .null)
        XCTAssertEqual(rows(off["recent"]), [])
        XCTAssertEqual(rows(rows(off["directions"]).first?["tasks"]).map { $0["id"] }, [.string("classic")])
        XCTAssertEqual(rows(off["pinned"]), [])
    }

    func testAnOlderTreeKeepsPinnedAndOmitsMissingConversationHomes() throws {
        let legacy = try value(#"{"directions":[{"id":"main","secretary":true},{"id":"outside","external":true,"machine_id":"box","session_id":"work","running":false,"counts":{"working":1},"tasks":[{"id":"keep"}],"sessions":[{"machine_id":"box","session_id":"chat","state":"working","assistant":true,"agent":"claude"}]}]}"#)
        XCTAssertTrue(ConversationSidebar.isTree(legacy))
        XCTAssertFalse(ConversationSidebar.isTree(.record([:])))
        let projection = fields(project(classic: legacy, expanded: legacy, enabled: true))
        XCTAssertEqual(rows(projection["recent"]), [])
        XCTAssertEqual(rows(projection["pinned"]), [])
        let direction = try XCTUnwrap(rows(projection["directions"]).first)
        XCTAssertEqual(direction["path"], .string("/s/box/work"))
        XCTAssertEqual(direction["running"], .bool(false))
        XCTAssertEqual(rows(direction["tasks"]).map { $0["id"] }, [.string("keep")])
        XCTAssertEqual(rows(direction["agents"]).map { $0["path"] }, [.string("/persona/chat")])
        XCTAssertEqual(rows(direction["agents"]).map { $0["agent"] }, [.string("claude")])
    }

    func testAttentionUsesScalarFallbackAndDoesNotCountUserChecksTwice() throws {
        let main = try value(#"{"directions":[{"id":"main","secretary":true,"counts":{"needs_you":3,"stuck":1,"review":3,"user_check":2}}]}"#)
        let chat = try value(#"{"session_id":"main","assistant":true,"pending_interactions":2}"#)
        let node = fields(fields(project(expanded: main, enabled: true, sessions: [chat]))["main"])
        XCTAssertEqual(node["needsYou"], .int(3))
        XCTAssertEqual(node["stuck"], .int(1))
        XCTAssertEqual(node["review"], .int(1))
        XCTAssertEqual(node["userCheck"], .int(2))
    }

    func testRecentKeepsRunningAndSelectedChatsAndSeparatesSingleAgentRoute() throws {
        let tree = try value(#"{"directions":[{"id":"main","secretary":true},{"id":"pinned"}],"conversations":[{"id":"active","running":true,"tasks":[{"id":"task","agents":[{"machine_id":"node","session_id":"agent/one"}]}]}]}"#)
        let ordinary = (1...7).map { n in
            Value.record(["session_id": .string("chat-\(n)"), "assistant": .bool(true),
                          "updated_at": .string("2026-01-0\(n)T11:49:02.123Z")])
        }
        let other = ["active", "main", "pinned", "background"].map { id in
            Value.record(["session_id": .string(id), "assistant": .bool(true)])
        }
        let assistant = try value(#"{"background_supervisor":"background"}"#)
        let recent = rows(fields(project(expanded: tree, enabled: true, sessions: ordinary + other,
                                         current: "chat-1", assistant: assistant))["recent"])
        XCTAssertEqual(recent.compactMap { $0["id"]?.asString }, ["chat-7", "chat-6", "chat-5", "chat-4", "chat-3", "chat-1", "active"])
        let task = try XCTUnwrap(rows(recent.last?["tasks"]).first)
        XCTAssertEqual(task["path"], .string("/todos/task"))
        XCTAssertEqual(rows(task["agents"]).map { $0["path"] }, [.string("/s/node/agent%2Fone")])
    }

    func testChatTotalIsTheManagersOwnAndAbsentFromAnOlderHub() throws {
        let counted = try value(#"{"sidebar":{"unarchived_chat_count":42}}"#)
        XCTAssertEqual(fields(project(expanded: nil, enabled: true, assistant: counted))["chatTotal"], .int(42))
        let empty = try value(#"{"sidebar":{"unarchived_chat_count":0}}"#)
        XCTAssertEqual(fields(project(expanded: nil, enabled: true, assistant: empty))["chatTotal"], .int(0))
        XCTAssertEqual(fields(project(expanded: nil, enabled: true, assistant: Value.record([:])))["chatTotal"], .null)
        XCTAssertEqual(fields(project(expanded: nil, enabled: true))["chatTotal"], .null)
    }

    func testRecentKeepsIdleChatsWhoseWorkNeedsTheUserBeyondTheWindow() throws {
        let tree = try value(#"""
        {"directions":[{"id":"main","secretary":true}],"conversations":[
            {"id":"asks-task","running":false,"counts":{"needs_you":1},"tasks":[{"id":"t1","state":"needs_you"}]},
            {"id":"asks-agent","running":false,"counts":{"needs_you":0},"sessions":[
                {"machine_id":"node","session_id":"lead","state":"","children":[{"machine_id":"node","session_id":"child","state":"needs_you"}]}]},
            {"id":"checks","running":false,"counts":{"review":2,"user_check":1},"tasks":[{"id":"t3","state":"review"}]},
            {"id":"reviews","running":false,"counts":{"review":1,"stuck":1},"tasks":[{"id":"t4","state":"review"}]},
            {"id":"quiet","running":false,"counts":{"needs_you":0,"waiting":1},"tasks":[{"id":"t2","state":"waiting"}],
             "sessions":[{"machine_id":"node","session_id":"done","state":""}]}
        ]}
        """#)
        let newer = (1...6).map { day in
            Value.record(["session_id": .string("chat-\(day)"), "assistant": .bool(true),
                          "updated_at": .string("2026-01-0\(day)T11:49:02Z")])
        }
        let older = ["asks-task", "asks-agent", "checks", "reviews", "quiet", "bare"].map { id in
            Value.record(["session_id": .string(id), "assistant": .bool(true), "state": .string("idle")])
        }
        let recent = rows(fields(project(expanded: tree, enabled: true, sessions: newer + older))["recent"])
        XCTAssertEqual(recent.compactMap { $0["id"]?.asString },
                       ["chat-6", "chat-5", "chat-4", "chat-3", "chat-2", "asks-agent", "asks-task", "checks"])
        XCTAssertEqual(recent.suffix(3).map { $0["needsYou"] }, [.int(1), .int(1), .int(0)])
        XCTAssertEqual(recent.suffix(3).map { $0["userCheck"] }, [.int(0), .int(0), .int(1)])
        XCTAssertEqual(recent.last?["review"], .int(1))
        XCTAssertEqual(rows(recent.suffix(2).first?["tasks"]).first?["state"], .string("needs_you"))
    }

    func testAgentRowsDoNotTakeThePlacementTimeForActivity() throws {
        let tree = try value(#"""
        {"directions":[{"id":"main","secretary":true,
            "tasks":[{"id":"t","state":"review","agents":[{"machine_id":"m","session_id":"worker","title":"Worker","agent":"claude","state":"unread"}]}],
            "sessions":[{"machine_id":"m","session_id":"placed","title":"Placed","source":"leader","state":"working","at":"2026-01-02T10:00:00Z"}]}]}
        """#)
        let main = fields(fields(project(expanded: tree, enabled: true))["main"])
        XCTAssertEqual(rows(main["agents"]).map { $0["updated"] }, [.int(0)])
        let worker = try XCTUnwrap(rows(rows(main["tasks"]).first?["agents"]).first)
        XCTAssertEqual(worker["updated"], .int(0))
        XCTAssertEqual(worker["state"], .string("unread"))
    }

    @MainActor
    func testChatRowsSpeakAndHintTheirWorkWithItsNumbers() throws {
        let tree = try value(#"""
        {"directions":[{"id":"main","secretary":true,"running":true,"counts":{"needs_you":3}}],
         "conversations":[{"id":"busy","running":false,"counts":{"needs_you":2,"stuck":1,"review":3,"user_check":1}}]}
        """#)
        let chats = ["busy", "calm"].map { Value.record(["session_id": .string($0), "assistant": .bool(true)]) }
        let profile = try loadBundledProfile()
        let libraries = profile.libraries()
        let document = try Document(data: profile.compile("sidebar", libraries: libraries).encoded())
        let english = DefaultEnvironment(strings: profile.strings(for: ["en"]))
        let sidebar = LoomRuntime(document: document, environment: english, libraries: libraries, trust: .app)
        sidebar.set("conversations", project(expanded: tree, enabled: true, sessions: chats))
        _ = sidebar.flush()
        var spoken: [String: Value] = [:]
        var hints: [String: String] = [:]
        sidebar.root.forEachDescendant { node in
            guard node.style.id.hasPrefix("chat-") || node.style.id == "filter-needs_you" else { return }
            spoken[node.style.id] = node.style.accessibilityValue
            hints[node.style.id] = node.style.tooltip
        }
        let busy = "2 need you · 1 stuck · 2 in review · 1 to verify"
        XCTAssertEqual(spoken["chat-main"], .string("Working · 3 need you"))
        XCTAssertEqual(hints["chat-main"], "Working · 3 need you")
        XCTAssertEqual(spoken["chat-busy"], .string(busy))
        XCTAssertEqual(hints["chat-busy"], busy)
        XCTAssertEqual(hints["chat-calm"], "")
        XCTAssertEqual(spoken["filter-needs_you"], .string("0"))
        XCTAssertEqual(hints["filter-needs_you"], "Needs you 0")
        withExtendedLifetime(english) {}
    }

    func testAgentsAreListedOnceWhetherOrNotTheChatsCarryTheirWork() throws {
        let tree = try value(#"""
        {"directions":[{"id":"main","secretary":true,"tasks":[{"id":"inn","state":"needs_you","agents":[{"machine_id":"m","session_id":"compare","state":"needs_you"}]}]},
            {"id":"home","name":"Home","tasks":[{"id":"lease","state":"working","agents":[{"machine_id":"m","session_id":"lease","state":"working"}]}]}],
         "conversations":[]}
        """#)
        var sessions = try ["compare": "needs_you", "photos": "working", "cover": "unread", "lease": "working"].map { id, state in
            try value(#"{"machine_id":"m","session_id":"\#(id)","agent":"codex","state":"\#(state)","updated_at":"2026-01-02T10:00:00Z"}"#)
        }
        sessions.append(try value(#"{"machine_id":"m","session_id":"chat","assistant":true,"state":"working"}"#))
        sessions.append(try value(#"{"machine_id":"m","session_id":"gone","deleted":true,"state":"unread"}"#))
        let off = fields(project(classic: tree, expanded: nil, enabled: false, sessions: sessions))
        XCTAssertEqual(off["main"], .null)
        XCTAssertEqual(rows(off["agents"]).map { $0["id"] }, [.string("/s/m/compare"), .string("/s/m/cover"), .string("/s/m/photos")])
        XCTAssertEqual(rows(off["agents"]).map { $0["state"] }, [.string("needs_you"), .string("unread"), .string("working")])
        XCTAssertEqual(rows(off["agents"]).first?["agent"], .string("codex"))
        let on = fields(project(classic: tree, expanded: tree, enabled: true, sessions: sessions))
        XCTAssertEqual(rows(on["agents"]).map { $0["id"] }, [.string("/s/m/cover"), .string("/s/m/photos")])
    }

    func testAgentsUnderAnyRowOrChildAreNotListedAgain() throws {
        let tree = try value(#"""
        {"directions":[{"id":"main","secretary":true,"sessions":[{"machine_id":"m","session_id":"loose","state":"working"}]},
            {"id":"lead","name":"Lead","tasks":[{"id":"t1","agents":[{"machine_id":"m","session_id":"top","state":"idle","children":[{"machine_id":"m","session_id":"child","state":"unread"}]}]}]}],
         "conversations":[{"id":"pin","tasks":[{"id":"t2","agents":[{"machine_id":"m","session_id":"pinned","state":"unread"}]}]},
            {"id":"new","sessions":[{"machine_id":"m","session_id":"recent","state":"working"}]}]}
        """#)
        let roster = try value(#"""
        {"machine_id":"hub","conversation_pins_supported":true,"leaders":["lead"],"pinned_conversations":[{"conversation_id":"pin","machine_id":"hub"}],
         "conversations":[{"session_id":"pin","assistant":true},{"session_id":"new","assistant":true},{"session_id":"lead","assistant":true}]}
        """#)
        let sessions = ["loose", "top", "child", "pinned", "recent", "alone"].map { agent($0, state: "needs_you") }
        let shown = fields(project(expanded: tree, enabled: true, sessions: sessions, assistant: roster))
        XCTAssertEqual(rows(shown["pinned"]).count, 1)
        XCTAssertEqual(rows(shown["recent"]).count, 1)
        XCTAssertEqual(rows(shown["agents"]).map { $0["id"] }, [.string("/s/m/alone")])
    }

    func testUnreadAgentOfAnOlderQuietChatIsListedOnItsOwn() throws {
        let tree = try value(#"""
        {"directions":[{"id":"main","secretary":true}],"conversations":[{"id":"older","counts":{"review":1},
            "tasks":[{"id":"t","state":"review","agents":[{"machine_id":"m","session_id":"done","state":"unread"}]}]}]}
        """#)
        let chats = (1...6).map { day in
            Value.record(["session_id": .string("chat-\(day)"), "assistant": .bool(true), "updated_at": .string("2026-01-0\(day)T11:49:02Z")])
        }
        let older = try value(#"{"session_id":"older","assistant":true}"#)
        let shown = fields(project(expanded: tree, enabled: true, sessions: chats + [older, agent("done", state: "unread")]))
        XCTAssertFalse(rows(shown["recent"]).contains { $0["id"] == .string("older") })
        XCTAssertEqual(rows(shown["agents"]).map { $0["id"] }, [.string("/s/m/done")])
        XCTAssertEqual(rows(shown["agents"]).first?["title"], .string("Agent done"))
        XCTAssertEqual(rows(shown["agents"]).first?["state"], .string("unread"))
    }

    func testOnlyWhatTheManagerCountsNeedsTheUser() throws {
        let sessions = [
            agent("asks", state: "needs_you", view: ["phase": .string("needs_you"), "counted": .bool(true)]),
            agent("held", state: "needs_you", view: ["phase": .string("working")]),
            agent("muted", state: "needs_you", view: ["phase": .string("needs_you")]),
            agent("folds", state: "idle", view: ["phase": .string("needs_you"), "counted": .bool(true)]),
        ]
        let shown = fields(project(expanded: nil, enabled: true, sessions: sessions))
        let states = Dictionary(uniqueKeysWithValues: rows(shown["agents"]).compactMap { row in
            row["id"]?.asString.map { ($0, row["state"]?.asString ?? "") }
        })
        XCTAssertEqual(states, ["/s/m/asks": "needs_you", "/s/m/held": "working", "/s/m/muted": "needs_you", "/s/m/folds": "needs_you"])
        let counted = rows(shown["agents"]).filter { $0["counted"] == .bool(true) }.compactMap { $0["id"]?.asString }
        XCTAssertEqual(Set(counted), ["/s/m/asks", "/s/m/folds"])
    }

    /// The Agents page works these out in Loom, so both read the cases of its mock (agent-list.mock.json, "views").
    func testTheManagersViewIsDrawnAndOrderedAsItIs() throws {
        let mock = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
            .appendingPathComponent("../../Sources/PersonaMacLoom/Screens/agent-list.mock.json").standardizedFileURL
        var cases = try ValueJSON.value(data: Data(contentsOf: mock))
        for key in ["scenarios", "views", "libraries", "hub.get", "value", "sessions"] { cases = fields(cases)[key] ?? .null }
        let agents = rows(fields(project(expanded: nil, enabled: true, sessions: cases.asList ?? []))["agents"])
        XCTAssertEqual(agents.compactMap { $0["id"]?.asString },
                       ["broken", "asks", "muted", "fresh", "answered", "later", "busy", "seen", "off"].map { "/s/m/\($0)" })
        XCTAssertEqual(agents.compactMap { $0["state"]?.asString },
                       ["error", "needs_you", "needs_you", "unread", "idle", "working", "working", "idle", "idle"])
        XCTAssertEqual(agents.filter { $0["counted"] == .bool(true) }.map { $0["id"] }, [.string("/s/m/asks")])
        XCTAssertEqual(agents.first { $0["id"] == .string("/s/m/fresh") }?["agent"], .string("codex"))
    }

    func testAgentsInsideChatsTakeTheirSessionsView() throws {
        let tree = try value(#"""
        {"directions":[{"id":"main","secretary":true,"counts":{"needs_you":0},
            "tasks":[{"id":"t","state":"working","agents":[
                {"machine_id":"m","session_id":"lead","state":"idle","children":[{"machine_id":"m","session_id":"muted","state":"needs_you"}]},
                {"machine_id":"m","session_id":"held","state":"working"},
                {"machine_id":"m","session_id":"unlisted","state":"needs_you"}]}],
            "sessions":[{"machine_id":"m","session_id":"loosemuted","state":"needs_you","source":"leader"},
                {"machine_id":"m","session_id":"looseasks","state":"needs_you","source":"leader"}]}]}
        """#)
        let waiting: LoomRecord = ["phase": .string("needs_you"), "counted": .bool(false), "rank": .int(19)]
        let sessions = [agent("muted", state: "needs_you", view: waiting), agent("loosemuted", state: "needs_you", view: waiting),
                        agent("held", state: "needs_you", view: ["phase": .string("needs_you"), "counted": .bool(false), "rank": .int(11)]),
                        agent("looseasks", state: "needs_you", view: ["phase": .string("needs_you"), "counted": .bool(true), "rank": .int(10)])]
        let main = fields(fields(project(expanded: tree, enabled: true, sessions: sessions))["main"])
        let under = rows(rows(main["tasks"]).first?["agents"])
        XCTAssertEqual(under.map { $0["state"] }, [.string("idle"), .string("needs_you"), .string("working"), .string("needs_you")])
        XCTAssertEqual(under.map { $0["counted"] }, [.null, .bool(false), .null, .null])
        // The row's number leaves out what the manager leaves out.
        XCTAssertEqual(main["needsYou"], .int(1))
    }

    func testAMutedAgentAloneDoesNotKeepAnOlderChat() throws {
        let tree = try value(#"""
        {"directions":[{"id":"main","secretary":true}],"conversations":[
            {"id":"older","counts":{"needs_you":0},"sessions":[{"machine_id":"m","session_id":"muted","state":"needs_you","source":"leader"}]}]}
        """#)
        let chats = (1...6).map { day in
            Value.record(["session_id": .string("chat-\(day)"), "assistant": .bool(true), "updated_at": .string("2026-01-0\(day)T11:49:02Z")])
        }
        let muted = agent("muted", state: "needs_you", view: ["phase": .string("needs_you"), "counted": .bool(false), "rank": .int(19)])
        let shown = fields(project(expanded: tree, enabled: true, sessions: chats + [try value(#"{"session_id":"older","assistant":true}"#), muted]))
        XCTAssertFalse(rows(shown["recent"]).contains { $0["id"] == .string("older") })
        XCTAssertEqual(rows(shown["agents"]).map { $0["id"] }, [.string("/s/m/muted")])
    }

    func testSessionsHiddenByDirectoryAreNeitherListedNorCounted() throws {
        let sent = try value(#"""
        [{"machine_id":"m","session_id":"hidden","state":"needs_you","hidden_by_directory":true,"view":{"phase":"needs_you","counted":true,"rank":10}},
         {"machine_id":"m","session_id":"child","state":"working","folded_under":"hidden"},
         {"machine_id":"m","session_id":"parent","state":"idle"},
         {"machine_id":"m","session_id":"hiddenchild","state":"needs_you","hidden_by_directory":true,"folded_under":"parent"}]
        """#).asList ?? []
        let agents = rows(fields(project(expanded: nil, enabled: true, sessions: sent))["agents"])
        XCTAssertEqual(agents.map { $0["id"] }, [.string("/s/m/child"), .string("/s/m/parent")])
        XCTAssertEqual(agents.map { $0["state"] }, [.string("working"), .string("idle")])
    }

    @MainActor
    func testEveryUrgentAgentTheChipCountsIsDrawn() throws {
        let sessions = (0..<70).map { agent("w\($0)", state: "working") }
        let profile = try loadBundledProfile()
        let libraries = profile.libraries()
        let document = try Document(data: profile.compile("sidebar", libraries: libraries).encoded())
        let sidebar = LoomRuntime(document: document, libraries: libraries, trust: .app)
        sidebar.set("conversations", project(expanded: nil, enabled: true, sessions: sessions))
        _ = sidebar.flush()
        var drawn = 0
        sidebar.root.forEachDescendant { node in if node.style.id.hasPrefix("agent-own-") { drawn += 1 } }
        XCTAssertEqual(drawn, 70)
    }

    func testQuietAgentsStopAtWhatTheSectionDrawsAndUrgentOnesDoNot() throws {
        let sessions = (0..<80).map { n in
            Value.record(["machine_id": .string("m"), "session_id": .string("s\(n)"), "state": .string(n < 40 ? "unread" : "idle")])
        }
        XCTAssertEqual(rows(fields(project(expanded: nil, enabled: false, sessions: sessions))["agents"]).count, 40)
        XCTAssertEqual(rows(fields(project(expanded: nil, enabled: false, sessions: Array(sessions[40...])))["agents"]).count, 30)
    }

    func testManagerRosterKeepsOlderRunningChatAbsentFromTheMachineList() throws {
        let tree = try value(#"{"directions":[{"id":"main","secretary":true}],"conversations":[{"id":"older","name":"Old title","running":true,"tasks":[{"id":"work"}]},{"id":"archived","running":true},{"id":"scheduled","running":true}]}"#)
        let newer = (1...6).map { day in
            Value.record(["session_id": .string("chat-\(day)"), "assistant": .bool(true),
                          "updated_at": .string("2026-01-0\(day)T11:49:02Z")])
        }
        let older = try value(#"{"session_id":"older","assistant":true,"title":"Reading list","state":"idle"}"#)
        let archived = try value(#"{"session_id":"archived","assistant":true,"archived":true}"#)
        let scheduled = try value(#"{"session_id":"scheduled","assistant":true,"origin":"task"}"#)
        let enrichment = try value(#"{"session_id":"chat-6","assistant":true,"machine_id":"hub","manager":"default","title":"Old live title","state":"working"}"#)
        let otherManager = try value(#"{"session_id":"other","assistant":true,"machine_id":"remote","manager":"other","state":"working"}"#)
        let metadata = Value.record(["machine_id": .string("hub"), "manager": .string("default"),
                                     "conversations": .list(newer + [older, archived, scheduled])])
        let recent = rows(fields(project(expanded: tree, enabled: true, sessions: [enrichment, otherManager], assistant: metadata))["recent"])
        XCTAssertEqual(recent.compactMap { $0["id"]?.asString }, ["chat-6", "chat-5", "chat-4", "chat-3", "chat-2", "older"])
        XCTAssertEqual(recent.first?["running"], .bool(true))
        XCTAssertNotEqual(recent.first?["title"], .string("Old live title"))
        XCTAssertEqual(recent.last?["title"], .string("Reading list"))
        XCTAssertEqual(rows(recent.last?["tasks"]).first?["id"], .string("work"))
        let fallback = ConversationSidebar.AssistantRoster(metadata).conversation("older")
        XCTAssertEqual(fields(fallback)["machine_id"], .string("hub"))
    }

    func testOrdinaryPinsSeparateFromDirectionsWorkWithConversationTreeOffAndRespectCapability() throws {
        let classic = try value(#"{"directions":[{"id":"main","secretary":true},{"id":"lead","name":"Product","tasks":[{"id":"dir-task"}]}]}"#)
        let expanded = try value(#"{"directions":[{"id":"main","secretary":true},{"id":"lead","name":"Product","tasks":[{"id":"dir-task"}]}],"conversations":[{"id":"pin-a","running":true,"tasks":[{"id":"pin-task"}]}]}"#)
        let conversations = [
            try value(#"{"session_id":"main","assistant":true,"title":"Main"}"#),
            try value(#"{"session_id":"lead","assistant":true,"title":"Lead chat"}"#),
            try value(#"{"session_id":"bg","assistant":true,"title":"Background"}"#),
            try value(#"{"session_id":"pin-a","assistant":true,"title":"Pinned A","updated_at":"2026-01-01T10:00:00Z"}"#),
            try value(#"{"session_id":"pin-b","assistant":true,"title":"Pinned B","updated_at":"2026-01-02T10:00:00Z"}"#),
            try value(#"{"session_id":"recent-1","assistant":true,"title":"Recent 1","updated_at":"2026-01-03T10:00:00Z"}"#),
        ]
        // Roster includes conflicting pin entries for main, background_supervisor, and active direction:
        // only ordinary chats pin-b then pin-a (server pin order) survive into `pinned`.
        let supportedRoster = Value.record([
            "machine_id": .string("hub"),
            "main": .string("main"),
            "background_supervisor": .string("bg"),
            "leaders": .list([.string("lead")]),
            "conversation_pins_supported": .bool(true),
            "pinned_conversations": .list([
                .record(["conversation_id": .string("main"), "machine_id": .string("hub")]),
                .record(["conversation_id": .string("bg"), "machine_id": .string("hub")]),
                .record(["conversation_id": .string("lead"), "machine_id": .string("hub")]),
                .record(["conversation_id": .string("pin-b"), "machine_id": .string("hub")]),
                .record(["conversation_id": .string("pin-a"), "machine_id": .string("hub")]),
            ]),
            "conversations": .list(conversations),
        ])

        // Conversation tree OFF: ordinary pins still project from roster (without tree task children),
        // separate from directions.
        let treeOff = fields(project(classic: classic, expanded: expanded, enabled: false, assistant: supportedRoster))
        XCTAssertEqual(rows(treeOff["directions"]).compactMap { $0["id"]?.asString }, ["lead"])
        XCTAssertEqual(rows(treeOff["pinned"]).compactMap { $0["id"]?.asString }, ["pin-b", "pin-a"])
        XCTAssertEqual(rows(treeOff["pinned"]).compactMap { $0["title"]?.asString }, ["Pinned B", "Pinned A"])
        XCTAssertEqual(rows(rows(treeOff["pinned"]).last?["tasks"]), [])
        XCTAssertEqual(rows(treeOff["recent"]), [])

        // Conversation tree ON: ordinary pins stay in `pinned`, expand conversation-home tasks,
        // and never duplicate into `recent`.
        let treeOn = fields(project(classic: classic, expanded: expanded, enabled: true, assistant: supportedRoster))
        XCTAssertEqual(rows(treeOn["directions"]).compactMap { $0["id"]?.asString }, ["lead"])
        XCTAssertEqual(rows(treeOn["pinned"]).compactMap { $0["id"]?.asString }, ["pin-b", "pin-a"])
        XCTAssertEqual(rows(rows(treeOn["pinned"]).last?["tasks"]).map { $0["id"] }, [.string("pin-task")])
        XCTAssertEqual(rows(treeOn["recent"]).compactMap { $0["id"]?.asString }, ["recent-1"])

        // No direction tree at all (e.g. tree 404 or before load): ordinary pins still project.
        let treeNil = fields(project(classic: nil, expanded: nil, enabled: false, assistant: supportedRoster))
        XCTAssertEqual(rows(treeNil["directions"]), [])
        XCTAssertEqual(rows(treeNil["pinned"]).compactMap { $0["id"]?.asString }, ["pin-b", "pin-a"])

        // Unsupported hub/manager (`conversation_pins_supported` omitted or false): `pinned` is hidden,
        // directions stay intact, and chats stay in `recent`.
        let unsupportedRoster = Value.record([
            "machine_id": .string("hub"),
            "main": .string("main"),
            "background_supervisor": .string("bg"),
            "leaders": .list([.string("lead")]),
            "conversation_pins_supported": .bool(false),
            "pinned_conversations": .list([
                .record(["conversation_id": .string("pin-b"), "machine_id": .string("hub")]),
            ]),
            "conversations": .list(conversations),
        ])
        let legacy = fields(project(classic: classic, expanded: expanded, enabled: true, assistant: unsupportedRoster))
        XCTAssertEqual(rows(legacy["directions"]).compactMap { $0["id"]?.asString }, ["lead"])
        XCTAssertEqual(rows(legacy["pinned"]), [])
        XCTAssertEqual(rows(legacy["recent"]).compactMap { $0["id"]?.asString }, ["recent-1", "pin-b", "pin-a"])
    }

    @MainActor
    func testOrthogonalPinsCollapseToTwoSectionsAndPreserveDirectionTreesInPinnedAndRecent() throws {
        let expanded = try value(#"""
        {"directions":[
            {"id":"main","secretary":true},
            {"id":"lead-pin","name":"Roadmap","counts":{"needs_you":1},"tasks":[{"id":"pin-dir-task"}]},
            {"id":"lead-recent","name":"Quiet ops","counts":{"needs_you":2},"tasks":[{"id":"recent-dir-task"}]},
            {"id":"outside-dir","name":"External","external":true,"machine_id":"box","session_id":"ext","tasks":[{"id":"ext-task"}]}
        ],"conversations":[{"id":"chat-pin","running":true,"tasks":[{"id":"chat-pin-task"}]}]}
        """#)
        let conversations = [
            try value(#"{"session_id":"main","assistant":true,"title":"Main"}"#),
            try value(#"{"session_id":"bg","assistant":true,"title":"Background"}"#),
            try value(#"{"session_id":"lead-pin","assistant":true,"title":"Lead pin raw","updated_at":"2026-01-01T10:00:00Z"}"#),
            try value(#"{"session_id":"lead-recent","assistant":true,"title":"Lead recent raw","updated_at":"2026-01-01T08:00:00Z"}"#),
            try value(#"{"session_id":"chat-pin","assistant":true,"title":"Pinned Chat","updated_at":"2026-01-02T10:00:00Z"}"#),
            try value(#"{"session_id":"recent-1","assistant":true,"title":"Recent 1","updated_at":"2026-01-03T10:00:00Z"}"#),
        ]
        let orthogonalRoster = Value.record([
            "machine_id": .string("hub"),
            "main": .string("main"),
            "background_supervisor": .string("bg"),
            "leaders": .list([.string("lead-pin"), .string("lead-recent"), .string("outside-dir")]),
            "conversation_pins_supported": .bool(true),
            "conversation_pins_orthogonal": .bool(true),
            "pinned_conversations": .list([
                .record(["conversation_id": .string("main"), "machine_id": .string("hub")]),
                .record(["conversation_id": .string("bg"), "machine_id": .string("hub")]),
                .record(["conversation_id": .string("lead-pin"), "machine_id": .string("hub")]),
                .record(["conversation_id": .string("chat-pin"), "machine_id": .string("hub")]),
            ]),
            "conversations": .list(conversations),
        ])

        let conversationsValue = project(classic: expanded, expanded: expanded, enabled: true, assistant: orthogonalRoster)
        let projected = fields(conversationsValue)
        // Standalone Directions section is omitted in orthogonal mode.
        XCTAssertEqual(rows(projected["directions"]), [])
        // Pinned contains pinned direction + pinned ordinary chat (server order) + outside direction.
        let pinned = rows(projected["pinned"])
        XCTAssertEqual(pinned.compactMap { $0["id"]?.asString }, ["lead-pin", "chat-pin", "outside-dir"])
        XCTAssertEqual(pinned[0]["title"], .string("Roadmap"))
        XCTAssertEqual(pinned[0]["isDirection"], .bool(true))
        XCTAssertEqual(rows(pinned[0]["tasks"]).map { $0["id"] }, [.string("pin-dir-task")])
        XCTAssertEqual(pinned[1]["isDirection"], .bool(false))
        XCTAssertEqual(rows(pinned[1]["tasks"]).map { $0["id"] }, [.string("chat-pin-task")])
        XCTAssertEqual(pinned[2]["isDirection"], .bool(true))
        XCTAssertEqual(pinned[2]["path"], .string("/s/box/ext"))
        // Recent contains ordinary recent + unpinned direction with direction flag & expandable tasks.
        let recent = rows(projected["recent"])
        XCTAssertEqual(recent.compactMap { $0["id"]?.asString }, ["recent-1", "lead-recent"])
        XCTAssertEqual(recent[1]["title"], .string("Quiet ops"))
        XCTAssertEqual(recent[1]["isDirection"], .bool(true))
        XCTAssertEqual(rows(recent[1]["tasks"]).map { $0["id"] }, [.string("recent-dir-task")])

        // Changing only the placement must redraw both symbols without replacing the rows or closing their work.
        let profile = try loadBundledProfile()
        let libraries = profile.libraries()
        let document = try Document(data: profile.compile("sidebar", libraries: libraries).encoded())
        let sidebar = LoomRuntime(document: document, libraries: libraries, trust: .app)
        sidebar.set("conversations", conversationsValue)
        sidebar.set("openWork", .list([.string("chat-lead-pin")]))
        // As on the web, the direction badge trails the row's title; the row keeps its own glyph or state dot.
        let direction = "arrow.triangle.turn.up.right.diamond"
        XCTAssertEqual(sidebar.value(of: "directionMarkVisible"), .bool(false))
        for visible in [false, true, false] {
            sidebar.set("directionMarkVisible", .bool(visible))
            _ = sidebar.flush()
            var badges: [String: String] = [:]
            var rowsShown: Set<String> = []
            var taskVisible = false
            sidebar.root.forEachDescendant { node in
                if node.style.id == "task-chat-lead-pin-pin-dir-task" { taskVisible = true }
                if node.style.id.hasPrefix("chat-") { rowsShown.insert(node.style.id) }
                if node.style.id.hasPrefix("direction-"), node.kind == .image { badges[node.style.id] = node.style.image }
            }
            XCTAssertTrue(rowsShown.isSuperset(of: ["chat-lead-pin", "chat-lead-recent", "chat-chat-pin", "chat-outside-dir"]))
            XCTAssertEqual(badges["direction-lead-pin"], visible ? direction : nil)
            XCTAssertEqual(badges["direction-lead-recent"], visible ? direction : nil)
            XCTAssertNil(badges["direction-chat-pin"])
            XCTAssertEqual(badges["direction-outside-dir"], direction)
            XCTAssertTrue(taskVisible)
        }

        // Classic tree off still keeps unpinned conversation-backed directions visible in Recent.
        let treeOff = fields(project(classic: expanded, expanded: expanded, enabled: false, assistant: orthogonalRoster))
        XCTAssertEqual(rows(treeOff["directions"]), [])
        XCTAssertEqual(rows(treeOff["pinned"]).compactMap { $0["id"]?.asString }, ["lead-pin", "chat-pin", "outside-dir"])
        XCTAssertEqual(rows(treeOff["recent"]).compactMap { $0["id"]?.asString }, ["lead-recent"])
    }

    @MainActor
    func testDirectionBadgeSettingsPreviewAndOrthogonalPinPrerequisiteOnMac() throws {
        let unsupported = ConversationSidebar.AssistantRoster(Value.record([
            "conversation_pins_supported": .bool(true),
            "conversation_pins_orthogonal": .bool(false),
        ]))
        XCTAssertFalse(unsupported.supportsOrthogonalConversationPins)
        let missingPinsSupport = ConversationSidebar.AssistantRoster(Value.record([
            "conversation_pins_supported": .bool(false),
            "conversation_pins_orthogonal": .bool(true),
        ]))
        XCTAssertFalse(missingPinsSupport.supportsOrthogonalConversationPins)
        let supported = ConversationSidebar.AssistantRoster(Value.record([
            "conversation_pins_supported": .bool(true),
            "conversation_pins_orthogonal": .bool(true),
        ]))
        XCTAssertTrue(supported.supportsOrthogonalConversationPins)

        let profile = try loadBundledProfile()
        let libraries = profile.libraries()
        let document = try Document(data: profile.compile("settings", libraries: libraries).encoded())
        let runtime = LoomRuntime(document: document, libraries: libraries, trust: .app)
        runtime.set("openLayoutRegion", .string("core/navigation.sidebar-conversations"))

        func setLayout(visibility: String, available: Bool) {
            runtime.set("secondaryLayout", .list([.record([
                "id": .string("core/navigation.sidebar-conversations"),
                "title": .string("Layout.ConversationRows"),
                "status": .string("ready"),
                "feedback": .string(""),
                "hasOverride": .bool(visibility == "pinned"),
                "available": .bool(available),
                "actions": .list([.record([
                    "id": .string("core/navigation.conversation-row-direction-badge"),
                    "visibility": .string(visibility),
                    "allowsMore": .bool(false),
                    "available": .bool(available),
                    "unavailableReason": .string(available ? "" : ConversationSidebar.directionBadgeUnavailableReasonKey),
                    "status": .string("ready"),
                ])]),
            ])]))
            _ = runtime.flush()
        }

        func node(id: String) -> LoomCore.Element? {
            var match: LoomCore.Element?
            runtime.root.forEachDescendant { if $0.style.id == id { match = $0 } }
            return match
        }

        func images(in root: LoomCore.Element?) -> [String] {
            var found: [String] = []
            root?.forEachDescendant { if $0.kind == .image, !$0.style.image.isEmpty { found.append($0.style.image) } }
            return found
        }

        // Available + hidden: Before panel selected, After panel unselected, control enabled, no unavailable note.
        setLayout(visibility: "hidden", available: true)
        XCTAssertEqual(node(id: "placement-core/navigation.conversation-row-direction-badge")?.style.disabled, false)
        XCTAssertNil(node(id: "placement-unavailable-core/navigation.conversation-row-direction-badge"))
        let hiddenCard = try XCTUnwrap(node(id: "direction-badge-preview-hidden"))
        let shownCard = try XCTUnwrap(node(id: "direction-badge-preview-shown"))
        XCTAssertEqual(images(in: hiddenCard), ["checkmark", "pin", "bubble.left"])
        XCTAssertEqual(images(in: shownCard), ["arrow.triangle.turn.up.right.diamond", "arrow.triangle.turn.up.right.diamond"])

        // Available + shown: After panel selected immediately without changing sample icons.
        setLayout(visibility: "pinned", available: true)
        XCTAssertEqual(images(in: node(id: "direction-badge-preview-hidden")), ["pin", "bubble.left"])
        XCTAssertEqual(images(in: node(id: "direction-badge-preview-shown")),
                       ["checkmark", "arrow.triangle.turn.up.right.diamond", "arrow.triangle.turn.up.right.diamond"])

        // Unavailable: control & restore disabled, prerequisite explanation visible, neither preview panel selected.
        setLayout(visibility: "pinned", available: false)
        XCTAssertEqual(node(id: "placement-core/navigation.conversation-row-direction-badge")?.style.disabled, true)
        XCTAssertEqual(node(id: "restore-core/navigation.sidebar-conversations")?.style.disabled, true)
        XCTAssertNotNil(node(id: "placement-unavailable-core/navigation.conversation-row-direction-badge"))
        XCTAssertEqual(images(in: node(id: "direction-badge-preview-hidden")), ["pin", "bubble.left"])
        XCTAssertEqual(images(in: node(id: "direction-badge-preview-shown")),
                       ["arrow.triangle.turn.up.right.diamond", "arrow.triangle.turn.up.right.diamond"])
    }

    func testFoldedSessionsAreTheirParentsRowWhileItIsListedHere() throws {
        let rowsSent = try value(#"""
        [{"machine_id":"m","session_id":"lead","state":"idle","children":{"total":2,"working":1,"needs_you":0}},
         {"machine_id":"m","session_id":"helper","state":"working","folded_under":"lead","folded_as":"worker"},
         {"machine_id":"m2","session_id":"far","state":"idle","folded_under":"lead","folded_under_machine_id":"m"},
         {"machine_id":"m","session_id":"orphan","state":"unread","folded_under":"gone"}]
        """#).asList ?? []
        let shown = fields(project(expanded: nil, enabled: true, sessions: rowsSent))
        XCTAssertEqual(rows(shown["agents"]).map { $0["id"] }, [.string("/s/m/orphan"), .string("/s/m/lead")])
        XCTAssertEqual(rows(shown["agents"]).map { $0["state"] }, [.string("unread"), .string("working")])
        // A parent a chat already carries shows only itself there, so its helper keeps a row.
        let tree = try value(#"{"directions":[{"id":"main","secretary":true,"sessions":[{"machine_id":"m","session_id":"lead","state":"working"}]}]}"#)
        let held = fields(project(expanded: tree, enabled: true, sessions: Array(rowsSent.prefix(2))))
        XCTAssertEqual(rows(held["agents"]).map { $0["id"] }, [.string("/s/m/helper")])
    }

    private func agent(_ id: String, state: String, view: LoomRecord = [:]) -> Value {
        .record(["machine_id": .string("m"), "session_id": .string(id), "title": .string("Agent \(id)"),
                 "state": .string(state), "view": .record(view)])
    }

    private func value(_ json: String) throws -> Value { try ValueJSON.value(data: Data(json.utf8)) }

    private func fields(_ value: Value?) -> LoomRecord {
        guard case .record(let record) = value else { return [:] }
        return record
    }

    private func rows(_ value: Value?) -> [LoomRecord] { (value?.asList ?? []).map { fields($0) } }

    private func project(classic: Value? = nil, expanded: Value?, enabled: Bool, sessions: [Value] = [],
                         current: String? = nil, assistant: Value? = nil) -> Value {
        ConversationSidebar.project(classic: classic, expanded: expanded, enabled: enabled, sessions: sessions,
                                    current: current, assistant: assistant.map(ConversationSidebar.AssistantRoster.init))
    }
}
