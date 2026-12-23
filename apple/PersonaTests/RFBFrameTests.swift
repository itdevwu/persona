import AVFoundation
import CoreGraphics
import CoreVideo
import Foundation
import Testing
@testable import Persona

/// The live screen's cheaper paths (#3067): the damage a frame copies (RFBRegion), the frame sink copying only that
/// into the buffers it reuses, the outbox folding pointer motion, and the next update asked for once one is in.
struct RFBFrameTests {
    // MARK: RFBRegion

    @Test func regionMergesWhatOverlapsOrTouchesAndKeepsTheRest() {
        var r = RFBRegion()
        r.add(CGRect(x: 0, y: 0, width: 10, height: 10))
        r.add(CGRect(x: 5, y: 5, width: 10, height: 10)) // overlaps: one rectangle around both
        #expect(r.rects == [CGRect(x: 0, y: 0, width: 15, height: 15)])
        r.add(CGRect(x: 15, y: 0, width: 5, height: 5)) // touches its right edge: joins
        #expect(r.rects == [CGRect(x: 0, y: 0, width: 20, height: 15)])
        r.add(CGRect(x: 100, y: 100, width: 4, height: 4)) // far away: its own
        #expect(r.rects.count == 2)
        r.add(CGRect(x: 1, y: 1, width: 2, height: 2)) // inside one: nothing new
        #expect(r.rects.count == 2)
        r.add(.null)
        r.add(CGRect(x: 3, y: 3, width: 0, height: 9))
        #expect(r.rects.count == 2, "empty rectangles are left out")
        #expect(r.area == 20 * 15 + 16)
        #expect(r.clipped(to: CGRect(x: 0, y: 0, width: 10, height: 10)).rects == [CGRect(x: 0, y: 0, width: 10, height: 10)])
    }

    @Test func regionFoldsIntoItsBoundsPastMost() {
        var r = RFBRegion()
        for i in 0...RFBRegion.most { r.add(CGRect(x: i * 10, y: i * 10, width: 2, height: 2)) }
        #expect(r.rects.count == 1)
        #expect(r.rects.first == CGRect(x: 0, y: 0, width: RFBRegion.most * 10 + 2, height: RFBRegion.most * 10 + 2))
    }

    // MARK: RFBOutbox

    private func pointer(_ x: UInt8, _ buttons: UInt8) -> [UInt8] { [5, buttons, 0, x, 0, 1] }

    @Test func outboxFoldsWaitingMotionButNotPressesReleasesOrNotches() {
        let o = RFBOutbox()
        o.send(pointer(1, 0))
        o.send(pointer(2, 1)) // pressed: kept
        o.send(pointer(3, 1))
        o.send(pointer(4, 1))
        o.send(pointer(5, 1)) // three moves while pressed: the last one stands for them
        #expect(o.waiting == [pointer(1, 0), pointer(2, 1), pointer(5, 1)])
        o.send(pointer(6, 0)) // released where it was let go
        o.send(pointer(7, 0)) // then a move: not folded into the release
        o.send(pointer(8, 0))
        #expect(o.waiting.suffix(2) == [pointer(6, 0), pointer(8, 0)])
        o.send([4, 1, 0, 0, 0, 0, 0, 0x61])
        o.send(pointer(9, 0)) // after a key: its own
        #expect(o.waiting.suffix(2) == [[4, 1, 0, 0, 0, 0, 0, 0x61], pointer(9, 0)])
        for _ in 0..<2 { o.send(pointer(9, 8)); o.send(pointer(9, 0)) } // two wheel notches: all four go
        #expect(o.waiting.suffix(4) == [pointer(9, 8), pointer(9, 0), pointer(9, 8), pointer(9, 0)])
    }

    @Test func outboxHandsOverInOrderAndEndsOnFinishOrCancel() async {
        let o = RFBOutbox()
        o.send([1])
        o.send([2])
        #expect(await o.next() == [1])
        #expect(await o.next() == [2])
        let waiting = Task { await o.next() }
        try? await Task.sleep(for: .milliseconds(50))
        o.send([3]) // straight to the one waiting
        #expect(await waiting.value == [3])
        let cancelled = Task { await o.next() }
        try? await Task.sleep(for: .milliseconds(50))
        cancelled.cancel()
        #expect(await cancelled.value == nil, "a cancelled wait ends (the client's task group would wait for it forever)")
        let other = RFBOutbox()
        other.send([9])
        other.finish()
        #expect(await other.next() == nil, "finished: what waited is dropped")
        other.send([10])
        #expect(other.waiting.isEmpty)
    }

    // MARK: The client and the sink

    private static func u16(_ v: Int) -> [UInt8] { [UInt8(v >> 8), UInt8(v & 0xff)] }

    private static func rectangle(_ x: Int, _ y: Int, _ w: Int, _ h: Int, _ encoding: Int32) -> [UInt8] {
        var b: [UInt8] = [0, 0] + u16(1)
        b += u16(x) + u16(y)
        b += u16(w) + u16(h)
        b += RFBAuth.be32(UInt32(bitPattern: encoding))
        return b
    }

    private static func raw(_ x: Int, _ y: Int, _ w: Int, _ h: Int, _ bgra: [UInt8]) -> [UInt8] {
        var b = rectangle(x, y, w, h, 0)
        for _ in 0..<(w * h) { b += bgra }
        return b
    }

    private static func greeting(_ w: Int, _ h: Int, nameLength: UInt32 = 0) -> [[UInt8]] {
        [Array("RFB 003.889\n".utf8), [1, 1], RFBAuth.be32(0), u16(w) + u16(h) + [UInt8](repeating: 0, count: 16) + RFBAuth.be32(nameLength)]
    }

    @Test func refusesOversizedHeadersBeforeReadingMore() async throws {
        let server = Self.greeting(4, 3)
        let initPrefix = Array(server.dropLast())
        let wide = 8193, tall = 8192
        let size = Self.u16(wide) + Self.u16(tall)
        let cases: [(String, [[UInt8]])] = [
            ("ServerInit", initPrefix + [size]),
            ("desktop name", Self.greeting(4, 3, nameLength: 4097)),
            ("DesktopSize", server + [Self.rectangle(0, 0, wide, tall, -223)]),
            ("ExtendedDesktopSize", server + [Self.rectangle(0, 0, wide, tall, -308) + [0, 0, 0, 0]]),
            ("cursor", server + [Self.rectangle(0, 0, 1025, 1, -239)]),
            ("Raw size", server + [Self.rectangle(0, 0, wide, tall, 0)]),
            ("ZRLE bounds", server + [Self.rectangle(4, 0, 1, 1, 16)]),
            ("ZRLE length", server + [Self.rectangle(0, 0, 1, 1, 16) + RFBAuth.be32(545)]),
        ]
        for (field, script) in cases {
            let t = PacedTransport(script + [[2]], every: .milliseconds(1))
            let client = RFBClient(transport: t) { nil }
            let failures = Counter()
            client.onState = { if case .failed = $0 { failures.add() } }
            client.start()
            defer { client.close() }
            for _ in 0..<200 where failures.n == 0 { try await Task.sleep(for: .milliseconds(10)) }
            #expect(failures.n == 1, "\(field)")
            #expect(t.events.contains("said \(script.count - 1)"), "\(field) was never read")
            #expect(!t.events.contains("said \(script.count)"), "\(field) pulled another chunk before refusing")
        }
    }

    @Test func skipsOutOfBoundsRawRectanglesInBoundedPieces() async throws {
        let chunk = [UInt8](repeating: 0xff, count: 1 << 16)
        let pixels = [UInt8](1...48)
        let full = CGRect(x: 0, y: 0, width: 4, height: 3)
        var script = Self.greeting(4, 3)
        script.append(Self.rectangle(1, 0, 256, 256, 0))
        script += Array(repeating: chunk, count: 3)
        var tail = chunk
        tail += [3, 0, 0, 0] + RFBAuth.be32(0) // clipboard message marks the point between updates
        tail += Self.rectangle(0, 0, 4, 3, 0)
        tail += pixels
        script.append(tail)

        let t = PacedTransport(script, every: .milliseconds(1), holds: true)
        let client = RFBClient(transport: t) { nil }
        let frames = Counter(), validFrames = Counter(), untouched = Counter(), failures = Counter()
        client.onState = { if case .failed = $0 { failures.add() } }
        client.onFrame = { _, dirty in
            frames.add()
            if dirty == full { validFrames.add() }
        }
        client.onCutText = { [weak client] _ in
            guard let client else { return }
            let unchanged = client.withDamage { fb, damage in
                let bytes = UnsafeBufferPointer(start: fb.pixels, count: fb.bytesPerRow * fb.height)
                return damage.rects == [full] && bytes.allSatisfy { $0 == 0 }
            }
            if unchanged { untouched.add() }
        }
        client.start()
        defer { client.close() }
        for _ in 0..<200 where validFrames.n == 0 && failures.n == 0 { try await Task.sleep(for: .milliseconds(10)) }
        #expect(untouched.n == 1, "before the valid update, only the initial damage and black pixels remain")
        #expect(failures.n == 0)
        try #require(validFrames.n == 1, "the valid update emits a frame")
        #expect(frames.n == 1, "the discarded update emits no frame")
        // After the frame callback, the reader can only wait for the next one-byte message type.
        #expect(client.largestRead <= 1 << 16)
        let drawn = client.withFramebuffer { fb in
            Array(UnsafeBufferPointer(start: fb.pixels, count: fb.bytesPerRow * fb.height))
        }
        #expect(drawn == pixels)
    }

    @Test func truncatedOutOfBoundsRawRectangleFailsCleanly() async throws {
        var script = Self.greeting(4, 3)
        script.append(Self.rectangle(1, 0, 8192, 8192, 0))
        script.append([UInt8](repeating: 0xff, count: 1 << 16))
        let t = PacedTransport(script, every: .milliseconds(1))
        let client = RFBClient(transport: t) { nil }
        let failures = Counter(), frames = Counter()
        client.onState = { if case .failed = $0 { failures.add() } }
        client.onFrame = { _, _ in frames.add() }
        client.start()
        defer { client.close() }
        for _ in 0..<200 where failures.n == 0 { try await Task.sleep(for: .milliseconds(10)) }
        #expect(t.done, "the client read the available part of the Raw payload")
        #expect(failures.n == 1 && frames.n == 0)
        #expect(!t.events.contains("sent 3/1"), "an incomplete update sends no incremental request")
    }

    /// Someone copies a very long text on the remote computer: it is left out, and the session goes on.
    @Test func skipsClipboardTextOverTheLimit() async throws {
        let long = (1 << 20) + 1
        var script = Self.greeting(4, 3)
        script.append([3, 0, 0, 0] + RFBAuth.be32(UInt32(long)))
        script.append([UInt8](repeating: 65, count: long))
        script.append([3, 0, 0, 0] + RFBAuth.be32(2) + Array("ok".utf8))
        script.append(Self.raw(0, 0, 4, 3, [10, 20, 30, 0]))
        let t = PacedTransport(script, every: .milliseconds(1), holds: true)
        let client = RFBClient(transport: t) { nil }
        let texts = Counter(), short = Counter(), failures = Counter()
        client.onCutText = { texts.add(); if $0 == "ok" { short.add() } }
        client.onState = { if case .failed = $0 { failures.add() } }
        client.start()
        defer { client.close() }
        for _ in 0..<500 where client.withFramebuffer({ $0.pixel(3, 2) })[0] != 10 { try await Task.sleep(for: .milliseconds(10)) }
        #expect(client.withFramebuffer { $0.pixel(3, 2) } == [10, 20, 30, 0])
        #expect(texts.n == 1 && short.n == 1 && failures.n == 0)
    }

    /// Frames copied after the first two (each into a buffer the pool had not given before) copy only what changed
    /// since that buffer was last filled, and the picture the layers get is the framebuffer, pixel for pixel.
    @Test func sinkCopiesOnlyWhatChangedAndStaysExact() async throws {
        let w = 64, h = 48
        var script = Self.greeting(w, h)
        script.append(Self.raw(0, 0, w, h, [10, 20, 30, 0]))
        for (i, (x, y)) in [(0, 0), (40, 30), (60, 0), (10, 40), (30, 20), (0, 44)].enumerated() {
            script.append(Self.raw(x, y, 4, 4, [UInt8(50 + i * 20), 0, UInt8(200 - i * 20), 0]))
        }
        let t = PacedTransport(script, every: .milliseconds(40))
        let client = RFBClient(transport: t) { nil }
        let sink = RFBFrameSink()
        sink.attach(client) { _, _ in }
        client.start()
        for _ in 0..<300 where !t.done { try await Task.sleep(for: .milliseconds(10)) }
        try await Task.sleep(for: .milliseconds(150)) // the last copy
        let full = w * h * 4
        #expect(sink.copied > 2 * full, "the first two buffers are filled whole: \(sink.copied)")
        #expect(sink.copied < 2 * full + full / 4, "the rest only what changed: \(sink.copied)")
        let pb = try #require(sink.latestBuffer)
        CVPixelBufferLockBaseAddress(pb, .readOnly)
        defer { CVPixelBufferUnlockBaseAddress(pb, .readOnly) }
        let base = try #require(CVPixelBufferGetBaseAddress(pb)), row = CVPixelBufferGetBytesPerRow(pb)
        var wrong = 0
        client.withFramebuffer { fb in
            for y in 0..<h {
                for x in 0..<w where memcmp(base + y * row + x * 4, fb.pixels + (y * w + x) * 4, 4) != 0 { wrong += 1 }
            }
        }
        #expect(wrong == 0, "every pixel as the framebuffer has it")
        client.close()
    }

    /// The small window's part (Phone Screen's portrait display): the timed layers get buffers of the part's own size,
    /// pixel for pixel the framebuffer's there, while the page's layers keep the whole picture; a new cut is copied out
    /// at once, without waiting for the Mac to draw; a cut made for a framebuffer of another size shows all of it.
    @MainActor @Test func sinkCutsTheSmallWindowsPart() async throws {
        let w = 64, h = 48
        var script = Self.greeting(w, h)
        script.append(Self.raw(0, 0, w, h, [10, 20, 30, 0]))
        // Changes in the part (right of x 40) and out of it.
        for (i, (x, y)) in [(44, 4), (4, 4), (50, 40), (10, 30), (56, 20), (40, 0)].enumerated() {
            script.append(Self.raw(x, y, 4, 4, [UInt8(50 + i * 20), 0, UInt8(200 - i * 20), 0]))
        }
        let t = PacedTransport(script, every: .milliseconds(40))
        let client = RFBClient(transport: t) { nil }
        let sink = RFBFrameSink()
        let small = AVSampleBufferDisplayLayer()
        sink.add(small, timed: true)
        sink.cut(CGRect(x: 40, y: 0, width: 24, height: 48), of: CGSize(width: w, height: h))
        sink.attach(client) { _, _ in }
        client.start()
        for _ in 0..<300 where !t.done { try await Task.sleep(for: .milliseconds(10)) }
        try await Task.sleep(for: .milliseconds(150)) // the last copy
        let whole = try #require(sink.latestBuffer)
        #expect(CVPixelBufferGetWidth(whole) == w && CVPixelBufferGetHeight(whole) == h, "the page's layers: all of it")
        #expect(wrongPixels(try #require(sink.latestCutBuffer), client, at: CGRect(x: 40, y: 0, width: 24, height: 48)) == 0,
                "the part, at the framebuffer's pixels")

        // Another part: copied out at once from the framebuffer as it is (the Mac has stopped drawing).
        sink.cut(CGRect(x: 0, y: 8, width: 32, height: 40), of: CGSize(width: w, height: h))
        for _ in 0..<50 where sink.latestCutBuffer == nil { try await Task.sleep(for: .milliseconds(10)) }
        #expect(wrongPixels(try #require(sink.latestCutBuffer), client, at: CGRect(x: 0, y: 8, width: 32, height: 40)) == 0)

        // Cut for a framebuffer of another size (the Mac's displays changed since): no part, all of it.
        sink.cut(CGRect(x: 40, y: 0, width: 24, height: 48), of: CGSize(width: 128, height: 96))
        try await Task.sleep(for: .milliseconds(150))
        #expect(sink.latestCutBuffer == nil)
        client.close()
    }

    @MainActor @Test func addingALayerAfterDetachDoesNotReplayTheOldFrame() async throws {
        let script = Self.greeting(8, 8) + [Self.raw(0, 0, 8, 8, [10, 20, 30, 0])]
        let old = RFBClient(transport: PacedTransport(script, every: .milliseconds(2), holds: true)) { nil }
        let replacement = RFBClient(transport: PacedTransport([], every: .milliseconds(2), holds: true)) { nil }
        let sink = RFBFrameSink()
        let oldLayer = AVSampleBufferDisplayLayer()
        sink.add(oldLayer, timed: true)
        sink.cut(CGRect(x: 0, y: 0, width: 4, height: 4), of: CGSize(width: 8, height: 8))
        sink.attach(old) { _, _ in }
        old.start()
        defer { old.close(); sink.detach() }
        for _ in 0..<100 where sink.latestCutBuffer == nil { try await Task.sleep(for: .milliseconds(10)) }
        try #require(sink.latestBuffer != nil && sink.latestCutBuffer != nil)

        let pending = AVSampleBufferDisplayLayer()
        sink.add(pending) // The cached frame is queued for a main-actor hop.
        sink.detach()
        sink.attach(replacement) { _, _ in }
        let page = AVSampleBufferDisplayLayer(), small = AVSampleBufferDisplayLayer()
        sink.add(page)
        sink.add(small, timed: true)
        try await Task.sleep(for: .milliseconds(50))
        #expect(sink.latestBuffer == nil && sink.latestCutBuffer == nil)
        #expect(pending.sampleBufferRenderer.status == .unknown)
        #expect(page.sampleBufferRenderer.status == .unknown && small.sampleBufferRenderer.status == .unknown)
        withExtendedLifetime(oldLayer) {} // Keep the sink's weak timed layer present for the first copy.
    }

    /// Pixels of `pb` that are not the framebuffer's at `part` (its size checked too: a wrong size counts every pixel).
    private func wrongPixels(_ pb: CVPixelBuffer, _ client: RFBClient, at part: CGRect) -> Int {
        let pw = Int(part.width), ph = Int(part.height), ox = Int(part.minX), oy = Int(part.minY)
        guard CVPixelBufferGetWidth(pb) == pw, CVPixelBufferGetHeight(pb) == ph else { return pw * ph }
        CVPixelBufferLockBaseAddress(pb, .readOnly)
        defer { CVPixelBufferUnlockBaseAddress(pb, .readOnly) }
        guard let base = CVPixelBufferGetBaseAddress(pb) else { return pw * ph }
        let row = CVPixelBufferGetBytesPerRow(pb)
        var wrong = 0
        client.withFramebuffer { fb in
            for y in 0..<ph {
                for x in 0..<pw where memcmp(base + y * row + x * 4, fb.pixels + (y + oy) * fb.bytesPerRow + (x + ox) * 4, 4) != 0 { wrong += 1 }
            }
        }
        return wrong
    }

    /// The next update is asked for once this one is in, even a small one (#3067: asked for as an update started,
    /// macOS's Screen Sharing answered typing later, and went quiet for seconds when it was still writing a big one).
    @Test func nextUpdateIsAskedOnceAnUpdateIsIn() async throws {
        var script = Self.greeting(8, 8)
        let update = Self.raw(0, 0, 8, 8, [1, 2, 3, 0])
        script.append(Array(update.prefix(4 + 12))) // the update's header and its rectangle's
        script.append(Array(update.dropFirst(4 + 12)))
        let t = PacedTransport(script, every: .milliseconds(20), holds: true)
        let client = RFBClient(transport: t) { nil }
        let frames = Counter()
        client.onFrame = { _, _ in frames.add() }
        client.start()
        for _ in 0..<200 where frames.n == 0 { try await Task.sleep(for: .milliseconds(10)) }
        try await Task.sleep(for: .milliseconds(100))
        #expect(frames.n == 1)
        let incremental = t.events.firstIndex { $0 == "sent 3/1" }, data = t.events.firstIndex { $0 == "said 5" }
        #expect(incremental != nil && data != nil && incremental! > data!, "asked for after the data: \(t.events)")
        client.close()
    }
}

nonisolated private final class Counter: @unchecked Sendable {
    private let lock = NSLock()
    private var count = 0
    var n: Int { lock.withLock { count } }
    func add() { lock.withLock { count += 1 } }
}

/// A server that says each part of its script `every` apart, then closes.
nonisolated private final class PacedTransport: RFBTransport, @unchecked Sendable {
    private let lock = NSLock()
    private var script: [[UInt8]]
    private var _sent: [[UInt8]] = []
    private var at = 0
    private let every: Duration
    var sent: [[UInt8]] { lock.withLock { _sent } }
    var done: Bool { lock.withLock { at >= script.count } }

    /// holds: once the script is said, it stays open (and quiet) instead of closing.
    private let holds: Bool

    init(_ script: [[UInt8]], every: Duration, holds: Bool = false) {
        self.script = script
        self.every = every
        self.holds = holds
    }

    func send(_ bytes: [UInt8]) async throws {
        lock.withLock {
            _sent.append(bytes)
            _events.append(bytes.count == 10 && bytes[0] == 3 ? "sent 3/\(bytes[1])" : "sent \(bytes.first ?? 0)")
        }
    }

    /// What was said and sent, in order: "said <part>", "sent <message type>" ("sent 3/<incremental>" for requests).
    private var _events: [String] = []
    var events: [String] { lock.withLock { _events } }

    func receive() async throws -> [UInt8] {
        try await Task.sleep(for: every)
        while holds, lock.withLock({ at >= script.count }) { try await Task.sleep(for: .milliseconds(20)) }
        return try lock.withLock {
            guard at < script.count else { throw URLError(.networkConnectionLost) }
            defer { at += 1 }
            _events.append("said \(at)")
            return script[at]
        }
    }

    func close() {}
}
