import Foundation
import CryptoKit
import Darwin
import PersonaWire

/// The authenticated local partition an operation belongs to. Hashes avoid persisting hub URLs or pairing tokens.
nonisolated struct ExtensionQuickScope: Codable, Hashable, Sendable {
    var group: String
    var hub: String
    var manager: String
    var installation: String
    var authorization: String
    var generation: UUID

    init(group: String, credential: ExtensionSurfaceCredential, manager: String = "", installation: String = "",
         generation: UUID) {
        self.group = group
        hub = Self.digest(credential.url.absoluteString)
        self.manager = manager
        self.installation = installation.isEmpty ? (credential.deviceID ?? "") : installation
        authorization = Self.digest(credential.token)
        self.generation = generation
    }

    static func digest(_ value: String) -> String {
        SHA256.hash(data: Data(value.utf8)).map { String(format: "%02x", $0) }.joined()
    }
}

nonisolated enum ExtensionQuickSource {
    static func resolve(credential: ExtensionSurfaceCredential, occurrenceRef: String?) -> String {
        if occurrenceRef != nil { return ExtensionQuickSourceValues.notification }
        return credential.isAnswerOnly ? ExtensionQuickSourceValues.watch : ExtensionQuickSourceValues.shortcut
    }
}

private nonisolated enum ExtensionQuickSourceValues {
    static let watch = "watch"
    static let shortcut = "shortcut"
    static let notification = "notification"
}

nonisolated enum ExtensionQuickFailureKind: String, Codable, Sendable {
    case denied
    case authorizationChanged
    case invalid
    case ticketInvalid
    case conflict
    case notFound
    case unavailable
    case uncertain
    case malformed
}

nonisolated struct ExtensionQuickError: LocalizedError, Sendable {
    var kind: ExtensionQuickFailureKind
    var status: Int?
    var code: String?

    var errorDescription: String? {
        switch kind {
        case .denied, .authorizationChanged:
            return String(localized: "Health access changed. Open Persona to review the connection, then check Health before trying again.")
        case .invalid:
            return String(localized: "This Health action couldn't be completed. Check the amount or text and try again.")
        case .ticketInvalid:
            return String(localized: "This confirmation is no longer valid. Check Health before starting the action again.")
        case .conflict:
            return String(localized: "This action was already settled differently. Check Health before trying again.")
        case .notFound, .unavailable:
            return String(localized: "Health isn't available right now. Check Health before trying again later.")
        case .uncertain:
            return String(localized: "Persona couldn't confirm the result. Check Health before trying again.")
        case .malformed:
            return String(localized: "Persona received an invalid Health response. Check Health before trying again.")
        }
    }
}

/// One durable intended operation. The operation id and input never change across prepare/execute/receipt retries.
nonisolated struct ExtensionQuickOperation: Codable, Sendable {
    enum Phase: String, Codable, Sendable {
        case preparing, prepared, executing, uncertain, confirmed, blocked
    }

    var operationID: String
    var scope: ExtensionQuickScope
    var extensionID: String
    var shortcutID: String
    var source: String
    var occurrenceRef: String?
    var input: ExtensionQuickInput?
    var declaration: String
    var createdAt: Date
    var updatedAt: Date
    var phase: Phase
    var ticket: String?
    var ticketExpiresAt: Date?
    var receipt: ExtensionQuickReceipt?
    var failure: ExtensionQuickFailureKind?
    var retriedNotFound = false

    func matches(_ other: Self) -> Bool {
        scope == other.scope && extensionID == other.extensionID && shortcutID == other.shortcutID
            && source == other.source && occurrenceRef == other.occurrenceRef && input == other.input
    }
}

/// Bounded App Group persistence shared by intents, notifications and the watch. It contains no hub credential.
nonisolated struct ExtensionQuickActionStore: Sendable {
    var root: URL?
    var lease: ExtensionSurfaceLockLease.Provider? = nil
    private var memory: MemoryBox

    static var shared: Self {
        #if DEBUG
        if ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil { return Self(root: nil) }
        #endif
        let name = Bundle.main.object(forInfoDictionaryKey: "PersonaAppGroup") as? String
        let container = name.flatMap { FileManager.default.containerURL(forSecurityApplicationGroupIdentifier: $0) }
        return Self(root: container?.appendingPathComponent("QuickActions", isDirectory: true),
                    lease: ExtensionSurfaceLockLease.provider)
    }

    init(root: URL?, lease: ExtensionSurfaceLockLease.Provider? = nil) {
        self.root = root
        self.lease = lease
        memory = MemoryBox()
    }

    func record(_ operationID: String) -> ExtensionQuickOperation? {
        try? withFile(write: false) { $0[operationID] }
    }

    func records() -> [ExtensionQuickOperation] {
        (try? withFile(write: false) { Array($0.values) }) ?? []
    }

    func save(_ operation: ExtensionQuickOperation) throws {
        var value = operation
        value.updatedAt = .now
        try withFile { values in
            // A concurrent recovery may already have the durable outcome; a stale writer must not erase it.
            if let current = values[value.operationID], current.phase == .confirmed, current.receipt != nil,
               value.phase != .confirmed { return }
            values[value.operationID] = value
            let encoder = JSONEncoder()
            let sorted = values.values.sorted { $0.updatedAt < $1.updatedAt }
            for old in sorted where old.phase == .confirmed || old.phase == .blocked {
                if (try? encoder.encode(values).count) ?? .max <= 900_000 { break }
                values.removeValue(forKey: old.operationID)
            }
            guard try encoder.encode(values).count <= 900_000 else { throw CocoaError(.fileWriteUnknown) }
        }
    }

    private final class MemoryBox: @unchecked Sendable {
        let lock = NSLock()
        var values: [String: ExtensionQuickOperation] = [:]
    }

    private func withFile<T>(write: Bool = true, _ body: (inout [String: ExtensionQuickOperation]) throws -> T) throws -> T {
        guard let root else {
            memory.lock.lock()
            defer { memory.lock.unlock() }
            return try body(&memory.values)
        }
        var end: ExtensionSurfaceLockLease.End?
        if let lease {
            guard let granted = lease() else { throw CancellationError() }
            end = granted
        }
        defer { end?() }
        let fm = FileManager.default
        try fm.createDirectory(at: root, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        var excluded = root
        var values = URLResourceValues(); values.isExcludedFromBackup = true
        try excluded.setResourceValues(values)
        let descriptor = open(root.appendingPathComponent("store.lock").path, O_CREAT | O_RDWR, 0o600)
        guard descriptor >= 0 else { throw CocoaError(.fileReadNoPermission) }
        defer { close(descriptor) }
        guard flock(descriptor, LOCK_EX) == 0 else { throw CocoaError(.fileReadUnknown) }
        defer { flock(descriptor, LOCK_UN) }
        let file = root.appendingPathComponent("operations.json")
        var operations: [String: ExtensionQuickOperation] = [:]
        if fm.fileExists(atPath: file.path) {
            let data = try Data(contentsOf: file)
            guard data.count <= 1_048_576 else { throw CocoaError(.fileReadTooLarge) }
            operations = try JSONDecoder().decode([String: ExtensionQuickOperation].self, from: data)
        }
        let result = try body(&operations)
        if write {
            var options: Data.WritingOptions = [.atomic]
            #if os(iOS) || os(watchOS) || os(visionOS)
            options.insert(.completeFileProtectionUntilFirstUserAuthentication)
            #endif
            try JSONEncoder().encode(operations).write(to: file, options: options)
            try fm.setAttributes([.posixPermissions: 0o600], ofItemAtPath: file.path)
        }
        return result
    }
}

/// Discovers and executes typed quick actions. All entry surfaces share the same source, operation and recovery rules.
nonisolated struct ExtensionQuickActionClient: Sendable {
    var group: String
    var credential: ExtensionSurfaceCredential
    var generation: UUID
    var manager: String
    var installation: String
    var surfaces: ExtensionSurfaceStore
    var store: ExtensionQuickActionStore
    var api: ExtensionSurfaceClient
    var clock: @Sendable () -> Date

    init(group: String, state: ExtensionSurfaceGroup, manager: String = "", installation: String = "",
         surfaces: ExtensionSurfaceStore = .shared, store: ExtensionQuickActionStore = .shared,
         transport: ExtensionSurfaceClient.Transport? = nil, clock: @escaping @Sendable () -> Date = { .now }) {
        self.group = group
        credential = state.credential
        generation = state.generation
        self.manager = manager
        self.installation = installation
        self.surfaces = surfaces
        self.store = store
        api = ExtensionSurfaceClient(credential: state.credential, transport: transport,
                                     managerID: manager.isEmpty ? nil : manager,
                                     clientMetadata: .init(surface: .intent))
        self.clock = clock
    }

    var scope: ExtensionQuickScope {
        .init(group: group, credential: credential, manager: manager, installation: installation, generation: generation)
    }

    func discover(extension extensionID: String, shortcut shortcutID: String, source: String,
                  occurrenceRef: String?) async throws -> ExtensionShortcutPlace {
        try authorizationUnchanged()
        let places = try await api.shortcutCatalog(enabled: true, includeQuick: true).shortcuts
        try authorizationUnchanged()
        guard let place = places.first(where: { $0.extension == extensionID && $0.id == shortcutID }),
              let spec = place.quick else { throw ExtensionQuickError(kind: .denied) }
        guard valid(place: place, source: source, occurrenceRef: occurrenceRef) else {
            throw ExtensionQuickError(kind: .denied)
        }
        return place
    }

    func snapshot(extension extensionID: String, shortcut shortcutID: String,
                  source: String? = nil) async throws -> ExtensionQuickSnapshot {
        let resolvedSource = source ?? ExtensionQuickSource.resolve(credential: credential, occurrenceRef: nil)
        let place = try await discover(extension: extensionID, shortcut: shortcutID,
                                       source: resolvedSource, occurrenceRef: nil)
        return try await snapshot(place: place)
    }

    func snapshot(place: ExtensionShortcutPlace) async throws -> ExtensionQuickSnapshot {
        let result = try await call(place: place, mode: ExtensionQuickMode.snapshot, operationID: nil,
                                    occurrenceRef: nil, input: nil, ticket: nil)
        guard let snapshot = result.snapshot else {
            throw ExtensionQuickError(kind: .malformed)
        }
        try authorizationUnchanged()
        return snapshot
    }

    func perform(extension extensionID: String, shortcut shortcutID: String, source: String? = nil,
                 input: ExtensionQuickInput? = nil, occurrenceRef: String? = nil,
                 operationID requestedID: String? = nil, now: Date? = nil) async throws -> ExtensionQuickReceipt {
        let now = now ?? clock()
        let resolvedSource = source ?? ExtensionQuickSource.resolve(credential: credential, occurrenceRef: occurrenceRef)
        let place = try await discover(extension: extensionID, shortcut: shortcutID,
                                       source: resolvedSource, occurrenceRef: occurrenceRef)
        let declaration = Self.fingerprint(place.quick!)
        let operationID: String
        if let requestedID {
            guard Self.validOperation(requestedID) else { throw ExtensionQuickError(kind: .invalid) }
            operationID = requestedID
        } else if occurrenceRef != nil {
            operationID = Self.deterministicOperation(scope: scope, extensionID: extensionID, shortcutID: shortcutID,
                                                      source: resolvedSource, occurrenceRef: occurrenceRef, input: input)
        } else if let active = store.records().filter({
            $0.matches(base(operationID: "", extensionID: extensionID, shortcutID: shortcutID, source: resolvedSource,
                            occurrenceRef: occurrenceRef, input: input, declaration: declaration, now: now))
                && [.preparing, .prepared, .executing, .uncertain].contains($0.phase)
        }).sorted(by: { $0.updatedAt > $1.updatedAt }).first {
            operationID = active.operationID
        } else {
            operationID = UUID().uuidString
        }

        var operation: ExtensionQuickOperation
        if let old = store.record(operationID) {
            let expected = base(operationID: operationID, extensionID: extensionID, shortcutID: shortcutID,
                                source: resolvedSource, occurrenceRef: occurrenceRef, input: input,
                                declaration: declaration, now: now)
            guard old.matches(expected) else { throw ExtensionQuickError(kind: .conflict) }
            if let receipt = old.receipt, old.phase == .confirmed { return receipt }
            if old.phase == .blocked {
                // A prepare failure cannot have committed anything. An explicit later invocation may prepare that
                // same operation once; execute/receipt uncertainty remains terminal for automatic retries.
                if old.ticket == nil, old.failure == .uncertain {
                    operation = old
                    operation.phase = .preparing
                    operation.failure = nil
                } else if let failure = old.failure {
                    throw ExtensionQuickError(kind: failure)
                } else {
                    throw ExtensionQuickError(kind: .uncertain)
                }
            } else {
                operation = old
            }
            if operation.phase == .executing || operation.phase == .uncertain {
                guard operation.ticket != nil else {
                    try block(&operation, kind: .uncertain)
                }
                // Receipt recovery does not require the declaration to be unchanged; only a retry of execute does.
                return try await recoverAfterUnknown(&operation, place: place, allowRetryAfterNotFound: true)
            }
            guard old.declaration == declaration else { throw ExtensionQuickError(kind: .conflict) }
        } else {
            guard validInput(input, spec: place.quick!) else { throw ExtensionQuickError(kind: .invalid) }
            operation = base(operationID: operationID, extensionID: extensionID, shortcutID: shortcutID,
                             source: resolvedSource, occurrenceRef: occurrenceRef, input: input,
                             declaration: declaration, now: now)
            try store.save(operation)
        }

        if let expires = operation.ticketExpiresAt, expires <= clock() {
            try block(&operation, kind: .ticketInvalid)
        } else if operation.ticket == nil {
            do {
                let prepared = try await call(place: place, mode: ExtensionQuickMode.prepare, operationID: operationID,
                                              occurrenceRef: occurrenceRef, input: input, ticket: nil)
                guard let ticket = prepared.ticket, !ticket.token.isEmpty,
                      let expires = JSON.parseDate(ticket.expiresAt), expires > clock() else {
                    throw ExtensionQuickError(kind: .malformed)
                }
                operation.ticket = ticket.token
                operation.ticketExpiresAt = expires
                operation.phase = .prepared
                try store.save(operation)
            } catch {
                if error is CancellationError { throw error }
                let failure = Self.error(error, fallback: .uncertain).kind
                operation.phase = .blocked
                operation.failure = failure
                try? store.save(operation)
                throw ExtensionQuickError(kind: failure, status: (error as? ExtensionSurfaceHTTPError)?.status,
                                          code: (error as? ExtensionSurfaceHTTPError)?.code)
            }
        }
        return try await execute(&operation, place: place, allowRetryAfterNotFound: true)
    }

    func receipt(operationID: String, extensionID: String, shortcutID: String, source: String,
                 occurrenceRef: String?) async throws -> ExtensionQuickReceipt {
        let place = try await discover(extension: extensionID, shortcut: shortcutID,
                                       source: source, occurrenceRef: occurrenceRef)
        let result = try await call(place: place, mode: ExtensionQuickMode.receipt, operationID: operationID,
                                    occurrenceRef: occurrenceRef, input: nil, ticket: nil)
        return try validatedReceipt(result, operationID: operationID)
    }

    // MARK: internals

    private func execute(_ operation: inout ExtensionQuickOperation, place: ExtensionShortcutPlace,
                         allowRetryAfterNotFound: Bool) async throws -> ExtensionQuickReceipt {
        if let current = store.record(operation.operationID), current.phase == .confirmed,
           let receipt = current.receipt { return receipt }
        if let expires = operation.ticketExpiresAt, expires <= clock() {
            try block(&operation, kind: .ticketInvalid)
        }
        operation.phase = .executing
        try store.save(operation)
        do {
            let result = try await call(place: place, mode: ExtensionQuickMode.execute,
                                        operationID: operation.operationID, occurrenceRef: operation.occurrenceRef,
                                        input: operation.input, ticket: operation.ticket)
            let receipt = try validatedReceipt(result, operationID: operation.operationID)
            operation.receipt = receipt
            operation.phase = .confirmed
            operation.failure = nil
            try store.save(operation)
            return receipt
        } catch {
            if error is CancellationError { throw error }
            if let current = store.record(operation.operationID), current.phase == .confirmed,
               let receipt = current.receipt { return receipt }
            if Self.isAmbiguous(error) {
                return try await recoverAfterUnknown(&operation, place: place,
                                                     allowRetryAfterNotFound: allowRetryAfterNotFound)
            }
            let kind = Self.error(error, fallback: .unavailable).kind
            try block(&operation, kind: kind)
            throw ExtensionQuickError(kind: kind, status: (error as? ExtensionSurfaceHTTPError)?.status,
                                      code: (error as? ExtensionSurfaceHTTPError)?.code)
        }
    }

    private func recoverAfterUnknown(_ operation: inout ExtensionQuickOperation, place: ExtensionShortcutPlace,
                                      allowRetryAfterNotFound: Bool) async throws -> ExtensionQuickReceipt {
        operation.phase = .uncertain
        try? store.save(operation)
        do {
            let result = try await call(place: place, mode: ExtensionQuickMode.receipt,
                                        operationID: operation.operationID, occurrenceRef: operation.occurrenceRef,
                                        input: nil, ticket: nil)
            let receipt = try validatedReceipt(result, operationID: operation.operationID)
            operation.receipt = receipt
            operation.phase = .confirmed
            operation.failure = nil
            try store.save(operation)
            return receipt
        } catch let error as ExtensionSurfaceHTTPError where error.status == 404 && error.code == "receipt_not_found" {
            guard allowRetryAfterNotFound, !operation.retriedNotFound,
                  await authorizationAllowsRetry(operation) else {
                throw ExtensionQuickError(kind: .uncertain)
            }
            // Exactly one original execute retry per operation. Never prepare a replacement or rotate the id.
            operation.retriedNotFound = true
            try? store.save(operation)
            var retry = operation
            return try await execute(&retry, place: place, allowRetryAfterNotFound: false)
        } catch {
            // Permission loss or another lookup failure does not prove that the original write did not commit.
            // Keep the operation uncertain so a later authorized invocation can query the same receipt.
            throw ExtensionQuickError(kind: .uncertain, status: (error as? ExtensionSurfaceHTTPError)?.status,
                                      code: (error as? ExtensionSurfaceHTTPError)?.code)
        }
    }

    private func authorizationAllowsRetry(_ operation: ExtensionQuickOperation) async -> Bool {
        guard operation.ticket != nil, (try? authorizationUnchanged()) != nil else { return false }
        if let expires = operation.ticketExpiresAt, expires <= clock() { return false }
        guard let place = try? await discover(extension: operation.extensionID, shortcut: operation.shortcutID,
                                              source: operation.source, occurrenceRef: operation.occurrenceRef),
              let spec = place.quick, Self.fingerprint(spec) == operation.declaration else { return false }
        return true
    }

    private func block(_ operation: inout ExtensionQuickOperation, kind: ExtensionQuickFailureKind) throws -> Never {
        operation.phase = .blocked
        operation.failure = kind
        try store.save(operation)
        throw ExtensionQuickError(kind: kind)
    }

    private func authorizationUnchanged() throws {
        guard let current = surfaces.read().groups[group], current.generation == generation,
              current.credential.sameAuthorization(as: credential) else {
            throw ExtensionQuickError(kind: .authorizationChanged)
        }
    }

    private func base(operationID: String, extensionID: String, shortcutID: String, source: String,
                      occurrenceRef: String?, input: ExtensionQuickInput?, declaration: String,
                      now: Date) -> ExtensionQuickOperation {
        .init(operationID: operationID, scope: scope, extensionID: extensionID, shortcutID: shortcutID,
              source: source, occurrenceRef: occurrenceRef, input: input, declaration: declaration,
              createdAt: now, updatedAt: now, phase: .preparing)
    }

    private func call(place: ExtensionShortcutPlace, mode: String, operationID: String?,
                      occurrenceRef: String?, input: ExtensionQuickInput?, ticket: String?) async throws -> ExtensionQuickResult {
        var quick = ExtensionQuickRequest(mode: mode,
                                          operationId: operationID.map { ExtensionQuickOperationID($0) },
                                          ticket: ticket, occurrenceRef: occurrenceRef, input: input)
        quick.caller = nil
        let body = ExtensionShortcutRequest(quick: quick, context: .here())
        let path = "/api/v1/extensions/\(place.extension)/-/shortcut/\(place.id)"
        let result: ExtensionShortcutResult = try await api.request(path, body: body, method: "POST")
        guard let result = result.quick else { throw ExtensionQuickError(kind: .malformed) }
        return result
    }

    private func validatedReceipt(_ result: ExtensionQuickResult, operationID: String) throws -> ExtensionQuickReceipt {
        guard let receipt = result.receipt, receipt.operationId.rawValue == operationID,
              !receipt.receiptId.isEmpty,
              [ExtensionQuickReceiptStatus.received, ExtensionQuickReceiptStatus.committed,
               ExtensionQuickReceiptStatus.delivered, ExtensionQuickReceiptStatus.executed].contains(receipt.status),
              JSON.parseDate(receipt.confirmedAt) != nil else {
            throw ExtensionQuickError(kind: .malformed)
        }
        return receipt
    }

    private func valid(place: ExtensionShortcutPlace, source: String, occurrenceRef: String?) -> Bool {
        guard let spec = place.quick,
              [ExtensionQuickInputKind.none, ExtensionQuickInputKind.option,
               ExtensionQuickInputKind.integer, ExtensionQuickInputKind.text].contains(spec.inputKind),
              [ExtensionQuickAudience.answer, ExtensionQuickAudience.full].contains(spec.audience),
              spec.sources.contains(source),
              (!credential.isAnswerOnly || spec.audience == ExtensionQuickAudience.answer),
              !(spec.requiresOccurrence ?? false) || occurrenceRef != nil else { return false }
        if let occurrenceRef {
            let range = occurrenceRef.utf8.count
            guard (8...192).contains(range), occurrenceRef.allSatisfy({ $0.isLetter || $0.isNumber || "._:-".contains($0) }) else {
                return false
            }
        }
        return true
    }

    private func validInput(_ input: ExtensionQuickInput?, spec: ExtensionQuickActionSpec) -> Bool {
        switch spec.inputKind {
        case ExtensionQuickInputKind.none:
            return input == nil
        case ExtensionQuickInputKind.option:
            guard let input, let option = input.optionId, !option.isEmpty, input.integer == nil, input.text == nil,
                  (1...64).contains(option.utf8.count) else { return false }
            return option.allSatisfy { $0.isLetter || $0.isNumber || "._:-".contains($0) }
        case ExtensionQuickInputKind.integer:
            guard let input, let value = input.integer, input.optionId == nil, input.text == nil else { return false }
            if let min = spec.min, value < Int64(min) { return false }
            if let max = spec.max, value > Int64(max) { return false }
            return true
        case ExtensionQuickInputKind.text:
            guard let input, let text = input.text, !text.isEmpty, input.optionId == nil, input.integer == nil,
                  text.utf8.count <= (spec.maxTextBytes ?? 0), !text.contains("\0") else { return false }
            return true
        default:
            return false
        }
    }

    static func validOperation(_ value: String) -> Bool {
        (8...128).contains(value.utf8.count) && value.allSatisfy {
            $0.isLetter || $0.isNumber || "._:-".contains($0)
        }
    }

    static func deterministicOperation(scope: ExtensionQuickScope, extensionID: String, shortcutID: String,
                                       source: String, occurrenceRef: String?, input: ExtensionQuickInput?) -> String {
        let raw = [scope.group, scope.hub, scope.manager, scope.installation, scope.authorization,
                   scope.generation.uuidString, extensionID, shortcutID, source, occurrenceRef ?? "",
                   stableInput(input)].joined(separator: "\n")
        return "q_" + ExtensionQuickScope.digest(raw)
    }

    private static func stableInput(_ input: ExtensionQuickInput?) -> String {
        guard let input, let data = try? JSONEncoder().encode(input),
              let text = String(data: data, encoding: .utf8) else { return "" }
        return text
    }

    static func fingerprint(_ spec: ExtensionQuickActionSpec) -> String {
        let encoder = JSONEncoder(); encoder.outputFormatting = [.sortedKeys]
        let data = (try? encoder.encode(spec)) ?? Data()
        return data.base64EncodedString()
    }

    static func isAmbiguous(_ error: Error) -> Bool {
        if error is CancellationError { return false }
        if let error = error as? ExtensionQuickError { return error.kind == .uncertain || error.kind == .malformed }
        guard let http = error as? ExtensionSurfaceHTTPError else { return true }
        return http.status == 0 || (500...599).contains(http.status)
    }

    static func error(_ error: Error, fallback: ExtensionQuickFailureKind) -> ExtensionQuickError {
        if let error = error as? ExtensionQuickError { return error }
        guard let http = error as? ExtensionSurfaceHTTPError else {
            return ExtensionQuickError(kind: fallback)
        }
        let kind: ExtensionQuickFailureKind
        switch http.status {
        case 400, 422: kind = .invalid
        case 401, 403: kind = .denied
        case 404: kind = .notFound
        case 409: kind = .conflict
        case 500...599: kind = .unavailable
        default: kind = fallback
        }
        return .init(kind: kind, status: http.status, code: http.code)
    }
}

private nonisolated enum ExtensionQuickMode {
    static let snapshot = ExtensionQuickModeValues.snapshot
    static let prepare = ExtensionQuickModeValues.prepare
    static let execute = ExtensionQuickModeValues.execute
    static let receipt = ExtensionQuickModeValues.receipt
}

private nonisolated enum ExtensionQuickModeValues {
    static let snapshot = "snapshot"
    static let prepare = "prepare"
    static let execute = "execute"
    static let receipt = "receipt"
}

nonisolated extension ExtensionQuickReceipt {
    /// `received` is durable acceptance only; it must not be presented as delivery or execution.
    var healthConfirmation: String {
        switch status {
        case ExtensionQuickReceiptStatus.executed:
            return message?.isEmpty == false ? message! : String(localized: "Executed in Health")
        case ExtensionQuickReceiptStatus.delivered:
            return message?.isEmpty == false ? message! : String(localized: "Delivered to Health")
        case ExtensionQuickReceiptStatus.received:
            return message?.isEmpty == false ? message! : String(localized: "Received by Health")
        default:
            return message?.isEmpty == false ? message! : String(localized: "Confirmed by Health")
        }
    }
}
