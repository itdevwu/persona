import Foundation

/// The small JSON representation used by the relay. Unlike `JSONSerialization`, it keeps
/// numbers in their wire form and rejects duplicate object fields instead of silently
/// keeping the last value.
nonisolated enum DeviceRelayJSON: Sendable, Equatable {
    case object([String: DeviceRelayJSON])
    case array([DeviceRelayJSON])
    case string(String)
    case number(String)
    case bool(Bool)
    case null

    enum ParseError: Error, Equatable {
        case malformed
        case duplicateField
        case tooDeep
        case tooLarge
    }

    static func parseObject(_ data: Data, maxBytes: Int = 512 * 1024) throws -> [String: DeviceRelayJSON] {
        guard data.count <= maxBytes else { throw ParseError.tooLarge }
        var parser = Parser(bytes: [UInt8](data))
        let value = try parser.parse(depth: 0)
        parser.skipWhitespace()
        guard parser.isAtEnd, case .object(let object) = value else { throw ParseError.malformed }
        return object
    }

    var object: [String: DeviceRelayJSON]? {
        if case .object(let value) = self { return value }
        return nil
    }

    var array: [DeviceRelayJSON]? {
        if case .array(let value) = self { return value }
        return nil
    }

    var string: String? {
        if case .string(let value) = self { return value }
        return nil
    }

    var bool: Bool? {
        if case .bool(let value) = self { return value }
        return nil
    }

    func int64() -> Int64? {
        guard case .number(let text) = self,
              text == "0" || text.first != "0" || text.hasPrefix("-0"),
              !text.contains("."), !text.contains("e"), !text.contains("E") else { return nil }
        return Int64(text)
    }

    nonisolated private struct Parser {
        let bytes: [UInt8]
        var index = 0

        var isAtEnd: Bool { index == bytes.count }

        mutating func skipWhitespace() {
            while !isAtEnd {
                switch bytes[index] {
                case 0x20, 0x09, 0x0a, 0x0d: index += 1
                default: return
                }
            }
        }

        mutating func parse(depth: Int) throws -> DeviceRelayJSON {
            guard depth <= 32 else { throw ParseError.tooDeep }
            skipWhitespace()
            guard !isAtEnd else { throw ParseError.malformed }
            switch bytes[index] {
            case 0x7b: return try parseObject(depth: depth + 1)
            case 0x5b: return try parseArray(depth: depth + 1)
            case 0x22: return .string(try parseString())
            case 0x74:
                try expectLiteral([0x74, 0x72, 0x75, 0x65])
                return .bool(true)
            case 0x66:
                try expectLiteral([0x66, 0x61, 0x6c, 0x73, 0x65])
                return .bool(false)
            case 0x6e:
                try expectLiteral([0x6e, 0x75, 0x6c, 0x6c])
                return .null
            case 0x2d, 0x30...0x39: return .number(try parseNumber())
            default: throw ParseError.malformed
            }
        }

        private mutating func parseObject(depth: Int) throws -> DeviceRelayJSON {
            index += 1 // {
            skipWhitespace()
            if consume(0x7d) { return .object([:]) }
            var fields: [String: DeviceRelayJSON] = [:]
            while true {
                skipWhitespace()
                guard bytes[index] == 0x22 else { throw ParseError.malformed }
                let key = try parseString()
                guard fields[key] == nil else { throw ParseError.duplicateField }
                skipWhitespace()
                try expect(0x3a)
                let value = try parse(depth: depth)
                fields[key] = value
                skipWhitespace()
                if consume(0x7d) { return .object(fields) }
                try expect(0x2c)
            }
        }

        private mutating func parseArray(depth: Int) throws -> DeviceRelayJSON {
            index += 1 // [
            skipWhitespace()
            if consume(0x5d) { return .array([]) }
            var values: [DeviceRelayJSON] = []
            while true {
                values.append(try parse(depth: depth))
                skipWhitespace()
                if consume(0x5d) { return .array(values) }
                try expect(0x2c)
            }
        }

        private mutating func parseString() throws -> String {
            let start = index
            try expect(0x22)
            var escaped = false
            while !isAtEnd {
                let byte = bytes[index]
                if escaped {
                    escaped = false
                    index += 1
                    continue
                }
                if byte == 0x5c {
                    escaped = true
                    index += 1
                    continue
                }
                index += 1
                if byte == 0x22 {
                    let literal = Data(bytes[start..<index])
                    guard let value = try? JSONSerialization.jsonObject(with: literal, options: [.fragmentsAllowed]) as? String else {
                        throw ParseError.malformed
                    }
                    return value
                }
            }
            throw ParseError.malformed
        }

        private mutating func parseNumber() throws -> String {
            let start = index
            if consume(0x2d) {
                guard !isAtEnd else { throw ParseError.malformed }
            }
            if consume(0x30) {
                // A leading zero is only valid as the complete integer part.
            } else {
                guard let byte = current, (0x31...0x39).contains(byte) else { throw ParseError.malformed }
                while let byte = current, (0x30...0x39).contains(byte) { index += 1 }
            }
            if consume(0x2e) {
                guard let byte = current, (0x30...0x39).contains(byte) else { throw ParseError.malformed }
                while let byte = current, (0x30...0x39).contains(byte) { index += 1 }
            }
            if consume(0x65) || consume(0x45) {
                if consume(0x2b) || consume(0x2d) {}
                guard let byte = current, (0x30...0x39).contains(byte) else { throw ParseError.malformed }
                while let byte = current, (0x30...0x39).contains(byte) { index += 1 }
            }
            return String(decoding: bytes[start..<index], as: UTF8.self)
        }

        private var current: UInt8? {
            isAtEnd ? nil : bytes[index]
        }

        private mutating func consume(_ expected: UInt8) -> Bool {
            guard current == expected else { return false }
            index += 1
            return true
        }

        private mutating func expect(_ expected: UInt8) throws {
            guard consume(expected) else { throw ParseError.malformed }
        }

        private mutating func expectLiteral(_ literal: [UInt8]) throws {
            guard index + literal.count <= bytes.count else { throw ParseError.malformed }
            guard Array(bytes[index..<index + literal.count]) == literal else { throw ParseError.malformed }
            index += literal.count
        }
    }
}

nonisolated enum DeviceRelayTime {
    static func parse(_ text: String) -> Date? {
        let fractional = ISO8601DateFormatter()
        fractional.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        if let date = fractional.date(from: text) { return date }
        let plain = ISO8601DateFormatter()
        plain.formatOptions = [.withInternetDateTime]
        return plain.date(from: text)
    }

    static func string(_ date: Date) -> String {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return formatter.string(from: date)
    }
}

nonisolated enum DeviceRelayWire {
    static let channel = "health-read"
    static let scope = "device.relay:health-read"
    static let protocolVersion = 1
    static let originVersion = 1
}

nonisolated enum DeviceRelayOperation: String, Sendable {
    case call = "device.relay.call"
    case cancel = "device.relay.cancel"
}

nonisolated enum DeviceRelayError: String, Error, Sendable, Equatable {
    case originBindingRequired = "origin_binding_required"
    case originBindingInvalid = "origin_binding_invalid"
    case originBindingExpired = "origin_binding_expired"
    case permissionRequired = "permission_required"
    case permissionDenied = "permission_denied"
    case unsupported = "unsupported"
    case invalidQuery = "invalid_query"
    case writeDenied = "write_denied"
    case cursorExpired = "cursor_expired"
    case unavailable = "unavailable"
    case cancelled = "cancelled"
}

/// The ten-field proof copied from the authenticated Manager-to-Hub relay path.
/// The phone never receives or holds the Manager's signing key.
nonisolated struct DeviceRelayRegistrationPolicy: Sendable, Equatable {
    var isRealPhone: Bool
    var isDemo: Bool
    var isForeground: Bool
    var isConnected: Bool
    var hasAuthenticatedHello: Bool
    var healthModuleLoaded: Bool
    var managerRosterKnown: Bool
    var hasFullDeviceCredential: Bool
    var localHealthAllowed: Bool

    var canRegister: Bool {
        isRealPhone && !isDemo && isForeground && isConnected && hasAuthenticatedHello &&
            healthModuleLoaded && managerRosterKnown && hasFullDeviceCredential && localHealthAllowed
    }
}

nonisolated struct DeviceRelayOrigin: Sendable, Equatable {
    let managerID: String
    let installationID: String
    let installationGeneration: Int64
    let channel: String
    let deviceID: String
    let operation: DeviceRelayOperation
    let scope: String
    let issuedAt: Date
    let expiresAt: Date

    private static let fields: Set<String> = [
        "version", "manager_id", "installation_id", "installation_generation",
        "channel", "device_id", "operation", "scope", "issued_at", "expires_at",
    ]

    static func parse(_ value: DeviceRelayJSON?, expected operation: DeviceRelayOperation) throws -> Self {
        guard let value else { throw DeviceRelayError.originBindingRequired }
        guard case .object(let fields) = value,
              Set(fields.keys) == Self.fields,
              fields["version"]?.int64() == 1,
              let managerID = fields["manager_id"]?.string, validID(managerID, max: 64),
              let installationID = fields["installation_id"]?.string,
              (32...64).contains(installationID.utf8.count), !installationID.contains(where: \.isWhitespace),
              let generation = fields["installation_generation"]?.int64(), generation > 0,
              fields["channel"]?.string == DeviceRelayWire.channel,
              let deviceID = fields["device_id"]?.string, validID(deviceID, max: 128),
              fields["operation"]?.string == operation.rawValue,
              fields["scope"]?.string == DeviceRelayWire.scope,
              let issuedText = fields["issued_at"]?.string,
              let expiresText = fields["expires_at"]?.string,
              let issuedAt = DeviceRelayTime.parse(issuedText), let expiresAt = DeviceRelayTime.parse(expiresText),
              expiresAt > issuedAt,
              expiresAt.timeIntervalSince(issuedAt) <= 120 else {
            throw DeviceRelayError.originBindingInvalid
        }
        return Self(managerID: managerID, installationID: installationID,
                    installationGeneration: generation, channel: DeviceRelayWire.channel,
                    deviceID: deviceID, operation: operation, scope: DeviceRelayWire.scope,
                    issuedAt: issuedAt, expiresAt: expiresAt)
    }

    func isCurrent(now: Date, routeDeviceID: String, validManagers: Set<String>) -> Bool {
        guard validManagers.contains(managerID), deviceID == routeDeviceID else { return false }
        guard issuedAt > Date(timeIntervalSince1970: 0), issuedAt <= now.addingTimeInterval(60) else { return false }
        return true
    }

    func expiryStatus(now: Date) -> DeviceRelayError? {
        expiresAt <= now ? .originBindingExpired : nil
    }

    private static func validID(_ value: String, max: Int) -> Bool {
        (1...max).contains(value.utf8.count) && !value.contains(where: \.isWhitespace)
    }
}
