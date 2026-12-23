import Foundation
import Testing
@testable import Persona

struct DeviceRelayProtocolTests {
    private let issued = Date(timeIntervalSince1970: 1_798_009_200.123)

    private static var validFields: [String: DeviceRelayJSON] {
        [
            "version": .number("1"),
            "manager_id": .string("manager-a"),
            "installation_id": .string(String(repeating: "a", count: 32)),
            "installation_generation": .number("42"),
            "channel": .string("health-read"),
            "device_id": .string("paired-device"),
            "operation": .string("device.relay.call"),
            "scope": .string("device.relay:health-read"),
            "issued_at": .string("2026-12-23T07:00:00.123Z"),
            "expires_at": .string("2026-12-23T07:00:30.123Z"),
        ]
    }

    private func parse(_ fields: [String: DeviceRelayJSON], operation: DeviceRelayOperation = .call) throws -> DeviceRelayOrigin {
        try DeviceRelayOrigin.parse(.object(fields), expected: operation)
    }

    @Test func validOriginUsesExactWireTypesAndFractionalTime() throws {
        let origin = try parse(Self.validFields)
        #expect(origin.managerID == "manager-a")
        #expect(origin.installationGeneration == 42)
        #expect(origin.expiresAt.timeIntervalSince(origin.issuedAt) == 30)
        #expect(origin.isCurrent(now: issued, routeDeviceID: "paired-device", validManagers: ["manager-a"]))
        #expect(origin.expiryStatus(now: issued) == nil)
        #expect(origin.expiryStatus(now: origin.expiresAt) == .originBindingExpired)
    }

    @Test(arguments: [
        "version", "manager_id", "installation_id", "installation_generation", "channel",
        "device_id", "operation", "scope", "issued_at", "expires_at",
    ]) func everyRequiredFieldIsPresent(field: String) throws {
        var fields = Self.validFields
        fields.removeValue(forKey: field)
        #expect(throws: DeviceRelayError.originBindingInvalid) { try parse(fields) }
    }

    @Test func extraAndDuplicateFieldsAreRejected() throws {
        var extra = Self.validFields
        extra["unknown"] = .string("value")
        #expect(throws: DeviceRelayError.originBindingInvalid) { try parse(extra) }

        let raw = """
        {"version":1,"version":1,"manager_id":"manager-a","installation_id":"\(String(repeating: "a", count: 32))","installation_generation":42,"channel":"health-read","device_id":"paired-device","operation":"device.relay.call","scope":"device.relay:health-read","issued_at":"2026-12-23T07:00:00Z","expires_at":"2026-12-23T07:00:30Z"}
        """
        #expect(throws: DeviceRelayJSON.ParseError.duplicateField) {
            _ = try DeviceRelayJSON.parseObject(Data(raw.utf8))
        }
    }

    private static var invalidChanges: [[String: DeviceRelayJSON]] {
        [
            ["version": .string("1")], ["version": .number("1.0")], ["version": .bool(true)], ["version": .number("2")],
            ["manager_id": .string("")], ["manager_id": .string(" ")],
            ["manager_id": .string(String(repeating: "m", count: 65))],
            ["installation_id": .string(String(repeating: "a", count: 31))],
            ["installation_id": .string(String(repeating: "a", count: 65))],
            ["installation_generation": .string("42")], ["installation_generation": .number("42.0")],
            ["installation_generation": .bool(true)], ["installation_generation": .number("0")],
            ["installation_generation": .number("-1")],
            ["installation_generation": .number("9223372036854775808")],
            ["channel": .string("other")], ["device_id": .string("")], ["device_id": .string("other device")],
            ["operation": .string("device.relay.cancel")], ["scope": .string("device.relay:other")],
            ["issued_at": .string("yesterday")], ["expires_at": .string("2026-12-23T07:00:00Z")],
            ["expires_at": .string("2026-12-23T07:02:01Z")], ["expires_at": .number("30")],
        ]
    }

    @Test(arguments: invalidChanges) func malformedOrOverbroadOriginsAreRejected(changes: [String: DeviceRelayJSON]) throws {
        var fields = Self.validFields
        for (key, value) in changes { fields[key] = value }
        #expect(throws: DeviceRelayError.originBindingInvalid) { try parse(fields) }
    }

    @Test func cancellationRequiresItsOwnOperation() throws {
        #expect(throws: DeviceRelayError.originBindingInvalid) { try parse(Self.validFields, operation: .cancel) }
        var fields = Self.validFields
        fields["operation"] = .string("device.relay.cancel")
        let cancel = try parse(fields, operation: .cancel)
        #expect(cancel.operation == .cancel)
    }

    @Test func routeManagerDeviceAndFutureIssueAreCheckedBeforeQueries() throws {
        let origin = try parse(Self.validFields)
        #expect(!origin.isCurrent(now: issued, routeDeviceID: "other", validManagers: ["manager-a"]))
        #expect(!origin.isCurrent(now: issued, routeDeviceID: "paired-device", validManagers: ["manager-b"]))
        #expect(!origin.isCurrent(now: issued.addingTimeInterval(-61),
                                  routeDeviceID: "paired-device", validManagers: ["manager-a"]))
    }

    @Test func registrationRequiresEveryIdentityForegroundManagerAndLocalCondition() {
        let policy = DeviceRelayRegistrationPolicy(
            isRealPhone: true, isDemo: false, isForeground: true, isConnected: true,
            hasAuthenticatedHello: true, healthModuleLoaded: true, managerRosterKnown: true,
            hasFullDeviceCredential: true, localHealthAllowed: true
        )
        #expect(policy.canRegister)
        let conditions: [WritableKeyPath<DeviceRelayRegistrationPolicy, Bool>] = [
            \.isRealPhone, \.isDemo, \.isForeground, \.isConnected, \.hasAuthenticatedHello,
            \.healthModuleLoaded, \.managerRosterKnown, \.hasFullDeviceCredential, \.localHealthAllowed,
        ]
        for condition in conditions {
            var changed = policy
            changed[keyPath: condition].toggle()
            #expect(!changed.canRegister)
        }
    }

    @Test func missingOriginIsDistinctFromMalformedOrigin() {
        #expect(throws: DeviceRelayError.originBindingRequired) {
            try DeviceRelayOrigin.parse(nil, expected: .call)
        }
        #expect(throws: DeviceRelayError.originBindingInvalid) {
            try DeviceRelayOrigin.parse(.null, expected: .call)
        }
    }

    @Test func parserRejectsTrailingJSONAndNonObjects() throws {
        #expect(throws: DeviceRelayJSON.ParseError.malformed) {
            _ = try DeviceRelayJSON.parseObject(Data("{} trailing".utf8))
        }
        #expect(throws: DeviceRelayJSON.ParseError.malformed) {
            _ = try DeviceRelayJSON.parseObject(Data("[]".utf8))
        }
    }
}
