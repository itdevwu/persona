import Foundation
import LoomCore
import LoomCompiler
import XCTest
@testable import PersonaMacKit
@testable import PersonaMacLoom

/// Drives `loadPipelines()` through the real Mac `HubClient` route boundary. Core fixtures are built from the exact
/// TaskSummary and taskDetailRow fields in server/internal/assistantwire/task_core_gen.go and
/// server/internal/assistant/task_read_detail.go; no legacy conversation_id/direction_id is invented for a Core detail.
final class PipelineTaskReadTests: XCTestCase {
    private typealias Answer = (status: Int, body: String, headers: [String: String])
    private static let updatedAt = "2026-12-23T00:00:00Z"

    private final class Transport: HubTransporting {
        var requests: [URLRequest] = []
        var answers: [Answer]
        var firstDetailDelay: TimeInterval = 0
        private var detailRequests = 0

        init(_ answers: [Answer]) {
            self.answers = answers
        }

        func enqueue(_ newAnswers: [Answer]) {
            answers.append(contentsOf: newAnswers)
        }

        func send(_ request: URLRequest) async throws -> (Data, HTTPURLResponse) {
            requests.append(request)
            let isDetail = request.url?.path.hasPrefix("/api/v1/tasks/") == true
            if isDetail { detailRequests += 1 }
            guard !answers.isEmpty else { throw HubError.unreachable("no answer") }
            let answer = answers.removeFirst()
            if isDetail && detailRequests == 1 && firstDetailDelay > 0 {
                try await Task.sleep(nanoseconds: UInt64(firstDetailDelay * 1_000_000_000))
            }
            let response = HTTPURLResponse(url: request.url!, statusCode: answer.status, httpVersion: nil,
                                           headerFields: answer.headers.isEmpty ? nil : answer.headers)!
            return (Data(answer.body.utf8), response)
        }
    }

    @MainActor
    private func spin(until condition: () -> Bool) {
        let deadline = Date().addingTimeInterval(5)
        while !condition() && Date() < deadline {
            RunLoop.main.run(until: Date().addingTimeInterval(0.005))
        }
    }

    private func record(_ value: Value?) -> LoomRecord {
        guard case let .record(fields) = value else { return [:] }
        return fields
    }

    private func queryItems(_ request: URLRequest) -> [String: String] {
        let items = URLComponents(url: request.url!, resolvingAgainstBaseURL: false)?.queryItems ?? []
        return Dictionary(uniqueKeysWithValues: items.compactMap { item in
            item.value.map { (item.name, $0) }
        })
    }

    private func json(_ object: [String: Any]) throws -> String {
        String(decoding: try JSONSerialization.data(withJSONObject: object), as: UTF8.self)
    }

    private func answer(_ object: [String: Any], status: Int = 200,
                        headers: [String: String] = [:]) throws -> Answer {
        (status, try json(object), headers)
    }

    private func assistantAnswer(main: String = "main-1", leaders: [String] = []) throws -> Answer {
        try answer(["collaboration_roles": true, "main": main, "leaders": leaders])
    }

    private func taskSummary(
        id: String,
        manager: String = "work",
        phase: String = "needs_you",
        updatedAt: String = PipelineTaskReadTests.updatedAt,
        effectiveDirection: String? = nil,
        askPending: Bool = false,
        needsKind: String? = nil,
        rolePipeline: [String: Any]? = nil
    ) -> [String: Any] {
        var row: [String: Any] = [
            "id": id,
            "manager": manager,
            "title": "Task \(id)",
            "phase": phase,
            "updated_at": updatedAt,
            "created_at": updatedAt,
        ]
        if let effectiveDirection { row["effective_direction_id"] = effectiveDirection }
        if askPending { row["ask_pending"] = true }
        if let needsKind { row["needs"] = ["kind": needsKind, "since": updatedAt] }
        if let rolePipeline { row["role_pipeline"] = rolePipeline }
        return row
    }

    private func rolePipeline(state: String = "running") -> [String: Any] {
        [
            "state": state,
            "current": 0,
            "total": 1,
            "rework_rounds": 0,
            "max_rework_rounds": 2,
            "stages": [],
            "updated_at": PipelineTaskReadTests.updatedAt,
        ]
    }

    private func taskDetail(
        id: String,
        phase: String = "needs_you",
        updatedAt: String = PipelineTaskReadTests.updatedAt,
        origin: String? = "main-1",
        effectiveDirection: String? = nil,
        supervisor: String? = nil,
        supervisionState: String? = nil,
        askOutcome: String? = nil,
        forBriefing: Bool = false,
        externalStatus: String? = nil,
        startError: String? = nil,
        needsKind: String? = nil,
        rolePipeline: [String: Any]? = nil
    ) -> [String: Any] {
        var row = taskSummary(
            id: id,
            phase: phase,
            updatedAt: updatedAt,
            effectiveDirection: effectiveDirection,
            askPending: askOutcome != nil,
            needsKind: needsKind,
            rolePipeline: rolePipeline
        )
        // taskDetailRow's own required fields; agents is always a non-nil slice and quiet has no omitempty.
        row["notes"] = ""
        row["quiet"] = false
        row["agents"] = []
        if let origin { row["origin"] = origin }
        if let supervisor { row["supervision"] = supervision(supervisor: supervisor, state: supervisionState ?? "accepted", at: updatedAt) }
        if let supervisionState {
            row["supervision"] = supervision(supervisor: supervisor ?? origin ?? "main-1", state: supervisionState, at: updatedAt)
        }
        if let askOutcome {
            var ask: [String: Any] = [
                "outcome": askOutcome,
                "verdict": "",
                "asked_at": updatedAt,
            ]
            if forBriefing { ask["for_briefing"] = true }
            row["ask"] = ask
        }
        if let externalStatus {
            row["external_run"] = [
                "source": "muse",
                "run_id": "run-\(id)",
                "status": externalStatus,
                "updated_at": updatedAt,
            ]
        }
        if let startError { row["start_error"] = startError }
        return row
    }

    private func supervision(supervisor: String, state: String, at: String) -> [String: Any] {
        [
            "supervisor": supervisor,
            "done_when": [],
            "criteria": [],
            "state": state,
            "round": 0,
            "reviews": [],
            "updated_at": at,
        ]
    }

    private func detailAnswer(_ task: [String: Any]) throws -> Answer {
        try answer([
            "task": task,
            "criteria": [],
            "rounds": [],
            "decisions": [],
        ])
    }

    private func taskListAnswer(_ tasks: [[String: Any]]) throws -> Answer {
        let needsYou = tasks.filter { ($0["phase"] as? String) == "needs_you" }.count
        return try answer([
            "tasks": tasks,
            "counts": ["open": tasks.count, "closed": 0, "needs_you": needsYou],
        ], headers: [HubTodoRoutePolicy.taskOwnerRowsHeader: "1"])
    }

    @MainActor
    private func runPipelineRead(
        features: [String] = ["tasks_contracts_v1"],
        answers: [Answer],
        expectedRows: Int = 1,
        selectedChat: String? = nil,
        knownConversations: [String] = [],
        firstDetailDelay: TimeInterval = 0
    ) throws -> (LoomRuntime, Transport) {
        let profile = try loadBundledProfile()
        let libs = profile.libraries()
        let transport = Transport(answers)
        transport.firstDetailDelay = firstDetailDelay
        let client = HubClient(base: URL(string: "https://hub.example.com")!, token: "t", transport: transport)
        client.noteHello(features: features)
        libs.implementAsync("hub.get") { args, call in
            guard let path = args.first?.asString else {
                call.fail(.string("bad_path"))
                return
            }
            let manager = args.count > 1 ? args[1].asString : nil
            Task { @MainActor in
                do {
                    let data = try await client.get(path, manager: manager?.isEmpty == true ? nil : manager)
                    call.reply(try ValueJSON.value(data: data))
                } catch {
                    call.fail(.string("unreachable"))
                }
            }
        }
        let document = try Document(data: profile.compile("persona", libraries: libs).encoded())
        let runtime = LoomRuntime(document: document, libraries: libs, trust: .app)
        if let selectedChat {
            var ids = ["main-1", selectedChat] + knownConversations
            var seen = Set<String>()
            ids = ids.filter { seen.insert($0).inserted }
            runtime.set("chats", .list(ids.map {
                .record(["machine_id": .string("hub"), "session_id": .string($0),
                         "title": .string($0), "assistant": .bool(true)])
            }))
            runtime.set("selected", .record(["machine_id": .string("hub"), "session_id": .string(selectedChat),
                                             "title": .string(selectedChat), "is_main": .bool(selectedChat == "main-1")]))
        }
        XCTAssertTrue(runtime.handle("loadPipelines"))
        spin { (runtime.value(of: "todos")?.asList?.count ?? 0) == expectedRows }
        return (runtime, transport)
    }

    @MainActor
    private func row(_ id: String, in runtime: LoomRuntime) -> LoomRecord? {
        let rows = runtime.value(of: "todos")?.asList ?? []
        guard let value = rows.first(where: { record($0)["id"] == .string(id) }) else { return nil }
        return record(value)
    }

    @MainActor
    private func node(_ id: String, in runtime: LoomRuntime) -> LoomCore.Element? {
        var match: LoomCore.Element?
        runtime.root.forEachDescendant { if $0.style.id == id { match = $0 } }
        return match
    }

    private func detailRequestCount(_ transport: Transport) -> Int {
        transport.requests.filter { $0.url?.path.hasPrefix("/api/v1/tasks/") == true }.count
    }

    @MainActor
    private func waitForDetails(_ ids: [String], in runtime: LoomRuntime) {
        spin {
            ids.allSatisfy { id in
                row(id, in: runtime)?["pipeline_detail_ready"] == .bool(true)
            }
        }
        for id in ids {
            XCTAssertEqual(row(id, in: runtime)?["pipeline_detail_ready"], .bool(true), "detail for \(id) was not applied")
        }
    }

    @MainActor
    func testCoreListUsesRealDetailFieldsWithoutInventingConversationKeys() throws {
        let pipeline = rolePipeline()
        let summary = taskSummary(id: "p1", phase: "needs_you", effectiveDirection: "dir-1",
                                  askPending: true, needsKind: "decision", rolePipeline: pipeline)
        let detail = taskDetail(id: "p1", effectiveDirection: "dir-1", supervisor: "main-1",
                                supervisionState: "needs_user", askOutcome: "decide",
                                needsKind: "decision", rolePipeline: pipeline)
        let (runtime, transport) = try runPipelineRead(answers: [
            assistantAnswer(),
            taskListAnswer([summary]),
            detailAnswer(detail),
        ])

        waitForDetails(["p1"], in: runtime)
        XCTAssertEqual(transport.requests.map { $0.url?.path }, [
            "/api/v1/assistant",
            "/api/v1/tasks",
            "/api/v1/tasks/p1",
        ])
        XCTAssertEqual(queryItems(transport.requests[1])["include"], "owner_rows")
        XCTAssertEqual(transport.requests[2].value(forHTTPHeaderField: "X-Persona-Manager"), "work")
        let row = try XCTUnwrap(self.row("p1", in: runtime))
        XCTAssertEqual(row["id"], .string("p1"))
        XCTAssertEqual(row["origin"], .string("main-1"))
        XCTAssertEqual(row["effective_direction_id"], .string("dir-1"))
        XCTAssertNil(row["conversation_id"], "taskDetailRow has no conversation_id; absence must stay absent")
        XCTAssertNil(row["direction_id"], "taskDetailRow has no legacy direction_id; use effective_direction_id")
        XCTAssertNotNil(row["supervision"])
        XCTAssertNotNil(row["ask"])
        XCTAssertEqual(row["agents"], .list([]))
    }

    @MainActor
    func testPreHandlerMissingRouteFallsBackExactlyOnceToLegacyList() throws {
        let (runtime, transport) = try runPipelineRead(answers: [
            try assistantAnswer(),
            (404, "404 page not found\n", [:]),
            try answer(["todos": [[
                "id": "legacy-1",
                "title": "Legacy decision",
                "created_at": PipelineTaskReadTests.updatedAt,
                "updated_at": PipelineTaskReadTests.updatedAt,
                "done_at": NSNull(),
                "origin": "main-1",
                "view": ["section": "needs_you", "reason": "owner_decides"],
            ]]]),
        ])

        XCTAssertEqual(transport.requests.map { $0.url?.path }, [
            "/api/v1/assistant",
            "/api/v1/tasks",
            "/api/v1/todos",
        ])
        XCTAssertEqual(queryItems(transport.requests[1])["include"], "owner_rows")
        XCTAssertNil(transport.requests[2].url?.query)
        let row = try XCTUnwrap(self.row("legacy-1", in: runtime))
        XCTAssertEqual(row["origin"], .string("main-1"))
        XCTAssertNotNil(row["view"], "a converted legacy row keeps its rich scoping and briefing fields")
    }

    @MainActor
    func testCorePendingExcludesAwaitsReplyAndBriefingButKeepsOtherUrgentRequests() throws {
        let ids = ["now", "held", "reply", "external", "tool", "supervised"]
        let summaries = [
            taskSummary(id: "now", askPending: true, needsKind: "decision"),
            taskSummary(id: "held", askPending: true, needsKind: "decision"),
            taskSummary(id: "reply"),
            taskSummary(id: "external"),
            taskSummary(id: "tool", needsKind: "tool"),
            taskSummary(id: "supervised"),
        ]
        let details = [
            taskDetail(id: "now", askOutcome: "decide", needsKind: "decision"),
            taskDetail(id: "held", askOutcome: "decide", forBriefing: true, needsKind: "decision"),
            taskDetail(id: "reply"),
            taskDetail(id: "external", externalStatus: "waiting"),
            taskDetail(id: "tool", needsKind: "tool"),
            taskDetail(id: "supervised", supervisionState: "needs_user"),
        ]
        var answers = [try assistantAnswer(), try taskListAnswer(summaries)]
        answers.append(contentsOf: try details.map { try detailAnswer($0) })
        let (runtime, _) = try runPipelineRead(answers: answers, expectedRows: ids.count, selectedChat: "main-1")
        waitForDetails(ids, in: runtime)
        _ = runtime.flush()

        for id in ["now", "external", "tool", "supervised"] {
            XCTAssertNotNil(node("pending-\(id)", in: runtime), "\(id) is an immediate request")
        }
        XCTAssertNil(node("pending-held", in: runtime), "a briefing-held decision stays in Can wait")
        XCTAssertNil(node("pending-reply", in: runtime), "awaits_reply is can_wait and must not enter the immediate strip/count")
        XCTAssertNotNil(node("pending-tasks", in: runtime))
    }

    @MainActor
    func testCoreDetailOwnershipKeepsAnotherConversationOutOfMainPendingStrip() throws {
        let ids = ["other-origin", "other-supervisor"]
        let summaries = ids.map {
            taskSummary(id: $0, effectiveDirection: "dir-other", askPending: true, needsKind: "decision")
        }
        let details = [
            taskDetail(id: "other-origin", origin: "other-1", effectiveDirection: "dir-other",
                       askOutcome: "decide", needsKind: "decision"),
            taskDetail(id: "other-supervisor", origin: nil, effectiveDirection: "dir-other",
                       supervisor: "other-1", supervisionState: "needs_user",
                       askOutcome: "decide", needsKind: "decision"),
        ]
        var answers = [try assistantAnswer(), try taskListAnswer(summaries)]
        answers.append(contentsOf: try details.map { try detailAnswer($0) })

        let (mainRuntime, _) = try runPipelineRead(
            answers: answers, expectedRows: ids.count, selectedChat: "main-1", knownConversations: ["other-1"])
        waitForDetails(ids, in: mainRuntime)
        _ = mainRuntime.flush()
        for id in ids {
            XCTAssertNil(node("pending-\(id)", in: mainRuntime),
                         "origin/supervision prove this task has another conversation's home")
        }
        let originRow = try XCTUnwrap(self.row("other-origin", in: mainRuntime))
        XCTAssertEqual(originRow["origin"], .string("other-1"))
        let supervisorRow = try XCTUnwrap(self.row("other-supervisor", in: mainRuntime))
        XCTAssertNil(supervisorRow["origin"])
        XCTAssertNotNil(supervisorRow["supervision"])

        let (otherRuntime, _) = try runPipelineRead(
            answers: answers, expectedRows: ids.count, selectedChat: "other-1", knownConversations: ["other-1"])
        waitForDetails(ids, in: otherRuntime)
        _ = otherRuntime.flush()
        for id in ids {
            XCTAssertNotNil(node("pending-\(id)", in: otherRuntime),
                            "the same real ownership fields place the request in its own conversation")
        }
    }

    @MainActor
    func testUnchangedDetailIsCachedAndChangedUpdatedAtRefetches() throws {
        let firstSummary = taskSummary(id: "cache-1", askPending: true, needsKind: "decision")
        let firstDetail = taskDetail(id: "cache-1", askOutcome: "decide", needsKind: "decision")
        let (runtime, transport) = try runPipelineRead(answers: [
            try assistantAnswer(),
            try taskListAnswer([firstSummary]),
            try detailAnswer(firstDetail),
        ])
        waitForDetails(["cache-1"], in: runtime)
        XCTAssertEqual(detailRequestCount(transport), 1)

        transport.enqueue([
            try assistantAnswer(),
            try taskListAnswer([firstSummary]),
        ])
        XCTAssertTrue(runtime.handle("loadPipelines"))
        spin { transport.requests.filter { $0.url?.path == "/api/v1/tasks" }.count == 2 }
        RunLoop.main.run(until: Date().addingTimeInterval(0.15))
        XCTAssertEqual(detailRequestCount(transport), 1, "same id/manager/updated_at must reuse the cached detail")

        let changedAt = "2026-12-23T01:00:00Z"
        let changedSummary = taskSummary(id: "cache-1", updatedAt: changedAt, askPending: true, needsKind: "decision")
        let changedDetail = taskDetail(id: "cache-1", updatedAt: changedAt, askOutcome: "decide", needsKind: "decision")
        transport.enqueue([
            try assistantAnswer(),
            try taskListAnswer([changedSummary]),
            try detailAnswer(changedDetail),
        ])
        XCTAssertTrue(runtime.handle("loadPipelines"))
        spin { detailRequestCount(transport) == 2 }
        waitForDetails(["cache-1"], in: runtime)
        XCTAssertEqual(self.row("cache-1", in: runtime)?["updated_at"], .string(changedAt))
        XCTAssertEqual(detailRequestCount(transport), 2)
    }

    @MainActor
    func testOneRefreshStartsAtMostThirtyNewDetailRequests() throws {
        let summaries = (0..<35).map { taskSummary(id: "p\($0)") }
        let details = try (0..<30).map { try detailAnswer(taskDetail(id: "p\($0)")) }
        var answers = [try assistantAnswer(), try taskListAnswer(summaries)]
        answers.append(contentsOf: details)
        let (runtime, transport) = try runPipelineRead(answers: answers, expectedRows: summaries.count)

        spin { (runtime.value(of: "pipelineDetailCache")?.asList?.count ?? 0) == 30 }
        RunLoop.main.run(until: Date().addingTimeInterval(0.15))
        XCTAssertEqual(detailRequestCount(transport), 30)
        XCTAssertEqual(runtime.value(of: "todos")?.asList?.count, 35)
    }

    @MainActor
    func testSummariesPaintBeforeSlowDetailArrives() throws {
        let summary = taskSummary(id: "slow", askPending: true, needsKind: "decision")
        let detail = taskDetail(id: "slow", askOutcome: "decide", needsKind: "decision")
        let (runtime, _) = try runPipelineRead(answers: [
            try assistantAnswer(),
            try taskListAnswer([summary]),
            try detailAnswer(detail),
        ], firstDetailDelay: 0.3)

        XCTAssertNotEqual(self.row("slow", in: runtime)?["pipeline_detail_ready"], .bool(true),
                          "todos must be published from summaries before the detail response")
        XCTAssertEqual(self.row("slow", in: runtime)?["id"], .string("slow"))
        waitForDetails(["slow"], in: runtime)
    }

    @MainActor
    func testLateDetailFromStaleGenerationCannotOverwriteNewerRefresh() throws {
        let summary = taskSummary(id: "gen-1", askPending: true, needsKind: "decision")
        let staleDetail = taskDetail(id: "gen-1", origin: "stale-1", askOutcome: "decide", needsKind: "decision")
        let freshDetail = taskDetail(id: "gen-1", origin: "fresh-1", askOutcome: "decide", needsKind: "decision")
        let (runtime, transport) = try runPipelineRead(answers: [
            try assistantAnswer(),
            try taskListAnswer([summary]),
            try detailAnswer(staleDetail),
        ], firstDetailDelay: 0.35)
        spin { detailRequestCount(transport) == 1 }

        transport.enqueue([
            try assistantAnswer(),
            try taskListAnswer([summary]),
            try detailAnswer(freshDetail),
        ])
        XCTAssertTrue(runtime.handle("loadPipelines"))
        spin { self.row("gen-1", in: runtime)?["origin"] == .string("fresh-1") }
        XCTAssertEqual(self.row("gen-1", in: runtime)?["origin"], .string("fresh-1"))

        // Let the first generation's delayed answer arrive after the fresh row was published.
        RunLoop.main.run(until: Date().addingTimeInterval(0.45))
        XCTAssertEqual(self.row("gen-1", in: runtime)?["origin"], .string("fresh-1"),
                       "a late response from an obsolete refresh must not write todos or the cache")
    }

    @MainActor
    func testNMinusOneHelloUsesTheLegacyListDirectlyWithoutDetailFanOut() throws {
        let (runtime, transport) = try runPipelineRead(features: [], answers: [
            try assistantAnswer(),
            try answer(["todos": [[
                "id": "old-1",
                "title": "Old task",
                "created_at": PipelineTaskReadTests.updatedAt,
                "updated_at": PipelineTaskReadTests.updatedAt,
                "done_at": NSNull(),
                "origin": "main-1",
                "view": ["section": "working", "reason": "agent_running"],
                "role_pipeline": ["state": "running", "current": 0, "total": 1, "stages": []],
            ]]]),
        ])

        XCTAssertEqual(transport.requests.map { $0.url?.path }, [
            "/api/v1/assistant",
            "/api/v1/todos",
        ])
        let row = try XCTUnwrap(self.row("old-1", in: runtime))
        XCTAssertNotNil(row["role_pipeline"])
    }
}
