import Foundation
import Testing
@testable import Persona

struct DeviceRelaySessionTests {
    private func makeSession(gateway: StubHealthGateway, consent: DeviceRelayConsent = DeviceRelayConsent()) async
        -> (DeviceRelaySession, RelayFrameSender, DeviceRelayConsent) {
        let sender = RelayFrameSender()
        let session = DeviceRelaySession(route: relayTestRoute, appVersion: "1.0", validManagers: ["manager-a"],
                                         consent: consent, gateway: gateway, now: { relayTestNow },
                                         send: { sender.send($0) })
        await session.start()
        sender.reset()
        return (session, sender, consent)
    }

    private func approve(_ consent: DeviceRelayConsent, generation: Int64 = 42) async {
        let key = DeviceRelayConsentKey(route: relayTestRoute, managerID: "manager-a",
                                        installationID: relayTestInstallation, generation: generation,
                                        channel: "health-read")
        await consent.approve(key)
    }

    private func code(_ frame: [String: DeviceRelayJSON]) -> String? {
        frame["error"]?.object?["code"]?.string
    }

    @Test func registrationDeclaresOriginBindingV1AndReadOnlyForegroundMeta() async {
        let sender = RelayFrameSender()
        let session = DeviceRelaySession(route: relayTestRoute, appVersion: "1.0", validManagers: ["manager-a"],
                                         gateway: StubHealthGateway(), now: { relayTestNow }, send: { sender.send($0) })
        await session.start()
        let registration = sender.frames.first
        #expect(registration?["type"]?.string == "device_relay_register")
        #expect(registration?["device_id"]?.string == "paired-device")
        #expect(registration?["origin_binding"]?.object?["version"]?.int64() == 1)
        #expect(registration?["origin_binding"]?.object?["required"]?.bool == true)
        #expect(registration?["meta"]?.object?["read_only"]?.bool == true)
        #expect(registration?["meta"]?.object?["foreground_only"]?.bool == true)
    }

    @Test func everyInvalidOriginIsRejectedBeforeAnyHealthKitQuery() async throws {
        let gateway = StubHealthGateway()
        let (session, sender, _) = await makeSession(gateway: gateway)
        var cases: [(String, [String: Any]?, Bool, String)] = []

        cases.append(("missing", nil, false, "origin_binding_required"))
        var extra = relayOriginFields(); extra["extra"] = true
        cases.append(("extra", extra, true, "origin_binding_invalid"))
        var version = relayOriginFields(); version["version"] = "1"
        cases.append(("version", version, true, "origin_binding_invalid"))
        var manager = relayOriginFields(); manager["manager_id"] = "manager-b"
        cases.append(("manager", manager, true, "origin_binding_invalid"))
        var device = relayOriginFields(); device["device_id"] = "other-device"
        cases.append(("device", device, true, "origin_binding_invalid"))
        var installation = relayOriginFields(); installation["installation_id"] = "too-short"
        cases.append(("installation", installation, true, "origin_binding_invalid"))
        var generation = relayOriginFields(); generation["installation_generation"] = "42"
        cases.append(("generation", generation, true, "origin_binding_invalid"))
        var operation = relayOriginFields(); operation["operation"] = "device.relay.cancel"
        cases.append(("operation", operation, true, "origin_binding_invalid"))
        var expired = relayOriginFields(); expired["expires_at"] = "2026-12-23T06:59:59Z"
        cases.append(("expired", expired, true, "origin_binding_expired"))
        var future = relayOriginFields(); future["issued_at"] = "2026-12-23T07:01:01Z"; future["expires_at"] = "2026-12-23T07:01:30Z"
        cases.append(("future", future, true, "origin_binding_invalid"))

        for (index, testCase) in cases.enumerated() {
            let data = try relayCallData("invalid-\(index)", origin: testCase.1, includeOrigin: testCase.2)
            await session.receive(data)
            let result = sender.results.last
            #expect(result?["call_id"]?.string == "invalid-\(index)")
            #expect(code(result ?? [:]) == testCase.3)
        }
        #expect(gateway.recordsCalls == 0)
        #expect(gateway.summariesCalls == 0)
    }

    @Test func unconfirmedInstallationCannotReadAndGenerationChangeNeedsNewApproval() async throws {
        let gateway = StubHealthGateway()
        let (session, sender, consent) = await makeSession(gateway: gateway)
        await session.receive(try relayCallData("pending-approval"))
        await waitUntil { sender.results.count == 1 }
        #expect(code(sender.results[0]) == "permission_required")
        #expect(gateway.recordsCalls == 0)
        let requests = await consent.requests(for: relayTestRoute)
        #expect(requests.count == 1)

        await approve(consent)
        await session.receive(try relayCallData("approved"))
        await waitUntil { sender.results.count == 2 }
        #expect(sender.results[1]["ok"]?.bool == true)
        #expect(gateway.recordsCalls == 1)

        await session.receive(try relayCallData("new-generation", origin: {
            var fields = relayOriginFields(); fields["installation_generation"] = 43; return fields
        }()))
        await waitUntil { sender.results.count == 3 }
        #expect(code(sender.results[2]) == "permission_required")
        #expect(gateway.recordsCalls == 1)
    }

    @Test func cancellationTerminatesOnceAndLaterCancelsHaveNoEffect() async throws {
        let gateway = StubHealthGateway()
        gateway.recordDelay = 30
        let (session, sender, consent) = await makeSession(gateway: gateway)
        await approve(consent)
        await session.receive(try relayCallData("cancel-once"))
        await waitUntil { gateway.recordsCalls == 1 }
        await session.receive(try relayCancelData("cancel-once", reason: "caller_cancelled"))
        await waitUntil { sender.results.count == 1 }
        #expect(sender.results[0]["ok"]?.bool == false)
        #expect(code(sender.results[0]) == "cancelled")

        await session.receive(try relayCancelData("cancel-once", reason: "timeout"))
        try await Task.sleep(for: .milliseconds(100))
        #expect(sender.results.count == 1)
    }

    @Test func deadlineTimeoutHasOneTerminalResult() async throws {
        let gateway = StubHealthGateway()
        gateway.recordDelay = 30
        let (session, sender, consent) = await makeSession(gateway: gateway)
        await approve(consent)
        await session.receive(try relayCallData("timeout", deadlineMS: 50))
        await waitUntil { sender.results.count == 1 }
        #expect(code(sender.results[0]) == "unavailable")
        await session.receive(try relayCancelData("timeout", reason: "caller_cancelled"))
        try await Task.sleep(for: .milliseconds(100))
        #expect(sender.results.count == 1)
    }

    @Test func wrongBoundCancelAndUnknownHostReasonDoNotCancel() async throws {
        let gateway = StubHealthGateway()
        let (session, sender, consent) = await makeSession(gateway: gateway)
        await approve(consent)
        await session.receive(try relayCallData("keep-going"))
        var wrong = relayOriginFields(operation: "device.relay.cancel")
        wrong["installation_id"] = String(repeating: "b", count: 64)
        await session.receive(try relayCancelData("keep-going", origin: wrong, includeOrigin: true))
        await session.receive(try relayCancelData("keep-going", reason: "other"))
        await waitUntil { sender.results.count == 1 }
        #expect(sender.results[0]["ok"]?.bool == true)
    }

    @Test func stopClearsPendingAndALateCompletionCannotSend() async throws {
        let gateway = StubHealthGateway()
        gateway.recordDelay = 0.2
        let (session, sender, consent) = await makeSession(gateway: gateway)
        await approve(consent)
        await session.receive(try relayCallData("stopped"))
        await waitUntil { gateway.recordsCalls == 1 }
        await session.stop(notifyHub: false)
        try await Task.sleep(for: .milliseconds(300))
        #expect(sender.results.isEmpty)
    }

    @Test func duplicateInFlightCallExecutesOnlyOnce() async throws {
        let gateway = StubHealthGateway()
        gateway.recordDelay = 0.05
        let (session, sender, consent) = await makeSession(gateway: gateway)
        await approve(consent)
        let data = try relayCallData("duplicate")
        await session.receive(data)
        await session.receive(data)
        await waitUntil { sender.results.count == 1 }
        try await Task.sleep(for: .milliseconds(100))
        #expect(sender.results.count == 1)
        #expect(gateway.recordsCalls == 1)
    }
}
