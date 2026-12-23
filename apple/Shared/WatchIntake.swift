#if os(iOS) || os(watchOS)
import Foundation
import Darwin
import WidgetKit
import PersonaWire

nonisolated enum WatchIntakeKind: String, CaseIterable, Sendable {
    case water, protein
    var widgetKind: String { "persona.watch.\(rawValue)" }
    static var widgetKinds: [String] { allCases.map(\.widgetKind) }
    static let families: [WidgetFamily] = [.accessoryCircular, .accessoryRectangular, .accessoryInline]

    /// Call after an accepted watch intake write. Providers always re-read, even if the cache is still fresh.
    static func reloadTimelines() {
        for kind in widgetKinds { WidgetCenter.shared.reloadTimelines(ofKind: kind) }
    }
}

/// Decode only what a complication draws; records and notes never enter its persisted snapshot.
nonisolated struct WatchIntakeReading: Codable, Equatable, Sendable {
    struct Portion: Codable, Equatable, Sendable {
        var today: Double
        var goal: Double
        var fraction: Double { goal > 0 ? max(0, min(1, today / goal)) : 0 }
    }
    var water: Portion
    var protein: Portion?
    var nextDay: Date
    var zone: String
    var items: [String]?
    /// Quick snapshots are authoritative only until the hub's bounded expiry; legacy answers leave this nil.
    var validUntil: Date?

    func contains(_ kind: WatchIntakeKind) -> Bool { items?.contains(kind.rawValue) ?? true }

    func isExpired(at date: Date) -> Bool {
        date >= nextDay || (validUntil.map { date >= $0 } ?? false)
    }

    func portion(_ kind: WatchIntakeKind, at date: Date) -> Portion? {
        // A new day or an expired snapshot has no confirmed total. Never turn that uncertainty into "0 today".
        guard !isExpired(at: date) else { return nil }
        return kind == .water ? water : protein
    }

    struct Answer: Decodable, Sendable {
        struct Day: Decodable, Sendable { var date: String }
        var water: Portion
        var protein: Portion
        var days: [Day]
        var zone: String
        var items: [String]?
    }

    init(_ value: Answer, at now: Date) throws {
        guard [value.water.today, value.water.goal, value.protein.today, value.protein.goal]
            .allSatisfy({ $0.isFinite && $0 >= 0 }) else { throw URLError(.cannotParseResponse) }
        // Go's unresolved "Local" label is not the watch's zone. Keep the hub's authoritative bucket until
        // the next GET rather than clearing its current amounts at a guessed UTC/phone midnight.
        guard value.zone != "Local", let zone = TimeZone(identifier: value.zone) else {
            self.init(water: value.water, protein: value.protein, nextDay: .distantFuture, zone: value.zone, items: value.items)
            return
        }
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = zone
        let fields = value.days.last?.date.split(separator: "-").compactMap { Int($0) } ?? []
        let start: Date
        if fields.count == 3, let day = calendar.date(from: DateComponents(year: fields[0], month: fields[1], day: fields[2])) {
            start = day
        } else { start = calendar.startOfDay(for: now) }
        let boundary = calendar.date(byAdding: .day, value: 1, to: start) ?? now
        self.init(water: value.water, protein: value.protein, nextDay: boundary, zone: value.zone, items: value.items)
    }

    init(water: Portion, protein: Portion? = nil, nextDay: Date, zone: String, items: [String]? = nil,
         validUntil: Date? = nil) {
        self.water = water; self.protein = protein; self.nextDay = nextDay; self.zone = zone; self.items = items
        self.validUntil = validUntil
    }
}

nonisolated struct WatchIntakeRecord: Codable, Sendable {
    enum Source: String, Codable, Sendable { case legacy, quick }

    var generation: UUID
    var requestedAt: Date
    var reading: WatchIntakeReading?
    var needsHubUpdate = false
    var source: Source? = nil
    var scope: ExtensionQuickScope? = nil
    var declaration: String? = nil
}

/// A separate, bounded file in the watch App Group. No credentials and no extension catalog/cache mutations.
nonisolated struct WatchIntakeStore: Sendable {
    var root: URL?
    /// Background time around every App Group file lock (`ExtensionSurfaceLockLease`, #11360).
    var lease: ExtensionSurfaceLockLease.Provider? = nil
    static var shared: Self {
        #if DEBUG
        if ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil { return Self(root: nil) }
        #endif
        return Self(
            root: ExtensionSurfaceStore.shared.root?.deletingLastPathComponent()
                .appendingPathComponent("WatchIntake", isDirectory: true),
            lease: ExtensionSurfaceLockLease.provider
        )
    }

    func intakeRecord(group: String, generation: UUID, scope: ExtensionQuickScope? = nil) -> WatchIntakeRecord? {
        let record = try? withIntakeFile(write: false) { $0[group] }
        guard let record, record.generation == generation else { return nil }
        if let expected = scope, record.scope != expected { return nil }
        return record
    }

    func forget(group: String, generation: UUID, notNewerThan: Date = .distantFuture) throws {
        try withIntakeFile { values in
            guard let old = values[group], old.generation == generation,
                  old.requestedAt <= notNewerThan else { return }
            values[group] = nil
        }
    }

    /// Removes another hub/account/manager/installation's projections instead of merely hiding them.
    func prune(current: [String: ExtensionSurfaceGroup]) throws {
        var stale = false
        try withIntakeFile(write: false) { values in
            stale = values.contains { id, record in
                guard let state = current[id], state.generation == record.generation,
                      let savedScope = record.scope else { return true }
                let expected = ExtensionQuickScope(group: id, credential: state.credential, generation: state.generation)
                return savedScope != expected
            }
        }
        guard stale else { return }
        try withIntakeFile { values in
            values = values.filter { id, record in
                guard let state = current[id], state.generation == record.generation,
                      let savedScope = record.scope else { return false }
                let expected = ExtensionQuickScope(group: id, credential: state.credential, generation: state.generation)
                return savedScope == expected
            }
        }
    }

    func storeIntake(_ record: WatchIntakeRecord, group: String, current: [String: ExtensionSurfaceGroup]) throws {
        try withIntakeFile { values in
            values = values.filter { current[$0.key]?.generation == $0.value.generation }
            guard current[group]?.generation == record.generation else { return }
            if let old = values[group], old.requestedAt > record.requestedAt { return }
            values[group] = record
            // A configured device normally has only a few groups; retain at most 32 small projections.
            let keep = Set(values.sorted { $0.value.requestedAt > $1.value.requestedAt }.prefix(32).map(\.key))
            values = values.filter { keep.contains($0.key) }
        }
    }

    /// Holds `lease` strictly around the App Group file lock; exposed internally for tests. Not `transaction`: by that
    /// name the isolation lint matches SwiftUI's `.transaction { … }` modifier on a view it cannot type (#21371).
    func withIntakeFile<T>(write: Bool = true, _ body: (inout [String: WatchIntakeRecord]) throws -> T) throws -> T {
        guard let root else { throw CocoaError(.fileNoSuchFile) }
        // Held strictly around the shared-container flock so suspension cannot terminate the process (`0xdead10cc`, #11360).
        var end: ExtensionSurfaceLockLease.End?
        if let lease {
            guard let granted = lease() else { throw CancellationError() }
            end = granted
        }
        defer { end?() }
        let fm = FileManager.default
        try fm.createDirectory(at: root, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        var directory = root
        var attributes = URLResourceValues(); attributes.isExcludedFromBackup = true
        try directory.setResourceValues(attributes)
        let descriptor = open(root.appendingPathComponent("store.lock").path, O_CREAT | O_RDWR, 0o600)
        guard descriptor >= 0 else { throw CocoaError(.fileReadNoPermission) }
        defer { close(descriptor) }
        guard flock(descriptor, LOCK_EX) == 0 else { throw CocoaError(.fileReadUnknown) }
        defer { flock(descriptor, LOCK_UN) }
        let file = root.appendingPathComponent("snapshot.json")
        var values: [String: WatchIntakeRecord] = [:]
        if fm.fileExists(atPath: file.path) {
            let data = try Data(contentsOf: file)
            guard data.count <= 65_536 else { throw CocoaError(.fileReadTooLarge) }
            values = try JSONDecoder().decode([String: WatchIntakeRecord].self, from: data)
        }
        let result = try body(&values)
        if write {
            var options: Data.WritingOptions = [.atomic]
            #if os(iOS) || os(watchOS) || os(visionOS)
            options.insert(.completeFileProtectionUntilFirstUserAuthentication)
            #endif
            try JSONEncoder().encode(values).write(to: file, options: options)
            try fm.setAttributes([.posixPermissions: 0o600], ofItemAtPath: file.path)
        }
        return result
    }
}

nonisolated struct WatchIntakeEntry: TimelineEntry, Sendable {
    var date: Date
    var reading: WatchIntakeReading?
    var paired = false
    var needsHubUpdate = false
    var cached = false
    var expired = false
    var healthOff = false
}

nonisolated enum WatchIntakeTimeline {
    static let refreshInterval: TimeInterval = 15 * 60

    static func group(_ selected: String?, in snapshot: ExtensionSurfaceSnapshot) -> String? {
        if let selected { return snapshot.groups[selected] == nil ? nil : selected }
        if snapshot.groups[""] != nil { return "" }
        return snapshot.groups.count == 1 ? snapshot.groups.keys.first : nil
    }

    @concurrent static func cached(group selected: String?, surfaces: ExtensionSurfaceStore = .shared,
                                   cache: WatchIntakeStore = .shared, now: Date = .now) async -> WatchIntakeEntry {
        let snapshot = surfaces.read()
        guard let id = group(selected, in: snapshot), let state = snapshot.groups[id] else { return .init(date: now) }
        try? cache.prune(current: snapshot.groups)
        if let capabilities = state.credential.capabilities, !Set(capabilities).loadsHealth {
            try? cache.forget(group: id, generation: state.generation)
            return .init(date: now, paired: true, healthOff: true)
        }
        let scope = ExtensionQuickScope(group: id, credential: state.credential, generation: state.generation)
        let saved = cache.intakeRecord(group: id, generation: state.generation, scope: scope)
        let expired = saved?.reading?.isExpired(at: now) ?? false
        return .init(date: now, reading: saved?.reading, paired: true,
                     needsHubUpdate: saved?.needsHubUpdate ?? false,
                     cached: saved.map { expired || now >= $0.requestedAt.addingTimeInterval(refreshInterval) } ?? false,
                     expired: expired)
    }

    @concurrent static func load(group selected: String?, surfaces: ExtensionSurfaceStore = .shared,
                                cache: WatchIntakeStore = .shared, transport: ExtensionSurfaceClient.Transport? = nil,
                                now: Date = .now) async -> WatchIntakeEntry {
        let snapshot = surfaces.read()
        guard let id = group(selected, in: snapshot), let state = snapshot.groups[id] else { return .init(date: now) }
        if let capabilities = state.credential.capabilities, !Set(capabilities).loadsHealth {
            return await cached(group: id, surfaces: surfaces, cache: cache, now: now)
        }
        let client = ExtensionSurfaceClient(credential: state.credential, transport: transport)
        let features: Set<String>
        if let forwarded = state.credential.capabilities {
            features = Set(forwarded)
        } else {
            do {
                features = try await client.features()
                if !features.loadsHealth { return .init(date: now, paired: true, healthOff: true) }
            } catch { return await offlineEntry(group: id, surfaces: surfaces, cache: cache, error: error, now: now) }
        }
        if features.contains("quick_actions") {
            return await loadQuick(group: id, state: state, features: features, surfaces: surfaces, cache: cache,
                                   transport: transport, now: now)
        }
        return await loadLegacy(group: id, state: state, client: client, surfaces: surfaces, cache: cache, now: now)
    }

    private static func loadQuick(group id: String, state: ExtensionSurfaceGroup, features: Set<String>,
                                  surfaces: ExtensionSurfaceStore, cache: WatchIntakeStore,
                                  transport: ExtensionSurfaceClient.Transport?, now: Date) async -> WatchIntakeEntry {
        let scope = ExtensionQuickScope(group: id, credential: state.credential, generation: state.generation)
        let quick = ExtensionQuickActionClient(group: id, state: state, surfaces: surfaces,
                                               store: ExtensionQuickActionStore(root: nil), transport: transport)
        do {
            let source = ExtensionQuickSource.resolve(credential: state.credential, occurrenceRef: nil)
            let place = try await quick.discover(extension: "health", shortcut: "water_today",
                                                 source: source, occurrenceRef: nil)
            let answer = try await quick.snapshot(place: place)
            var protein: WatchIntakeReading.Portion?
            var items: [String]?
            // The bounded quick snapshot carries water only. Preserve the existing protein complication when the
            // legacy summary is available for the same authoritative day; its failure never substitutes water data.
            if features.contains("health_intake") {
                let client = ExtensionSurfaceClient(credential: state.credential, transport: transport)
                let legacyAnswer: WatchIntakeReading.Answer? = try? await client.request(
                    "/api/v1/assistant/health/intake",
                    query: [.init(name: "space", value: "health"), .init(name: "days", value: "1")])
                if let legacyAnswer, let legacy = try? WatchIntakeReading(legacyAnswer, at: now),
                   legacy.nextDay == JSON.parseDate(answer.dayEnd ?? ""), legacy.zone == answer.timezone {
                    protein = legacy.protein
                    items = legacy.items
                }
            }
            let reading = try quickReading(answer, at: now, protein: protein, items: items)
            try Task.checkCancellation()
            let current = surfaces.read()
            guard current.groups[id]?.generation == state.generation,
                  current.groups[id]?.credential.sameAuthorization(as: state.credential) == true else {
                return .init(date: now)
            }
            let declaration = ExtensionQuickActionClient.fingerprint(place.quick!)
            let record = WatchIntakeRecord(generation: state.generation, requestedAt: now, reading: reading,
                                           source: .quick, scope: scope, declaration: declaration)
            try? cache.storeIntake(record, group: id, current: current.groups)
            if cache.intakeRecord(group: id, generation: state.generation, scope: scope) != nil {
                return await cached(group: id, surfaces: surfaces, cache: cache, now: now)
            }
            return .init(date: now, reading: reading, paired: true)
        } catch {
            if error is CancellationError || Task.isCancelled { return .init(date: now) }
            if (error as? ExtensionSurfaceHTTPError)?.status == 401 { return .init(date: now) }
            let status = (error as? ExtensionSurfaceHTTPError)?.status
            let accessChanged = status == 403 || status == 404
                || (error as? ExtensionQuickError).map { [.denied, .authorizationChanged, .notFound].contains($0.kind) } == true
            if accessChanged {
                try? cache.forget(group: id, generation: state.generation, notNewerThan: now)
                var entry = await cached(group: id, surfaces: surfaces, cache: cache, now: now)
                if (error as? ExtensionQuickError)?.kind == .authorizationChanged { entry = .init(date: now) }
                return entry
            }
            // A failed quick read never falls back to the legacy Health endpoint or invents a zero day.
            return await offlineEntry(group: id, surfaces: surfaces, cache: cache, error: error, now: now)
        }
    }

    private static func loadLegacy(group id: String, state: ExtensionSurfaceGroup, client: ExtensionSurfaceClient,
                                   surfaces: ExtensionSurfaceStore, cache: WatchIntakeStore,
                                   now: Date) async -> WatchIntakeEntry {
        let scope = ExtensionQuickScope(group: id, credential: state.credential, generation: state.generation)
        do {
            // This narrow wrapper decodes through the existing authenticated, redirect-refusing client.
            let answer: WatchIntakeReading.Answer = try await client.request("/api/v1/assistant/health/intake",
                query: [.init(name: "space", value: "health"), .init(name: "days", value: "1")])
            let reading = try WatchIntakeReading(answer, at: now)
            try Task.checkCancellation()
            let current = surfaces.read()
            guard current.groups[id]?.generation == state.generation,
                  current.groups[id]?.credential.sameAuthorization(as: state.credential) == true else { return .init(date: now) }
            let record = WatchIntakeRecord(generation: state.generation, requestedAt: now, reading: reading,
                                           source: .legacy, scope: scope)
            try? cache.storeIntake(record, group: id, current: current.groups)
            if cache.intakeRecord(group: id, generation: state.generation, scope: scope) != nil {
                return await cached(group: id, surfaces: surfaces, cache: cache, now: now)
            }
            return .init(date: now, reading: reading, paired: true)
        } catch {
            if let error = error as? ExtensionSurfaceHTTPError, [403, 404].contains(error.status), !Task.isCancelled {
                let current = surfaces.read()
                try? cache.storeIntake(.init(generation: state.generation, requestedAt: now, reading: nil,
                                             needsHubUpdate: true, source: .legacy, scope: scope),
                                       group: id, current: current.groups)
                var entry = await cached(group: id, surfaces: surfaces, cache: cache, now: now)
                // Even an unavailable protected cache must not turn a hub's 403 into an invented zero.
                let newer = cache.intakeRecord(group: id, generation: state.generation, scope: scope)
                    .map { $0.requestedAt > now } ?? false
                if current.groups[id]?.generation == state.generation, !newer { entry.needsHubUpdate = true }
                return entry
            }
            if (error as? ExtensionSurfaceHTTPError)?.status == 401 { return .init(date: now) }
            return await offlineEntry(group: id, surfaces: surfaces, cache: cache, error: error, now: now)
        }
    }

    private static func offlineEntry(group id: String, surfaces: ExtensionSurfaceStore, cache: WatchIntakeStore,
                                     error: Error, now: Date) async -> WatchIntakeEntry {
        if error is CancellationError || Task.isCancelled { return .init(date: now) }
        var entry = await cached(group: id, surfaces: surfaces, cache: cache, now: now)
        entry.cached = entry.reading != nil
        return entry
    }

    private static func quickReading(_ snapshot: ExtensionQuickSnapshot, at now: Date,
                                     protein: WatchIntakeReading.Portion? = nil,
                                     items: [String]? = nil) throws -> WatchIntakeReading {
        guard let metric = snapshot.metrics.first(where: { $0.id == "water_today" }),
              (0...8).contains(metric.scale), let goal = metric.goal,
              let validUntil = JSON.parseDate(snapshot.validUntil), validUntil > now,
              let dayEnd = snapshot.dayEnd.flatMap(JSON.parseDate), dayEnd > now,
              let zone = snapshot.timezone, TimeZone(identifier: zone) != nil else {
            throw ExtensionQuickError(kind: .malformed)
        }
        let divisor = pow(10.0, Double(metric.scale))
        let today = Double(metric.value) / divisor
        let goalValue = Double(goal) / divisor
        guard today.isFinite, today >= 0, goalValue.isFinite, goalValue >= 0 else {
            throw ExtensionQuickError(kind: .malformed)
        }
        return .init(water: .init(today: today, goal: goalValue), protein: protein,
                     nextDay: dayEnd, zone: zone, items: items, validUntil: min(validUntil, dayEnd))
    }

    static func timeline(_ entry: WatchIntakeEntry) -> Timeline<WatchIntakeEntry> {
        var entries = [entry]
        let due = entry.date.addingTimeInterval(refreshInterval)
        let boundary = entry.reading?.nextDay
        let validUntil = entry.reading?.validUntil
        var nextRefresh = due
        if let validUntil, validUntil > entry.date, validUntil < due,
           boundary.map { validUntil < $0 } ?? true {
            var expired = entry; expired.date = validUntil; expired.cached = true; expired.expired = true
            entries.append(expired)
            nextRefresh = min(nextRefresh, validUntil)
        } else if entry.reading != nil, !entry.cached,
                  boundary.map { due < $0 } ?? true {
            var stale = entry; stale.date = due; stale.cached = true
            entries.append(stale)
        }
        if let boundary, boundary > entry.date, boundary != .distantFuture {
            var next = entry; next.date = boundary; next.cached = true; next.expired = true
            entries.append(next)
            nextRefresh = min(nextRefresh, boundary)
        }
        return Timeline(entries: entries, policy: .after(nextRefresh))
    }
}
#endif
