import Foundation

nonisolated struct DeviceRelayRoute: Hashable, Sendable {
    let accountID: String
    let hubID: String
    let deviceID: String
}

nonisolated struct DeviceRelayConsentKey: Hashable, Sendable {
    let route: DeviceRelayRoute
    let managerID: String
    let installationID: String
    let generation: Int64
    let channel: String
}

nonisolated struct DeviceRelayConsentRequest: Sendable, Identifiable {
    let key: DeviceRelayConsentKey
    let requestedAt: Date

    var id: DeviceRelayConsentKey { key }
    var managerID: String { key.managerID }
}

/// In-memory per-Installation approval. Nothing is persisted across app launches, and a generation change never
/// inherits an earlier approval. Other hubs' approvals are untouched when one route is removed.
actor DeviceRelayConsent {
    static let shared = DeviceRelayConsent()

    private var grants: Set<DeviceRelayConsentKey> = []
    private var pending: [DeviceRelayConsentKey: Date] = [:]

    func allows(_ key: DeviceRelayConsentKey) -> Bool { grants.contains(key) }

    func request(_ key: DeviceRelayConsentKey, at date: Date = Date()) {
        guard !grants.contains(key) else { return }
        pending[key] = date
        postChanged()
    }

    func approve(_ key: DeviceRelayConsentKey) {
        pending.removeValue(forKey: key)
        grants.insert(key)
        postChanged()
    }

    func deny(_ key: DeviceRelayConsentKey) {
        pending.removeValue(forKey: key)
        grants.remove(key)
        postChanged()
    }

    func requests(for route: DeviceRelayRoute? = nil) -> [DeviceRelayConsentRequest] {
        pending.compactMap { key, date in
            guard route == nil || key.route == route else { return nil }
            return DeviceRelayConsentRequest(key: key, requestedAt: date)
        }.sorted { $0.requestedAt < $1.requestedAt }
    }

    func approvedManagers(for route: DeviceRelayRoute) -> Set<String> {
        Set(grants.filter { $0.route == route }.map(\.managerID))
    }

    func grants(for route: DeviceRelayRoute) -> [DeviceRelayConsentKey] {
        grants.filter { $0.route == route }.sorted {
            if $0.managerID != $1.managerID { return $0.managerID < $1.managerID }
            if $0.installationID != $1.installationID { return $0.installationID < $1.installationID }
            return $0.generation < $1.generation
        }
    }

    func revoke(_ key: DeviceRelayConsentKey) {
        grants.remove(key)
        pending.removeValue(forKey: key)
        postChanged()
    }

    func revokeRoute(_ route: DeviceRelayRoute) {
        for key in grants where key.route == route { grants.remove(key) }
        for (key, _) in pending where key.route == route { pending.removeValue(forKey: key) }
        postChanged()
    }

    func revokeManagers(_ managers: Set<String>, route: DeviceRelayRoute) {
        guard !managers.isEmpty else { return }
        for key in grants where key.route == route && managers.contains(key.managerID) { grants.remove(key) }
        for (key, _) in pending where key.route == route && managers.contains(key.managerID) { pending.removeValue(forKey: key) }
        postChanged()
    }

    private func postChanged() {
        DispatchQueue.main.async {
            NotificationCenter.default.post(name: .healthRelayConsentChanged, object: nil)
        }
    }
}

extension Notification.Name {
    static let healthRelayConsentChanged = Notification.Name("Persona.healthRelayConsentChanged")
}

private struct PendingCall: Sendable {
    let origin: DeviceRelayOrigin
    let generation: Int
    var timedOut = false
}

private struct CallFrame: Sendable {
    let callID: String
    let deadlineMS: Int64
    let origin: DeviceRelayJSON?
    let hasOrigin: Bool
    let payload: [String: DeviceRelayJSON]
}

private struct CancelFrame: Sendable {
    let callID: String
    let reason: String
    let origin: DeviceRelayJSON?
    let hasOrigin: Bool
}

actor DeviceRelaySession {
    private let route: DeviceRelayRoute
    private let deviceName: String
    private let appVersion: String
    private let send: @Sendable (Data) -> Void
    private let consent: DeviceRelayConsent
    private let bridge: HealthReadBridge
    private let now: @Sendable () -> Date

    private var validManagers: Set<String>
    private var active = false
    private var registered = false
    private var foreground = true
    private var generation = 0
    private var pending: [String: PendingCall] = [:]
    private var tasks: [String: Task<Void, Never>] = [:]
    private var completed: [String] = []

    init(route: DeviceRelayRoute, deviceName: String = "iPhone", appVersion: String,
         validManagers: Set<String>, consent: DeviceRelayConsent = .shared,
         gateway: (any HealthReadGateway)? = nil,
         now: @escaping @Sendable () -> Date = Date.init,
         send: @escaping @Sendable (Data) -> Void) {
        self.route = route
        self.deviceName = deviceName
        self.appVersion = appVersion
        self.validManagers = validManagers
        self.consent = consent
        self.now = now
        self.send = send
        self.bridge = HealthReadBridge(gateway: gateway ?? HealthKitReadGateway(), deviceID: route.deviceID, now: now)
    }

    func start() {
        guard !active else { return }
        generation += 1
        active = true
        registered = true
        foreground = true
        sendObject([
            "type": "device_relay_register",
            "channel": DeviceRelayWire.channel,
            "protocol_version": 1,
            "device_id": route.deviceID,
            "device_name": deviceName,
            "platform": "ios",
            "app_version": appVersion,
            "origin_binding": ["version": 1, "required": true],
            "meta": [
                "read_only": true,
                "foreground_only": true,
                "protocol_versions": [1],
            ],
        ])
    }

    /// Stops new calls and HealthKit work. `forgetConsent` is for account/hub/credential/permission removal, not a
    /// routine foreground transition or a transient socket drop.
    func stop(notifyHub: Bool, forgetConsent: Bool = false) async {
        guard active || !pending.isEmpty else { return }
        active = false
        registered = false
        generation += 1
        let ids = Array(pending.keys)
        for id in ids { tasks[id]?.cancel() }
        tasks.removeAll()
        pending.removeAll()
        completed.removeAll()
        await bridge.clearCursors()
        if notifyHub {            sendObject(["type": "device_relay_unregister", "channel": DeviceRelayWire.channel])
        }
        if forgetConsent {
            let route = route
            Task { await consent.revokeRoute(route) }
        }
    }

    func setForeground(_ value: Bool) {
        foreground = value
        if !value { Task { await stop(notifyHub: true) } }
    }

    func setValidManagers(_ managers: Set<String>) async {
        let removed = validManagers.subtracting(managers)
        validManagers = managers
        guard active else { return }
        for (id, call) in pending where !managers.contains(call.origin.managerID) {
            tasks[id]?.cancel()
        }
        for manager in removed {
            await bridge.clearCursors(manager: manager)
        }
        if !removed.isEmpty {
            await consent.revokeManagers(removed, route: route)
        }
    }

    func receive(_ data: Data) {
        guard active,
              let fields = try? DeviceRelayJSON.parseObject(data, maxBytes: 768 * 1024),
              let type = fields["type"]?.string,
              fields["channel"]?.string == DeviceRelayWire.channel else { return }
        switch type {
        case "device_relay_call": receiveCall(fields)
        case "device_relay_cancel": receiveCancel(fields)
        default: return
        }
    }

    // MARK: Calls

    private func receiveCall(_ fields: [String: DeviceRelayJSON]) {
        guard let callID = validCallID(fields["call_id"]), pending[callID] == nil,
              !completed.contains(callID) else { return }
        let deadline = fields["deadline_ms"]?.int64() ?? 15_000
        guard (1...60_000).contains(deadline) else { return }
        let payload: [String: DeviceRelayJSON]
        if let raw = fields["payload"], raw != .null {
            guard let object = raw.object else { return }
            payload = object
        } else {
            payload = [:]
        }
        let hasOrigin = fields["origin_binding"] != nil
        let originJSON = fields["origin_binding"]
        let origin: DeviceRelayOrigin
        do {
            origin = try DeviceRelayOrigin.parse(originJSON, expected: .call)
            try validate(origin)
        } catch let error as DeviceRelayError {
            sendFailure(callID: callID, code: error, message: error == .originBindingExpired
                        ? "The health-read origin binding has expired" : "The health-read origin binding is invalid")
            return
        } catch {
            return
        }
        guard pending.count < 8 else {
            sendFailure(callID: callID, code: .unavailable, message: "Too many Health reads are already in progress")
            return
        }
        guard foreground else {
            sendFailure(callID: callID, code: .unavailable, message: "Persona is not in the foreground")
            return
        }
        let call = CallFrame(callID: callID, deadlineMS: deadline, origin: originJSON,
                             hasOrigin: hasOrigin, payload: payload)
        let generation = generation
        pending[callID] = PendingCall(origin: origin, generation: generation)
        tasks[callID] = Task { [weak self] in
            await self?.run(call)
        }
    }

    private func run(_ call: CallFrame) async {
        let id = call.callID
        guard var current = pending[id], current.generation == generation else { return }
        let started = now()
        let remaining = min(TimeInterval(call.deadlineMS) / 1000,
                            current.origin.expiresAt.timeIntervalSince(started))
        guard remaining > 0 else {
            finish(id: id, result: .failure(HealthReadFailure(.originBindingExpired, "The origin binding has expired")))
            return
        }
        let callGeneration = current.generation
        let timeout = Task { [weak self] in
            try? await Task.sleep(nanoseconds: UInt64(remaining * 1_000_000_000))
            await self?.timeout(id: id, generation: callGeneration)
        }
        defer { timeout.cancel() }

        let key = consentKey(current.origin)
        var approved = await consent.allows(key)
        if !approved {
            await consent.request(key)
        }
        if Task.isCancelled {
            finishCancelled(id: id)
            return
        }
        let request: HealthReadRequest
        do {
            request = try HealthReadRequest.parse(call.payload)
        } catch let failure as HealthReadFailure {
            finish(id: id, result: .failure(failure))
            return
        } catch {
            finish(id: id, result: .failure(HealthReadFailure(.invalidQuery, "Invalid health query")))
            return
        }
        approved = await consent.allows(key)
        let result = await bridge.read(request, origin: current.origin, installationApproved: approved)
        if Task.isCancelled {
            finishCancelled(id: id)
        } else {
            finish(id: id, result: result)
        }
    }

    private func timeout(id: String, generation: Int) {
        guard var call = pending[id], call.generation == generation, active else { return }
        call.timedOut = true
        pending[id] = call
        tasks[id]?.cancel()
    }

    private func finishCancelled(id: String) {
        guard let call = pending[id], call.generation == generation, active else { return }
        if call.timedOut {
            finish(id: id, result: .failure(HealthReadFailure(.unavailable, "Health read timed out")))
        } else {
            finish(id: id, result: .failure(HealthReadFailure(.cancelled, "Health read cancelled")))
        }
    }

    private func finish(id: String, result: HealthReadResult) {
        guard let call = pending[id], call.generation == generation, active else { return }
        pending.removeValue(forKey: id)
        tasks[id]?.cancel()
        tasks.removeValue(forKey: id)
        completed.append(id)
        if completed.count > 128 { completed.removeFirst(completed.count - 128) }
        if let value = result.result {
            sendSuccess(callID: id, result: value)
        } else if let failure = result.failure {
            sendFailure(callID: id, code: failure.code, message: failure.message)
        }
    }

    // MARK: Cancellation

    private func receiveCancel(_ fields: [String: DeviceRelayJSON]) {
        guard let callID = validCallID(fields["call_id"]), let pendingCall = pending[callID] else { return }
        let reason = fields["reason"]?.string ?? "caller_cancelled"
        let hasOrigin = fields["origin_binding"] != nil
        if !hasOrigin {
            // The hub itself uses this narrow, unsigned cancellation for timeout and caller cancellation only.
            guard reason == "timeout" || reason == "caller_cancelled" else { return }
        } else {
            guard let origin = try? DeviceRelayOrigin.parse(fields["origin_binding"], expected: .cancel),
                  (try? validate(origin)) != nil,
                  origin.managerID == pendingCall.origin.managerID,
                  origin.deviceID == pendingCall.origin.deviceID,
                  origin.installationID == pendingCall.origin.installationID,
                  origin.installationGeneration == pendingCall.origin.installationGeneration else { return }
        }
        if reason == "timeout" {
            var call = pendingCall
            call.timedOut = true
            pending[callID] = call
        }
        tasks[callID]?.cancel()
    }

    // MARK: Origin and output

    private func validate(_ origin: DeviceRelayOrigin) throws {
        guard origin.isCurrent(now: now(), routeDeviceID: route.deviceID, validManagers: validManagers) else {
            throw DeviceRelayError.originBindingInvalid
        }
        if let expired = origin.expiryStatus(now: now()) { throw expired }
    }

    private func consentKey(_ origin: DeviceRelayOrigin) -> DeviceRelayConsentKey {
        DeviceRelayConsentKey(route: route, managerID: origin.managerID,
                              installationID: origin.installationID,
                              generation: origin.installationGeneration, channel: DeviceRelayWire.channel)
    }

    private func validCallID(_ value: DeviceRelayJSON?) -> String? {
        guard let id = value?.string, (1...128).contains(id.utf8.count) else { return nil }
        return id
    }

    private func sendSuccess(callID: String, result: [String: DeviceRelayJSON]) {
        let payload = result.mapValues(\.anyValue)
        var frame: [String: Any] = [
            "type": "device_relay_result",
            "channel": DeviceRelayWire.channel,
            "call_id": callID,
            "ok": true,
            "result": payload,
        ]
        if Self.serializedSize(frame) > 4 * 1024 * 1024 {
            frame = Self.failureFrame(callID: callID, code: "unavailable", message: "Health result is too large; use a smaller limit")
        }
        sendObject(frame)
    }

    private func sendFailure(callID: String, code: DeviceRelayError, message: String) {
        sendObject(Self.failureFrame(callID: callID, code: code.rawValue, message: message))
    }

    private func sendObject(_ object: [String: Any]) {
        guard let data = try? JSONSerialization.data(withJSONObject: object) else { return }
        send(data)
    }

    private static func failureFrame(callID: String, code: String, message: String) -> [String: Any] {
        [
            "type": "device_relay_result",
            "channel": DeviceRelayWire.channel,
            "call_id": callID,
            "ok": false,
            "error": ["code": code, "message": String(message.prefix(4_000))],
        ]
    }

    private static func serializedSize(_ object: [String: Any]) -> Int {
        (try? JSONSerialization.data(withJSONObject: object).count) ?? .max
    }
}

nonisolated extension DeviceRelayJSON {
    var anyValue: Any {
        return switch self {
        case .object(let fields): fields.mapValues(\.anyValue)
        case .array(let values): values.map(\.anyValue)
        case .string(let value): value
        case .number(let text): Int64(text).map { NSNumber(value: $0) } ?? NSNumber(value: Double(text) ?? 0)
        case .bool(let value): value
        case .null: NSNull()
        }
    }
}
