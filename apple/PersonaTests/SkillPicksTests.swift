import Foundation
import Testing
import UIKit
@testable import Persona

/// A chat's skills in its "/" and @ lists (#6171): read from the hub as the web reads them, ranked as the web ranks them,
/// and sent as the same reference the web sends.
@MainActor
struct SkillPicksTests {
    private static let review = CLISkill(id: "ref-review", name: "code-review", description: "Check the diff for problems", source: "user")
    private static let notes = CLISkill(id: "ref-notes", name: "release-notes", description: "Write notes from the commits", source: "project · .")
    private static let trip = CLISkill(id: "ref-trip", name: "trip-planner", description: "Plan days within a budget", source: "user")
    private static let weekly = CLISkill(id: "ref-weekly", name: "weekly-report", description: nil, source: "user")
    private static let all = [review, notes, trip, weekly]

    // MARK: Ranking (web `rankSlashSkills`)

    @Test func ranksAsTheWebDoes() {
        // Exact name, then the name's start, then inside the name, then the description; ties keep the catalog's order.
        #expect(SkillPicks.rankSkills(Self.all, query: "re").map(\.name) == ["release-notes", "code-review", "weekly-report"])
        #expect(SkillPicks.rankSkills(Self.all, query: "code-review").map(\.name) == ["code-review"])
        #expect(SkillPicks.rankSkills(Self.all, query: "BUDGET").map(\.name) == ["trip-planner"])
        #expect(SkillPicks.rankSkills(Self.all, query: "commit").map(\.name) == ["release-notes"])
        #expect(SkillPicks.rankSkills(Self.all, query: "zzz").isEmpty)
        // "/" alone keeps them all, in the catalog's order.
        #expect(SkillPicks.rankSkills(Self.all, query: "").map(\.name) == Self.all.map(\.name))
    }

    // MARK: The reference a pick sends (web `skillContext` + `contextXML`)

    @Test func aPickGoesAsTheWebsBlock() {
        let ref = ContextRef.skill(Self.notes)
        #expect(ref.skillRef == "ref-notes")
        #expect(ref.xml == "<persona-context kind=\"skill\" title=\"release-notes\" url=\"\" ref=\"ref-notes\">\nproject · .\nWrite notes from the commits\n</persona-context>")
        // The hub refuses a skill block with any attribute besides kind, title, url and ref.
        #expect(ContextRef.skill(Self.weekly).xml == "<persona-context kind=\"skill\" title=\"weekly-report\" url=\"\" ref=\"ref-weekly\">\nuser\n</persona-context>")
        #expect(ContextRef.message([ref], body: "Draft them").hasPrefix("<persona-context kind=\"skill\""))
    }

    @Test func aSkillIsAddedOnceAndNeverSwallowsAnother() throws {
        let one = try #require(ContextRef.addingMention(.skill(Self.review), to: []))
        #expect(ContextRef.addingMention(.skill(Self.review), to: one) == nil)
        // Every skill's URL is empty: two skills, and a skill beside an empty-URL quote, all stay.
        let two = try #require(ContextRef.addingMention(.skill(Self.notes), to: one))
        #expect(two.compactMap(\.skillRef) == ["ref-review", "ref-notes"])
        let quote = ContextRef(kind: "context", title: "Note", url: "", text: "Words")
        let withQuote = try #require(ContextRef.addingMention(quote, to: two))
        #expect(withQuote.count == 3)
        #expect(ContextRef.addingMention(.skill(Self.trip), to: [quote])?.count == 2)
    }

    @Test func aSentSkillShowsAsItsOwnLineAndTheHubsNoteDoesNot() throws {
        let text = ContextRef.skill(Self.notes).xml + "\n<persona-context kind=\"skill-instructions\">\nRead the file.\n</persona-context>\n\nDraft them"
        let parsed = ContextRef.parse(text)
        #expect(parsed.rest == "Draft them")
        let quotes = try #require(ContextRef.quotes(parsed.refs))
        #expect(quotes.map(\.kind) == ["skill"])
        #expect(quotes[0].skillRef == "ref-notes")
        #expect(quotes[0].quoteHeading == "技能 · release-notes")
        #expect(quotes[0].quoteSummary == "Write notes from the commits")
    }

    @Test func aMessageWithAPickedSkillIsKnown() {
        #expect(ContextRef.carriesSkill(ContextRef.message([.skill(Self.notes)], body: "Draft them")))
        #expect(ContextRef.carriesSkill(ContextRef.message([ContextRef(kind: "context", title: "Note", url: "", text: "Words"), .skill(Self.trip)], body: "Go")))
        #expect(!ContextRef.carriesSkill("Draft them"))
        // The notice names the task's chip, whose × hands the message to Persona; a long title is cut to one short line.
        #expect(ContextRef.skillRouteNotice(task: "Fix photo sync").contains("Fix photo sync"))
        // Chinese counts two columns a character: a long Chinese title is cut to as wide as a long English one.
        let long = String(repeating: "照片同步重试间隔", count: 6)
        #expect(ContextRef.noticeTitle(long) == "照片同步重试间…")
        #expect(ContextRef.columns(ContextRef.noticeTitle(long)) <= ContextRef.noticeTitleLimit)
        #expect(ContextRef.columns("✅") == 2 && ContextRef.columns("⚠️") == 2 && ContextRef.columns("a") == 1)
        #expect(ContextRef.noticeTitle("修小组件横屏崩溃") == "修小组件横屏崩溃") // 16 columns: whole
        #expect(ContextRef.noticeTitle("  短任务  ") == "短任务")
        // A cut that ends on a space leaves none before the "…".
        #expect(ContextRef.noticeTitle("Agent task 10: move settings sync to the new store") == "Agent task 10:…")
        #expect(!ContextRef.carriesSkill(ContextRef.message([ContextRef(kind: "context", title: "Note", url: "", text: "Words")], body: "Go")))
    }

    @Test func aForwardLeavesThePickedSkillOut() {
        #expect(ForwardMessage.body(ContextRef.message([.skill(Self.notes)], body: "Draft them")) == "Draft them")
    }

    // MARK: The list (`SlashList.make`)

    private func skills(_ phase: SkillPicks.Phase, _ matching: [CLISkill], bare: Bool = true) -> SlashList.Skills {
        SlashList.Skills(phase: phase, matching: matching, bare: bare)
    }

    @Test func personasListShowsSavedPromptsThenSkillsForSlashAlone() {
        let saved = SlashMenuRow.saved(SavedPrompt(id: "p1", name: "code-review", text: "Mine."))
        let list = SlashList.make(base: [saved], query: "", skills: skills(.ready, Self.all))
        #expect(list.rows.map(\.word) == ["/code-review", "/code-review", "/release-notes", "/trip-planner", "/weekly-report"])
        // A saved prompt and a skill of one name are two rows, each saying where it comes from.
        #expect(Set(list.rows.map(\.id)).count == list.rows.count)
        #expect(list.rows[0].detail == SlashMenuRow.savedDetail)
        #expect(list.rows[1].detail == SlashMenuRow.skillDetail)
        #expect(list.rows[1].preview == "Check the diff for problems")
        #expect(list.status == nil)
    }

    @Test func whileTheFirstReadRunsTheOwnRowsShowAndALineSaysSo() {
        let saved = SlashMenuRow.saved(SavedPrompt(id: "p1", name: "weekly", text: "Mine."))
        let loading = SlashList.make(base: [saved], query: "", skills: skills(.loading, []))
        #expect(loading.rows.map(\.word) == ["/weekly"])
        #expect(loading.status == SlashList.loadingLine)
        #expect(SlashList.make(base: [], query: "", skills: skills(.idle, [])).status == SlashList.loadingLine)
        // Skills already read (a later opening) list at once, with no line.
        #expect(SlashList.make(base: [saved], query: "", skills: skills(.loading, Self.all)).status == nil)
    }

    @Test func slashAloneWithNothingToListSaysWhy() {
        let none = SlashList.make(base: [], query: "", skills: skills(.unavailable, []))
        #expect(none.rows.isEmpty && none.status == SlashList.noneLine && !none.isEmpty)
        #expect(SlashList.make(base: [], query: "", skills: skills(.ready, [])).status == SlashList.noneLine)
        #expect(SlashList.make(base: [], query: "", skills: skills(.failed, [])).status == SlashList.failedLine)
        // A failed read says nothing while the list has rows of its own.
        #expect(SlashList.make(base: [.clear], query: "", skills: skills(.failed, [])).status == nil)
    }

    @Test func aCatalogThatListsOnlyWhatItFoundSaysNoneWereFound() {
        // Claude's and Antigravity's catalogs list the local skill folders only (complete false): an empty one found none.
        let partial = SlashList.Skills(phase: .ready, matching: [], bare: true, complete: false)
        #expect(SlashList.make(base: [], query: "", skills: partial).status == SlashList.notFoundLine)
        #expect(SlashList.make(base: [], query: "", skills: skills(.ready, [])).status == SlashList.noneLine)
        #expect(SlashList.make(base: [], query: "", skills: skills(.unavailable, [])).status == SlashList.noneLine)
        // With rows of its own the list says nothing more, and a typed word that matches nothing still closes it.
        #expect(SlashList.make(base: [.clear], query: "", skills: partial).status == nil)
        #expect(SlashList.make(base: [], query: "xyz", skills: partial).isEmpty)
    }

    @Test func aWordThatMatchesNothingClosesTheListAsBefore() {
        // A word of the message or a path: no line hangs over the box.
        for phase in [SkillPicks.Phase.ready, .unavailable, .failed] {
            #expect(SlashList.make(base: [], query: "xyz", skills: skills(phase, [])).isEmpty)
        }
        #expect(SlashList.make(base: [], query: "usr/local", skills: skills(.loading, [])).isEmpty)
        // Only the first read's wait says so, for a word that could still be a skill's.
        #expect(SlashList.make(base: [], query: "re", skills: skills(.loading, [])).status == SlashList.loadingLine)
    }

    @Test func anAgentsSlashAloneListsItsCommandsAndAWordAddsSkills() {
        let commands = SlashMenuRow.rows(model: false, clear: false)
        let bare = SlashList.make(base: commands, query: "", skills: skills(.loading, [], bare: false))
        #expect(bare == SlashList(rows: commands))
        let word = SlashMenuRow.matching("/co", in: commands)
        let typed = SlashList.make(base: word, query: "co", skills: skills(.ready, [Self.review], bare: false))
        #expect(typed.rows.map(\.word) == ["/compact", "/context", "/code-review"])
        #expect(typed.rows.last?.skill == Self.review)
    }

    @Test func withoutSkillsTheListIsAsBefore() {
        #expect(SlashList.make(base: [], query: "", skills: nil).isEmpty)
        #expect(SlashList.make(base: [.clear], query: "", skills: nil) == SlashList(rows: [.clear]))
    }

    @Test func onlyALoneSlashWordIsAQuery() {
        #expect(SlashMenuRow.query("/") == "")
        #expect(SlashMenuRow.query("/re") == "re")
        // A path or a sentence after "/" is the message's text: the list and its lines stay away.
        #expect(SlashMenuRow.query("/usr/local bin") == nil)
        #expect(SlashMenuRow.query("/re view") == nil)
        #expect(SlashMenuRow.query("re") == nil)
        #expect(SlashMenuRow.query("/compact", picked: "/compact") == nil)
    }

    // MARK: Reading the catalog

    @Test func anAgentsCatalogIsItsSessionsAndPersonasNamesItsLauncher() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/sessions/box/s1/skills", json: #"{"catalog_version":1,"skills":[{"id":"ref-review","name":"code-review","source":"user"}],"complete":false}"#)
        hub.on("GET", "/api/v1/assistant/skills", json: #"{"catalog_version":1,"skills":null,"complete":false}"#)
        let picks = SkillPicks()
        let agent = SkillSource(route: .session(SessionKey(machineID: "box", sessionID: "s1")), manager: "work")
        await picks.load(agent, api: hub.client, cache: nil)
        #expect(picks.phase == .ready)
        #expect(picks.skills.map(\.id) == ["ref-review"])
        #expect(hub.sent("GET", "/api/v1/sessions/box/s1/skills").first?.headers[APIClient.managerHeader] == "work")

        let starter = SkillSource(route: .assistant(machine: MachineRef(id: "box"), session: nil, launcher: "gemini"), manager: nil)
        await picks.load(starter, api: hub.client, cache: nil)
        #expect(picks.phase == .ready && picks.skills.isEmpty)
        let sent = hub.sent("GET", "/api/v1/assistant/skills")
        #expect(sent.first?.query == ["machine_id": "box", "launcher": "gemini"])
        #expect(sent.first?.headers[APIClient.managerHeader] == nil)
    }

    @Test func aHubWithoutCatalogsMeansNoSkillsAndAnOfflineComputerMeansTryAgain() async {
        let hub = FakeHub()
        let gone = SkillSource(route: .session(SessionKey(machineID: "old", sessionID: "s1")), manager: nil)
        let picks = SkillPicks()
        await picks.load(gone, api: hub.client, cache: nil) // an older hub: 404
        #expect(picks.phase == .unavailable)

        hub.on("GET", "/api/v1/sessions/box/s2/skills") { _ in
            throw APIError(status: 503, message: "offline", fields: ["code": "node_unreachable"])
        }
        let offline = SkillSource(route: .session(SessionKey(machineID: "box", sessionID: "s2")), manager: nil)
        await picks.load(offline, api: hub.client, cache: nil)
        #expect(picks.phase == .failed)

        hub.on("GET", "/api/v1/sessions/box/s3/skills", json: #"{"catalog_version":2,"skills":[],"complete":true}"#)
        await picks.load(SkillSource(route: .session(SessionKey(machineID: "box", sessionID: "s3")), manager: nil), api: hub.client, cache: nil)
        #expect(picks.phase == .unavailable)

        #expect(SkillPicks.isTransient(URLError(.timedOut)))
        #expect(SkillPicks.isTransient(APIError(status: 502, message: "", fields: ["code": "timeout"])))
        #expect(!SkillPicks.isTransient(APIError(status: 502, message: "skill selection is unavailable for this runtime")))
        #expect(!SkillPicks.isTransient(APIError(status: 409, message: "", fields: ["code": "skill_unavailable"])))
    }

    @Test func theCatalogsCompletenessIsKeptAndCached() async {
        let hub = FakeHub()
        let source = SkillSource(route: .session(SessionKey(machineID: "box", sessionID: "s1")), manager: nil)
        hub.on("GET", "/api/v1/sessions/box/s1/skills", json: #"{"catalog_version":1,"skills":[],"complete":false}"#)
        let cache = SkillCatalogCache()
        let picks = SkillPicks()
        await picks.load(source, api: hub.client, cache: cache)
        #expect(picks.phase == .ready && picks.skills.isEmpty && !picks.complete)
        #expect(cache.complete(for: source) == false)
        hub.on("GET", "/api/v1/sessions/box/s1/skills") { _ in throw URLError(.notConnectedToInternet) }
        let next = SkillPicks()
        await next.load(source, api: hub.client, cache: cache)
        #expect(next.phase == .ready && !next.complete)
    }

    @Test func aLaterOpeningListsTheLastCatalogAtOnce() async {
        let hub = FakeHub()
        let source = SkillSource(route: .session(SessionKey(machineID: "box", sessionID: "s1")), manager: nil)
        hub.on("GET", "/api/v1/sessions/box/s1/skills", json: #"{"catalog_version":1,"skills":[{"id":"ref-review","name":"code-review","source":"user"}],"complete":false}"#)
        let cache = SkillCatalogCache()
        await SkillPicks().load(source, api: hub.client, cache: cache)
        #expect(cache.skills(for: source)?.map(\.id) == ["ref-review"])

        // The next composer shows it before its own read answers, and an offline read keeps it.
        hub.on("GET", "/api/v1/sessions/box/s1/skills") { _ in throw URLError(.notConnectedToInternet) }
        let next = SkillPicks()
        await next.load(source, api: hub.client, cache: cache)
        #expect(next.phase == .ready)
        #expect(next.skills.map(\.id) == ["ref-review"])
    }

    @Test func theCacheKeepsAFewEnvironments() {
        let cache = SkillCatalogCache()
        let sources = (0...SkillCatalogCache.capacity).map {
            SkillSource(route: .session(SessionKey(machineID: "box", sessionID: "s\($0)")), manager: nil)
        }
        for source in sources { cache.put([Self.review], complete: false, for: source) }
        #expect(cache.skills(for: sources[0]) == nil)
        #expect(cache.skills(for: sources[SkillCatalogCache.capacity]) != nil)
    }

    @Test func theRankingIsKeptForTheSameWord() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/sessions/box/s1/skills", json: #"{"catalog_version":1,"skills":[{"id":"a","name":"alpha","source":"user"},{"id":"b","name":"beta","source":"user"}],"complete":false}"#)
        let picks = SkillPicks()
        await picks.load(SkillSource(route: .session(SessionKey(machineID: "box", sessionID: "s1")), manager: nil), api: hub.client, cache: nil)
        #expect(picks.ranked("be").map(\.id) == ["b"])
        #expect(picks.ranked("be").map(\.id) == ["b"])
        #expect(picks.ranked("").map(\.id) == ["a", "b"])
    }

    // MARK: Pinyin

    @Test func theListFollowsTheConfirmedWordWhileTheKeyboardComposes() {
        let view = UITextView(frame: CGRect(x: 0, y: 0, width: 300, height: 44))
        view.insertText("/")
        #expect(TypedText.confirmed(view) == nil) // nothing marked: the draft as it is
        view.setMarkedText("ji neng", selectedRange: NSRange(location: 7, length: 0))
        #expect(TypedText.confirmed(view) == "/")
        view.unmarkText()
        #expect(TypedText.confirmed(view) == nil)
    }

    // MARK: The @ list

    @Test func theAtListPutsSkillsAfterTheFilesAsAGroup() {
        let rows = MentionRows.rows(query: "", cwd: "/sample", used: ["/sample/README.md"], listing: nil, sessions: [],
                                    except: nil, skills: [Self.review, Self.notes])
        #expect(rows.map(\.name) == ["README.md", "code-review", "release-notes"])
        #expect(rows[1].isSkill && rows[1].group != rows[0].group)
        #expect(rows[1].detail == "Check the diff for problems")
        #expect(MentionRows.rows(query: "", cwd: "/sample", used: ["/sample/README.md"], listing: nil, sessions: [], except: nil)
            .map(\.name) == ["README.md"])
    }
}
