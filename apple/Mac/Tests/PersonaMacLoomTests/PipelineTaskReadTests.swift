import Foundation
import LoomCore
import LoomCompiler
import XCTest
@testable import PersonaMacKit
@testable import PersonaMacLoom

/// Drives `loadPipelines()` through the real Mac `HubClient` route boundary. The screen asks for Core Task summaries;
/// the client verifies owner-row honoring and performs at most one guarded legacy replay for a pre-handler refusal.
final class PipelineTaskReadTests: XCTestCase {
    private final class Transport: HubTransporting {
        var requests: [URLRequest] = []
        var answers: [(status: Int, body: String, headers: [String: String])]

        init(_ answers: [(Int, String, [String: String])]) {
            self.answers = answers.map { ($0.0, $0.1, $0.2) }
        }

        func send(_ request: URLRequest) async throws -> (Data, HTTPURLResponse) {
            requests.append(request)
            guard !answers.isEmpty else { throw HubError.unreachable("no answer") }
            let answer = answers.removeFirst()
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

    @MainActor
    private func runPipelineRead(
        features: [String],
        answers: [(Int, String, [String: String])],
        expectedRows: Int = 1,
        mainSelected: Bool = false
    ) throws -> (LoomRuntime, Transport) {
        let profile = try loadBundledProfile()
        let libs = profile.libraries()
        let transport = Transport(answers)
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
        if mainSelected {
            runtime.set("chats", .list([
                .record(["machine_id": .string("hub"), "session_id": .string("main-1"),
                         "title": .string("Persona"), "assistant": .bool(true), "is_main": .bool(true)]),
            ]))
            runtime.set("selected", .record(["machine_id": .string("hub"), "session_id": .string("main-1"),
                                             "title": .string("Persona"), "is_main": .bool(true)]))
        }
        XCTAssertTrue(runtime.handle("loadPipelines"))
        spin { (runtime.value(of: "todos")?.asList?.count ?? 0) == expectedRows }
        return (runtime, transport)
    }

    @MainActor
    func testCoreListIsUsedAndActivePipelineDetailRestoresChatScopingFields() throws {
        let ownerRows = [HubTodoRoutePolicy.taskOwnerRowsHeader: "1"]
        let (runtime, transport) = try runPipelineRead(
            features: ["tasks_contracts_v1"],
            answers: [
                (200, #"{"collaboration_roles":true,"main":"main-1","leaders":[]}"#, [:]),
                (200, #"{"tasks":[{"id":"p1","title":"Fix login","manager":"work","phase":"working","ask_pending":true,"effective_direction_id":"dir-1","role_pipeline":{"state":"running","current":0,"total":1,"stages":[]}}]}"#, ownerRows),
                (200, #"{"task":{"id":"p1","phase":"working","origin":"main-1","conversation_id":"conv-1","direction_id":"dir-1","supervision":{"supervisor":"main-1","state":"needs_user"},"ask":{"outcome":"decide","for_briefing":false}}}"#, [:]),
            ]
        )

        XCTAssertEqual(transport.requests.map { $0.url?.path }, [
            "/api/v1/assistant",
            "/api/v1/tasks",
            "/api/v1/tasks/p1",
        ])
        XCTAssertEqual(queryItems(transport.requests[1])["include"], "owner_rows")
        XCTAssertEqual(transport.requests[2].value(forHTTPHeaderField: "X-Persona-Manager"), "work")
        let rows = try XCTUnwrap(runtime.value(of: "todos")?.asList)
        let row = record(rows.first)
        XCTAssertEqual(row["id"], .string("p1"))
        XCTAssertEqual(row["origin"], .string("main-1"))
        XCTAssertEqual(row["conversation_id"], .string("conv-1"))
        XCTAssertEqual(row["direction_id"], .string("dir-1"))
        XCTAssertNotNil(row["supervision"])
        XCTAssertNotNil(row["ask"])
    }

    @MainActor
    func testPreHandlerMissingRouteFallsBackExactlyOnceToLegacyList() throws {
        let (runtime, transport) = try runPipelineRead(
            features: ["tasks_contracts_v1"],
            answers: [
                (200, #"{"collaboration_roles":true,"main":"main-1","leaders":[]}"#, [:]),
                (404, "404 page not found\n", [:]),
                (200, #"{"todos":[{"id":"legacy-1","title":"Legacy decision","phase":"working","origin":"main-1","view":{"section":"needs_you","reason":"owner_decides"}}]}"#, [:]),
            ]
        )

        XCTAssertEqual(transport.requests.map { $0.url?.path }, [
            "/api/v1/assistant",
            "/api/v1/tasks",
            "/api/v1/todos",
        ])
        XCTAssertEqual(queryItems(transport.requests[1])["include"], "owner_rows")
        XCTAssertNil(transport.requests[2].url?.query)
        let row = record(try XCTUnwrap(runtime.value(of: "todos")?.asList).first)
        XCTAssertEqual(row["id"], .string("legacy-1"))
        XCTAssertEqual(row["origin"], .string("main-1"))
        XCTAssertNotNil(row["view"], "a converted legacy row keeps its rich scoping and briefing fields")
    }

    @MainActor
    func testCoreNeedsYouUsesPhaseAndStillHidesBriefingHeldDecision() throws {
        let ownerRows = [HubTodoRoutePolicy.taskOwnerRowsHeader: "1"]
        let (runtime, _) = try runPipelineRead(
            features: ["tasks_contracts_v1"],
            answers: [
                (200, #"{"collaboration_roles":true,"main":"main-1","leaders":[]}"#, [:]),
                (200, #"{"tasks":[{"id":"now","title":"Choose rollout","phase":"needs_you"},{"id":"held","title":"Pick window","phase":"needs_you"}]}"#, ownerRows),
                (200, #"{"task":{"id":"now","origin":"main-1","ask":{"outcome":"decide","for_briefing":false}}}"#, [:]),
                (200, #"{"task":{"id":"held","origin":"main-1","ask":{"outcome":"decide","for_briefing":true}}}"#, [:]),
            ],
            expectedRows: 2,
            mainSelected: true
        )
        _ = runtime.flush()
        func node(_ id: String) -> LoomCore.Element? {
            var match: LoomCore.Element?
            runtime.root.forEachDescendant { if $0.style.id == id { match = $0 } }
            return match
        }
        XCTAssertNotNil(node("pending-now"))
        XCTAssertNil(node("pending-held"), "a briefing-held decision stays in Can wait, not the immediate pending strip")
    }

    @MainActor
    func testNMinusOneHelloUsesTheLegacyListDirectlyWithoutDetailFanOut() throws {
        let (runtime, transport) = try runPipelineRead(
            features: [],
            answers: [
                (200, #"{"collaboration_roles":true,"main":"main-1","leaders":[]}"#, [:]),
                (200, #"{"todos":[{"id":"old-1","title":"Old task","phase":"working","origin":"main-1","view":{"section":"working","reason":"agent_running"},"role_pipeline":{"state":"running","stages":[]}}]}"#, [:]),
            ]
        )

        XCTAssertEqual(transport.requests.map { $0.url?.path }, [
            "/api/v1/assistant",
            "/api/v1/todos",
        ])
        let row = record(try XCTUnwrap(runtime.value(of: "todos")?.asList).first)
        XCTAssertEqual(row["id"], .string("old-1"))
        XCTAssertNotNil(row["role_pipeline"])
    }
}
