import Foundation
import XCTest
@testable import VelvetServerSDK

#if canImport(CryptoKit)
private actor SyncFixtureClock {
    var now: Int64 = 1000
    func read() -> Int64 { now }
    func set(_ value: Int64) { now = value }
}
private actor SyncFixtureRequests {
    var requests: [AccountSyncMutation] = []
    func record(_ input: AccountSyncMutation) { requests.append(input) }
    func all() -> [AccountSyncMutation] { requests }
}
private actor SyncFixtureCodes {
    var codes: [AccountSyncFailure] = []
    func record(_ code: AccountSyncFailure) { codes.append(code) }
    func all() -> [AccountSyncFailure] { codes }
}
private actor HeldSyncFixtureRequests {
    var requests: [CheckedContinuation<AccountSyncResult, Error>?] = []
    func send() async throws -> AccountSyncResult {
        try await withCheckedThrowingContinuation { requests.append($0) }
    }
    func count() -> Int { requests.count }
    func finish(_ index: Int, _ result: Result<AccountSyncResult, Error>) {
        guard requests.indices.contains(index) else { return }
        requests[index]?.resume(with: result); requests[index] = nil
    }
}
private actor SyncFixtureAuthority {
    var value: AccountSyncAuthority
    init(_ value: AccountSyncAuthority) { self.value = value }
    func read() -> AccountSyncAuthority { value }
    func set(_ value: AccountSyncAuthority) { self.value = value }
}
private actor SyncFixtureAcknowledgements {
    var values: [AccountSyncAcknowledgement] = []
    func record(_ value: AccountSyncAcknowledgement) { values.append(value) }
    func all() -> [AccountSyncAcknowledgement] { values }
}
/// Holds the next document read until the test opens it, so the test can change
/// authority while the outbox waits on storage.
private actor GatedSyncStorage: OfflineDocumentStorage {
    private let inner = OfflineFixtureDocumentStorage()
    private var armed = false
    private var waiting: CheckedContinuation<Void, Never>?
    private(set) var blocked = false
    func arm() { armed = true }
    func open() { blocked = false; waiting?.resume(); waiting = nil }
    func read(scope: String, collection: String) async throws -> OfflineRecord {
        if armed { armed = false; blocked = true; await withCheckedContinuation { waiting = $0 } }
        return await inner.read(scope: scope, collection: collection)
    }
    func replace(scope: String, collection: String, revision: Int64, data: Data, payloads: [String: Data], livePayloads: Set<String>) async throws -> Bool {
        try await inner.replace(scope: scope, collection: collection, revision: revision, data: data, payloads: payloads, livePayloads: livePayloads)
    }
    func payload(scope: String, collection: String, id: String, maximumBytes: Int64) async throws -> Data? {
        try await inner.payload(scope: scope, collection: collection, id: id, maximumBytes: maximumBytes)
    }
}
/// Fails every document replacement while armed.
private actor FailingReplaceStorage: OfflineDocumentStorage {
    private let inner = OfflineFixtureDocumentStorage()
    private var failing = false
    func fail(_ value: Bool) { failing = value }
    func read(scope: String, collection: String) async throws -> OfflineRecord { await inner.read(scope: scope, collection: collection) }
    func replace(scope: String, collection: String, revision: Int64, data: Data, payloads: [String: Data], livePayloads: Set<String>) async throws -> Bool {
        if failing { throw OfflineStorageError.denied }
        return try await inner.replace(scope: scope, collection: collection, revision: revision, data: data, payloads: payloads, livePayloads: livePayloads)
    }
    func payload(scope: String, collection: String, id: String, maximumBytes: Int64) async throws -> Data? {
        try await inner.payload(scope: scope, collection: collection, id: id, maximumBytes: maximumBytes)
    }
}
/// A Core stand-in for the HTTP transport: records each request body, and answers a read or an
/// apply, or a 409 with `conflictCode` as its error code, padded to `conflictSize` bytes. A
/// `truncated` 409 announces 1000 bytes and loses the connection after a few.
private final class AccountSyncFixtureCore: @unchecked Sendable {
    private let lock = NSLock()
    private var code: String?
    private var size = 0
    private var cut = false
    private var received: [[String: Any]] = []
    var conflictCode: String? { get { lock.lock(); defer { lock.unlock() }; return code } set { lock.lock(); code = newValue; lock.unlock() } }
    var conflictSize: Int { get { lock.lock(); defer { lock.unlock() }; return size } set { lock.lock(); size = newValue; lock.unlock() } }
    var truncated: Bool { get { lock.lock(); defer { lock.unlock() }; return cut } set { lock.lock(); cut = newValue; lock.unlock() } }
    func record(_ body: [String: Any]) { lock.lock(); received.append(body); lock.unlock() }
    func take() -> [[String: Any]] { lock.lock(); defer { received = []; lock.unlock() }; return received }
    func reset() { lock.lock(); code = nil; size = 0; cut = false; received = []; erasing = nil; unauthorized = 0; lock.unlock() }
    /// Answers the next `count` requests 401.
    private var unauthorized = 0
    func unauthorize(_ count: Int) { lock.lock(); unauthorized = count; lock.unlock() }
    func takeUnauthorized() -> Bool { lock.lock(); defer { lock.unlock() }; guard unauthorized > 0 else { return false }; unauthorized -= 1; return true }
    /// Answers a mutation of these target kinds with 409 user_data_erased naming `category` and the
    /// account's generations (`details` replaces the whole details object when set).
    private var erasing: (kinds: Set<String>, details: String)?
    func erase(kinds: Set<String>, details: String) { lock.lock(); erasing = (kinds, details); lock.unlock() }
    func erasure(for kind: String?) -> String? { lock.lock(); defer { lock.unlock() }; return kind.flatMap { erasing?.kinds.contains($0) == true ? erasing?.details : nil } }
}
/// Every category at zero, as Core answers for an account never cleared.
/// Every category at zero, as an AccountSyncResult carries it (Core always names all ten).
private let zeroMap: [String: Int64] = Dictionary(uniqueKeysWithValues: AccountSyncCategory.allCases.map { ($0.rawValue, 0) })
private let zeroGenerations = #"{"resume":0,"scene_favorites":0,"entity_favorites.performers":0,"entity_favorites.studios":0,"entity_favorites.tags":0,"playlists":0,"history":0,"settings":0,"recommendation_feedback":0,"release_following":0}"#
private final class AccountSyncFixtureProtocol: URLProtocol, @unchecked Sendable {
    static let core = AccountSyncFixtureCore()
    override class func canInit(with request: URLRequest) -> Bool { request.url?.host == "account.sync.invalid" }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    override func startLoading() {
        var body = request.httpBody ?? Data()
        if request.httpBody == nil, let stream = request.httpBodyStream {
            stream.open(); defer { stream.close() }
            var buffer = [UInt8](repeating: 0, count: 4096)
            while stream.hasBytesAvailable, body.count <= 512 * 1024 {
                let count = stream.read(&buffer, maxLength: buffer.count)
                if count <= 0 { break }; body.append(buffer, count: count)
            }
        }
        let received = (try? JSONSerialization.jsonObject(with: body) as? [String: Any]) ?? [:]
        Self.core.record(received)
        guard let url = request.url else { return }
        if Self.core.takeUnauthorized() {
            guard let response = HTTPURLResponse(url: url, statusCode: 401, httpVersion: "HTTP/1.1", headerFields: ["Content-Length": "0"]) else { return }
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed); client?.urlProtocolDidFinishLoading(self); return
        }
        if let details = Self.core.erasure(for: (received["target"] as? [String: Any])?["kind"] as? String) {
            let answer = #"{"error":{"code":"user_data_erased","requestId":"r","message":"erased","details":"# + details + "}}"
            guard let response = HTTPURLResponse(url: url, statusCode: 409, httpVersion: "HTTP/1.1", headerFields: ["Content-Type": "application/json"]) else { return }
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: Data(answer.utf8)); client?.urlProtocolDidFinishLoading(self); return
        }
        if Self.core.truncated {
            guard let response = HTTPURLResponse(url: url, statusCode: 409, httpVersion: "HTTP/1.1", headerFields: ["Content-Type": "application/json", "Content-Length": "1000"]) else { return }
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: Data(#"{"error""#.utf8))
            client?.urlProtocol(self, didFailWithError: URLError(.networkConnectionLost)); return
        }
        let revision = "v1:" + String(repeating: "a", count: 32) + ":" + String(repeating: "2", count: 64)
        let (status, answer): (Int, String) = if let code = Self.core.conflictCode {
            (409, { let head = #"{"error":{"code":"\#(code)","requestId":"r","message":""#, tail = #""}}"#
                return head + String(repeating: "x", count: max(0, Self.core.conflictSize - head.utf8.count - tail.utf8.count)) + tail }())
        } else {
            (200, #"{"clearGenerations":\#(zeroGenerations),"value":null,"status":"\#(url.path.hasSuffix("/read") ? "read" : "applied")","revision":"\#(revision)"}"#)
        }
        guard let response = HTTPURLResponse(url: url, statusCode: status, httpVersion: "HTTP/1.1",
            headerFields: ["Content-Type": "application/json", "Content-Length": String(answer.utf8.count)]) else { return }
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: Data(answer.utf8))
        client?.urlProtocolDidFinishLoading(self)
    }
    override func stopLoading() {}
}
/// Keeps the journal document (`outbox`, not its `outbox-clear` sidecar) each replacement wrote.
private actor RecordingSyncStorage: OfflineDocumentStorage {
    private let inner = OfflineFixtureDocumentStorage()
    private(set) var written: Data?
    func read(scope: String, collection: String) async throws -> OfflineRecord { await inner.read(scope: scope, collection: collection) }
    func replace(scope: String, collection: String, revision: Int64, data: Data, payloads: [String: Data], livePayloads: Set<String>) async throws -> Bool {
        let replaced = try await inner.replace(scope: scope, collection: collection, revision: revision, data: data, payloads: payloads, livePayloads: livePayloads)
        if replaced, collection == "outbox" { written = data }
        return replaced
    }
    func payload(scope: String, collection: String, id: String, maximumBytes: Int64) async throws -> Data? {
        try await inner.payload(scope: scope, collection: collection, id: id, maximumBytes: maximumBytes)
    }
}
/// The older helpers' journal schema, as their synthesized decoder reads it: a failure
/// outside these cases makes the whole journal corrupt there.
private enum OldAccountSyncFailure: String, Codable { case network, authentication, permission, upgrade, server, invalid }
private struct OldAccountSyncEntry: Codable {
    let id: String; let target: AccountSyncTarget; let value: [String: JSONValue]?; let expectedRevision: String?; let predecessor: String?
    let sequence: Int64; let createdAt: Int64; let attempts: Int; let nextAttemptAt: Int64; let state: AccountSyncState; let leaseOwner: String?
    let leaseUntil: Int64; let failure: OldAccountSyncFailure?; let remoteRevision: String?; let remoteValue: [String: JSONValue]?
}
private struct OldAccountSyncDocument: Codable { let version: Int; let retired: Bool; let scope: OfflineScope; let nextSequence: Int64; let lastTime: Int64; let entries: [OldAccountSyncEntry] }
/// Rewrites each unpaired surrogate escape in JSON text as �, which is how Core's (Go's)
/// decoder reads it; Foundation's decoders reject one.
private func goDecodableJSON(_ text: String) -> String {
    let characters = Array(text.unicodeScalars)
    var output = String.UnicodeScalarView(), index = 0
    func hex(_ at: Int) -> UInt32? {
        guard at + 6 <= characters.count, characters[at] == "\\", characters[at + 1] == "u" else { return nil }
        return UInt32(String(String.UnicodeScalarView(characters[(at + 2)..<(at + 6)])), radix: 16)
    }
    while index < characters.count {
        if let unit = hex(index) {
            if (0xD800...0xDBFF).contains(unit), let low = hex(index + 6), (0xDC00...0xDFFF).contains(low) {
                output.append(contentsOf: characters[index..<(index + 12)]); index += 12; continue
            }
            if (0xD800...0xDFFF).contains(unit) { output.append(contentsOf: "\\ufffd".unicodeScalars); index += 6; continue }
            output.append(contentsOf: characters[index..<(index + 6)]); index += 6; continue
        }
        if characters[index] == "\\", index + 1 < characters.count { output.append(contentsOf: characters[index...(index + 1)]); index += 2; continue }
        output.append(characters[index]); index += 1
    }
    return String(output)
}
final class AccountSyncOutboxFixtureTests: XCTestCase {
    func testTheAccountPinHelperNamesEveryAccountPinCaseAsCoreDoes() throws {
        let url = try XCTUnwrap(Bundle.module.url(forResource: "account-pin-cases", withExtension: "json"))
        let fixture = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(contentsOf: url)) as? [String: Any])
        let cases = try XCTUnwrap(fixture["cases"] as? [[String: Any]]); XCTAssertFalse(cases.isEmpty)
        for item in cases {
            let name = try XCTUnwrap(item["name"] as? String), text = try XCTUnwrap(item["claims"] as? String)
            // The claims as Core decodes them: iss and sub when they are strings.
            let claims = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(goDecodableJSON(text).utf8)) as? [String: Any], name)
            let pin = (claims["iss"] as? String).flatMap { issuer in (claims["sub"] as? String).flatMap { AccountSyncHTTPTransport.expectedAccount(issuer: issuer, subject: $0) } }
            XCTAssertEqual(pin, item["accountPin"] as? String, name)
        }
        // Core's blank test is Go's strings.TrimSpace: U+0085 and U+3000 are space, U+200B and U+001C are not.
        XCTAssertNil(AccountSyncHTTPTransport.expectedAccount(issuer: "https://id.example", subject: "\u{85}\u{3000}\u{2000}\t"))
        XCTAssertNotNil(AccountSyncHTTPTransport.expectedAccount(issuer: "https://id.example", subject: "\u{200B}"))
        XCTAssertNotNil(AccountSyncHTTPTransport.expectedAccount(issuer: "https://id.example", subject: "\u{1C}"))
        XCTAssertNil(AccountSyncHTTPTransport.expectedAccount(issuer: "", subject: "alice"))
        XCTAssertNotNil(AccountSyncHTTPTransport.expectedAccount(issuer: " ", subject: "alice"))
    }
    func testAnAccountMismatchSuspendsReplayUntilResumeOtherConflictsStayInvalidAndReadsCarryTheAccount() async throws {
        let account = try XCTUnwrap(AccountSyncHTTPTransport.expectedAccount(issuer: "https://id.example", subject: "alice"))
        let core = AccountSyncFixtureProtocol.core; core.reset(); defer { core.reset() }
        let server = OfflineScope(server: "https://account.sync.invalid", environment: "production", account: "actor")
        let configuration = URLSessionConfiguration.ephemeral; configuration.protocolClasses = [AccountSyncFixtureProtocol.self]
        let transport = AccountSyncHTTPTransport(scope: server, apiConfiguration: VelvetServerSDKAPIConfiguration(basePath: server.server), configuration: configuration)
        let target = AccountSyncTarget(kind: .setting, id: "visual")
        func failure(_ operation: () async throws -> Void) async -> AccountSyncFailure? {
            do { try await operation(); return nil } catch { return (error as? AccountSyncTransportError)?.code }
        }
        // Reads and writes name the account when given one, and nothing by default.
        let read = try await transport.read(target, expectedAccount: account)
        XCTAssertEqual(read.status, .read)
        XCTAssertEqual(core.take().map { $0["expectedAccount"] as? String }, [account])
        _ = try await transport.read(target)
        XCTAssertEqual(core.take().map { $0["expectedAccount"] == nil }, [true])
        _ = try await transport.apply(AccountSyncMutation(target: target, clearGeneration: 0, operationId: UUID().uuidString.lowercased(), expectedRevision: revision("1"), value: nil), expectedAccount: account)
        XCTAssertEqual(core.take().map { $0["expectedAccount"] as? String }, [account])
        let malformed = await failure { _ = try await transport.read(target, expectedAccount: String(repeating: "A", count: 64)) }
        XCTAssertEqual(malformed, .invalid)
        let another = await failure {
            _ = try await transport.apply(AccountSyncMutation(target: target, clearGeneration: 0, operationId: UUID().uuidString.lowercased(), expectedRevision: self.revision("1"),
                expectedAccount: String(repeating: "b", count: 64), value: nil), expectedAccount: account)
        }
        XCTAssertEqual(another, .invalid)
        XCTAssertTrue(core.take().isEmpty)

        // An answer the app refuses (made for another account) fails as accountMismatch before its body is read.
        let refusing = AccountSyncHTTPTransport(scope: server, apiConfiguration: VelvetServerSDKAPIConfiguration(basePath: server.server),
            configuration: configuration, answerCheck: { $0.statusCode != 200 })
        let refusedAnswer = await failure { _ = try await refusing.read(target, expectedAccount: account) }
        XCTAssertEqual(refusedAnswer, .accountMismatch)
        XCTAssertEqual(core.take().count, 1)
        let admitting = AccountSyncHTTPTransport(scope: server, apiConfiguration: VelvetServerSDKAPIConfiguration(basePath: server.server),
            configuration: configuration, answerCheck: { _ in true })
        let admitted = try await admitting.read(target, expectedAccount: account)
        XCTAssertEqual(admitted.status, .read)
        XCTAssertEqual(core.take().count, 1)

        // The 409 body is read up to exactly 64 KiB; one byte more is invalid.
        core.conflictCode = "account_mismatch"
        let mismatch = await failure { _ = try await transport.read(target, expectedAccount: account) }
        XCTAssertEqual(mismatch, .accountMismatch)
        core.conflictSize = 64 * 1024
        let atLimit = await failure { _ = try await transport.read(target, expectedAccount: account) }
        XCTAssertEqual(atLimit, .accountMismatch)
        core.conflictSize = 64 * 1024 + 1
        let overLimit = await failure { _ = try await transport.read(target, expectedAccount: account) }
        XCTAssertEqual(overLimit, .invalid)
        core.conflictSize = 0
        // A 409 whose body never arrives is a network failure, not an outcome.
        core.truncated = true
        do { _ = try await transport.read(target, expectedAccount: account); XCTFail("A lost 409 body was answered") }
        catch { XCTAssertFalse(error is AccountSyncTransportError, "\(error)") }
        core.truncated = false
        _ = core.take()

        let authority = try authority(), storage = RecordingSyncStorage()
        let box = try AccountSyncOutbox(scope: scope, storage: storage)
        let first = try await box.enqueue(target: favorite, value: ["favorite": .bool(true)], observedRevision: revision("1"), clearGeneration: 0, authority: authority, now: 1000)
        _ = try await box.enqueue(target: target, value: ["value": .dictionary(["theme": .string("dark")])], observedRevision: revision("1"), clearGeneration: 0, authority: authority, now: 1001)
        func flush(_ outbox: AccountSyncOutbox, _ now: Int64) async -> AccountSyncFailure? {
            await failure { _ = try await outbox.flush(transport: { try await transport.apply($0, expectedAccount: account) }, authority: { authority }, clock: { now }) }
        }
        // The flush stops at the mismatch and says so; the second operation was never sent.
        let refused = await flush(box, 1002)
        XCTAssertEqual(refused, .accountMismatch)
        XCTAssertEqual(core.take().count, 1)
        let waiting = try await box.pending(authority: authority, now: 1003)
        XCTAssertEqual(waiting.first { $0.id == first }?.state, .pending)
        XCTAssertEqual(waiting.first { $0.id == first }?.failure, .accountMismatch)
        XCTAssertEqual(waiting.first { $0.id == first }?.nextAttemptAt, 1002)
        XCTAssertFalse(waiting.contains { $0.state == .blocked })
        // Earlier builds still read the journal: the failure they know, the refusal beside it.
        let recorded = await storage.written
        let written = try XCTUnwrap(recorded)
        let old = try JSONDecoder().decode(OldAccountSyncDocument.self, from: written)
        XCTAssertEqual(old.entries.first { $0.id == first }?.failure, .authentication)
        XCTAssertEqual(old.entries.first { $0.id == first }?.state, .pending)
        let stored = try XCTUnwrap(JSONSerialization.jsonObject(with: written) as? [String: Any])
        XCTAssertEqual((stored["entries"] as? [[String: Any]])?.first { $0["id"] as? String == first }?["refusal"] as? String, "accountMismatch")
        // Replay stays suspended, whatever Core would answer now, until resume.
        core.conflictCode = nil
        let suspended = await flush(box, 1004), stillSuspended = await flush(box, 30_000)
        XCTAssertEqual(suspended, .accountMismatch); XCTAssertEqual(stillSuspended, .accountMismatch)
        XCTAssertTrue(core.take().isEmpty)
        try await box.resume(authority: authority, now: 30_001)
        let resumed = try await box.flush(transport: { try await transport.apply($0, expectedAccount: account) }, authority: { authority }, clock: { 30_002 })
        XCTAssertEqual(resumed, 2); XCTAssertEqual(core.take().count, 2)

        // A 409 whose body never arrives stays network, with backoff, and never ends a suspension.
        core.truncated = true
        let lost = try AccountSyncOutbox(scope: OfflineScope(server: scope.server, environment: scope.environment, account: "actor-c"), storage: OfflineFixtureDocumentStorage())
        _ = try await lost.enqueue(target: favorite, value: ["favorite": .bool(true)], observedRevision: revision("1"), clearGeneration: 0, authority: authority, now: 1000)
        let lostFlush = await flush(lost, 1001)
        XCTAssertNil(lostFlush)
        let retrying = try await lost.pending(authority: authority, now: 1002)
        XCTAssertEqual(retrying.first?.failure, .network); XCTAssertGreaterThan(retrying.first?.nextAttemptAt ?? 0, 1001)
        core.truncated = false; core.conflictCode = "account_mismatch"
        let lostRefused = await flush(lost, 30_000)
        XCTAssertEqual(lostRefused, .accountMismatch)
        core.conflictCode = nil; core.truncated = true; _ = core.take()
        let lostSuspended = await flush(lost, 50_000)
        XCTAssertEqual(lostSuspended, .accountMismatch); XCTAssertTrue(core.take().isEmpty)
        core.truncated = false
        // retry of the refused operation also ends the suspension.
        let refusedEntries = try await lost.pending(authority: authority, now: 50_001)
        let refusedID = try XCTUnwrap(refusedEntries.first?.id)
        try await lost.retry(id: refusedID, authority: authority, now: 50_001)
        let retried = try await lost.flush(transport: { try await transport.apply($0, expectedAccount: account) }, authority: { authority }, clock: { 50_002 })
        XCTAssertEqual(retried, 1)

        // Any other 409 stays invalid: blocked, and the flush goes on.
        core.conflictCode = "conflict"
        let conflict = await failure { _ = try await transport.read(target, expectedAccount: account) }
        XCTAssertEqual(conflict, .invalid)
        _ = core.take()
        let other = try AccountSyncOutbox(scope: OfflineScope(server: scope.server, environment: scope.environment, account: "actor-b"), storage: OfflineFixtureDocumentStorage())
        _ = try await other.enqueue(target: favorite, value: ["favorite": .bool(true)], observedRevision: revision("1"), clearGeneration: 0, authority: authority, now: 1000)
        _ = try await other.enqueue(target: target, value: ["value": .dictionary(["theme": .string("dark")])], observedRevision: revision("1"), clearGeneration: 0, authority: authority, now: 1001)
        let otherFlush = await flush(other, 1002)
        XCTAssertNil(otherFlush)
        XCTAssertEqual(core.take().count, 2)
        let blocked = try await other.pending(authority: authority, now: 1003)
        XCTAssertEqual(blocked.map(\.state), [.blocked, .blocked]); XCTAssertEqual(blocked.map(\.failure), [.invalid, .invalid])
    }
    private func revision(_ digit: String) -> String { "v1:" + String(repeating: "a", count: 32) + ":" + String(repeating: digit, count: 64) }
    private func authority() throws -> AccountSyncAuthority {
        let url = try XCTUnwrap(Bundle.module.url(forResource: "offline-cache-policy", withExtension: "json"))
        let decoder = JSONDecoder(); decoder.dateDecodingStrategy = .iso8601
        var policy = try decoder.decode(EffectiveClientPolicy.self, from: Data(contentsOf: url)); policy.accountId = sessionAccount
        return AccountSyncAuthority(policy: policy, serverStorage: true)
    }
    /// The account the sessions in these tests are bound to (the fixture policy names it).
    private let sessionAccount = String(repeating: "a", count: 64)
    private let scope = OfflineScope(server: "https://velvet.example", environment: "production", account: "actor-a")
    private var favorite: AccountSyncTarget { AccountSyncTarget(kind: .sceneFavorite, id: "scene-a", libraryId: "library-a") }
    func testOfflineProgressSurvivesRestartButCannotCrossAClearOrAuthorizeSync() async throws {
        let storage = OfflineFixtureDocumentStorage(), auth = try authority()
        let first = try await OfflineAccountSession(scope: scope, storage: storage, accountId: sessionAccount)
        let installation = try await first.downloads.installationId()
        let permit = OfflineProgressPermit(libraryId: "library-a", sceneId: "scene-a", resume: 0, history: 0,
            subject: sessionAccount, installation: installation, environment: "production", issued: 0, expires: 3600)
        let resume = AccountSyncTarget(kind: .resume, id: "scene-a", libraryId: "library-a")
        let history = AccountSyncTarget(kind: .history, id: "scene-a")
        let one = revision("1")
        for target in [resume, history] {
            _ = try await first.sync.refresh(target: target, transport: { target in
                AccountSyncResult(clearGenerations: zeroMap, status: .read, revision: one,
                    value: target.kind == .resume ? ["positionMs": .int(12000)] : nil)
            }, authority: { auth }, clock: { 1000 })
        }
        let initial = try await first.offlineResume(permit, now: 1002)
        XCTAssertEqual(initial, 12000)
        try await first.sync.purge(policy: nil, now: 80000)
        let preserved = try await first.offlineResume(permit, now: 80001)
        XCTAssertEqual(preserved, 12000)
        for session in [nil, "play-one", "play-one"] {
            try await first.recordOfflineProgress(permit, positionMs: 35000, durationMs: 120000, finished: false,
                historySession: session, now: 81000, admission: { _ in true })
        }
        do { _ = try await first.sync.pending(authority: auth, now: 81001); XCTFail("expired policy read the journal") }
        catch AccountSyncError.denied {}
        await first.retire()
        let second = try await OfflineAccountSession(scope: scope, storage: storage, accountId: sessionAccount)
        let position = try await second.offlineResume(permit, now: 82000)
        XCTAssertEqual(position, 35000)
        do { try await second.recordOfflineProgress(permit, positionMs: 60000, durationMs: 120000, finished: false,
            now: 82001, admission: { _ in false }); XCTFail("personalization denial ignored") }
        catch AccountSyncError.refused {}
        _ = try await second.sync.adoptClearGenerations([.resume: 4], epochs: second.sync.clearEpochs())
        do { _ = try await second.offlineResume(permit, now: 83000); XCTFail("read after clear") }
        catch AccountSyncError.cleared {}
        do { try await second.recordOfflineProgress(permit, positionMs: 90000, durationMs: 120000, finished: false,
            now: 83001, admission: { _ in true }); XCTFail("restamped old progress") }
        catch AccountSyncError.cleared {}
        let pending = try await second.sync.pending(authority: weekAuthority(), now: 83002)
        XCTAssertEqual(pending.count, 1)
        XCTAssertEqual(pending.first?.value?["plays"], .int(1))
        do { _ = try await second.offlineResume(permit, now: 3600000); XCTFail("expired permit") }
        catch AccountSyncError.denied {}
    }

    func testProtectedOutboxRestartOrderingConflictsReplayAndRetirement() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("velvet-outbox-\(UUID())")
        defer { try? FileManager.default.removeItem(at: directory) }
        let authority = try authority(), requests = SyncFixtureRequests()
        let box = try AccountSyncOutbox(scope: scope, storage: FileOfflineStorage(root: directory))
        let first = try await box.enqueue(target: favorite, value: ["favorite": .bool(true)], observedRevision: revision("1"), clearGeneration: 0, authority: authority, now: 1000)
        _ = try await box.enqueue(target: favorite, value: ["favorite": .bool(false)], observedRevision: revision("1"), clearGeneration: 0, authority: authority, now: 1001)
        _ = try await box.flush(transport: { input in await requests.record(input); throw AccountSyncTransportError(.network) }, authority: { authority }, clock: { 1002 })
        let restarted = try AccountSyncOutbox(scope: scope, storage: FileOfflineStorage(root: directory))
        let waiting = try await restarted.pending(authority: authority, now: 1003)
        XCTAssertEqual(waiting.first?.id, first); XCTAssertEqual(waiting.first?.attempts, 1)
        _ = try await restarted.flush(transport: { _ in XCTFail("Backoff was not retained"); throw AccountSyncTransportError(.invalid) }, authority: { authority }, clock: { 1003 })
        try await restarted.retry(id: first, authority: authority, now: 1004)
        let secondRevision = revision("2"), thirdRevision = revision("3"), fourthRevision = revision("4"), fifthRevision = revision("5")
        _ = try await restarted.flush(transport: { input in await requests.record(input); return AccountSyncResult(clearGenerations: [:], status: .applied, revision: secondRevision) }, authority: { authority }, clock: { 1004 }, maximum: 1)
        let children = try await restarted.pending(authority: authority, now: 1005)
        XCTAssertEqual(children.first?.expectedRevision, secondRevision)
        _ = try await restarted.flush(transport: { input in await requests.record(input); return AccountSyncResult(clearGenerations: [:], status: .applied, revision: thirdRevision) }, authority: { authority }, clock: { 1005 })
        let sent = await requests.all()
        XCTAssertEqual(sent[0].operationId, sent[1].operationId)
        XCTAssertEqual(sent.map(\.value), [["favorite": .bool(true)], ["favorite": .bool(true)], ["favorite": .bool(false)]])
        XCTAssertEqual(sent[2].expectedRevision, secondRevision)
        let settings = AccountSyncTarget(kind: .setting, id: "visual")
        let conflict = try await restarted.enqueue(target: settings, value: ["value": .dictionary(["theme": .string("dark")])], observedRevision: revision("1"), clearGeneration: 0, authority: authority, now: 2000)
        _ = try await restarted.flush(transport: { _ in AccountSyncResult(clearGenerations: [:], status: .conflict, revision: fourthRevision, value: ["value": .dictionary(["theme": .string("light")])]) }, authority: { authority }, clock: { 2001 })
        _ = try await restarted.flush(transport: { _ in XCTFail("Conflict silently rebased"); throw AccountSyncTransportError(.invalid) }, authority: { authority }, clock: { 2002 })
        try await restarted.resolve(id: conflict, keepLocal: true, authority: authority, now: 2003)
        _ = try await restarted.flush(transport: { input in XCTAssertNotEqual(input.operationId, conflict); XCTAssertEqual(input.expectedRevision, fourthRevision); return AccountSyncResult(clearGenerations: [:], status: .applied, revision: fifthRevision) }, authority: { authority }, clock: { 2004 })
        let resume = AccountSyncTarget(kind: .resume, id: "scene-a", libraryId: "library-a")
        _ = try await restarted.enqueue(target: resume, value: ["positionMs": .int(100000), "durationMs": .int(200000)], observedRevision: revision("1"), clearGeneration: 0, authority: authority, now: 3000)
        _ = try await restarted.enqueue(target: resume, value: ["positionMs": .int(5000), "durationMs": .int(200000)], observedRevision: revision("1"), clearGeneration: 0, authority: authority, now: 3001)
        let progress = try await restarted.pending(authority: authority, now: 3002)
        XCTAssertEqual(progress.count, 1); XCTAssertEqual(progress.first?.value?["positionMs"], .int(5000))
        let isolated = try AccountSyncOutbox(scope: OfflineScope(server: scope.server, environment: scope.environment, account: "actor-b"), storage: FileOfflineStorage(root: directory))
        let isolatedRows = try await isolated.pending(authority: authority, now: 3003); XCTAssertTrue(isolatedRows.isEmpty)
        try await restarted.close()
        let retired = try AccountSyncOutbox(scope: scope, storage: FileOfflineStorage(root: directory))
        do { _ = try await retired.pending(authority: authority, now: 3004); XCTFail("Retired journal reopened") }
        catch { XCTAssertEqual(error as? AccountSyncError, .closed) }
    }
    func testRetainedObservationsRejectPassiveReadsAfterAnAcknowledgedOfflineEdit() async throws {
        let authority = try authority(), storage = OfflineFixtureDocumentStorage(), wire = HeldSyncFixtureRequests()
        let box = try AccountSyncOutbox(scope: scope, storage: storage)
        let visual = AccountSyncTarget(kind: .setting, id: "visual")
        let light: [String: JSONValue] = ["value": .dictionary(["theme": .string("light")])]
        let dark: [String: JSONValue] = ["value": .dictionary(["theme": .string("dark")])]
        let one = revision("1"), two = revision("2"), three = revision("3")
        _ = try await box.refresh(target: visual, transport: { _ in AccountSyncResult(clearGenerations: zeroMap, status: .read, revision: one, value: light) }, authority: { authority }, clock: { 1000 })
        let restarted = try AccountSyncOutbox(scope: scope, storage: storage)
        let original = try await restarted.snapshot(target: visual, authority: authority, now: 1001)
        XCTAssertEqual(original?.value, light); XCTAssertEqual(original?.valueKnown, true)
        _ = try await restarted.enqueue(target: visual, value: dark, clearGeneration: 0, authority: authority, now: 1002)
        let pending = try await box.snapshot(target: visual, authority: authority, now: 1003)
        XCTAssertEqual(pending?.localValue, dark); XCTAssertEqual(pending?.hasLocalIntent, true)
        let stale = Task { try await box.refresh(target: visual, transport: { _ in try await wire.send() }, authority: { authority }, clock: { 1004 }) }
        for _ in 0..<300 { if await wire.count() >= 1 { break }; try await Task.sleep(for: .milliseconds(10)) }
        let started = await wire.count(); XCTAssertEqual(started, 1)
        _ = try await restarted.flush(transport: { input in XCTAssertEqual(input.expectedRevision, one); return AccountSyncResult(clearGenerations: [:], status: .applied, revision: two) }, authority: { authority }, clock: { 1005 })
        await wire.finish(0, .success(AccountSyncResult(clearGenerations: zeroMap, status: .read, revision: one, value: light)))
        let committed = try await stale.value
        // The applied write stays readable as this device's latest value until a new read.
        XCTAssertEqual(committed?.revision, two); XCTAssertEqual(committed?.value, light); XCTAssertEqual(committed?.needsRefresh, true)
        XCTAssertEqual(committed?.hasLocalIntent, true); XCTAssertEqual(committed?.hasPendingIntent, false); XCTAssertEqual(committed?.localValue, dark)
        let id = try await box.enqueue(target: visual, value: nil, clearGeneration: 0, authority: authority, now: 1006)
        _ = try await box.flush(transport: { input in XCTAssertEqual(input.expectedRevision, two); return AccountSyncResult(clearGenerations: [:], status: .conflict, revision: three, value: light) }, authority: { authority }, clock: { 1007 })
        try await box.resolve(id: id, keepLocal: false, authority: authority, now: 1008)
        let accepted = try await box.snapshot(target: visual, authority: authority, now: 1009)
        XCTAssertEqual(accepted?.value, light); XCTAssertEqual(accepted?.valueKnown, true); XCTAssertEqual(accepted?.hasLocalIntent, false)
        do {
            _ = try await box.enqueue(target: AccountSyncTarget(kind: .history, id: "unknown-scene"), value: nil, clearGeneration: 0, authority: authority, now: 1010)
            XCTFail("Unobserved edit was admitted")
        } catch { XCTAssertEqual(error as? AccountSyncError, .unobserved) }
        var extended = authority.policy; extended.expiresAt = Date(timeIntervalSince1970: 9 * 86400)
        let expiring = AccountSyncAuthority(policy: extended, serverStorage: true)
        let expiredID = try await box.enqueue(target: visual, value: dark, clearGeneration: 0, authority: expiring, now: 2000)
        _ = try await box.enqueue(target: visual, value: nil, clearGeneration: 0, authority: expiring, now: 2001)
        _ = try await box.flush(transport: { _ in XCTFail("Expired intent was sent"); throw AccountSyncTransportError(.invalid) }, authority: { expiring }, clock: { 7 * 86_400_000 + 2002 })
        let expired = try await box.pending(authority: expiring, now: 7 * 86_400_000 + 2003); XCTAssertEqual(expired.first?.state, .expired)
        try await box.discard(id: expiredID, authority: expiring, now: 7 * 86_400_000 + 2004)
        // Discard drops only that record; the later (also expired) one stays.
        let discarded = try await box.pending(authority: expiring, now: 7 * 86_400_000 + 2005)
        XCTAssertEqual(discarded.count, 1); XCTAssertNotEqual(discarded.first?.id, expiredID); XCTAssertEqual(discarded.first?.state, .expired)
    }
    // The policy expires, or stops allowing offline storage, while the
    // replay waits on storage. Nothing is sent and the operation stays queued unsent.
    func testReplayRevalidatesAuthorityAfterABlockedStorageStep() async throws {
        let base = try authority() // The fixture policy expires at 60 s.
        for change in ["expired", "offline storage disallowed"] {
            let storage = GatedSyncStorage(), box = try AccountSyncOutbox(scope: scope, storage: storage)
            let holder = SyncFixtureAuthority(base), clock = SyncFixtureClock(), sent = SyncFixtureRequests(), two = revision("2")
            let id = try await box.enqueue(target: favorite, value: ["favorite": .bool(true)], observedRevision: revision("1"), clearGeneration: 0, authority: base, now: 1000)
            await storage.arm()
            let flush = Task {
                try await box.flush(transport: { input in await sent.record(input); return AccountSyncResult(clearGenerations: [:], status: .applied, revision: two) },
                    authority: { await holder.read() }, clock: { await clock.read() })
            }
            for _ in 0..<300 { if await storage.blocked { break }; try await Task.sleep(for: .milliseconds(10)) }
            let blocked = await storage.blocked; XCTAssertTrue(blocked, change)
            if change == "expired" { await clock.set(60001) }
            else { var policy = base.policy; policy.rules.offlineStorageAllowed = false; await holder.set(AccountSyncAuthority(policy: policy, serverStorage: true)) }
            await storage.open()
            do { _ = try await flush.value; XCTFail("Replay continued under the old admission: \(change)") }
            catch { XCTAssertEqual(error as? AccountSyncError, .denied, change) }
            let sentCount = await sent.all().count; XCTAssertEqual(sentCount, 0, change)
            let rows = try await box.pending(authority: base, now: 1001)
            XCTAssertEqual(rows.first?.id, id); XCTAssertEqual(rows.first?.state, .pending, change); XCTAssertEqual(rows.first?.attempts, 0, change)
        }
    }
    // Canceling the flushing task cancels the in-flight request and
    // stops before the next operation; the interrupted one replays under its identity.
    func testCancellingAFlushStopsTheRequestAndTheReplay() async throws {
        let auth = try authority(), box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage())
        let started = SyncFixtureRequests(), replayed = SyncFixtureRequests(), two = revision("2")
        let first = try await box.enqueue(target: favorite, value: ["favorite": .bool(true)], observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1000)
        _ = try await box.enqueue(target: AccountSyncTarget(kind: .setting, id: "visual"), value: nil, observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1001)
        let flush = Task {
            try await box.flush(transport: { input in
                await started.record(input); try await Task.sleep(for: .seconds(30)); return AccountSyncResult(clearGenerations: [:], status: .applied, revision: two)
            }, authority: { auth }, clock: { 1002 })
        }
        for _ in 0..<300 { if await started.all().count >= 1 { break }; try await Task.sleep(for: .milliseconds(10)) }
        flush.cancel()
        do { _ = try await flush.value; XCTFail("A canceled flush finished") } catch { XCTAssertTrue(error is CancellationError, "\(error)") }
        let startedCount = await started.all().count; XCTAssertEqual(startedCount, 1)
        let rows = try await box.pending(authority: auth, now: 1003)
        XCTAssertEqual(rows.count, 2); XCTAssertEqual(rows.first?.id, first)
        XCTAssertEqual(rows.first?.state, .pending); XCTAssertEqual(rows.first?.attempts, 1)
        let applied = try await box.flush(transport: { input in await replayed.record(input); return AccountSyncResult(clearGenerations: [:], status: .applied, revision: two) }, authority: { auth }, clock: { 1004 })
        XCTAssertEqual(applied, 2)
        let replay = await replayed.all(); XCTAssertEqual(replay.first?.operationId, first)
    }
    // The outbox owns no list projection; an acknowledgment tells the
    // app, which invalidates the cached list it keeps.
    func testAcknowledgementLetsTheAppInvalidateItsProjection() async throws {
        let auth = try authority(), account = try await OfflineAccountSession(scope: scope, storage: OfflineFixtureDocumentStorage(), accountId: sessionAccount)
        let cache = account.cache, acknowledged = SyncFixtureAcknowledgements(), two = revision("2"), three = revision("3")
        let lists = OfflineCacheKey(library: "_account", resource: "playlists")
        try await cache.put(key: lists, kind: .metadata, bytes: Data("[{\"id\":\"list-a\",\"name\":\"Old\"}]".utf8), policy: auth.policy, now: 1000, freshForMs: 10000, retainForMs: 10000)
        let playlist = AccountSyncTarget(kind: .playlist, id: "list-a"), renamed: [String: JSONValue] = ["name": .string("New")]
        let operation = try await account.sync.enqueue(target: playlist, value: renamed, observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1001)
        _ = try await account.sync.enqueue(target: favorite, value: ["favorite": .bool(true)], observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1002)
        let applied = try await account.sync.flush(transport: { input in
            input.target.kind == .playlist ? AccountSyncResult(clearGenerations: [:], status: .applied, revision: two) : AccountSyncResult(clearGenerations: [:], status: .conflict, revision: three, value: ["favorite": .bool(false)])
        }, authority: { auth }, clock: { 1003 }, onAcknowledged: { acknowledgement in
            await acknowledged.record(acknowledgement)
            if acknowledgement.target.kind == .playlist { try? await cache.remove(key: lists, kind: .metadata) }
        })
        XCTAssertEqual(applied, 1)
        let values = await acknowledged.all()
        XCTAssertEqual(values.count, 1, "A conflict is not an acknowledgment")
        XCTAssertEqual(values.first?.operationId, operation); XCTAssertEqual(values.first?.target.id, "list-a")
        XCTAssertEqual(values.first?.revision, two); XCTAssertEqual(values.first?.value, renamed)
        let cached = try await cache.get(key: lists, kind: .metadata, policy: auth.policy, now: 1004); XCTAssertNil(cached)
    }
    // One call purges what the policy no longer allows. Expiry drops the
    // canonical values the journal holds; disallowing offline storage drops everything.
    func testEnforcePolicyPurgesTheJournalAndCache() async throws {
        let auth = try authority(), account = try await OfflineAccountSession(scope: scope, storage: OfflineFixtureDocumentStorage(), accountId: sessionAccount)
        var later = auth.policy; later.expiresAt = Date(timeIntervalSince1970: 9 * 86400)
        let fresh = AccountSyncAuthority(policy: later, serverStorage: true), one = revision("1"), two = revision("2")
        let playlist = AccountSyncTarget(kind: .playlist, id: "list-a"), visual = AccountSyncTarget(kind: .setting, id: "visual")
        let saved: [String: JSONValue] = ["name": .string("Saved")], light: [String: JSONValue] = ["value": .dictionary(["theme": .string("light")])]
        let key = OfflineCacheKey(library: "_account", resource: "playlists")
        _ = try await account.sync.refresh(target: playlist, transport: { _ in AccountSyncResult(clearGenerations: zeroMap, status: .read, revision: one, value: saved) }, authority: { auth }, clock: { 1000 })
        _ = try await account.sync.enqueue(target: favorite, value: ["favorite": .bool(true)], observedRevision: one, clearGeneration: 0, authority: auth, now: 1001)
        let conflict = try await account.sync.enqueue(target: visual, value: ["value": .dictionary(["theme": .string("dark")])], observedRevision: one, clearGeneration: 0, authority: auth, now: 1002)
        _ = try await account.sync.flush(transport: { input in
            if input.target.kind == .setting { return AccountSyncResult(clearGenerations: [:], status: .conflict, revision: two, value: light) }
            throw AccountSyncTransportError(.network)
        }, authority: { auth }, clock: { 1003 })
        try await account.cache.put(key: key, kind: .metadata, bytes: Data("[]".utf8), policy: auth.policy, now: 1004, freshForMs: 10000, retainForMs: 10000)

        try await account.enforcePolicy(auth.policy, now: 60001) // Expired at 60 s.
        let observed = try await account.sync.snapshot(target: playlist, authority: fresh, now: 60002)
        XCTAssertNil(observed?.value); XCTAssertEqual(observed?.valueKnown, false); XCTAssertEqual(observed?.needsRefresh, true); XCTAssertEqual(observed?.revision, one)
        let kept = try await account.sync.pending(authority: fresh, now: 60003)
        XCTAssertEqual(kept.count, 2, "Unsent intents are the user's own and stay")
        let reopened = kept.first { $0.id == conflict }
        XCTAssertEqual(reopened?.state, .pending); XCTAssertNil(reopened?.remoteValue); XCTAssertNil(reopened?.remoteRevision)
        let expiredUsage = try await account.cache.usage(); XCTAssertEqual(expiredUsage.entries, 0)

        try await account.cache.put(key: key, kind: .metadata, bytes: Data("[]".utf8), policy: later, now: 60004, freshForMs: 10000, retainForMs: 10000)
        try await account.enforcePolicy(nil, now: 60005)
        let missingUsage = try await account.cache.usage(); XCTAssertEqual(missingUsage.entries, 0)

        var disallowed = later; disallowed.rules.offlineStorageAllowed = false
        try await account.enforcePolicy(disallowed, now: 60006)
        let remaining = try await account.sync.pending(authority: fresh, now: 60007); XCTAssertTrue(remaining.isEmpty)
        let gone = try await account.sync.snapshot(target: playlist, authority: fresh, now: 60008); XCTAssertNil(gone)
    }
    private func position(_ ms: Int) -> [String: JSONValue] { ["positionMs": .int(ms), "durationMs": .int(1_000_000)] }
    private func view(_ plays: Int, _ seconds: Int) -> [String: JSONValue] { ["plays": .int(plays), "watchedSeconds": .int(seconds)] }
    // Progress ticks after a failed flush coalesce instead of growing the
    // queue, and at the journal cap the newest position replaces the queued one.
    func testResumeAndHistoryCoalesceAfterAFailedFlushAndTheCapKeepsTheNewestPosition() async throws {
        let auth = try authority(), box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage())
        let resume = AccountSyncTarget(kind: .resume, id: "scene-a", libraryId: "library-a"), history = AccountSyncTarget(kind: .history, id: "scene-a")
        let head = try await box.enqueue(target: resume, value: position(1000), observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1000)
        _ = try await box.enqueue(target: history, value: view(1, 10), observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1000)
        _ = try await box.flush(transport: { _ in throw AccountSyncTransportError(.network) }, authority: { auth }, clock: { 1001 })
        for tick in 0..<50 {
            _ = try await box.enqueue(target: resume, value: position(2000 + tick), clearGeneration: 0, authority: auth, now: 1002 + Int64(tick))
            _ = try await box.enqueue(target: history, value: view(1, 20 + tick), clearGeneration: 0, authority: auth, now: 1002 + Int64(tick))
        }
        var rows = try await box.pending(authority: auth, now: 1100)
        let positions = rows.filter { $0.target.kind == .resume }, views = rows.filter { $0.target.kind == .history }
        XCTAssertEqual(positions.count, 2, "A sent operation is kept; one follower holds the latest value")
        XCTAssertEqual(positions.first?.id, head); XCTAssertEqual(positions.first?.attempts, 1)
        XCTAssertEqual(positions.last?.value, position(2049)); XCTAssertEqual(positions.last?.predecessor, head)
        XCTAssertEqual(views.count, 2); XCTAssertEqual(views.last?.value?["plays"], .int(50)); XCTAssertEqual(views.last?.value?["watchedSeconds"], .int(69))

        // Fill the journal to its cap, then end the follower so the attempted head is the tail.
        try await box.discard(id: try XCTUnwrap(positions.last?.id), authority: auth, now: 1101)
        for index in 0..<(1000 - 3) { // Ten targets: the journal also keeps at most 500 observed targets.
            _ = try await box.enqueue(target: AccountSyncTarget(kind: .sceneFavorite, id: "scene-\(index % 10)", libraryId: "library-a"), value: ["favorite": .bool(index % 2 == 0)],
                observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1102)
        }
        rows = try await box.pending(authority: auth, now: 1103); XCTAssertEqual(rows.count, 1000)
        let newest = try await box.enqueue(target: resume, value: position(9000), clearGeneration: 0, authority: auth, now: 1104)
        rows = try await box.pending(authority: auth, now: 1105)
        XCTAssertEqual(rows.count, 1000)
        let kept = rows.filter { $0.target.kind == .resume }
        XCTAssertEqual(kept.map(\.id), [newest]); XCTAssertEqual(kept.first?.value, position(9000)); XCTAssertEqual(kept.first?.expectedRevision, revision("1"))
        do { _ = try await box.enqueue(target: favorite, value: ["favorite": .bool(false)], observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1106); XCTFail("The cap admitted a new target") }
        catch { XCTAssertEqual(error as? AccountSyncError, .capacity) }
    }
    // An operation that expires leaves a record but no longer blocks the
    // edits queued behind it, or new ones.
    func testAnExpiredHeadNoLongerWedgesItsTarget() async throws {
        var policy = try authority().policy; policy.expiresAt = Date(timeIntervalSince1970: 9 * 86400)
        let auth = AccountSyncAuthority(policy: policy, serverStorage: true), box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage())
        let visual = AccountSyncTarget(kind: .setting, id: "visual"), sent = SyncFixtureRequests(), two = revision("2")
        let old = try await box.enqueue(target: visual, value: ["value": .dictionary(["theme": .string("dark")])], observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1000)
        _ = try await box.flush(transport: { _ in throw AccountSyncTransportError(.network) }, authority: { auth }, clock: { 1001 })
        let week: Int64 = 7 * 86_400_000
        let newer = try await box.enqueue(target: visual, value: ["value": .dictionary(["theme": .string("light")])], clearGeneration: 0, authority: auth, now: week - 1000)
        let applied = try await box.flush(transport: { input in await sent.record(input); return AccountSyncResult(clearGenerations: [:], status: .applied, revision: two) }, authority: { auth }, clock: { week + 1000 })
        XCTAssertEqual(applied, 1)
        let requests = await sent.all()
        XCTAssertEqual(requests.map(\.operationId), [newer]); XCTAssertEqual(requests.first?.expectedRevision, revision("1"))
        var rows = try await box.pending(authority: auth, now: week + 1001)
        XCTAssertEqual(rows.map(\.id), [old]); XCTAssertEqual(rows.first?.state, .expired)
        let later = try await box.enqueue(target: visual, value: nil, clearGeneration: 0, authority: auth, now: week + 1002)
        rows = try await box.pending(authority: auth, now: week + 1003)
        let queued = rows.first { $0.id == later }
        XCTAssertNil(queued?.predecessor); XCTAssertEqual(queued?.expectedRevision, two)
        try await box.discard(id: old, authority: auth, now: week + 1004)
        rows = try await box.pending(authority: auth, now: week + 1005); XCTAssertEqual(rows.map(\.id), [later])
    }
    // "use server" and discard settle one edit; later edits still apply.
    func testUseServerAndDiscardKeepLaterEdits() async throws {
        let auth = try authority(), box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage()), sent = SyncFixtureRequests()
        let playlist = AccountSyncTarget(kind: .playlist, id: "list-a"), two = revision("2"), three = revision("3"), four = revision("4")
        let named: @Sendable (String) -> [String: JSONValue] = { ["name": .string($0), "items": .array([])] }
        let first = try await box.enqueue(target: playlist, value: named("A"), observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1000)
        let second = try await box.enqueue(target: playlist, value: named("B"), clearGeneration: 0, authority: auth, now: 1001)
        _ = try await box.flush(transport: { _ in AccountSyncResult(clearGenerations: [:], status: .conflict, revision: two, value: named("Server")) }, authority: { auth }, clock: { 1002 })
        try await box.resolve(id: first, keepLocal: false, authority: auth, now: 1003)
        let state = try await box.snapshot(target: playlist, authority: auth, now: 1004)
        XCTAssertEqual(state?.value, named("Server")); XCTAssertEqual(state?.localValue, named("B")); XCTAssertEqual(state?.hasPendingIntent, true)
        var rows = try await box.pending(authority: auth, now: 1005)
        XCTAssertEqual(rows.map(\.id), [second]); XCTAssertNil(rows.first?.predecessor); XCTAssertEqual(rows.first?.expectedRevision, two)
        _ = try await box.flush(transport: { input in await sent.record(input); return AccountSyncResult(clearGenerations: [:], status: .applied, revision: three) }, authority: { auth }, clock: { 1006 })
        let third = try await box.enqueue(target: playlist, value: named("C"), clearGeneration: 0, authority: auth, now: 1007)
        let fourth = try await box.enqueue(target: playlist, value: named("D"), clearGeneration: 0, authority: auth, now: 1008)
        try await box.discard(id: third, authority: auth, now: 1009)
        rows = try await box.pending(authority: auth, now: 1010)
        XCTAssertEqual(rows.map(\.id), [fourth]); XCTAssertNil(rows.first?.predecessor); XCTAssertEqual(rows.first?.expectedRevision, three)
        _ = try await box.flush(transport: { input in await sent.record(input); return AccountSyncResult(clearGenerations: [:], status: .applied, revision: four) }, authority: { auth }, clock: { 1011 })
        let requests = await sent.all()
        XCTAssertEqual(requests.map(\.operationId), [second, fourth]); XCTAssertEqual(requests.map(\.expectedRevision), [two, three])
        XCTAssertEqual(requests.map(\.value), [named("B"), named("D")])
    }
    // After an applied write, a read that fails during an outage still
    // finds the value this device synced, not absence.
    func testAnAppliedWriteStaysReadableDuringAnOutage() async throws {
        let auth = try authority(), box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage())
        let resume = AccountSyncTarget(kind: .resume, id: "scene-a", libraryId: "library-a"), one = revision("1"), two = revision("2")
        let canonical: [String: JSONValue] = ["positionMs": .int(100), "durationMs": .int(1_000_000), "updatedAt": .string("1970-01-01T00:00:01Z")]
        _ = try await box.refresh(target: resume, transport: { _ in AccountSyncResult(clearGenerations: zeroMap, status: .read, revision: one, value: canonical) }, authority: { auth }, clock: { 1000 })
        _ = try await box.enqueue(target: resume, value: position(500), clearGeneration: 0, authority: auth, now: 1001)
        _ = try await box.flush(transport: { _ in AccountSyncResult(clearGenerations: [:], status: .applied, revision: two) }, authority: { auth }, clock: { 1002 })
        do { _ = try await box.refresh(target: resume, transport: { _ in throw AccountSyncTransportError(.network) }, authority: { auth }, clock: { 1003 }); XCTFail("The outage read succeeded") }
        catch { XCTAssertEqual((error as? AccountSyncTransportError)?.code, .network) }
        let offline = try await box.snapshot(target: resume, authority: auth, now: 1004)
        XCTAssertEqual(offline?.revision, two); XCTAssertEqual(offline?.hasLocalIntent, true); XCTAssertEqual(offline?.hasPendingIntent, false)
        XCTAssertEqual(offline?.localValue, position(500)); XCTAssertEqual(offline?.needsRefresh, true); XCTAssertEqual(offline?.value, canonical)
        let reread: [String: JSONValue] = ["positionMs": .int(500), "durationMs": .int(1_000_000), "updatedAt": .string("1970-01-01T00:00:02Z")]
        let online = try await box.refresh(target: resume, transport: { _ in AccountSyncResult(clearGenerations: zeroMap, status: .read, revision: two, value: reread) }, authority: { auth }, clock: { 1005 })
        XCTAssertEqual(online?.value, reread); XCTAssertEqual(online?.hasLocalIntent, false); XCTAssertEqual(online?.needsRefresh, false)

        let history = AccountSyncTarget(kind: .history, id: "scene-a"), aggregate: [String: JSONValue] = ["playCount": .int(3)]
        _ = try await box.refresh(target: history, transport: { _ in AccountSyncResult(clearGenerations: zeroMap, status: .read, revision: one, value: aggregate) }, authority: { auth }, clock: { 1006 })
        _ = try await box.enqueue(target: history, value: view(1, 30), clearGeneration: 0, authority: auth, now: 1007)
        _ = try await box.flush(transport: { _ in AccountSyncResult(clearGenerations: [:], status: .applied, revision: two) }, authority: { auth }, clock: { 1008 })
        let viewed = try await box.snapshot(target: history, authority: auth, now: 1009)
        XCTAssertEqual(viewed?.hasLocalIntent, false, "An increment is not a value"); XCTAssertEqual(viewed?.value, aggregate); XCTAssertEqual(viewed?.needsRefresh, true)
    }
    // One playback session counts one play, across a process restart.
    func testAPlaybackSessionCountsOnePlayAcrossRestarts() async throws {
        let auth = try authority(), storage = OfflineFixtureDocumentStorage(), sent = SyncFixtureRequests()
        let history = AccountSyncTarget(kind: .history, id: "scene-a"), two = revision("2")
        let box = try AccountSyncOutbox(scope: scope, storage: storage)
        _ = try await box.enqueue(target: history, value: view(1, 10), observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1000, playbackSession: "session-a")
        _ = try await box.flush(transport: { input in await sent.record(input); return AccountSyncResult(clearGenerations: [:], status: .applied, revision: two) }, authority: { auth }, clock: { 1001 })
        let restarted = try AccountSyncOutbox(scope: scope, storage: storage)
        _ = try await restarted.enqueue(target: history, value: view(1, 20), clearGeneration: 0, authority: auth, now: 1002, playbackSession: "session-a")
        var rows = try await restarted.pending(authority: auth, now: 1003); XCTAssertEqual(rows.first?.value?["plays"], .int(0))
        _ = try await restarted.enqueue(target: history, value: view(1, 5), clearGeneration: 0, authority: auth, now: 1004, playbackSession: "session-b")
        rows = try await restarted.pending(authority: auth, now: 1005)
        XCTAssertEqual(rows.count, 1); XCTAssertEqual(rows.first?.value?["plays"], .int(1)); XCTAssertEqual(rows.first?.value?["watchedSeconds"], .int(5))
        let first = await sent.all(); XCTAssertEqual(first.first?.value?["plays"], .int(1))
        do {
            _ = try await restarted.enqueue(target: AccountSyncTarget(kind: .resume, id: "scene-a", libraryId: "library-a"), value: position(1), observedRevision: revision("1"),
                clearGeneration: 0, authority: auth, now: 1006, playbackSession: "session-a")
            XCTFail("A playback session was accepted outside history")
        } catch { XCTAssertEqual(error as? AccountSyncError, .invalid) }
    }
    // Written by an older Swift outbox (94a5e742): two favorite edits from t=1000 both
    // expired, the second still chained to the first; a visual edit from t=1000 expired with
    // a newer edit chained behind it; an unrelated playlist edit was applied.
    private static let legacyChainedJournal = #"{"retired":false,"nextSequence":5,"lastTime":604801000,"scope":{"account":"actor-a","server":"https:\/\/velvet.example","environment":"production"},"observations":[{"valueKnown":false,"revision":"v1:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:1111111111111111111111111111111111111111111111111111111111111111","observedAt":1000,"target":{"libraryId":"library-a","kind":"scene_favorite","id":"scene-a"}},{"valueKnown":false,"revision":"v1:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:1111111111111111111111111111111111111111111111111111111111111111","observedAt":1000,"target":{"kind":"setting","id":"visual"}},{"valueKnown":false,"revision":"v1:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:2222222222222222222222222222222222222222222222222222222222222222","observedAt":604801000,"target":{"kind":"playlist","id":"list-a"}}],"entries":[{"failure":"network","createdAt":1000,"expectedRevision":"v1:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:1111111111111111111111111111111111111111111111111111111111111111","target":{"libraryId":"library-a","kind":"scene_favorite","id":"scene-a"},"attempts":1,"value":{"favorite":true},"state":"expired","id":"d922b2e9-7735-4d55-b303-d847898e1fe1","sequence":0,"leaseUntil":0,"nextAttemptAt":3002},{"createdAt":1000,"target":{"libraryId":"library-a","kind":"scene_favorite","id":"scene-a"},"attempts":0,"value":{"favorite":false},"state":"expired","id":"8fcb86da-0abf-47f0-a2d3-c3a7fa6b7f14","predecessor":"d922b2e9-7735-4d55-b303-d847898e1fe1","sequence":1,"leaseUntil":0,"nextAttemptAt":1000},{"failure":"network","createdAt":1000,"expectedRevision":"v1:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:1111111111111111111111111111111111111111111111111111111111111111","target":{"kind":"setting","id":"visual"},"attempts":1,"value":{"value":{"theme":"dark"}},"state":"expired","id":"ba206169-8852-4568-a38d-65750553ca16","sequence":2,"leaseUntil":0,"nextAttemptAt":3002},{"createdAt":604799000,"target":{"kind":"setting","id":"visual"},"attempts":0,"value":{"value":{"theme":"light"}},"state":"pending","id":"26f62ece-22e2-4946-9003-7dcf687c8b55","predecessor":"ba206169-8852-4568-a38d-65750553ca16","sequence":3,"leaseUntil":0,"nextAttemptAt":604799000}],"version":1}"#
    private func weekAuthority() throws -> AccountSyncAuthority {
        var policy = try authority().policy; policy.expiresAt = Date(timeIntervalSince1970: 9 * 86400)
        return AccountSyncAuthority(policy: policy, serverStorage: true)
    }
    // An older journal loads, its expired records are detached,
    // and the edits queued behind them (and unrelated ones) are sent.
    func testAPreN1JournalWithChainedExpiredRecordsMigratesOnLoad() async throws {
        let auth = try weekAuthority(), storage = OfflineFixtureDocumentStorage(), sent = SyncFixtureRequests(), two = revision("2")
        let name = String(decoding: try JSONEncoder().encode([scope.server, scope.environment, scope.account]), as: UTF8.self)
        let stored = try await storage.replace(scope: name, collection: "outbox", revision: 0, data: Data(Self.legacyChainedJournal.utf8), payloads: [:], livePayloads: [])
        XCTAssertTrue(stored)
        // As if a helper with clear generations had kept this journal (without a sidecar the
        // first open drops every entry; see testEntriesFromBeforeTheSidecarAreDroppedOnTheFirstOpen).
        let sidecar = try await storage.replace(scope: name, collection: "outbox-clear", revision: 0, data: Data(#"{"version":1,"generations":\#(zeroGenerations),"adopting":[]}"#.utf8), payloads: [:], livePayloads: [])
        XCTAssertTrue(sidecar)
        let box = try AccountSyncOutbox(scope: scope, storage: storage), week: Int64 = 7 * 86_400_000
        var rows = try await box.pending(authority: auth, now: week + 2000)
        XCTAssertEqual(rows.count, 4); XCTAssertTrue(rows.filter { $0.state == .expired }.allSatisfy { $0.predecessor == nil })
        let light = rows.first { $0.id == "26f62ece-22e2-4946-9003-7dcf687c8b55" }
        XCTAssertNil(light?.predecessor); XCTAssertEqual(light?.expectedRevision, revision("1"))
        let unrelated = try await box.enqueue(target: AccountSyncTarget(kind: .playlist, id: "list-b"), value: ["name": .string("New"), "items": .array([])],
            observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: week + 2001)
        let applied = try await box.flush(transport: { input in await sent.record(input); return AccountSyncResult(clearGenerations: [:], status: .applied, revision: two) }, authority: { auth }, clock: { week + 2002 })
        XCTAssertEqual(applied, 2)
        let requests = await sent.all(); XCTAssertEqual(requests.map(\.operationId), ["26f62ece-22e2-4946-9003-7dcf687c8b55", unrelated])
        rows = try await box.pending(authority: auth, now: week + 2003); XCTAssertEqual(rows.map(\.state), [.expired, .expired, .expired])
    }
    // Discarding an expired record whose follower was since applied keeps
    // the follower's acknowledged value.
    func testDiscardingAnExpiredRecordKeepsTheNewerAcknowledgedValue() async throws {
        let auth = try weekAuthority(), box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage()), two = revision("2")
        let visual = AccountSyncTarget(kind: .setting, id: "visual"), light: [String: JSONValue] = ["value": .dictionary(["theme": .string("light")])], week: Int64 = 7 * 86_400_000
        let old = try await box.enqueue(target: visual, value: ["value": .dictionary(["theme": .string("dark")])], observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1000)
        _ = try await box.flush(transport: { _ in throw AccountSyncTransportError(.network) }, authority: { auth }, clock: { 1001 })
        _ = try await box.enqueue(target: visual, value: light, clearGeneration: 0, authority: auth, now: week - 1000)
        _ = try await box.flush(transport: { _ in AccountSyncResult(clearGenerations: [:], status: .applied, revision: two) }, authority: { auth }, clock: { week + 1000 })
        try await box.discard(id: old, authority: auth, now: week + 1001)
        let state = try await box.snapshot(target: visual, authority: auth, now: week + 1002)
        XCTAssertEqual(state?.revision, two); XCTAssertEqual(state?.localValue, light); XCTAssertEqual(state?.hasLocalIntent, true)
    }
    // A lapsed policy clears server values in every
    // state, including a conflict that has since expired; with keepUnsentEdits false it
    // removes the unsent edits too.
    func testALapsedPolicyClearsServerValuesInEveryStateAndCanDropUnsentEdits() async throws {
        let auth = try weekAuthority(), account = try await OfflineAccountSession(scope: scope, storage: OfflineFixtureDocumentStorage(), accountId: sessionAccount), week: Int64 = 7 * 86_400_000
        let visual = AccountSyncTarget(kind: .setting, id: "visual"), two = revision("2")
        _ = try await account.sync.enqueue(target: visual, value: ["value": .dictionary(["theme": .string("dark")])], observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1000)
        _ = try await account.sync.flush(transport: { _ in AccountSyncResult(clearGenerations: [:], status: .conflict, revision: two, value: ["value": .dictionary(["theme": .string("server")])]) }, authority: { auth }, clock: { 1001 })
        _ = try await account.sync.enqueue(target: favorite, value: ["favorite": .bool(true)], observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: week + 500)
        _ = try await account.sync.flush(transport: { _ in throw AccountSyncTransportError(.network) }, authority: { auth }, clock: { week + 1000 })
        var rows = try await account.sync.pending(authority: auth, now: week + 1001)
        XCTAssertEqual(rows.first?.state, .expired); XCTAssertNotNil(rows.first?.remoteValue)
        try await account.enforcePolicy(nil, now: week + 1002)
        rows = try await account.sync.pending(authority: auth, now: week + 1003)
        XCTAssertEqual(rows.count, 2); XCTAssertNil(rows.first?.remoteValue); XCTAssertNil(rows.first?.remoteRevision)
        try await account.enforcePolicy(nil, now: week + 1004, keepUnsentEdits: false)
        rows = try await account.sync.pending(authority: auth, now: week + 1005); XCTAssertTrue(rows.isEmpty)
    }
    // The user's own applied write stays sealed through a lapsed
    // policy, so a failed read afterwards still finds it.
    func testAnAppliedValueStaysSealedThroughALapsedPolicy() async throws {
        let auth = try weekAuthority(), account = try await OfflineAccountSession(scope: scope, storage: OfflineFixtureDocumentStorage(), accountId: sessionAccount)
        let resume = AccountSyncTarget(kind: .resume, id: "scene-a", libraryId: "library-a"), one = revision("1"), two = revision("2")
        let canonical: [String: JSONValue] = ["positionMs": .int(100), "durationMs": .int(1_000_000), "updatedAt": .string("1970-01-01T00:00:01Z")]
        _ = try await account.sync.refresh(target: resume, transport: { _ in AccountSyncResult(clearGenerations: zeroMap, status: .read, revision: one, value: canonical) }, authority: { auth }, clock: { 1000 })
        _ = try await account.sync.enqueue(target: resume, value: position(500), clearGeneration: 0, authority: auth, now: 1001)
        _ = try await account.sync.flush(transport: { _ in AccountSyncResult(clearGenerations: [:], status: .applied, revision: two) }, authority: { auth }, clock: { 1002 })
        try await account.enforcePolicy(nil, now: 1003)
        do { _ = try await account.sync.refresh(target: resume, transport: { _ in throw AccountSyncTransportError(.network) }, authority: { auth }, clock: { 1004 }); XCTFail("The outage read succeeded") }
        catch { XCTAssertEqual((error as? AccountSyncTransportError)?.code, .network) }
        let state = try await account.sync.snapshot(target: resume, authority: auth, now: 1005)
        XCTAssertNil(state?.value, "The server-read value was purged"); XCTAssertEqual(state?.needsRefresh, true)
        XCTAssertEqual(state?.hasLocalIntent, true); XCTAssertEqual(state?.localValue, position(500)); XCTAssertEqual(state?.revision, two)
    }
    // Authority lost while the request is out returns the operation to the queue
    // instead of leaving it sending until its lease runs out.
    func testAuthorityLostDuringTheRequestReturnsTheOperationToTheQueue() async throws {
        let base = try authority() // Expires at 60 s.
        for change in ["expired", "server storage off"] {
            let box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage())
            let holder = SyncFixtureAuthority(base), clock = SyncFixtureClock(), two = revision("2")
            let id = try await box.enqueue(target: favorite, value: ["favorite": .bool(true)], observedRevision: revision("1"), clearGeneration: 0, authority: base, now: 1000)
            do {
                let applied = try await box.flush(transport: { _ in
                    if change == "expired" { await clock.set(60001) } else { await holder.set(AccountSyncAuthority(policy: base.policy, serverStorage: false)) }
                    return AccountSyncResult(clearGenerations: [:], status: .applied, revision: two)
                }, authority: { await holder.read() }, clock: { await clock.read() })
                XCTAssertEqual(change, "server storage off"); XCTAssertEqual(applied, 0)
            } catch { XCTAssertEqual(change, "expired"); XCTAssertEqual(error as? AccountSyncError, .denied) }
            let row = try await box.pending(authority: base, now: 1001).first
            XCTAssertEqual(row?.id, id); XCTAssertEqual(row?.state, .pending, change); XCTAssertEqual(row?.attempts, 1, change)
        }
    }
    // At the cap, a resume behind an in-flight operation keeps exactly one
    // successor, and newer positions replace it.
    func testAResumeKeepsOneSuccessorBehindAnInFlightOperationAtTheCap() async throws {
        let auth = try authority(), box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage()), wire = HeldSyncFixtureRequests()
        let resume = AccountSyncTarget(kind: .resume, id: "scene-a", libraryId: "library-a")
        let head = try await box.enqueue(target: resume, value: position(1000), observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1000)
        for index in 0..<999 { // Ten targets: the journal also keeps at most 500 observed targets.
            _ = try await box.enqueue(target: AccountSyncTarget(kind: .sceneFavorite, id: "scene-\(index % 10)", libraryId: "library-a"), value: ["favorite": .bool(index % 2 == 0)],
                observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1001)
        }
        let flush = Task { try await box.flush(transport: { _ in try await wire.send() }, authority: { auth }, clock: { 1002 }, maximum: 1) }
        for _ in 0..<300 { if await wire.count() >= 1 { break }; try await Task.sleep(for: .milliseconds(10)) }
        let started = await wire.count(); XCTAssertEqual(started, 1)
        _ = try await box.enqueue(target: resume, value: position(2000), clearGeneration: 0, authority: auth, now: 1003)
        let newest = try await box.enqueue(target: resume, value: position(3000), clearGeneration: 0, authority: auth, now: 1004)
        var rows = try await box.pending(authority: auth, now: 1005)
        XCTAssertEqual(rows.count, 1001)
        let positions = rows.filter { $0.target.kind == .resume }
        XCTAssertEqual(positions.map(\.id), [head, newest]); XCTAssertEqual(positions.last?.predecessor, head); XCTAssertEqual(positions.last?.value, position(3000))
        do { _ = try await box.enqueue(target: AccountSyncTarget(kind: .sceneFavorite, id: "scene-x", libraryId: "library-a"), value: ["favorite": .bool(true)], observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1006); XCTFail("The cap admitted a new target") }
        catch { XCTAssertEqual(error as? AccountSyncError, .capacity) }
        await wire.finish(0, .success(AccountSyncResult(clearGenerations: [:], status: .applied, revision: revision("2"))))
        let applied = try await flush.value; XCTAssertEqual(applied, 1)
        rows = try await box.pending(authority: auth, now: 1007)
        let successor = rows.first { $0.id == newest }
        XCTAssertEqual(rows.count, 1000); XCTAssertNil(successor?.predecessor); XCTAssertEqual(successor?.expectedRevision, revision("2"))
    }
    // Final re-check finding 3: replacing a queued resume adds no entry, so the cap never
    // refuses it, even with the journal past 1000 after two in-flight heads got successors.
    func testReplacingAQueuedResumeIsNeverRefusedByTheCap() async throws {
        let auth = try authority(), box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage()), wire = HeldSyncFixtureRequests()
        let first = AccountSyncTarget(kind: .resume, id: "scene-a", libraryId: "library-a"), second = AccountSyncTarget(kind: .resume, id: "scene-b", libraryId: "library-a")
        _ = try await box.enqueue(target: first, value: position(1000), observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1000)
        _ = try await box.enqueue(target: second, value: position(1000), observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1000)
        let history = AccountSyncTarget(kind: .history, id: "scene-a"), third = AccountSyncTarget(kind: .resume, id: "scene-c", libraryId: "library-a")
        _ = try await box.enqueue(target: history, value: view(1, 10), observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1000)
        _ = try await box.enqueue(target: third, value: position(1000), observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1000)
        for index in 0..<996 { // Ten targets: the journal also keeps at most 500 observed targets.
            _ = try await box.enqueue(target: AccountSyncTarget(kind: .sceneFavorite, id: "scene-\(index % 10)", libraryId: "library-a"), value: ["favorite": .bool(index % 2 == 0)],
                observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1001)
        }
        // Two flushes, one per in-flight head: the first claims scene-a, the second scene-b.
        var flushes: [Task<Int, Error>] = []
        for expected in [1, 2] {
            flushes.append(Task { try await box.flush(transport: { _ in try await wire.send() }, authority: { auth }, clock: { 1002 }, maximum: 1) })
            for _ in 0..<300 { if await wire.count() >= expected { break }; try await Task.sleep(for: .milliseconds(10)) }
        }
        let started = await wire.count(); XCTAssertEqual(started, 2)
        _ = try await box.enqueue(target: first, value: position(2000), clearGeneration: 0, authority: auth, now: 1003)
        _ = try await box.enqueue(target: second, value: position(2000), clearGeneration: 0, authority: auth, now: 1003)
        var rows = try await box.pending(authority: auth, now: 1004); XCTAssertEqual(rows.count, 1002)
        // Review A: above 1000, coalescing a queued history increment or another scene's queued
        // resume (tails that aren't in flight) adds nothing and is admitted.
        _ = try await box.enqueue(target: history, value: view(1, 20), clearGeneration: 0, authority: auth, now: 1004)
        let thirdNewest = try await box.enqueue(target: third, value: position(5000), clearGeneration: 0, authority: auth, now: 1004)
        rows = try await box.pending(authority: auth, now: 1004); XCTAssertEqual(rows.count, 1002)
        let views = rows.filter { $0.target.kind == .history }, thirds = rows.filter { $0.target.kind == .resume && $0.target.id == "scene-c" }
        XCTAssertEqual(views.count, 1); XCTAssertEqual(views.first?.value?["plays"], .int(2), "The queued plays were lost")
        XCTAssertEqual(thirds.map(\.id), [thirdNewest]); XCTAssertEqual(thirds.first?.value, position(5000))
        await wire.finish(0, .success(AccountSyncResult(clearGenerations: [:], status: .applied, revision: revision("2"))))
        let applied = try await flushes[0].value; XCTAssertEqual(applied, 1)
        rows = try await box.pending(authority: auth, now: 1005); XCTAssertEqual(rows.count, 1001)
        let newest = try await box.enqueue(target: first, value: position(3000), clearGeneration: 0, authority: auth, now: 1006)
        rows = try await box.pending(authority: auth, now: 1007)
        XCTAssertEqual(rows.count, 1001)
        let kept = rows.filter { $0.target.id == first.id && $0.target.kind == .resume }
        XCTAssertEqual(kept.map(\.id), [newest]); XCTAssertEqual(kept.first?.value, position(3000)); XCTAssertNil(kept.first?.predecessor)
        await wire.finish(1, .success(AccountSyncResult(clearGenerations: [:], status: .applied, revision: revision("2"))))
        _ = try await flushes[1].value
    }
    // Review B: a refusal after the send is what the caller sees, even when releasing the
    // operation fails too (Kotlin keeps the release failure as a suppressed exception).
    func testAPostSendRefusalIsThrownEvenWhenTheReleaseFails() async throws {
        let base = try authority(), storage = FailingReplaceStorage(), clock = SyncFixtureClock(), two = revision("2") // Expires at 60 s.
        let box = try AccountSyncOutbox(scope: scope, storage: storage)
        _ = try await box.enqueue(target: favorite, value: ["favorite": .bool(true)], observedRevision: revision("1"), clearGeneration: 0, authority: base, now: 1000)
        do {
            _ = try await box.flush(transport: { _ in await clock.set(60001); await storage.fail(true); return AccountSyncResult(clearGenerations: [:], status: .applied, revision: two) },
                authority: { base }, clock: { await clock.read() })
            XCTFail("The flush succeeded under an expired policy")
        } catch { XCTAssertEqual(error as? AccountSyncError, .denied, "\(error)") }
    }
    // A counted playback session is remembered for exactly seven days.
    func testPlaybackSessionDedupEndsAtTheSevenDayBoundary() async throws {
        let auth = try weekAuthority(), box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage()), sent = SyncFixtureRequests()
        let history = AccountSyncTarget(kind: .history, id: "scene-a"), week: Int64 = 7 * 86_400_000, two = revision("2")
        for (index, now) in [Int64(1000), 1000 + week - 1, 1000 + week].enumerated() {
            _ = try await box.enqueue(target: history, value: view(1, index), observedRevision: index == 0 ? revision("1") : nil, clearGeneration: 0, authority: auth, now: now, playbackSession: "session-a")
            _ = try await box.flush(transport: { input in await sent.record(input); return AccountSyncResult(clearGenerations: [:], status: .applied, revision: two) }, authority: { auth }, clock: { now })
        }
        let plays = await sent.all().map { $0.value?["plays"] }
        XCTAssertEqual(plays, [.int(1), .int(0), .int(1)])
    }
    func testExpiredLeaseCompletionCannotReplaceANewerAttempt() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("velvet-outbox-leases-\(UUID())")
        defer { try? FileManager.default.removeItem(at: directory) }
        let authority = try authority(), clock = SyncFixtureClock(), wire = HeldSyncFixtureRequests()
        let box = try AccountSyncOutbox(scope: scope, storage: FileOfflineStorage(root: directory))
        _ = try await box.enqueue(target: favorite, value: ["favorite": .bool(true)], observedRevision: revision("1"), clearGeneration: 0, authority: authority, now: 1000)
        let first = Task { try await box.flush(transport: { _ in try await wire.send() }, authority: { authority }, clock: { await clock.read() }, maximum: 1) }
        for _ in 0..<300 { if await wire.count() >= 1 { break }; try await Task.sleep(for: .milliseconds(10)) }
        let oldStarted = await wire.count(); XCTAssertEqual(oldStarted, 1)
        await clock.set(31001)
        let second = Task { try await box.flush(transport: { _ in try await wire.send() }, authority: { authority }, clock: { await clock.read() }, maximum: 1) }
        for _ in 0..<300 { if await wire.count() >= 2 { break }; try await Task.sleep(for: .milliseconds(10)) }
        let newStarted = await wire.count(); XCTAssertEqual(newStarted, 2)
        await wire.finish(0, .failure(AccountSyncTransportError(.network)))
        _ = try await first.value
        await wire.finish(1, .success(AccountSyncResult(clearGenerations: [:], status: .applied, revision: revision("2"))))
        _ = try await second.value
        let remaining = try await box.pending(authority: authority, now: 31002); XCTAssertTrue(remaining.isEmpty)
    }
}

// MARK: Clear generations

/// Document storage that plays a crash: it fails the next journal write, or a sidecar write after some
/// successes.
private actor ClearScriptStorage: OfflineDocumentStorage {
    let inner = OfflineFixtureDocumentStorage()
    private var failOutbox = 0
    private var failSidecarAfter: Int?
    func failNextOutboxReplace() { failOutbox += 1 }
    private var passOutbox = 0
    /// Fails the journal write after the next `successes` ones.
    func failOutboxReplace(after successes: Int) { passOutbox = successes; failOutbox += 1 }
    func failSidecarReplace(after successes: Int) { failSidecarAfter = successes }
    func read(scope: String, collection: String) async throws -> OfflineRecord { await inner.read(scope: scope, collection: collection) }
    func replace(scope: String, collection: String, revision: Int64, data: Data, payloads: [String: Data], livePayloads: Set<String>) async throws -> Bool {
        if collection == "outbox", failOutbox > 0 {
            if passOutbox > 0 { passOutbox -= 1 } else { failOutbox -= 1; throw OfflineStorageError.denied }
        }
        if collection == "outbox-clear", let after = failSidecarAfter {
            if after == 0 { failSidecarAfter = nil; throw OfflineStorageError.denied }
            failSidecarAfter = after - 1
        }
        return try await inner.replace(scope: scope, collection: collection, revision: revision, data: data, payloads: payloads, livePayloads: livePayloads)
    }
    func payload(scope: String, collection: String, id: String, maximumBytes: Int64) async throws -> Data? {
        try await inner.payload(scope: scope, collection: collection, id: id, maximumBytes: maximumBytes)
    }
    nonisolated func json(_ scope: String, _ collection: String) async -> [String: Any]? {
        await raw(scope, collection).flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Any] }
    }
    func raw(_ scope: String, _ collection: String) async -> Data? { await inner.read(scope: scope, collection: collection).data }
}
/// One helper's view of storage shared with others (another outbox instance, as another process would
/// be): it can stop that helper just before a given read or write, so a test interleaves real helpers.
private actor InterleavingStorage: OfflineDocumentStorage {
    private let inner: any OfflineDocumentStorage
    private var trigger: (collection: String, replace: Bool, count: Int)?
    private(set) var paused = false
    private var waiting: CheckedContinuation<Void, Never>?
    init(_ inner: any OfflineDocumentStorage) { self.inner = inner }
    /// Stops before this helper's next write of `collection`.
    func pause(beforeReplaceOf collection: String) { trigger = (collection, true, 1) }
    /// Stops before this helper's `count`th write of `collection` from now.
    func pause(beforeReplace count: Int, of collection: String) { trigger = (collection, true, count) }
    /// Stops before this helper's `count`th read of `collection` from now.
    func pause(beforeRead count: Int, of collection: String) { trigger = (collection, false, count) }
    func resume() { paused = false; waiting?.resume(); waiting = nil }
    private func hold(_ collection: String, _ replace: Bool) async {
        guard let current = trigger, current.collection == collection, current.replace == replace else { return }
        if current.count > 1 { trigger = (collection, replace, current.count - 1); return }
        trigger = nil; paused = true
        await withCheckedContinuation { waiting = $0 }
    }
    func read(scope: String, collection: String) async throws -> OfflineRecord {
        await hold(collection, false); return try await inner.read(scope: scope, collection: collection)
    }
    func replace(scope: String, collection: String, revision: Int64, data: Data, payloads: [String: Data], livePayloads: Set<String>) async throws -> Bool {
        await hold(collection, true)
        return try await inner.replace(scope: scope, collection: collection, revision: revision, data: data, payloads: payloads, livePayloads: livePayloads)
    }
    func payload(scope: String, collection: String, id: String, maximumBytes: Int64) async throws -> Data? {
        try await inner.payload(scope: scope, collection: collection, id: id, maximumBytes: maximumBytes)
    }
}
private func waitPaused(_ storage: InterleavingStorage) async throws {
    for _ in 0..<500 { if await storage.paused { return }; try await Task.sleep(for: .milliseconds(10)) }
    XCTFail("The helper never reached the pause")
}
/// Rewrites the stored journal document, to construct entries in states a test can't reach quickly.
private func rewriteJournal(_ storage: any OfflineDocumentStorage, _ name: String, _ change: (inout [String: Any]) -> Void) async throws {
    let record = try await storage.read(scope: name, collection: "outbox")
    var document = try XCTUnwrap(JSONSerialization.jsonObject(with: try XCTUnwrap(record.data)) as? [String: Any])
    change(&document)
    let replaced = try await storage.replace(scope: name, collection: "outbox", revision: record.revision, data: JSONSerialization.data(withJSONObject: document), payloads: [:], livePayloads: [])
    XCTAssertTrue(replaced)
}
/// An app's admission: refuses the (phase, category) pairs it is told to and records every question.
private final class AdmissionProbe: @unchecked Sendable {
    private let lock = NSLock()
    private var refused: Set<String> = []
    private var asked: [AccountSyncAdmissionRequest] = []
    private func key(_ phase: AccountSyncAdmissionRequest.Phase, _ category: AccountSyncCategory) -> String { "\(phase):\(category.rawValue)" }
    func refuse(_ phase: AccountSyncAdmissionRequest.Phase, _ category: AccountSyncCategory) { lock.lock(); refused.insert(key(phase, category)); lock.unlock() }
    func allow() { lock.lock(); refused = []; lock.unlock() }
    var requests: [AccountSyncAdmissionRequest] { lock.lock(); defer { lock.unlock() }; return asked }
    func admit(_ request: AccountSyncAdmissionRequest) -> Bool {
        lock.lock(); defer { lock.unlock() }
        asked.append(request); return !refused.contains(key(request.phase, request.category))
    }
}
/// Holds `authorize` until released, as a token refresh would.
private actor AuthorizationHold {
    private var armed = true
    private(set) var entered = 0
    private var waiting: CheckedContinuation<Void, Never>?
    func wait() async { entered += 1; guard armed else { return }; await withCheckedContinuation { waiting = $0 } }
    func arm() { armed = true }
    func release() { armed = false; waiting?.resume(); waiting = nil }
}
private actor ClearedRecorder {
    var calls: [(changes: [AccountSyncCategory: Int64], dropped: [AccountSyncEntry])] = []
    func record(_ changes: [AccountSyncCategory: Int64], _ dropped: [AccountSyncEntry]) { calls.append((changes, dropped)) }
}
private actor CallCounter {
    var value = 0
    func add() { value += 1 }
}
private actor LowerRefusalRecorder {
    var calls: [[AccountSyncCategory: Int64]] = []
    func record(_ lower: [AccountSyncCategory: Int64]) { calls.append(lower) }
}
/// Takes the next journal read's snapshot, then holds it until released: a load whose read is older finishes
/// after one whose read is newer.
private actor StaleReadStorage: OfflineDocumentStorage {
    let inner = OfflineFixtureDocumentStorage()
    private var armed = false
    private(set) var holding = false
    private var waiting: CheckedContinuation<Void, Never>?
    func arm() { armed = true }
    func release() { holding = false; waiting?.resume(); waiting = nil }
    func read(scope: String, collection: String) async throws -> OfflineRecord {
        let record = await inner.read(scope: scope, collection: collection)
        if armed { armed = false; holding = true; await withCheckedContinuation { waiting = $0 } }
        return record
    }
    func replace(scope: String, collection: String, revision: Int64, data: Data, payloads: [String: Data], livePayloads: Set<String>) async throws -> Bool {
        try await inner.replace(scope: scope, collection: collection, revision: revision, data: data, payloads: payloads, livePayloads: livePayloads)
    }
    func payload(scope: String, collection: String, id: String, maximumBytes: Int64) async throws -> Data? {
        try await inner.payload(scope: scope, collection: collection, id: id, maximumBytes: maximumBytes)
    }
}
/// Committed clear states, as each change returned them, and snapshots read meanwhile (stress test).
private actor ClearStateLog {
    var committed: [AccountSyncClearState] = []
    var snapshots: [AccountSyncClearState] = []
    func commit(_ state: AccountSyncClearState) { committed.append(state) }
    func snapshot(_ state: AccountSyncClearState) { snapshots.append(state) }
}
/// Document storage that keeps every journal payload it accepted, in order, captured inside its own replace (the
/// storage's serialization): the independent record of what was committed (stress test).
private actor RecordingJournalStorage: OfflineDocumentStorage {
    let inner = OfflineFixtureDocumentStorage()
    private(set) var accepted: [Data] = []
    func read(scope: String, collection: String) async throws -> OfflineRecord { await inner.read(scope: scope, collection: collection) }
    func replace(scope: String, collection: String, revision: Int64, data: Data, payloads: [String: Data], livePayloads: Set<String>) async throws -> Bool {
        let replaced = try await inner.replace(scope: scope, collection: collection, revision: revision, data: data, payloads: payloads, livePayloads: livePayloads)
        if replaced, collection == "outbox" { accepted.append(data) }
        return replaced
    }
    func payload(scope: String, collection: String, id: String, maximumBytes: Int64) async throws -> Data? {
        try await inner.payload(scope: scope, collection: collection, id: id, maximumBytes: maximumBytes)
    }
}
/// The clear state of a stored journal, decoded from its JSON without the helper's own types or projection: the
/// stress test's oracle.
private func independentState(_ data: Data) throws -> AccountSyncClearState {
    let json = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
    let generations = categoryMap(json["generations"])
    var epochs = Dictionary(uniqueKeysWithValues: AccountSyncCategory.allCases.map { ($0, Int64(0)) })
    for (category, epoch) in categoryMap(json["epochs"]) { epochs[category] = epoch }
    let refusals = ((json["lowerRefusals"] as? [[String: Any]]) ?? []).compactMap { item -> AccountSyncLowerRefusal? in
        guard let category = AccountSyncCategory(rawValue: item["category"] as? String ?? ""), let generation = (item["generation"] as? NSNumber)?.int64Value,
              let expected = (item["expectedHeld"] as? NSNumber)?.int64Value, let epoch = (item["epoch"] as? NSNumber)?.int64Value else { return nil }
        return AccountSyncLowerRefusal(category: category, generation: generation, expectedHeld: expected, epoch: epoch)
    }.filter { generations[$0.category] == $0.expectedHeld && epochs[$0.category] == $0.epoch }
    return AccountSyncClearState(revision: (json["revision"] as? NSNumber)?.uint64Value ?? 0, generations: generations, epochs: epochs,
        pendingRefusals: AccountSyncCategory.allCases.compactMap { category in refusals.last { $0.category == category } })
}
private let zeroEpochs = Dictionary(uniqueKeysWithValues: AccountSyncCategory.allCases.map { ($0, Int64(0)) })
private func epochs(_ values: [AccountSyncCategory: Int64]) -> [AccountSyncCategory: Int64] { zeroEpochs.merging(values) { $1 } }
extension AccountSyncOutbox {
    /// Test shorthand: adopts a map as the answer to a request sent just now (its epochs read first).
    func adoptNow(_ generations: [AccountSyncCategory: Int64], refused: AccountSyncCategory? = nil) async throws -> AccountSyncClearAdoption {
        try await adoptClearGenerations(generations, refused: refused, epochs: try await clearEpochs())
    }
}
private func generationMap(_ value: Any?) -> [String: Int64] {
    ((value as? [String: Any]) ?? [:]).compactMapValues { ($0 as? NSNumber)?.int64Value }
}
private func categoryMap(_ value: Any?) -> [AccountSyncCategory: Int64] {
    Dictionary(uniqueKeysWithValues: generationMap(value).compactMap { key, value in AccountSyncCategory(rawValue: key).map { ($0, value) } })
}

extension AccountSyncOutboxFixtureTests {
    private func storageName(_ scope: OfflineScope) throws -> String {
        String(decoding: try JSONEncoder().encode([scope.server, scope.environment, scope.account]), as: UTF8.self)
    }
    private var historyTarget: AccountSyncTarget { AccountSyncTarget(kind: .history, id: "scene-a") }
    private var playlistTarget: AccountSyncTarget { AccountSyncTarget(kind: .playlist, id: "list-a") }
    private var visualTarget: AccountSyncTarget { AccountSyncTarget(kind: .setting, id: "visual") }

    // The shared fixture (api/fixtures/clear-generation-cases.json): mapping, header, adoption and effects.
    func testTheSharedClearGenerationFixture() async throws {
        let url = try XCTUnwrap(Bundle.module.url(forResource: "clear-generation-cases", withExtension: "json"))
        let fixture = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(contentsOf: url)) as? [String: Any])
        XCTAssertEqual(fixture["header"] as? String, AccountSyncClearGenerations.header)
        XCTAssertEqual((fixture["maximum"] as? NSNumber)?.int64Value, AccountSyncClearGenerations.maximum)
        XCTAssertEqual(fixture["categories"] as? [String], AccountSyncCategory.allCases.map(\.rawValue))
        for item in try XCTUnwrap(fixture["operations"] as? [[String: Any]]) {
            let category = AccountSyncCategory(operationId: try XCTUnwrap(item["operationId"] as? String), kind: item["kind"] as? String,
                action: item["action"] as? String, operation: item["operation"] as? String)
            XCTAssertEqual(category?.rawValue, item["category"] as? String, "\(item)")
        }
        for item in try XCTUnwrap(fixture["syncTargets"] as? [[String: Any]]) {
            let kind = try XCTUnwrap(AccountSyncTarget.Kind(rawValue: try XCTUnwrap(item["kind"] as? String)))
            let target = AccountSyncTarget(kind: kind, id: "x", entityKind: (item["entityKind"] as? String).flatMap(AccountSyncTarget.EntityKind.init(rawValue:)))
            XCTAssertEqual(AccountSyncCategory(target: target)?.rawValue, item["category"] as? String, "\(item)")
        }
        XCTAssertNil(AccountSyncCategory(target: AccountSyncTarget(kind: .entityFavorite, id: "x")))
        for item in try XCTUnwrap(fixture["clears"] as? [[String: Any]]) {
            XCTAssertNil(AccountSyncCategory(operationId: try XCTUnwrap(item["operationId"] as? String), kind: item["kind"] as? String,
                action: item["action"] as? String, operation: item["operation"] as? String), "A clear sends no generation: \(item)")
            XCTAssertTrue(Set(try XCTUnwrap(item["bumps"] as? [String])).isSubset(of: AccountSyncCategory.allCases.map(\.rawValue)))
        }
        for item in try XCTUnwrap(fixture["parse"] as? [[String: Any]]) {
            let name = try XCTUnwrap(item["name"] as? String)
            let parsed = AccountSyncClearGenerations.parse(try XCTUnwrap(item["header"] as? String))
            if item["valid"] as? Bool == true {
                XCTAssertEqual(parsed, categoryMap(item["generations"]), name)
            } else { XCTAssertNil(parsed, name) }
        }
        for item in try XCTUnwrap(fixture["serialize"] as? [[String: Any]]) {
            XCTAssertEqual(AccountSyncClearGenerations.serialize(categoryMap(item["generations"])), item["header"] as? String)
            XCTAssertEqual(AccountSyncClearGenerations.parse(try XCTUnwrap(item["header"] as? String)), categoryMap(item["generations"]))
        }
        let auth = try authority()
        for (index, item) in try XCTUnwrap(fixture["adopt"] as? [[String: Any]]).enumerated() {
            let name = try XCTUnwrap(item["name"] as? String)
            let held = categoryMap(item["held"]), learned = categoryMap(item["learned"])
            let refused = item["source"] as? String == "refusal" ? AccountSyncCategory(rawValue: try XCTUnwrap(item["category"] as? String)) : nil
            let changed = try XCTUnwrap(item["changed"] as? [String])
            let pure = AccountSyncClearGenerations.adopt(held: held, learned: learned, refused: refused)
            XCTAssertEqual(pure.generations, categoryMap(item["result"]), name); XCTAssertEqual(pure.changed.map(\.rawValue), changed, name)
            XCTAssertEqual(pure.lowerRefusals, categoryMap(item["lowerRefusals"]), name)
            // The journal adopts the same way, and drops exactly the changed categories' edits.
            let box = try AccountSyncOutbox(scope: OfflineScope(server: scope.server, environment: scope.environment, account: "adopt-\(index)"), storage: OfflineFixtureDocumentStorage())
            let learnedFirst = try await box.adoptNow(held); XCTAssertTrue(learnedFirst.isEmpty, name)
            if let generation = held[.history] {
                _ = try await box.enqueue(target: historyTarget, value: view(1, 10), observedRevision: revision("1"), clearGeneration: generation, authority: auth, now: 1000)
            }
            let adoption = try await box.adoptNow(learned, refused: refused)
            XCTAssertEqual(AccountSyncCategory.allCases.filter { adoption.changes[$0] != nil }.map(\.rawValue), changed, name)
            let current = try await box.clearGenerations()
            XCTAssertEqual(current, categoryMap(item["result"]), name)
            XCTAssertEqual(adoption.dropped.count, held[.history] != nil && changed.contains("history") ? 1 : 0, name)
            XCTAssertEqual(adoption.lowerRefusals, categoryMap(item["lowerRefusals"]), name)
            if let epochs = item["epochs"] { let held = try await box.clearEpochs(); XCTAssertEqual(held.filter { $0.value > 0 }, categoryMap(epochs), name) }
            // A lower refusal is applied only by a confirmed compare-and-set against the generation held.
            for (step, confirm) in ((item["confirm"] as? [[String: Any]]) ?? []).enumerated() {
                let label = "\(name): \(confirm["name"] as? String ?? "")", category = try XCTUnwrap(refused)
                let journal = try AccountSyncOutbox(scope: OfflineScope(server: scope.server, environment: scope.environment, account: "confirm-\(index)-\(step)"), storage: OfflineFixtureDocumentStorage())
                _ = try await journal.adoptNow(held)
                _ = try await journal.enqueue(target: historyTarget, value: view(1, 10), observedRevision: revision("1"), clearGeneration: try XCTUnwrap(held[.history]), authority: auth, now: 1000)
                let refusal = try await journal.adoptNow(learned, refused: refused)
                XCTAssertEqual(refusal.lowerRefusals, categoryMap(item["lowerRefusals"]), label); XCTAssertTrue(refusal.dropped.isEmpty, label)
                if let meanwhile = confirm["meanwhile"] { _ = try await journal.adoptNow(categoryMap(meanwhile)) }
                if let meanwhile = confirm["meanwhileRefused"] { _ = try await journal.adoptNow(categoryMap(meanwhile), refused: category) }
                if let status = confirm["settledMeanwhile"] { _ = try await journal.adoptNow(categoryMap(status)) }
                if confirm["forgetMeanwhile"] as? Bool == true {
                    _ = try await journal.forgetClearGeneration(category); _ = try await journal.adoptNow(categoryMap(confirm["relearn"]))
                }
                let expected = try XCTUnwrap((confirm["expectedHeld"] as? NSNumber)?.int64Value), generation = try XCTUnwrap((confirm["generation"] as? NSNumber)?.int64Value)
                let epoch = try XCTUnwrap((confirm["expectedEpoch"] as? NSNumber)?.int64Value)
                if confirm["invalid"] as? Bool == true {
                    do { _ = try await journal.adoptConfirmedLowerGeneration(category, generation, expectedHeld: expected, expectedEpoch: epoch); XCTFail("\(label): accepted") }
                    catch { XCTAssertEqual(error as? AccountSyncError, .invalid, label) }
                } else {
                    let lowered = try await journal.adoptConfirmedLowerGeneration(category, generation, expectedHeld: expected, expectedEpoch: epoch)
                    XCTAssertEqual(lowered, confirm["lowers"] as? Bool, label)
                }
                let result = try await journal.clearGenerations(); XCTAssertEqual(result, categoryMap(confirm["result"]), label)
                let epochs = try await journal.clearEpochs(); XCTAssertEqual(epochs.filter { $0.value > 0 }, categoryMap(confirm["epochs"]), label)
                // The edit made under the held generation is gone when the lowering or a newer clear dropped it.
                let rows = try await journal.pending(authority: auth, now: 1001)
                let gone = confirm["lowers"] as? Bool == true || confirm["meanwhile"] != nil || confirm["forgetMeanwhile"] != nil
                XCTAssertEqual(rows.count, gone ? 0 : 1, label)
                let pending = try await journal.pendingLowerRefusals()
                XCTAssertEqual(pending.map(\.generation), ((confirm["pending"] as? [NSNumber]) ?? []).map(\.int64Value), label)
            }
        }
        for (index, item) in try XCTUnwrap((fixture["effects"] as? [String: Any])?["cases"] as? [[String: Any]]).enumerated() {
            let changed = Set(try XCTUnwrap(item["changed"] as? [String]).compactMap(AccountSyncCategory.init(rawValue:)))
            let storage = ClearScriptStorage(), account = OfflineScope(server: scope.server, environment: scope.environment, account: "effects-\(index)")
            let box = try AccountSyncOutbox(scope: account, storage: storage)
            _ = try await box.adoptNow(Dictionary(uniqueKeysWithValues: AccountSyncCategory.allCases.map { ($0, Int64(0)) }))
            let targets = [AccountSyncTarget(kind: .resume, id: "scene-a", libraryId: "library-a"), favorite,
                AccountSyncTarget(kind: .entityFavorite, id: "performer-a", entityKind: .performers), AccountSyncTarget(kind: .entityFavorite, id: "studio-a", entityKind: .studios),
                AccountSyncTarget(kind: .entityFavorite, id: "tag-a", entityKind: .tags), playlistTarget, historyTarget, visualTarget]
            for target in targets {
                let read: [String: JSONValue] = ["server": .string(target.id)], one = revision("1")
                _ = try await box.refresh(target: target, transport: { _ in AccountSyncResult(clearGenerations: zeroMap, status: .read, revision: one, value: read) }, authority: { auth }, clock: { 1000 })
                _ = try await box.enqueue(target: target, value: target.kind == .history ? view(1, 10) : ["local": .bool(true)], clearGeneration: 0, authority: auth, now: 1001,
                    playbackSession: target.kind == .history ? "session-a" : nil)
            }
            // Entries in every state: pending, conflict, expired, sending (claimed, its request out) and blocked.
            let states = ["pending", "conflict", "expired", "sending", "blocked"], three = revision("3")
            try await rewriteJournal(storage, try storageName(account)) { document in
                var entries = document["entries"] as? [[String: Any]] ?? []
                for index in entries.indices {
                    let state = states[index % states.count]; entries[index]["state"] = state
                    switch state {
                    case "conflict": entries[index]["remoteRevision"] = three; entries[index]["remoteValue"] = ["server": "conflict"]
                    case "sending": entries[index]["leaseOwner"] = UUID().uuidString.lowercased(); entries[index]["leaseUntil"] = 1_000_000_000; entries[index]["attempts"] = 1
                    case "blocked": entries[index]["failure"] = "invalid"
                    default: break
                    }
                }
                document["entries"] = entries
            }
            let constructed = try await box.pending(authority: auth, now: 1001)
            XCTAssertEqual(Set(constructed.map(\.state.rawValue)), Set(states))
            let stateOf = Dictionary(uniqueKeysWithValues: constructed.map { ($0.id, $0.state) })
            let adoption = try await box.adoptNow(Dictionary(uniqueKeysWithValues: changed.map { ($0, Int64(1)) }))
            let drops = Set(try XCTUnwrap(item["dropsQueuedEditsOf"] as? [String]))
            XCTAssertEqual(Set(adoption.dropped.map(\.id)), Set(constructed.filter { drops.contains(AccountSyncCategory(target: $0.target)?.rawValue ?? "") }.map(\.id)), "\(item)")
            XCTAssertEqual(Set(adoption.dropped.compactMap { AccountSyncCategory(target: $0.target)?.rawValue }), drops, "\(item)")
            let rows = try await box.pending(authority: auth, now: 1002)
            XCTAssertEqual(Set(rows.compactMap { AccountSyncCategory(target: $0.target)?.rawValue }), Set(targets.compactMap { AccountSyncCategory(target: $0)?.rawValue }).subtracting(drops))
            for row in rows { XCTAssertEqual(row.state, stateOf[row.id], "Another category's entry changed state") }
            let copies = Set(try XCTUnwrap(item["dropsServerCopiesOf"] as? [String]))
            for target in targets {
                let state = try await box.snapshot(target: target, authority: auth, now: 1003)
                let category = try XCTUnwrap(AccountSyncCategory(target: target))
                XCTAssertEqual(state?.valueKnown, !copies.contains(category.rawValue), "\(category) \(item)")
                XCTAssertEqual(state?.value == nil, copies.contains(category.rawValue), "\(category) \(item)")
            }
            let journal = await storage.json(try storageName(account), "outbox")
            XCTAssertEqual((journal?["countedSessions"] as? [Any])?.count ?? 0, item["dropsCountedSessions"] as? Bool == true ? 0 : 1, "\(item)")
        }
        try await runForgetCases(try XCTUnwrap((fixture["forget"] as? [String: Any])?["cases"] as? [[String: Any]]), auth)
        try await runSettleCases(try XCTUnwrap((fixture["settle"] as? [String: Any])?["cases"] as? [[String: Any]]))
        for item in try XCTUnwrap(fixture["beforeWriting"] as? [[String: Any]]) {
            let held = categoryMap(item["held"]), category = try XCTUnwrap(AccountSyncCategory(rawValue: try XCTUnwrap(item["category"] as? String)))
            XCTAssertEqual(held[category] != nil, item["canWrite"] as? Bool)
            if let sends = (item["sends"] as? NSNumber)?.int64Value { XCTAssertEqual(held[category], sends) }
        }
    }

    /// The fixture's settle cases: a lower refusal pending, then a status read adopted with the epochs read
    /// before it was sent (before the refusal, or after it).
    private func runSettleCases(_ cases: [[String: Any]]) async throws {
        XCTAssertFalse(cases.isEmpty)
        for (index, item) in cases.enumerated() {
            let name = try XCTUnwrap(item["name"] as? String), refused = categoryMap(item["refused"])
            let box = try AccountSyncOutbox(scope: OfflineScope(server: scope.server, environment: scope.environment, account: "settle-\(index)"), storage: OfflineFixtureDocumentStorage())
            _ = try await box.adoptNow(categoryMap(item["held"]))
            let before = try await box.clearEpochs()
            let refusal = try await box.adoptNow(refused, refused: try XCTUnwrap(refused.keys.first)); XCTAssertEqual(refusal.lowerRefusals, refused, name)
            let after = try await box.clearEpochs()
            _ = try await box.adoptClearGenerations(categoryMap(item["status"]), epochs: item["statusSent"] as? String == "before" ? before : after)
            let held = try await box.clearGenerations(); XCTAssertEqual(held, categoryMap(item["result"]), name)
            let pending = try await box.pendingLowerRefusals()
            XCTAssertEqual(pending.map(\.generation), ((item["pending"] as? [NSNumber]) ?? []).map(\.int64Value), name)
        }
    }

    /// The fixture's forget cases, on a history target (the forgotten category) and a playlist edit (kept).
    private func runForgetCases(_ cases: [[String: Any]], _ auth: AccountSyncAuthority) async throws {
        XCTAssertFalse(cases.isEmpty)
        for (index, item) in cases.enumerated() {
            let name = try XCTUnwrap(item["name"] as? String), inFlight = item["inFlight"] as? String
            XCTAssertEqual(item["category"] as? String, AccountSyncCategory.history.rawValue, name)
            let held = categoryMap(item["held"]), heldMap = generationMap(item["held"]), answer = generationMap(item["answer"])
            let box = try AccountSyncOutbox(scope: OfflineScope(server: scope.server, environment: scope.environment, account: "forget-\(index)"), storage: OfflineFixtureDocumentStorage())
            _ = try await box.adoptNow(held)
            let one = revision("1"), two = revision("2"), before: [String: JSONValue] = ["server": .string("before")], after: [String: JSONValue] = ["server": .string("after")]
            _ = try await box.refresh(target: historyTarget, transport: { _ in AccountSyncResult(clearGenerations: heldMap, status: .read, revision: one, value: before) }, authority: { auth }, clock: { 1000 })
            let edit = try await box.enqueue(target: historyTarget, value: view(1, 10), clearGeneration: try XCTUnwrap(held[.history]), authority: auth, now: 1001, playbackSession: "session-a")
            let kept = try await box.enqueue(target: playlistTarget, value: ["name": .string("A")], observedRevision: one, clearGeneration: try XCTUnwrap(held[.playlists]), authority: auth, now: 1001)
            let wire = HeldSyncFixtureRequests(), history = historyTarget
            var sending: Task<Int, Error>?, reading: Task<AccountSyncSnapshot?, Error>?
            if inFlight == "send" { sending = Task { try await box.flush(transport: { _ in try await wire.send() }, authority: { auth }, clock: { 1002 }, maximum: 1) } }
            if inFlight == "read" { reading = Task { try await box.refresh(target: history, transport: { _ in try await wire.send() }, authority: { auth }, clock: { 1002 }) } }
            if sending != nil || reading != nil {
                for _ in 0..<300 { if await wire.count() >= 1 { break }; try await Task.sleep(for: .milliseconds(10)) }
                let out = await wire.count(); XCTAssertEqual(out, 1, name)
            }
            let dropped = try await box.forgetClearGeneration(.history)
            XCTAssertEqual(dropped.map(\.id), [edit], name)
            // Learned again (and edited) before the request made earlier answers.
            var survivor: String?
            if let relearn = item["relearn"] {
                let adoption = try await box.adoptNow(categoryMap(relearn)); XCTAssertTrue(adoption.isEmpty, name)
                survivor = try await box.enqueue(target: historyTarget, value: view(1, 15), clearGeneration: try XCTUnwrap(categoryMap(relearn)[.history]), authority: auth, now: 1002,
                    playbackSession: "session-a")
            }
            var answered: AccountSyncSnapshot?
            if let sending {
                await wire.finish(0, .success(AccountSyncResult(clearGenerations: answer, status: .applied, revision: two)))
                let applied = try await sending.value; XCTAssertEqual(applied, 0, "\(name): the send's answer was acknowledged")
            }
            if let reading {
                await wire.finish(0, .success(AccountSyncResult(clearGenerations: answer, status: .read, revision: two, value: after)))
                answered = try await reading.value; XCTAssertNil(answered?.value, name)
            }
            if inFlight == "readAfter" {
                answered = try await box.refresh(target: historyTarget, transport: { _ in AccountSyncResult(clearGenerations: answer, status: .read, revision: two, value: after) }, authority: { auth }, clock: { 1002 })
                XCTAssertEqual(answered?.value, after, name)
            } else {
                let state = try await box.snapshot(target: historyTarget, authority: auth, now: 1003)
                XCTAssertNil(state?.value, name); XCTAssertEqual(state?.valueKnown, false, name)
            }
            let afterForget = try await box.clearGenerations(); XCTAssertEqual(afterForget, categoryMap(item["afterForget"]), name)
            let counted = try await box.pending(authority: auth, now: 1003); XCTAssertEqual(Set(counted.map(\.id)), Set([kept] + (survivor.map { [$0] } ?? [])), name)
            let epochs = try await box.clearEpochs(); XCTAssertEqual(epochs.filter { $0.value > 0 }, categoryMap(item["epochs"]), name)
            for token in (item["refusedTokens"] as? [NSNumber]) ?? [] {
                do { _ = try await box.enqueue(target: historyTarget, value: view(1, 20), clearGeneration: token.int64Value, authority: auth, now: 1003); XCTFail("\(name): token \(token) was queued") }
                catch { XCTAssertEqual(error as? AccountSyncError, .cleared, name) }
            }
            let learned = categoryMap(item["learned"])
            if !learned.isEmpty { let adoption = try await box.adoptNow(learned); XCTAssertTrue(adoption.isEmpty, "\(name): a first learn dropped or changed something") }
            let result = try await box.clearGenerations(); XCTAssertEqual(result, categoryMap(item["result"]), name)
            let queued = try await box.enqueue(target: historyTarget, value: view(1, 20), clearGeneration: try XCTUnwrap((item["enqueueAt"] as? NSNumber)?.int64Value), authority: auth, now: 1004,
                playbackSession: "session-a")
            let rows = try await box.pending(authority: auth, now: 1005)
            XCTAssertEqual(Set(rows.map(\.id)), [kept, queued], name)
            XCTAssertEqual(rows.first { $0.id == queued }?.value?["plays"], .int(1), "\(name): the forgotten session still counted")
        }
    }

    // One journal write per operation: an adoption whose write fails changes nothing (no half-made state
    // remains for a later open to finish), and the retry makes it whole.
    func testAFailedAdoptionWriteChangesNothing() async throws {
        let auth = try authority(), storage = ClearScriptStorage(), name = try storageName(scope)
        let box = try AccountSyncOutbox(scope: scope, storage: storage)
        _ = try await box.adoptNow([.history: 2, .playlists: 4])
        let history = try await box.enqueue(target: historyTarget, value: view(1, 10), observedRevision: revision("1"), clearGeneration: 2, authority: auth, now: 1000, playbackSession: "session-a")
        let kept = try await box.enqueue(target: playlistTarget, value: ["name": .string("A")], observedRevision: revision("1"), clearGeneration: 4, authority: auth, now: 1000)
        await storage.failNextOutboxReplace()
        do { _ = try await box.adoptNow([.history: 3]); XCTFail("The failed adoption was written") } catch {}
        let restarted = try AccountSyncOutbox(scope: scope, storage: storage)
        var held = try await restarted.clearGenerations(); XCTAssertEqual(held, [.history: 2, .playlists: 4])
        var rows = try await restarted.pending(authority: auth, now: 1001); XCTAssertEqual(Set(rows.map(\.id)), [history, kept])
        let journal = await storage.json(name, "outbox"); XCTAssertEqual((journal?["countedSessions"] as? [Any])?.count, 1)
        let adoption = try await restarted.adoptNow([.history: 3]); XCTAssertEqual(adoption.dropped.map(\.id), [history])
        held = try await restarted.clearGenerations(); XCTAssertEqual(held, [.history: 3, .playlists: 4])
        rows = try await restarted.pending(authority: auth, now: 1002); XCTAssertEqual(rows.map(\.id), [kept])
        do { _ = try await restarted.enqueue(target: historyTarget, value: view(1, 20), clearGeneration: 2, authority: auth, now: 1003); XCTFail("An edit under the cleared generation was queued") }
        catch { XCTAssertEqual(error as? AccountSyncError, .cleared) }
        let again = try await restarted.enqueue(target: historyTarget, value: view(1, 20), clearGeneration: 3, authority: auth, now: 1003, playbackSession: "session-a")
        rows = try await restarted.pending(authority: auth, now: 1004)
        XCTAssertEqual(rows.first { $0.id == again }?.value?["plays"], .int(1), "The cleared session counts again")
        let sidecar = await storage.raw(name, "outbox-clear"); XCTAssertNil(sidecar, "A version 2 journal wrote a sidecar")
    }

    // Migration: a version 1 journal written before clear generations, with no sidecar: its entries carry
    // no generation, so the fold into version 2 drops them; observed revisions stay.
    func testAVersionOneJournalWithoutASidecarIsFoldedAndItsEntriesDropped() async throws {
        let auth = try weekAuthority(), storage = ClearScriptStorage(), name = try storageName(scope), week: Int64 = 7 * 86_400_000
        let stored = try await storage.replace(scope: name, collection: "outbox", revision: 0, data: Data(Self.legacyChainedJournal.utf8), payloads: [:], livePayloads: [])
        XCTAssertTrue(stored)
        let box = try AccountSyncOutbox(scope: scope, storage: storage)
        let rows = try await box.pending(authority: auth, now: week + 2000); XCTAssertTrue(rows.isEmpty)
        let journal = await storage.json(name, "outbox"); XCTAssertEqual(journal?["version"] as? Int, 3)
        let held = try await box.clearGenerations(); XCTAssertEqual(held, [:])
        let sidecar = await storage.raw(name, "outbox-clear"); XCTAssertNil(sidecar)
        // The observed revisions stay, so the next edit still knows what it was made against.
        let observed = try await box.snapshot(target: playlistTarget, authority: auth, now: week + 2001)
        XCTAssertEqual(observed?.revision, revision("2")); XCTAssertEqual(observed?.valueKnown, false)
        _ = try await box.enqueue(target: playlistTarget, value: ["name": .string("New")], clearGeneration: 0, authority: auth, now: week + 2002)
        let queued = try await box.pending(authority: auth, now: week + 2003); XCTAssertEqual(queued.count, 1)
    }

    // Enqueue: the token is checked inside the journal mutation, then the admission, immediately
    // before the append; a storage retry runs both again. The races are real: a second outbox on the
    // same storage (as another process would be) acts while this one is stopped.
    func testEnqueueChecksTheTokenAndTheAdmissionInsideTheMutation() async throws {
        let auth = try authority(), shared = OfflineFixtureDocumentStorage(), probe = AdmissionProbe(), paused = InterleavingStorage(shared)
        let box = try AccountSyncOutbox(scope: scope, storage: paused), other = try AccountSyncOutbox(scope: scope, storage: shared)
        let playlistLocal = playlistTarget, historyLocal = historyTarget, oneLocal = revision("1"), tenPlays = view(1, 10)
        // A category the journal does not hold adopts the token.
        let first = try await box.enqueue(target: historyTarget, value: view(1, 10), observedRevision: revision("1"), clearGeneration: 7, authority: auth, now: 1000,
            admission: { probe.admit($0) })
        let held = try await box.clearGenerations(); XCTAssertEqual(held[.history], 7)
        let asked = try XCTUnwrap(probe.requests.last)
        XCTAssertEqual(asked.phase, .enqueue); XCTAssertEqual(asked.category, .history); XCTAssertEqual(asked.clearGeneration, 7)
        XCTAssertEqual(asked.operationId, first); XCTAssertEqual(asked.target, historyTarget)
        // Any other token is refused, lower or higher.
        for token: Int64 in [6, 8] {
            do { _ = try await box.enqueue(target: historyTarget, value: view(1, 10), clearGeneration: token, authority: auth, now: 1001); XCTFail("Token \(token) was accepted") }
            catch { XCTAssertEqual(error as? AccountSyncError, .cleared) }
        }
        // A refusing admission queues nothing.
        probe.refuse(.enqueue, .history)
        do { _ = try await box.enqueue(target: historyTarget, value: view(1, 10), clearGeneration: 7, authority: auth, now: 1001, admission: { probe.admit($0) }); XCTFail("A refused edit was queued") }
        catch { XCTAssertEqual(error as? AccountSyncError, .refused) }
        let rows = try await box.pending(authority: auth, now: 1002); XCTAssertEqual(rows.map(\.id), [first]); XCTAssertEqual(rows.first?.value?["plays"], .int(1))
        probe.allow()
        // Another helper writes the journal between this enqueue's read and its write: the retry asks
        // the admission again.
        let before = probe.requests.count
        await paused.pause(beforeReplaceOf: "outbox")
        let racing = Task { try await box.enqueue(target: playlistLocal, value: ["name": .string("A")], observedRevision: oneLocal, clearGeneration: 0, authority: auth, now: 1003,
            admission: { probe.admit($0) }) }
        try await waitPaused(paused)
        _ = try await other.enqueue(target: visualTarget, value: ["value": .dictionary([:])], observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1003)
        await paused.resume()
        _ = try await racing.value
        XCTAssertEqual(probe.requests.count - before, 2)
        // Another helper adopts a clear between this enqueue's read and its write: the retry sees it.
        await paused.pause(beforeReplaceOf: "outbox")
        let raced = Task { try await box.enqueue(target: historyLocal, value: tenPlays, clearGeneration: 7, authority: auth, now: 1004, admission: { probe.admit($0) }) }
        try await waitPaused(paused)
        let history = try await other.adoptNow([.history: 8]); XCTAssertEqual(history.dropped.map(\.id), [first])
        await paused.resume()
        do { _ = try await raced.value; XCTFail("An edit raced past a clear") } catch { XCTAssertEqual(error as? AccountSyncError, .cleared) }
        let remaining = try await other.pending(authority: auth, now: 1006); XCTAssertEqual(Set(remaining.map(\.target.kind)), [.playlist, .setting])
    }

    // Claim: one journal write that skips claims the app refuses and records the category's generation. Another
    // helper adopts settings while this flush's claim is between its journal read and its write: the claim's
    // compare-and-set fails, and its retry sees the adoption (the settings edit is gone).
    func testTheClaimSkipsRefusedClaimsAndSeesAnAdoptionMadeMeanwhile() async throws {
        let auth = try authority(), shared = OfflineFixtureDocumentStorage(), probe = AdmissionProbe(), sent = SyncFixtureRequests(), two = revision("2")
        let paused = InterleavingStorage(shared)
        let box = try AccountSyncOutbox(scope: scope, storage: paused), other = try AccountSyncOutbox(scope: scope, storage: shared)
        _ = try await box.adoptNow([.settings: 1, .history: 2, .playlists: 4])
        let visual = try await box.enqueue(target: visualTarget, value: ["value": .dictionary([:])], observedRevision: revision("1"), clearGeneration: 1, authority: auth, now: 1000)
        let history = try await box.enqueue(target: historyTarget, value: view(1, 10), observedRevision: revision("1"), clearGeneration: 2, authority: auth, now: 1000)
        let playlist = try await box.enqueue(target: playlistTarget, value: ["name": .string("A")], observedRevision: revision("1"), clearGeneration: 4, authority: auth, now: 1000)
        probe.refuse(.claim, .history)
        await paused.pause(beforeReplaceOf: "outbox") // The claim's journal write.
        let flush = Task { try await box.flush(transport: { input in await sent.record(input); return AccountSyncResult(clearGenerations: [:], status: .applied, revision: two) },
            authority: { auth }, clock: { 1001 }, admission: { probe.admit($0) }) }
        try await waitPaused(paused)
        let adopted = try await other.adoptNow([.settings: 2]); XCTAssertEqual(adopted.changes, [.settings: 2]); XCTAssertEqual(adopted.dropped.map(\.id), [visual])
        await paused.resume()
        let applied = try await flush.value
        XCTAssertEqual(applied, 1)
        var requests = await sent.all()
        XCTAssertEqual(requests.map(\.operationId), [playlist]); XCTAssertEqual(requests.map(\.clearGeneration), [4])
        XCTAssertEqual(probe.requests.filter { $0.phase == .claim }.first { $0.category == .history }?.clearGeneration, 2)
        XCTAssertEqual(probe.requests.filter { $0.phase == .send }.map(\.operationId), [playlist])
        let rows = try await box.pending(authority: auth, now: 1002)
        XCTAssertEqual(rows.map(\.id), [history], "The settings adoption dropped \(visual); the refused claim stays")
        XCTAssertEqual(rows.first?.state, .pending); XCTAssertEqual(rows.first?.attempts, 0); XCTAssertEqual(rows.first?.nextAttemptAt, 1000)
        probe.allow()
        _ = try await box.flush(transport: { input in await sent.record(input); return AccountSyncResult(clearGenerations: [:], status: .applied, revision: two) },
            authority: { auth }, clock: { 1003 }, admission: { probe.admit($0) })
        requests = await sent.all()
        XCTAssertEqual(requests.map(\.operationId), [playlist, history]); XCTAssertEqual(requests.map(\.clearGeneration), [4, 2])
    }

    // The account refusal is kept in the journal: an adoption that drops the refused entry doesn't
    // lift it, nor does a restart; resume does.
    func testAnAccountRefusalSurvivesAnAdoptionThatDropsTheRefusedEntry() async throws {
        let auth = try authority(), storage = OfflineFixtureDocumentStorage(), sent = SyncFixtureRequests(), two = revision("2")
        let box = try AccountSyncOutbox(scope: scope, storage: storage)
        _ = try await box.enqueue(target: historyTarget, value: view(1, 10), observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1000)
        let playlist = try await box.enqueue(target: playlistTarget, value: ["name": .string("A")], observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1000)
        let transport: @Sendable (AccountSyncMutation) async throws -> AccountSyncResult = { input in
            if input.target.kind == .history { throw AccountSyncTransportError(.accountMismatch) }
            await sent.record(input); return AccountSyncResult(clearGenerations: [:], status: .applied, revision: two)
        }
        func flush(_ outbox: AccountSyncOutbox, _ now: Int64) async -> AccountSyncFailure? {
            do { _ = try await outbox.flush(transport: transport, authority: { auth }, clock: { now }); return nil } catch { return (error as? AccountSyncTransportError)?.code }
        }
        let refused = await flush(box, 1001); XCTAssertEqual(refused, .accountMismatch)
        let adoption = try await box.adoptNow([.history: 1]); XCTAssertEqual(adoption.dropped.map(\.target.kind), [.history])
        let rows = try await box.pending(authority: auth, now: 1002)
        XCTAssertEqual(rows.map(\.id), [playlist]); XCTAssertFalse(rows.contains { $0.failure == .accountMismatch })
        let suspended = await flush(box, 1003); XCTAssertEqual(suspended, .accountMismatch)
        let restarted = try AccountSyncOutbox(scope: scope, storage: storage)
        let stillSuspended = await flush(restarted, 1004); XCTAssertEqual(stillSuspended, .accountMismatch)
        var requests = await sent.all(); XCTAssertTrue(requests.isEmpty, "A suspended outbox sent")
        try await restarted.resume(authority: auth, now: 1005)
        let resumed = await flush(restarted, 1006); XCTAssertNil(resumed)
        requests = await sent.all(); XCTAssertEqual(requests.map(\.operationId), [playlist])
    }

    // A refusal that names the generation the journal holds changes nothing, but the refused write is
    // still dropped (unlinked: the edit queued behind it takes its expected revision).
    func testARefusalNamingTheHeldGenerationStillDropsTheRefusedWrite() async throws {
        let auth = try authority(), recorder = ClearedRecorder(), box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage())
        _ = try await box.adoptNow([.playlists: 4])
        let first = try await box.enqueue(target: playlistTarget, value: ["name": .string("A")], observedRevision: revision("1"), clearGeneration: 4, authority: auth, now: 1000)
        let second = try await box.enqueue(target: playlistTarget, value: ["name": .string("B")], clearGeneration: 4, authority: auth, now: 1000)
        let applied = try await box.flush(transport: { _ in throw AccountSyncTransportError(cleared: AccountSyncCleared(category: .playlists, generations: [.playlists: 4])) },
            authority: { auth }, clock: { 1001 }, maximum: 1, onCleared: { changes, dropped in await recorder.record(changes, dropped) })
        XCTAssertEqual(applied, 0)
        let calls = await recorder.calls
        XCTAssertEqual(calls.count, 1); XCTAssertEqual(calls.first?.changes, [:]); XCTAssertEqual(calls.first?.dropped.map(\.id), [first])
        let rows = try await box.pending(authority: auth, now: 1002)
        XCTAssertEqual(rows.map(\.id), [second]); XCTAssertNil(rows.first?.predecessor); XCTAssertEqual(rows.first?.expectedRevision, revision("1"))
        let held = try await box.clearGenerations(); XCTAssertEqual(held[.playlists], 4)
    }

    // Once a request of the mutation passed the gate, a later refusal (here a retry inside the app's
    // transport after a 401, while the app started clearing) is not withheld: the first request may have
    // been applied, so the operation keeps its attempt and waits out a backoff, as a network failure.
    func testARefusalAfterARequestPassedTheGateIsAnUncertainSend() async throws {
        let core = AccountSyncFixtureProtocol.core; core.reset(); defer { core.reset() }
        let server = OfflineScope(server: "https://account.sync.invalid", environment: "production", account: "actor")
        let configuration = URLSessionConfiguration.ephemeral; configuration.protocolClasses = [AccountSyncFixtureProtocol.self]
        let transport = AccountSyncHTTPTransport(scope: server, apiConfiguration: VelvetServerSDKAPIConfiguration(basePath: server.server), configuration: configuration)
        let auth = try authority(), probe = AdmissionProbe(), box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage())
        let first = try await box.enqueue(target: favorite, value: ["favorite": .bool(true)], observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1000)
        core.unauthorize(1)
        let retryCode = SyncFixtureCodes()
        let applied = try await box.flush(transport: { input in
            do { return try await transport.apply(input) }
            catch let error as AccountSyncTransportError where error.code == .authentication {
                probe.refuse(.send, .sceneFavorites)
                do { return try await transport.apply(input) }
                catch let retry as AccountSyncTransportError { await retryCode.record(retry.code); throw retry }
            }
        }, authority: { auth }, clock: { 1001 }, admission: { probe.admit($0) })
        XCTAssertEqual(applied, 0); XCTAssertEqual(core.take().count, 1)
        // The transport itself reports the refused retry as an uncertain send, not `withheld`.
        let codes = await retryCode.all(); XCTAssertEqual(codes, [.network])
        let row = try await box.pending(authority: auth, now: 1002).first
        XCTAssertEqual(row?.id, first); XCTAssertEqual(row?.state, .pending); XCTAssertEqual(row?.attempts, 1)
        XCTAssertEqual(row?.failure, .network); XCTAssertGreaterThan(row?.nextAttemptAt ?? 0, 1001)
    }

    // The send gate runs after authorization resolves, immediately before the request starts. A
    // refusal is withheld: no request, the operation back in the queue unsent with no backoff.
    func testTheSendGateRunsAfterAuthorizationAndWithholdsWithoutARequest() async throws {
        let core = AccountSyncFixtureProtocol.core; core.reset(); defer { core.reset() }
        let server = OfflineScope(server: "https://account.sync.invalid", environment: "production", account: "actor")
        let configuration = URLSessionConfiguration.ephemeral; configuration.protocolClasses = [AccountSyncFixtureProtocol.self]
        let hold = AuthorizationHold(), probe = AdmissionProbe(), auth = try authority(), storage = OfflineFixtureDocumentStorage()
        let transport = AccountSyncHTTPTransport(scope: server, apiConfiguration: VelvetServerSDKAPIConfiguration(basePath: server.server), configuration: configuration,
            authorize: { request in await hold.wait(); return request })
        let box = try AccountSyncOutbox(scope: scope, storage: storage)
        let first = try await box.enqueue(target: favorite, value: ["favorite": .bool(true)], observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1000)
        func waitForAuthorization(_ count: Int) async throws {
            for _ in 0..<300 { if await hold.entered >= count { return }; try await Task.sleep(for: .milliseconds(10)) }
            XCTFail("Authorization was never asked")
        }
        // The app refuses the send while authorization is held.
        var flush = Task { try await box.flush(transport: { try await transport.apply($0) }, authority: { auth }, clock: { 1001 }, admission: { probe.admit($0) }) }
        try await waitForAuthorization(1)
        probe.refuse(.send, .sceneFavorites)
        await hold.release()
        var applied = try await flush.value
        XCTAssertEqual(applied, 0); XCTAssertTrue(core.take().isEmpty, "A withheld mutation reached Core")
        var rows = try await box.pending(authority: auth, now: 1002)
        XCTAssertEqual(rows.map(\.id), [first]); XCTAssertEqual(rows.first?.state, .pending); XCTAssertEqual(rows.first?.attempts, 0)
        XCTAssertEqual(rows.first?.nextAttemptAt, 1000); XCTAssertNil(rows.first?.failure)
        // Admitted again, it is sent at once (no backoff), with its generation.
        probe.allow()
        applied = try await box.flush(transport: { try await transport.apply($0) }, authority: { auth }, clock: { 1002 }, admission: { probe.admit($0) })
        XCTAssertEqual(applied, 1)
        let bodies = core.take(); XCTAssertEqual(bodies.count, 1); XCTAssertEqual((bodies.first?["clearGeneration"] as? NSNumber)?.int64Value, 0)
        // A clear adopted while authorization is held changes the generation: nothing is sent and
        // the edit is gone.
        let second = try await box.enqueue(target: favorite, value: ["favorite": .bool(false)], clearGeneration: 0, authority: auth, now: 1003)
        await hold.arm()
        flush = Task { try await box.flush(transport: { try await transport.apply($0) }, authority: { auth }, clock: { 1004 }) }
        try await waitForAuthorization(3)
        let adoption = try await box.adoptNow([.sceneFavorites: 1])
        XCTAssertEqual(adoption.changes, [.sceneFavorites: 1]); XCTAssertEqual(adoption.dropped.map(\.id), [second])
        await hold.release()
        applied = try await flush.value
        XCTAssertEqual(applied, 0); XCTAssertTrue(core.take().isEmpty, "A mutation of a cleared generation reached Core")
        rows = try await box.pending(authority: auth, now: 1005); XCTAssertTrue(rows.isEmpty)
        // Another helper on the same storage (a second outbox, as another process would be) adopts a
        // clear while authorization is held. This outbox's own view never saw it; the gate reads the
        // shared sidecar, so nothing is sent.
        let otherHelper = try AccountSyncOutbox(scope: scope, storage: storage)
        let third = try await box.enqueue(target: favorite, value: ["favorite": .bool(true)], clearGeneration: 1, authority: auth, now: 1005)
        await hold.arm()
        flush = Task { try await box.flush(transport: { try await transport.apply($0) }, authority: { auth }, clock: { 1005 }) }
        try await waitForAuthorization(4)
        let elsewhere = try await otherHelper.adoptNow([.sceneFavorites: 2]); XCTAssertEqual(elsewhere.dropped.map(\.id), [third])
        await hold.release()
        applied = try await flush.value
        XCTAssertEqual(applied, 0); XCTAssertTrue(core.take().isEmpty, "A mutation cleared by another helper reached Core")
        rows = try await box.pending(authority: auth, now: 1005); XCTAssertTrue(rows.isEmpty)
        // The flush checks the gate itself before calling a transport, which then never runs.
        _ = try await box.enqueue(target: favorite, value: ["favorite": .bool(true)], clearGeneration: 2, authority: auth, now: 1006)
        probe.refuse(.send, .sceneFavorites)
        applied = try await box.flush(transport: { _ in XCTFail("A refused send reached the transport"); throw AccountSyncTransportError(.invalid) },
            authority: { auth }, clock: { 1007 }, admission: { probe.admit($0) })
        XCTAssertEqual(applied, 0)
        rows = try await box.pending(authority: auth, now: 1008); XCTAssertEqual(rows.first?.attempts, 0); XCTAssertEqual(rows.first?.nextAttemptAt, 1006)
    }

    // A 409 user_data_erased names the refused category and the account's generations: greater values
    // are adopted (and categories not held yet learned), a lower value of the refused category is only
    // reported, and only the refused writes and the changed categories' edits go.
    func testAUserDataErasedRefusalAdoptsGreaterGenerationsAndReportsALowerOne() async throws {
        let core = AccountSyncFixtureProtocol.core; core.reset(); defer { core.reset() }
        let server = OfflineScope(server: "https://account.sync.invalid", environment: "production", account: "actor")
        let configuration = URLSessionConfiguration.ephemeral; configuration.protocolClasses = [AccountSyncFixtureProtocol.self]
        let transport = AccountSyncHTTPTransport(scope: server, apiConfiguration: VelvetServerSDKAPIConfiguration(basePath: server.server), configuration: configuration)
        let refusal = #"{"category":"history","clearGenerations":{"resume":0,"scene_favorites":0,"entity_favorites.performers":0,"entity_favorites.studios":0,"entity_favorites.tags":0,"playlists":0,"history":0,"settings":7,"recommendation_feedback":0,"release_following":0,"future":3}}"#
        core.erase(kinds: ["history"], details: refusal)
        do {
            _ = try await transport.apply(AccountSyncMutation(target: historyTarget, clearGeneration: 5, operationId: UUID().uuidString.lowercased(), expectedRevision: revision("1"), value: view(1, 1)))
            XCTFail("The refusal was applied")
        } catch {
            let failure = try XCTUnwrap(error as? AccountSyncTransportError)
            XCTAssertEqual(failure.code, .cleared); XCTAssertEqual(failure.cleared?.category, .history)
            XCTAssertEqual(failure.cleared?.generations[.history], 0); XCTAssertEqual(failure.cleared?.generations[.settings], 7); XCTAssertEqual(failure.cleared?.generations.count, 10)
        }
        for malformed in [#"{"category":"playback","clearGenerations":{"history":0}}"#, #"{"category":"history"}"#, #"{"category":"history","clearGenerations":{"history":-1}}"#] {
            core.erase(kinds: ["history"], details: malformed)
            do { _ = try await transport.apply(AccountSyncMutation(target: historyTarget, clearGeneration: 5, operationId: UUID().uuidString.lowercased(), expectedRevision: revision("1"), value: nil)); XCTFail(malformed) }
            catch { XCTAssertEqual((error as? AccountSyncTransportError)?.code, .invalid, malformed) }
        }
        _ = core.take()

        let auth = try authority(), recorder = ClearedRecorder(), lower = LowerRefusalRecorder()
        let box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage())
        _ = try await box.adoptNow([.history: 5, .resume: 3, .playlists: 0])
        let resume = AccountSyncTarget(kind: .resume, id: "scene-a", libraryId: "library-a"), otherHistory = AccountSyncTarget(kind: .history, id: "scene-b")
        let refused = try await box.enqueue(target: historyTarget, value: view(1, 10), observedRevision: revision("1"), clearGeneration: 5, authority: auth, now: 1000)
        let queued = try await box.enqueue(target: otherHistory, value: view(1, 10), observedRevision: revision("1"), clearGeneration: 5, authority: auth, now: 1000)
        _ = try await box.enqueue(target: resume, value: position(10), observedRevision: revision("1"), clearGeneration: 3, authority: auth, now: 1000)
        _ = try await box.enqueue(target: playlistTarget, value: ["name": .string("A")], observedRevision: revision("1"), clearGeneration: 0, authority: auth, now: 1000)
        core.erase(kinds: ["history"], details: refusal)
        let applied = try await box.flush(transport: { try await transport.apply($0) }, authority: { auth }, clock: { 1001 },
            onLowerRefusal: { await lower.record($0) }, onCleared: { changes, dropped in await recorder.record(changes, dropped) })
        XCTAssertEqual(applied, 2)
        let bodies = core.take()
        // Each history write was sent under the generation still held, and refused.
        XCTAssertEqual(bodies.compactMap { ($0["target"] as? [String: Any])?["kind"] as? String }, ["history", "history", "resume", "playlist"])
        XCTAssertEqual(bodies.compactMap { ($0["clearGeneration"] as? NSNumber)?.int64Value }, [5, 5, 3, 0])
        let calls = await recorder.calls
        XCTAssertEqual(calls.map { $0.changes }, [[:], [:]]); XCTAssertEqual(calls.flatMap { $0.dropped.map(\.id) }, [refused, queued])
        let reported = await lower.calls; XCTAssertEqual(reported, [[.history: 0], [.history: 0]])
        var held = try await box.clearGenerations()
        XCTAssertEqual(held[.history], 5, "A refusal lowered the journal by itself")
        XCTAssertEqual(held[.resume], 3, "Another category is adopted only when greater")
        XCTAssertEqual(held[.settings], 7)
        let rows = try await box.pending(authority: auth, now: 1002); XCTAssertTrue(rows.isEmpty)
        // Confirmed by a status read, the app lowers it.
        let lowered = try await box.adoptConfirmedLowerGeneration(.history, 0, expectedHeld: 5, expectedEpoch: 2); XCTAssertTrue(lowered)
        held = try await box.clearGenerations(); XCTAssertEqual(held[.history], 0)
    }

    // Item 1 (journal forget): a read in flight when the app adopts a newer generation of its
    // category keeps nothing, even when its answer names that generation: it may predate the clear.
    func testAReadInFlightAcrossAnAdoptionOfItsCategoryKeepsNothing() async throws {
        let auth = try authority(), wire = HeldSyncFixtureRequests(), box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage())
        let one = revision("1"), two = revision("2"), saved: [String: JSONValue] = ["name": .string("Saved")], stale: [String: JSONValue] = ["name": .string("Before the clear")]
        _ = try await box.adoptNow([.playlists: 2])
        _ = try await box.refresh(target: playlistTarget, transport: { _ in AccountSyncResult(clearGenerations: ["playlists": 2], status: .read, revision: one, value: saved) }, authority: { auth }, clock: { 1000 })
        let playlist = playlistTarget
        let read = Task { try await box.refresh(target: playlist, transport: { _ in try await wire.send() }, authority: { auth }, clock: { 1001 }) }
        for _ in 0..<300 { if await wire.count() >= 1 { break }; try await Task.sleep(for: .milliseconds(10)) }
        let adoption = try await box.adoptNow([.playlists: 3]); XCTAssertEqual(adoption.changes, [.playlists: 3])
        await wire.finish(0, .success(AccountSyncResult(clearGenerations: ["playlists": 3], status: .read, revision: two, value: stale)))
        let late = try await read.value
        XCTAssertNil(late?.value, "A read from before the adoption entered the journal"); XCTAssertEqual(late?.valueKnown, false)
        let state = try await box.snapshot(target: playlistTarget, authority: auth, now: 1002)
        XCTAssertNil(state?.value); XCTAssertEqual(state?.revision, one)
        // A read made after the adoption keeps its value.
        let fresh = try await box.refresh(target: playlistTarget, transport: { _ in AccountSyncResult(clearGenerations: ["playlists": 3], status: .read, revision: two, value: saved) }, authority: { auth }, clock: { 1003 })
        XCTAssertEqual(fresh?.value, saved); XCTAssertEqual(fresh?.valueKnown, true)
    }

    // Item 3: a delayed refusal naming a lower generation never lowers the journal; it is reported, its
    // write is dropped, and a read of the category in flight across it keeps nothing.
    func testADelayedLowerRefusalNeverLowersTheJournalAndFencesAReadInFlight() async throws {
        let auth = try authority(), wire = HeldSyncFixtureRequests(), recorder = ClearedRecorder(), lower = LowerRefusalRecorder()
        let box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage())
        let one = revision("1"), two = revision("2"), saved: [String: JSONValue] = ["server": .string("saved")], stale: [String: JSONValue] = ["server": .string("stale")]
        _ = try await box.adoptNow([.history: 5, .playlists: 1])
        // The read is of another history target: a claim fences reads of its own target anyway.
        let other = AccountSyncTarget(kind: .history, id: "scene-b")
        _ = try await box.refresh(target: other, transport: { _ in AccountSyncResult(clearGenerations: ["history": 5, "playlists": 1], status: .read, revision: one, value: saved) },
            authority: { auth }, clock: { 1000 })
        let refused = try await box.enqueue(target: historyTarget, value: view(1, 10), observedRevision: one, clearGeneration: 5, authority: auth, now: 1001)
        _ = try await box.enqueue(target: playlistTarget, value: ["name": .string("A")], observedRevision: one, clearGeneration: 1, authority: auth, now: 1001)
        let read = Task { try await box.refresh(target: other, transport: { _ in try await wire.send() }, authority: { auth }, clock: { 1001 }) }
        for _ in 0..<300 { if await wire.count() >= 1 { break }; try await Task.sleep(for: .milliseconds(10)) }
        let applied = try await box.flush(transport: { input in
            if input.target.kind == .history { throw AccountSyncTransportError(cleared: AccountSyncCleared(category: .history, generations: [.history: 2, .playlists: 1])) }
            return AccountSyncResult(clearGenerations: ["history": 2, "playlists": 1], status: .applied, revision: two)
        }, authority: { auth }, clock: { 1002 }, onLowerRefusal: { await lower.record($0) }, onCleared: { changes, dropped in await recorder.record(changes, dropped) })
        XCTAssertEqual(applied, 1)
        let calls = await recorder.calls; XCTAssertEqual(calls.map { $0.changes }, [[:]]); XCTAssertEqual(calls.first?.dropped.map(\.id), [refused])
        let reported = await lower.calls; XCTAssertEqual(reported, [[.history: 2]])
        let held = try await box.clearGenerations(); XCTAssertEqual(held, [.history: 5, .playlists: 1], "A refusal lowered the journal")
        // The read answers under the generation the journal still holds: it is not accepted.
        await wire.finish(0, .success(AccountSyncResult(clearGenerations: ["history": 5, "playlists": 1], status: .read, revision: two, value: stale)))
        let late = try await read.value
        XCTAssertNil(late?.value, "A read across a refusal was accepted, or a server value survived it"); XCTAssertEqual(late?.revision, one)
        let pending = try await box.pendingLowerRefusals()
        XCTAssertEqual(pending, [AccountSyncLowerRefusal(category: .history, generation: 2, expectedHeld: 5, epoch: 1)])
        // The app's own adoption of the refusal reports it the same way.
        let direct = try await box.adoptNow([.history: 2], refused: .history)
        XCTAssertEqual(direct.lowerRefusals, [.history: 2]); XCTAssertTrue(direct.changes.isEmpty); XCTAssertFalse(direct.isEmpty)
        let still = try await box.clearGenerations(); XCTAssertEqual(still[.history], 5)
    }

    // Item 3: the confirmed lower value is a compare-and-set against the generation held when the refusal
    // came. It lowers and drops the category as an adoption does; when a newer clear was learned
    // meanwhile it fails and changes nothing.
    func testAConfirmedLowerGenerationIsACompareAndSet() async throws {
        let auth = try authority(), box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage())
        let one = revision("1"), saved: [String: JSONValue] = ["server": .string("saved")]
        _ = try await box.adoptNow([.history: 5, .playlists: 1])
        _ = try await box.refresh(target: historyTarget, transport: { _ in AccountSyncResult(clearGenerations: ["history": 5, "playlists": 1], status: .read, revision: one, value: saved) },
            authority: { auth }, clock: { 1000 })
        _ = try await box.enqueue(target: historyTarget, value: view(1, 10), clearGeneration: 5, authority: auth, now: 1001, playbackSession: "session-a")
        let kept = try await box.enqueue(target: playlistTarget, value: ["name": .string("A")], observedRevision: one, clearGeneration: 1, authority: auth, now: 1001)
        for (generation, expected) in [(Int64(5), Int64(5)), (6, 5)] {
            do { _ = try await box.adoptConfirmedLowerGeneration(.history, generation, expectedHeld: expected, expectedEpoch: 0); XCTFail("A value not lower than expectedHeld was taken") }
            catch { XCTAssertEqual(error as? AccountSyncError, .invalid) }
        }
        // The refusal being confirmed (round 6: a confirmation needs it still pending).
        let reported = try await box.adoptNow([.history: 2], refused: .history); XCTAssertEqual(reported.lowerRefusals, [.history: 2])
        // A stale expectation (the journal holds another value) changes nothing.
        let stale = try await box.adoptConfirmedLowerGeneration(.history, 2, expectedHeld: 4, expectedEpoch: 1); XCTAssertFalse(stale)
        var rows = try await box.pending(authority: auth, now: 1002); XCTAssertEqual(rows.count, 2)
        let lowered = try await box.adoptConfirmedLowerGeneration(.history, 2, expectedHeld: 5, expectedEpoch: 1); XCTAssertTrue(lowered)
        var held = try await box.clearGenerations(); XCTAssertEqual(held, [.history: 2, .playlists: 1])
        rows = try await box.pending(authority: auth, now: 1003); XCTAssertEqual(rows.map(\.id), [kept])
        let state = try await box.snapshot(target: historyTarget, authority: auth, now: 1003); XCTAssertNil(state?.value); XCTAssertEqual(state?.valueKnown, false)
        do { _ = try await box.enqueue(target: historyTarget, value: view(1, 10), clearGeneration: 5, authority: auth, now: 1004); XCTFail("An edit under the old generation was queued") }
        catch { XCTAssertEqual(error as? AccountSyncError, .cleared) }
        let again = try await box.enqueue(target: historyTarget, value: view(1, 10), clearGeneration: 2, authority: auth, now: 1004, playbackSession: "session-a")
        rows = try await box.pending(authority: auth, now: 1005)
        XCTAssertEqual(rows.first { $0.id == again }?.value?["plays"], .int(1), "The lowering kept the counted session")
        // A newer clear learned between the refusal and its confirmation makes the confirmation stale.
        let refusal = try await box.adoptNow([.history: 0], refused: .history); XCTAssertEqual(refusal.lowerRefusals, [.history: 0])
        let newer = try await box.adoptNow([.history: 9]); XCTAssertEqual(newer.changes, [.history: 9])
        let late = try await box.adoptConfirmedLowerGeneration(.history, 0, expectedHeld: 2, expectedEpoch: 3); XCTAssertFalse(late)
        held = try await box.clearGenerations(); XCTAssertEqual(held[.history], 9)
        // A forgotten category holds nothing to compare: the confirmation fails.
        _ = try await box.forgetClearGeneration(.history)
        let unknown = try await box.adoptConfirmedLowerGeneration(.history, 0, expectedHeld: 9, expectedEpoch: 4); XCTAssertFalse(unknown)
        held = try await box.clearGenerations(); XCTAssertNil(held[.history])
    }

    // Refresh adopts greater generations from AccountSyncResult.clearGenerations, and a read that
    // started before a clear cannot bring back what the clear erased.
    func testRefreshAdoptsGreaterGenerationsAndFencesAReadFromBeforeAClear() async throws {
        let auth = try authority(), recorder = ClearedRecorder(), wire = HeldSyncFixtureRequests()
        let box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage())
        let one = revision("1"), two = revision("2"), saved: [String: JSONValue] = ["name": .string("Saved")], fresh: [String: JSONValue] = ["name": .string("Fresh")]
        _ = try await box.adoptNow([.history: 1, .playlists: 2])
        let history = try await box.enqueue(target: historyTarget, value: view(1, 10), observedRevision: one, clearGeneration: 1, authority: auth, now: 1000)
        let read = try await box.refresh(target: playlistTarget, transport: { _ in AccountSyncResult(clearGenerations: ["history": 3, "playlists": 2, "resume": 0], status: .read, revision: one, value: saved) },
            authority: { auth }, clock: { 1001 }, onCleared: { changes, dropped in await recorder.record(changes, dropped) })
        XCTAssertEqual(read?.value, saved)
        var calls = await recorder.calls
        XCTAssertEqual(calls.count, 1); XCTAssertEqual(calls.first?.changes, [.history: 3]); XCTAssertEqual(calls.first?.dropped.map(\.id), [history])
        var held = try await box.clearGenerations(); XCTAssertEqual(held, [.history: 3, .playlists: 2, .resume: 0])
        // A lower value is not adopted.
        _ = try await box.refresh(target: playlistTarget, transport: { _ in AccountSyncResult(clearGenerations: ["history": 2, "playlists": 2], status: .read, revision: one, value: saved) },
            authority: { auth }, clock: { 1002 }, onCleared: { changes, dropped in await recorder.record(changes, dropped) })
        held = try await box.clearGenerations(); XCTAssertEqual(held[.history], 3)
        calls = await recorder.calls; XCTAssertEqual(calls.count, 1)
        // A read in flight across a clear of its category keeps nothing.
        let playlist = playlistTarget
        let stale = Task { try await box.refresh(target: playlist, transport: { _ in try await wire.send() }, authority: { auth }, clock: { 1003 }) }
        for _ in 0..<300 { if await wire.count() >= 1 { break }; try await Task.sleep(for: .milliseconds(10)) }
        let cleared = try await box.adoptNow([.playlists: 3]); XCTAssertEqual(cleared.changes, [.playlists: 3])
        let erased = try await box.snapshot(target: playlistTarget, authority: auth, now: 1004)
        XCTAssertNil(erased?.value); XCTAssertEqual(erased?.valueKnown, false)
        await wire.finish(0, .success(AccountSyncResult(clearGenerations: ["playlists": 2], status: .read, revision: one, value: saved)))
        let late = try await stale.value
        XCTAssertNil(late?.value, "A read from before the clear brought its value back"); XCTAssertEqual(late?.valueKnown, false)
        // An answer that does not name the target's category keeps no value (it still teaches the rest).
        let partial = try await box.refresh(target: playlistTarget, transport: { _ in AccountSyncResult(clearGenerations: ["settings": 5], status: .read, revision: two, value: fresh) },
            authority: { auth }, clock: { 1004 })
        XCTAssertNil(partial?.value); XCTAssertEqual(partial?.valueKnown, false)
        held = try await box.clearGenerations(); XCTAssertEqual(held[.settings], 5)
        // A read under a greater generation adopts it and keeps its value.
        let newer = try await box.refresh(target: playlistTarget, transport: { _ in AccountSyncResult(clearGenerations: ["playlists": 4], status: .read, revision: two, value: fresh) },
            authority: { auth }, clock: { 1005 })
        XCTAssertEqual(newer?.value, fresh); XCTAssertEqual(newer?.valueKnown, true)
        held = try await box.clearGenerations(); XCTAssertEqual(held[.playlists], 4)
    }

    // The round-3 interleaving, on one document: the sender's applied answer has read the journal and stops
    // before its write; another helper records a lower refusal (one write). The sender's compare-and-set fails,
    // its retry reads the moved epoch and commits nothing: no acknowledgment, the operation pending under its
    // identity with its attempt kept, no receipt revision, also after a restart.
    func testAnAppliedAnswerRacingALowerRefusalFromAnotherHelperIsNotCommitted() async throws {
        let auth = try authority(), one = revision("1"), three = revision("3"), shared = OfflineFixtureDocumentStorage()
        let senderStorage = InterleavingStorage(shared), acknowledgements = CallCounter()
        let sender = try AccountSyncOutbox(scope: scope, storage: senderStorage), refuser = try AccountSyncOutbox(scope: scope, storage: shared)
        _ = try await sender.adoptNow([.history: 5])
        let edit = try await sender.enqueue(target: historyTarget, value: view(1, 10), observedRevision: one, clearGeneration: 5, authority: auth, now: 1000)
        let sending = Task { try await sender.flush(transport: { _ in
            await senderStorage.pause(beforeReplaceOf: "outbox") // The answer's journal write.
            return AccountSyncResult(clearGenerations: ["history": 5], status: .applied, revision: three)
        }, authority: { auth }, clock: { 1001 }, maximum: 1, onAcknowledged: { _ in await acknowledgements.add() }) }
        try await waitPaused(senderStorage)
        let refusal = try await refuser.adoptNow([.history: 2], refused: .history); XCTAssertEqual(refusal.lowerRefusals, [.history: 2])
        await senderStorage.resume()
        let applied = try await sending.value; XCTAssertEqual(applied, 0)
        let acknowledged = await acknowledgements.value; XCTAssertEqual(acknowledged, 0, "acknowledged")
        for box in [sender, try AccountSyncOutbox(scope: scope, storage: shared)] {
            let rows = try await box.pending(authority: auth, now: 1002)
            XCTAssertEqual(rows.map(\.id), [edit]); XCTAssertEqual(rows.first?.state, .pending)
            XCTAssertEqual(rows.first?.attempts, 1); XCTAssertNil(rows.first?.failure)
            let state = try await box.snapshot(target: historyTarget, authority: auth, now: 1002)
            XCTAssertEqual(state?.revision, one, "The receipt's revision was kept"); XCTAssertEqual(state?.hasPendingIntent, true)
        }
    }

    // The round-4 interleaving (a claim made while a forget was under way): the forget has read the journal
    // and stops before its write; this flush claims a playlist edit (its claim changes the journal, so the
    // forget's compare-and-set fails and its retry lands after the claim). After the claim, before the send, the
    // forget lands and the category is learned again at the same value: the gate's fresh read finds the
    // operation gone and the epoch moved. Nothing is sent.
    func testAClaimMadeWhileAForgetIsUnderWayIsNotSent() async throws {
        let auth = try authority(), shared = OfflineFixtureDocumentStorage(), paused = InterleavingStorage(shared), sent = SyncFixtureRequests(), calls = CallCounter()
        let box = try AccountSyncOutbox(scope: scope, storage: shared), forgetter = try AccountSyncOutbox(scope: scope, storage: paused)
        let relearner = try AccountSyncOutbox(scope: scope, storage: shared), two = revision("2")
        _ = try await box.adoptNow([.playlists: 5])
        let edit = try await box.enqueue(target: playlistTarget, value: ["name": .string("A")], observedRevision: revision("1"), clearGeneration: 5, authority: auth, now: 1000)
        await paused.pause(beforeReplaceOf: "outbox")
        let forgetting = Task { try await forgetter.forgetClearGeneration(.playlists) }
        try await waitPaused(paused)
        let applied = try await box.flush(transport: { input in await sent.record(input); return AccountSyncResult(clearGenerations: [:], status: .applied, revision: two) },
            authority: {
                await calls.add()
                if await calls.value == 2 { // After the claim, before the send.
                    await paused.resume()
                    let dropped = try? await forgetting.value; XCTAssertEqual(dropped?.map(\.id), [edit])
                    _ = try? await relearner.adoptNow([.playlists: 5])
                }
                return auth
            }, clock: { 1001 })
        XCTAssertEqual(applied, 0)
        let requests = await sent.all(); XCTAssertTrue(requests.isEmpty, "An operation removed by the forget was sent")
        let epochs = try await box.clearEpochs(); XCTAssertEqual(epochs[.playlists], 1)
        let held = try await box.clearGenerations(); XCTAssertEqual(held[.playlists], 5)
    }

    // The round-4 interleaving (a request made while a forget was under way): a read records the epoch while
    // another helper's forget has read the journal but not written it. The forget lands, the category is learned
    // again lower (2) and edited; the read's delayed answer names 5. It teaches nothing and stores nothing: the
    // journal keeps 2 and the edit.
    func testARequestMadeWhileAForgetIsUnderWayTeachesNothing() async throws {
        let auth = try authority(), shared = OfflineFixtureDocumentStorage(), paused = InterleavingStorage(shared), wire = HeldSyncFixtureRequests()
        let box = try AccountSyncOutbox(scope: scope, storage: shared), forgetter = try AccountSyncOutbox(scope: scope, storage: paused)
        let two = revision("2"), stale: [String: JSONValue] = ["server": .string("stale")]
        _ = try await box.adoptNow([.history: 5])
        await paused.pause(beforeReplaceOf: "outbox")
        let forgetting = Task { try await forgetter.forgetClearGeneration(.history) }
        try await waitPaused(paused)
        let history = historyTarget
        let read = Task { try await box.refresh(target: history, transport: { _ in try await wire.send() }, authority: { auth }, clock: { 1001 }) }
        for _ in 0..<300 { if await wire.count() >= 1 { break }; try await Task.sleep(for: .milliseconds(10)) }
        await paused.resume()
        _ = try await forgetting.value
        _ = try await box.adoptNow([.history: 2])
        let edit = try await box.enqueue(target: historyTarget, value: view(1, 10), observedRevision: revision("1"), clearGeneration: 2, authority: auth, now: 1002)
        await wire.finish(0, .success(AccountSyncResult(clearGenerations: ["history": 5], status: .read, revision: two, value: stale)))
        let late = try await read.value; XCTAssertNil(late?.value, "A read made before the forget stored its value")
        let held = try await box.clearGenerations(); XCTAssertEqual(held[.history], 2, "A read made before the forget taught its generation")
        let rows = try await box.pending(authority: auth, now: 1003); XCTAssertEqual(rows.map(\.id), [edit])
    }

    // The round-4 overlapping changes: helper B forgets and learns again at 5; helper A (with the epochs read
    // after that) has read the journal for a lower refusal and stops before its write; B edits and sends. During
    // B's send A lands (its compare-and-set fails once, B's claim moved the journal; its retry records the refusal
    // against 5 and raises the epoch past B's claim). B's applied answer is then not committed: no
    // acknowledgment, the edit pending, the refusal recorded.
    func testOverlappingChangesNeverLetAnAnswerCommitPastAnEpochChange() async throws {
        let auth = try authority(), shared = OfflineFixtureDocumentStorage(), paused = InterleavingStorage(shared), acknowledgements = CallCounter()
        let box = try AccountSyncOutbox(scope: scope, storage: shared), refuser = try AccountSyncOutbox(scope: scope, storage: paused), three = revision("3")
        _ = try await box.adoptNow([.history: 5])
        _ = try await box.forgetClearGeneration(.history)
        _ = try await box.adoptNow([.history: 5])
        await paused.pause(beforeReplaceOf: "outbox")
        let refusing = Task { try await refuser.adoptNow([.history: 2], refused: .history) }
        try await waitPaused(paused)
        let edit = try await box.enqueue(target: historyTarget, value: view(1, 10), observedRevision: revision("1"), clearGeneration: 5, authority: auth, now: 1000)
        let applied = try await box.flush(transport: { _ in
            await paused.resume()
            _ = try await refusing.value
            return AccountSyncResult(clearGenerations: ["history": 5], status: .applied, revision: three)
        }, authority: { auth }, clock: { 1001 }, maximum: 1, onAcknowledged: { _ in await acknowledgements.add() })
        XCTAssertEqual(applied, 0)
        let acknowledged = await acknowledgements.value; XCTAssertEqual(acknowledged, 0)
        let rows = try await box.pending(authority: auth, now: 1002); XCTAssertEqual(rows.map(\.id), [edit]); XCTAssertEqual(rows.first?.state, .pending)
        let epochs = try await box.clearEpochs(); XCTAssertEqual(epochs[.history], 2)
        let pending = try await box.pendingLowerRefusals(); XCTAssertEqual(pending, [AccountSyncLowerRefusal(category: .history, generation: 2, expectedHeld: 5, epoch: 2)])
    }

    // Round 4: the confirmation needs exactly the category's current epoch. An epoch already raised in the journal
    // (a newer refusal) and an inflated one are both refused; the current one lowers.
    func testAConfirmationNeedsExactlyTheCurrentEpoch() async throws {
        let box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage())
        _ = try await box.adoptNow([.history: 5])
        _ = try await box.adoptNow([.history: 2], refused: .history)
        _ = try await box.adoptNow([.history: 3], refused: .history)
        let behind = try await box.adoptConfirmedLowerGeneration(.history, 2, expectedHeld: 5, expectedEpoch: 1); XCTAssertFalse(behind, "An epoch behind the journal's lowered it")
        let inflated = try await box.adoptConfirmedLowerGeneration(.history, 2, expectedHeld: 5, expectedEpoch: 999); XCTAssertFalse(inflated, "An inflated epoch lowered it")
        var held = try await box.clearGenerations(); XCTAssertEqual(held[.history], 5)
        let lowered = try await box.adoptConfirmedLowerGeneration(.history, 3, expectedHeld: 5, expectedEpoch: 2); XCTAssertTrue(lowered)
        held = try await box.clearGenerations(); XCTAssertEqual(held[.history], 3)
        let epochs = try await box.clearEpochs(); XCTAssertEqual(epochs[.history], 3)
    }

    // A playlist edit claimed at 5 is forgotten and the category
    // learned again at 5 by another helper while the flush checks its authority before sending. The flush's
    // last journal check finds the operation gone and its category's epoch moved: nothing is sent.
    func testAClaimForgottenAndRelearnedAtTheSameValueBeforeItsSendIsNotSent() async throws {
        let auth = try authority(), shared = OfflineFixtureDocumentStorage(), sent = SyncFixtureRequests(), calls = CallCounter()
        let box = try AccountSyncOutbox(scope: scope, storage: shared), other = try AccountSyncOutbox(scope: scope, storage: shared)
        _ = try await box.adoptNow([.playlists: 5])
        let edit = try await box.enqueue(target: playlistTarget, value: ["name": .string("A")], observedRevision: revision("1"), clearGeneration: 5, authority: auth, now: 1000)
        let two = revision("2")
        let applied = try await box.flush(transport: { input in await sent.record(input); return AccountSyncResult(clearGenerations: [:], status: .applied, revision: two) },
            authority: {
                await calls.add()
                if await calls.value == 2 { // The authority check after the claim, before the send.
                    let dropped = try? await other.forgetClearGeneration(.playlists); XCTAssertEqual(dropped?.map(\.id), [edit])
                    _ = try? await other.adoptNow([.playlists: 5])
                }
                return auth
            }, clock: { 1001 })
        XCTAssertEqual(applied, 0)
        let requests = await sent.all(); XCTAssertTrue(requests.isEmpty, "A forgotten operation was sent")
        let rows = try await box.pending(authority: auth, now: 1002); XCTAssertTrue(rows.isEmpty)
        let held = try await box.clearGenerations(); XCTAssertEqual(held[.playlists], 5)
    }

    // An operation removed from the journal after its claim (here by a lapsed policy
    // purge in another helper, which leaves its generation and epoch as they were) is never sent: the
    // flush's last journal check finds it gone.
    func testAClaimRemovedFromTheJournalBeforeItsSendIsNotSent() async throws {
        let auth = try authority(), shared = OfflineFixtureDocumentStorage(), sent = SyncFixtureRequests(), calls = CallCounter()
        let box = try AccountSyncOutbox(scope: scope, storage: shared), other = try AccountSyncOutbox(scope: scope, storage: shared)
        _ = try await box.adoptNow([.playlists: 5])
        _ = try await box.enqueue(target: playlistTarget, value: ["name": .string("A")], observedRevision: revision("1"), clearGeneration: 5, authority: auth, now: 1000)
        let two = revision("2")
        let applied = try await box.flush(transport: { input in await sent.record(input); return AccountSyncResult(clearGenerations: [:], status: .applied, revision: two) },
            authority: {
                await calls.add()
                if await calls.value == 2 { try? await other.purge(policy: nil, now: 1001, keepUnsentEdits: false) }
                return auth
            }, clock: { 1001 })
        XCTAssertEqual(applied, 0)
        let requests = await sent.all(); XCTAssertTrue(requests.isEmpty, "A removed operation was sent")
    }

    // The send gate compares the claim's epoch. A forget and a relearn of the same value
    // inside the transport, after its authorization and after the flush's own checks, still withhold the
    // request: no request reaches Core.
    func testTheSendGateRefusesAClaimWhoseCategoryWasForgottenAndRelearned() async throws {
        let core = AccountSyncFixtureProtocol.core; core.reset(); defer { core.reset() }
        let server = OfflineScope(server: "https://account.sync.invalid", environment: "production", account: "actor")
        let configuration = URLSessionConfiguration.ephemeral; configuration.protocolClasses = [AccountSyncFixtureProtocol.self]
        let auth = try authority(), shared = OfflineFixtureDocumentStorage()
        let box = try AccountSyncOutbox(scope: scope, storage: shared), other = try AccountSyncOutbox(scope: scope, storage: shared)
        let transport = AccountSyncHTTPTransport(scope: server, apiConfiguration: VelvetServerSDKAPIConfiguration(basePath: server.server), configuration: configuration,
            authorize: { request in
                _ = try? await other.forgetClearGeneration(.sceneFavorites); _ = try? await other.adoptNow([.sceneFavorites: 5])
                return request
            })
        _ = try await box.adoptNow([.sceneFavorites: 5])
        _ = try await box.enqueue(target: favorite, value: ["favorite": .bool(true)], observedRevision: revision("1"), clearGeneration: 5, authority: auth, now: 1000)
        let applied = try await box.flush(transport: { try await transport.apply($0) }, authority: { auth }, clock: { 1001 })
        XCTAssertEqual(applied, 0); XCTAssertTrue(core.take().isEmpty, "A forgotten operation reached Core")
        let held = try await box.clearGenerations(); XCTAssertEqual(held[.sceneFavorites], 5)
    }

    // Round 4: the gate compares the claim's epoch exactly. A lower refusal recorded by another helper inside the
    // transport (after the flush's own check, before the request) leaves the operation claimed under its lease and
    // the generation held, but moves the epoch: the request is withheld, nothing reaches Core, and the operation
    // waits, unsent, for a claim under the new epoch.
    func testTheSendGateRefusesAClaimWhoseEpochMovedUnderALowerRefusal() async throws {
        let core = AccountSyncFixtureProtocol.core; core.reset(); defer { core.reset() }
        let server = OfflineScope(server: "https://account.sync.invalid", environment: "production", account: "actor")
        let configuration = URLSessionConfiguration.ephemeral; configuration.protocolClasses = [AccountSyncFixtureProtocol.self]
        let auth = try authority(), shared = OfflineFixtureDocumentStorage()
        let box = try AccountSyncOutbox(scope: scope, storage: shared), other = try AccountSyncOutbox(scope: scope, storage: shared)
        let transport = AccountSyncHTTPTransport(scope: server, apiConfiguration: VelvetServerSDKAPIConfiguration(basePath: server.server), configuration: configuration,
            authorize: { request in _ = try? await other.adoptNow([.sceneFavorites: 2], refused: .sceneFavorites); return request })
        _ = try await box.adoptNow([.sceneFavorites: 5])
        let edit = try await box.enqueue(target: favorite, value: ["favorite": .bool(true)], observedRevision: revision("1"), clearGeneration: 5, authority: auth, now: 1000)
        let applied = try await box.flush(transport: { try await transport.apply($0) }, authority: { auth }, clock: { 1001 }, maximum: 1)
        XCTAssertEqual(applied, 0); XCTAssertTrue(core.take().isEmpty, "A claim whose epoch moved reached Core")
        let rows = try await box.pending(authority: auth, now: 1002)
        XCTAssertEqual(rows.map(\.id), [edit]); XCTAssertEqual(rows.first?.state, .pending); XCTAssertEqual(rows.first?.attempts, 0)
        let epochs = try await box.clearEpochs(); XCTAssertEqual(epochs[.sceneFavorites], 1)
        let held = try await box.clearGenerations(); XCTAssertEqual(held[.sceneFavorites], 5)
    }

    // Every value the flush stores is gated by the claim's epochs. A send made at 5
    // answers after another helper recorded a lower refusal: neither its conflict copy nor its receipt
    // is stored, nothing is acknowledged, and the operation waits under its identity for a fresh answer.
    func testAnAnswerToASendFromBeforeALowerRefusalStoresNothing() async throws {
        let auth = try authority(), shared = OfflineFixtureDocumentStorage()
        let box = try AccountSyncOutbox(scope: scope, storage: shared), other = try AccountSyncOutbox(scope: scope, storage: shared)
        let one = revision("1"), three = revision("3"), saved: [String: JSONValue] = ["server": .string("saved")], stale: [String: JSONValue] = ["server": .string("stale")]
        _ = try await box.adoptNow([.history: 5])
        _ = try await box.refresh(target: historyTarget, transport: { _ in AccountSyncResult(clearGenerations: ["history": 5], status: .read, revision: one, value: saved) }, authority: { auth }, clock: { 1000 })
        let edit = try await box.enqueue(target: historyTarget, value: view(1, 10), clearGeneration: 5, authority: auth, now: 1001)
        for (step, status) in [AccountSyncResult.Status.conflict, .applied].enumerated() {
            let wire = HeldSyncFixtureRequests(), acknowledgements = CallCounter()
            let sending = Task { try await box.flush(transport: { _ in try await wire.send() }, authority: { auth }, clock: { 1002 }, maximum: 1,
                onAcknowledged: { _ in await acknowledgements.add() }) }
            for _ in 0..<300 { if await wire.count() >= 1 { break }; try await Task.sleep(for: .milliseconds(10)) }
            let refusal = try await other.adoptNow([.history: 2], refused: .history); XCTAssertEqual(refusal.lowerRefusals, [.history: 2])
            let answer = status == .conflict ? AccountSyncResult(clearGenerations: ["history": 5], status: .conflict, revision: three, value: stale)
                : AccountSyncResult(clearGenerations: ["history": 5], status: .applied, revision: three)
            await wire.finish(0, .success(answer))
            let applied = try await sending.value; XCTAssertEqual(applied, 0, "\(status)")
            let acknowledged = await acknowledgements.value; XCTAssertEqual(acknowledged, 0, "\(status) was acknowledged")
            let rows = try await box.pending(authority: auth, now: 1003)
            XCTAssertEqual(rows.map(\.id), [edit]); XCTAssertEqual(rows.first?.state, .pending)
            XCTAssertNil(rows.first?.remoteValue, "\(status)"); XCTAssertNil(rows.first?.remoteRevision, "\(status)"); XCTAssertEqual(rows.first?.attempts, step + 1)
            let state = try await box.snapshot(target: historyTarget, authority: auth, now: 1003)
            XCTAssertNil(state?.value, "\(status) stored a value"); XCTAssertEqual(state?.revision, one, "\(status) stored a revision"); XCTAssertEqual(state?.hasLocalIntent, true)
            let held = try await box.clearGenerations(); XCTAssertEqual(held[.history], 5)
        }
    }

    // A lower refusal drops the conflict copies of its category's kept entries: a
    // conflict goes back to pending against its old revision, `pending()` shows no old value, and
    // `resolve(keepLocal: false)` or `discard` can't bring it back.
    func testALowerRefusalDropsCachedConflictCopies() async throws {
        let auth = try authority(), box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage())
        let one = revision("1"), three = revision("3"), stale: [String: JSONValue] = ["server": .string("stale")]
        _ = try await box.adoptNow([.history: 5, .playlists: 1])
        let edit = try await box.enqueue(target: historyTarget, value: view(1, 10), observedRevision: one, clearGeneration: 5, authority: auth, now: 1000)
        let list = try await box.enqueue(target: playlistTarget, value: ["name": .string("A")], observedRevision: one, clearGeneration: 1, authority: auth, now: 1000)
        _ = try await box.flush(transport: { input in AccountSyncResult(clearGenerations: [:], status: .conflict, revision: three, value: input.target.kind == .history ? stale : ["name": .string("B")]) },
            authority: { auth }, clock: { 1001 })
        var rows = try await box.pending(authority: auth, now: 1002)
        XCTAssertEqual(rows.map(\.state), [.conflict, .conflict]); XCTAssertEqual(rows.first?.remoteValue, stale)
        _ = try await box.adoptNow([.history: 2], refused: .history)
        rows = try await box.pending(authority: auth, now: 1003)
        let history = try XCTUnwrap(rows.first { $0.id == edit }), playlist = try XCTUnwrap(rows.first { $0.id == list })
        XCTAssertEqual(history.state, .pending); XCTAssertNil(history.remoteValue); XCTAssertNil(history.remoteRevision); XCTAssertEqual(history.expectedRevision, one)
        XCTAssertEqual(playlist.state, .conflict, "Another category's conflict changed"); XCTAssertEqual(playlist.remoteRevision, three)
        do { try await box.resolve(id: edit, keepLocal: false, authority: auth, now: 1004); XCTFail("A dropped conflict copy was resolved") }
        catch { XCTAssertEqual(error as? AccountSyncError, .invalid) }
        try await box.discard(id: edit, authority: auth, now: 1004)
        let state = try await box.snapshot(target: historyTarget, authority: auth, now: 1005); XCTAssertNil(state?.value, "A dropped conflict copy came back")
    }

    // Round 4: a lower refusal is one journal write. When that write fails, nothing of it remains (no epoch, no
    // pending refusal, values and conflict copies as they were); the retry records it whole.
    func testAFailedLowerRefusalWriteChangesNothing() async throws {
        let auth = try authority(), storage = ClearScriptStorage(), box = try AccountSyncOutbox(scope: scope, storage: storage)
        let one = revision("1"), three = revision("3"), saved: [String: JSONValue] = ["server": .string("saved")], stale: [String: JSONValue] = ["server": .string("stale")]
        _ = try await box.adoptNow([.history: 5])
        let other = AccountSyncTarget(kind: .history, id: "scene-b")
        _ = try await box.refresh(target: other, transport: { _ in AccountSyncResult(clearGenerations: ["history": 5], status: .read, revision: one, value: saved) }, authority: { auth }, clock: { 1000 })
        let edit = try await box.enqueue(target: historyTarget, value: view(1, 10), observedRevision: one, clearGeneration: 5, authority: auth, now: 1000)
        _ = try await box.flush(transport: { _ in AccountSyncResult(clearGenerations: [:], status: .conflict, revision: three, value: stale) }, authority: { auth }, clock: { 1001 })
        await storage.failNextOutboxReplace()
        do { _ = try await box.adoptNow([.history: 2], refused: .history); XCTFail("The failed refusal was written") } catch {}
        let restarted = try AccountSyncOutbox(scope: scope, storage: storage)
        let epochs = try await restarted.clearEpochs(); XCTAssertEqual(epochs[.history], 0)
        var pending = try await restarted.pendingLowerRefusals(); XCTAssertTrue(pending.isEmpty)
        let kept = try await restarted.snapshot(target: other, authority: auth, now: 1002); XCTAssertEqual(kept?.value, saved)
        var rows = try await restarted.pending(authority: auth, now: 1002)
        XCTAssertEqual(rows.map(\.id), [edit]); XCTAssertEqual(rows.first?.state, .conflict); XCTAssertEqual(rows.first?.remoteValue, stale)
        let refusal = try await restarted.adoptNow([.history: 2], refused: .history); XCTAssertEqual(refusal.lowerRefusals, [.history: 2])
        pending = try await restarted.pendingLowerRefusals(); XCTAssertEqual(pending, [AccountSyncLowerRefusal(category: .history, generation: 2, expectedHeld: 5, epoch: 1)])
        rows = try await restarted.pending(authority: auth, now: 1003); XCTAssertEqual(rows.first?.state, .pending); XCTAssertNil(rows.first?.remoteValue)
        let dropped = try await restarted.snapshot(target: other, authority: auth, now: 1003); XCTAssertNil(dropped?.value)
    }

    // The confirmation is a compare-and-set on the epoch too. A
    // confirming status read sent before a forget and a relearn of the same value can't lower the journal
    // and drop the edit made since.
    func testAConfirmationCannotLowerAfterAForgetAndARelearnOfTheSameValue() async throws {
        let auth = try authority(), box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage())
        _ = try await box.adoptNow([.history: 5])
        _ = try await box.adoptNow([.history: 2], refused: .history)
        let sent = try await box.clearEpochs() // The confirming status read goes out.
        _ = try await box.forgetClearGeneration(.history)
        _ = try await box.adoptNow([.history: 5])
        let edit = try await box.enqueue(target: historyTarget, value: view(1, 10), observedRevision: revision("1"), clearGeneration: 5, authority: auth, now: 1000)
        let lowered = try await box.adoptConfirmedLowerGeneration(.history, 2, expectedHeld: 5, expectedEpoch: try XCTUnwrap(sent[.history]))
        XCTAssertFalse(lowered, "A confirmation from before the forget lowered the journal")
        let held = try await box.clearGenerations(); XCTAssertEqual(held[.history], 5)
        let rows = try await box.pending(authority: auth, now: 1001); XCTAssertEqual(rows.map(\.id), [edit])
    }

    // The epoch a forget raises is never removed, also across helpers on the same
    // storage. A read made before the forget, answered after the category was learned again (and edited),
    // teaches nothing: the journal keeps the relearned generation and the edit made under it.
    func testAForgetsEpochOutlivesARelearnAndARestart() async throws {
        let auth = try authority(), shared = OfflineFixtureDocumentStorage(), wire = HeldSyncFixtureRequests()
        let first = try AccountSyncOutbox(scope: scope, storage: shared)
        let one = revision("1"), two = revision("2"), stale: [String: JSONValue] = ["server": .string("stale")]
        _ = try await first.adoptNow([.history: 5, .playlists: 1])
        let history = historyTarget
        let read = Task { try await first.refresh(target: history, transport: { _ in try await wire.send() }, authority: { auth }, clock: { 1001 }) }
        for _ in 0..<300 { if await wire.count() >= 1 { break }; try await Task.sleep(for: .milliseconds(10)) }
        let second = try AccountSyncOutbox(scope: scope, storage: shared)
        _ = try await second.forgetClearGeneration(.history)
        let restarted = try AccountSyncOutbox(scope: scope, storage: shared)
        var epochs = try await restarted.clearEpochs(); XCTAssertEqual(epochs[.history], 1); XCTAssertEqual(epochs[.playlists], 0)
        do { _ = try await restarted.enqueue(target: historyTarget, value: view(1, 10), observedRevision: one, clearGeneration: 5, authority: auth, now: 1002); XCTFail("A forgotten category learned an edit's token") }
        catch { XCTAssertEqual(error as? AccountSyncError, .cleared) }
        // A status read made after the forget (its epochs recorded first) teaches it, lower than before.
        let sent = try await restarted.clearEpochs()
        let learned = try await restarted.adoptClearGenerations([.history: 2, .playlists: 1], epochs: sent); XCTAssertTrue(learned.isEmpty)
        let edit = try await restarted.enqueue(target: historyTarget, value: view(1, 10), observedRevision: one, clearGeneration: 2, authority: auth, now: 1003)
        epochs = try await restarted.clearEpochs(); XCTAssertEqual(epochs[.history], 1, "Relearning removed the epoch")
        // The read from before the forget answers now, naming the old generation.
        await wire.finish(0, .success(AccountSyncResult(clearGenerations: ["history": 5, "playlists": 1], status: .read, revision: two, value: stale)))
        let late = try await read.value
        XCTAssertNil(late?.value, "A read from before the forget was kept")
        let held = try await restarted.clearGenerations(); XCTAssertEqual(held, [.history: 2, .playlists: 1], "A read from before the forget raised the journal")
        let rows = try await restarted.pending(authority: auth, now: 1004); XCTAssertEqual(rows.map(\.id), [edit])
        // An app adoption of an answer to a request sent before the forget (old epochs) teaches nothing either.
        let stalled = try await restarted.adoptClearGenerations([.history: 9], epochs: [.history: 0]); XCTAssertTrue(stalled.isEmpty)
        let still = try await restarted.clearGenerations(); XCTAssertEqual(still[.history], 2)
    }

    // A confirmed lowering raises the epoch, so an answer to a request made before it
    // can't raise the journal back and drop the edits made under the lowered generation.
    func testAConfirmedLowerGenerationFencesAnAnswerFromBeforeIt() async throws {
        let auth = try authority(), wire = HeldSyncFixtureRequests(), box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage())
        let one = revision("1"), two = revision("2"), stale: [String: JSONValue] = ["server": .string("stale")]
        _ = try await box.adoptNow([.history: 5, .playlists: 1])
        let refusal = try await box.adoptNow([.history: 2], refused: .history); XCTAssertEqual(refusal.lowerRefusals, [.history: 2])
        var pending = try await box.pendingLowerRefusals(); XCTAssertEqual(pending, [AccountSyncLowerRefusal(category: .history, generation: 2, expectedHeld: 5, epoch: 1)])
        // A read goes out while the journal still holds 5.
        let history = historyTarget
        let read = Task { try await box.refresh(target: history, transport: { _ in try await wire.send() }, authority: { auth }, clock: { 1001 }) }
        for _ in 0..<300 { if await wire.count() >= 1 { break }; try await Task.sleep(for: .milliseconds(10)) }
        let lowered = try await box.adoptConfirmedLowerGeneration(.history, 2, expectedHeld: 5, expectedEpoch: 1); XCTAssertTrue(lowered)
        pending = try await box.pendingLowerRefusals(); XCTAssertTrue(pending.isEmpty)
        let epochs = try await box.clearEpochs(); XCTAssertEqual(epochs[.history], 2)
        let edit = try await box.enqueue(target: historyTarget, value: view(1, 10), observedRevision: one, clearGeneration: 2, authority: auth, now: 1002)
        await wire.finish(0, .success(AccountSyncResult(clearGenerations: ["history": 5, "playlists": 1], status: .read, revision: two, value: stale)))
        let late = try await read.value; XCTAssertNil(late?.value)
        let held = try await box.clearGenerations(); XCTAssertEqual(held[.history], 2, "An answer from before the lowering raised the journal back")
        let rows = try await box.pending(authority: auth, now: 1003); XCTAssertEqual(rows.map(\.id), [edit])
    }

    // Round 4: a lower refusal and a read answer race on the one journal document. The adopter (another helper)
    // has read the journal and stops before its write; the read's answer is stored first, since the refusal does
    // not exist yet. The adopter's compare-and-set then fails; its retry records the refusal and drops what the
    // read stored, in one write.
    func testALowerRefusalRacingAReadAnswerDropsWhatTheReadStored() async throws {
        let auth = try authority(), shared = OfflineFixtureDocumentStorage(), wire = HeldSyncFixtureRequests(), paused = InterleavingStorage(shared)
        let reader = try AccountSyncOutbox(scope: scope, storage: shared), adopter = try AccountSyncOutbox(scope: scope, storage: paused)
        let one = revision("1"), two = revision("2"), saved: [String: JSONValue] = ["server": .string("saved")], stale: [String: JSONValue] = ["server": .string("stale")]
        _ = try await reader.adoptNow([.history: 5])
        _ = try await reader.refresh(target: playlistTarget, transport: { _ in AccountSyncResult(clearGenerations: ["playlists": 1], status: .read, revision: one, value: saved) }, authority: { auth }, clock: { 1000 })
        let other = AccountSyncTarget(kind: .history, id: "scene-b")
        _ = try await reader.refresh(target: other, transport: { _ in AccountSyncResult(clearGenerations: ["history": 5], status: .read, revision: one, value: saved) }, authority: { auth }, clock: { 1000 })
        let history = historyTarget
        let read = Task { try await reader.refresh(target: history, transport: { _ in try await wire.send() }, authority: { auth }, clock: { 1001 }) }
        for _ in 0..<300 { if await wire.count() >= 1 { break }; try await Task.sleep(for: .milliseconds(10)) }
        await paused.pause(beforeReplaceOf: "outbox")
        let adoption = Task { try await adopter.adoptNow([.history: 2], refused: .history) }
        try await waitPaused(paused)
        await wire.finish(0, .success(AccountSyncResult(clearGenerations: ["history": 5], status: .read, revision: two, value: stale)))
        let late = try await read.value; XCTAssertEqual(late?.value, stale, "The read answered before the refusal existed")
        await paused.resume()
        let refused = try await adoption.value; XCTAssertEqual(refused.lowerRefusals, [.history: 2])
        for target in [historyTarget, other] {
            let state = try await reader.snapshot(target: target, authority: auth, now: 1002); XCTAssertNil(state?.value, "\(target.id) kept a server value")
        }
        let playlists = try await reader.snapshot(target: playlistTarget, authority: auth, now: 1002); XCTAssertEqual(playlists?.value, saved, "Another category's value went")
        let held = try await reader.clearGenerations(); XCTAssertEqual(held[.history], 5)
    }

    // A lower refusal waits in the journal until it is confirmed, across a restart; a
    // newer clear learned meanwhile retires it.
    func testPendingLowerRefusalsSurviveARestart() async throws {
        let shared = OfflineFixtureDocumentStorage(), box = try AccountSyncOutbox(scope: scope, storage: shared)
        _ = try await box.adoptNow([.history: 5, .settings: 3])
        _ = try await box.adoptNow([.history: 2], refused: .history)
        _ = try await box.adoptNow([.settings: 1], refused: .settings)
        let restarted = try AccountSyncOutbox(scope: scope, storage: shared)
        var pending = try await restarted.pendingLowerRefusals()
        XCTAssertEqual(pending, [AccountSyncLowerRefusal(category: .history, generation: 2, expectedHeld: 5, epoch: 1), AccountSyncLowerRefusal(category: .settings, generation: 1, expectedHeld: 3, epoch: 1)])
        // A second refusal of the same category replaces the first.
        _ = try await restarted.adoptNow([.history: 3], refused: .history)
        pending = try await restarted.pendingLowerRefusals()
        XCTAssertEqual(pending.first, AccountSyncLowerRefusal(category: .history, generation: 3, expectedHeld: 5, epoch: 2))
        // A newer clear of settings retires its refusal.
        _ = try await restarted.adoptNow([.settings: 4])
        pending = try await restarted.pendingLowerRefusals(); XCTAssertEqual(pending.map(\.category), [.history])
    }

    // Round 4 migration: a version 1 journal and the sidecar of the helpers before are folded into one version 2
    // journal by the first operation, in one write: generations and epochs (the larger of each, here including
    // the epochs a round-3 journal wrote first), the account refusal, the pending lower refusals, an unfinished
    // adoption (its categories dropped) and an unfinished drop. The sidecar then becomes a tombstone (version 3)
    // that every earlier helper refuses; the journal's version 2 is refused by them too.
    func testAVersionOneJournalAndSidecarAreFoldedIntoOneDocument() async throws {
        let auth = try weekAuthority(), storage = ClearScriptStorage(), name = try storageName(scope), week: Int64 = 7 * 86_400_000
        var journal = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(Self.legacyChainedJournal.utf8)) as? [String: Any])
        journal["epochs"] = ["history": 2]
        let legacy = #"{"version":2,"generations":{"settings":3,"history":2,"playlists":1},"adopting":["scene_favorites"],"suspended":true,"epochs":{"history":1,"settings":1},"lowerRefusals":[{"category":"settings","generation":1,"expectedHeld":3,"epoch":1}],"dropping":["playlists"]}"#
        var written = try await storage.replace(scope: name, collection: "outbox", revision: 0, data: JSONSerialization.data(withJSONObject: journal), payloads: [:], livePayloads: [])
        XCTAssertTrue(written)
        written = try await storage.replace(scope: name, collection: "outbox-clear", revision: 0, data: Data(legacy.utf8), payloads: [:], livePayloads: [])
        XCTAssertTrue(written)
        let box = try AccountSyncOutbox(scope: scope, storage: storage)
        let held = try await box.clearGenerations(); XCTAssertEqual(held, [.settings: 3, .history: 2, .playlists: 1])
        let epochs = try await box.clearEpochs(); XCTAssertEqual(epochs[.history], 2); XCTAssertEqual(epochs[.settings], 1)
        let pending = try await box.pendingLowerRefusals(); XCTAssertEqual(pending, [AccountSyncLowerRefusal(category: .settings, generation: 1, expectedHeld: 3, epoch: 1)])
        let rows = try await box.pending(authority: auth, now: week + 2000)
        XCTAssertEqual(Set(rows.map(\.target.kind)), [.setting], "The unfinished adoption of scene favorites kept its entries")
        do { _ = try await box.flush(transport: { _ in throw AccountSyncTransportError(.network) }, authority: { auth }, clock: { week + 2001 }); XCTFail("The account refusal was lost") }
        catch { XCTAssertEqual((error as? AccountSyncTransportError)?.code, .accountMismatch) }
        let stored = await storage.json(name, "outbox"); XCTAssertEqual(stored?["version"] as? Int, 3)
        let tombstone = await storage.json(name, "outbox-clear")
        XCTAssertEqual(tombstone?["version"] as? Int, 3); XCTAssertEqual(tombstone?["movedTo"] as? String, "outbox")
        // The earlier helpers' decoders (ee8e33fb and the round 1-3 builds) accept only journal version 1 and
        // sidecar versions 1 (or 1 and 2): both documents are refused.
        let raw = await storage.raw(name, "outbox"), data = try XCTUnwrap(raw)
        XCTAssertNotEqual(try JSONDecoder().decode(OldAccountSyncDocument.self, from: data).version, 1)
        // A journal version this helper doesn't know is corrupt.
        let later = ClearScriptStorage()
        var future = journal; future["version"] = 4
        let put = try await later.replace(scope: name, collection: "outbox", revision: 0, data: JSONSerialization.data(withJSONObject: future), payloads: [:], livePayloads: [])
        XCTAssertTrue(put)
        do { _ = try await AccountSyncOutbox(scope: scope, storage: later).clearGenerations(); XCTFail("A version 4 journal was read") }
        catch { XCTAssertEqual(error as? AccountSyncError, .corrupt) }
    }

    // Round 4 migration crash: the fold is written but the tombstone write fails. The version 2 journal is
    // complete on its own and is not folded again; the sidecar left behind is ignored (and earlier helpers refuse
    // the version 2 journal anyway).
    func testACrashBeforeTheTombstoneLeavesACompleteJournal() async throws {
        let storage = ClearScriptStorage(), name = try storageName(scope)
        let legacy = #"{"version":1,"generations":{"history":5,"playlists":1},"adopting":[]}"#
        let written = try await storage.replace(scope: name, collection: "outbox-clear", revision: 0, data: Data(legacy.utf8), payloads: [:], livePayloads: [])
        XCTAssertTrue(written)
        await storage.failSidecarReplace(after: 0)
        let box = try AccountSyncOutbox(scope: scope, storage: storage)
        var held = try await box.clearGenerations(); XCTAssertEqual(held, [.history: 5, .playlists: 1])
        let left = await storage.json(name, "outbox-clear"); XCTAssertEqual(left?["version"] as? Int, 1)
        let journal = await storage.json(name, "outbox"); XCTAssertEqual(journal?["version"] as? Int, 3)
        _ = try await box.forgetClearGeneration(.history)
        let restarted = try AccountSyncOutbox(scope: scope, storage: storage)
        held = try await restarted.clearGenerations(); XCTAssertEqual(held, [.playlists: 1], "The left sidecar was folded again")
    }

    // The journal is version 2: earlier helpers (version 1 only) refuse it as corrupt and never rewrite it. Their
    // decoders still read its entries, so the refusal is the version alone; no new failure is stored, and no
    // sidecar is written.
    func testEarlierHelpersRefuseTheVersionTwoJournal() async throws {
        let auth = try authority(), storage = ClearScriptStorage(), name = try storageName(scope), probe = AdmissionProbe(), one = revision("1")
        let box = try AccountSyncOutbox(scope: scope, storage: storage)
        _ = try await box.adoptNow([.history: 1, .playlists: 1, .sceneFavorites: 1])
        _ = try await box.refresh(target: visualTarget, transport: { _ in AccountSyncResult(clearGenerations: ["settings": 0], status: .read, revision: one, value: ["value": .dictionary([:])]) },
            authority: { auth }, clock: { 999 })
        _ = try await box.enqueue(target: favorite, value: ["favorite": .bool(true)], observedRevision: revision("1"), clearGeneration: 1, authority: auth, now: 1000)
        _ = try await box.enqueue(target: historyTarget, value: view(1, 10), observedRevision: revision("1"), clearGeneration: 1, authority: auth, now: 1000, playbackSession: "session-a")
        _ = try await box.enqueue(target: playlistTarget, value: ["name": .string("A")], observedRevision: revision("1"), clearGeneration: 1, authority: auth, now: 1000)
        _ = try await box.enqueue(target: visualTarget, value: ["value": .dictionary([:])], clearGeneration: 0, authority: auth, now: 1000)
        probe.refuse(.send, .sceneFavorites)
        _ = try await box.flush(transport: { input in
            switch input.target.kind {
            case .history: throw AccountSyncTransportError(cleared: AccountSyncCleared(category: .history, generations: [.history: 2]))
            case .playlist: throw AccountSyncTransportError(.network)
            default: throw AccountSyncTransportError(.withheld)
            }
        }, authority: { auth }, clock: { 1001 }, admission: { probe.admit($0) })
        let raw = await storage.raw(name, "outbox"), written = try XCTUnwrap(raw)
        let old = try JSONDecoder().decode(OldAccountSyncDocument.self, from: written)
        XCTAssertEqual(old.version, 3, "An earlier helper (version 1 or 2 only) would accept and rewrite this journal")
        XCTAssertEqual(old.entries.count, 3)
        XCTAssertEqual(Set(old.entries.compactMap(\.failure)), [.network])
        let stored = try XCTUnwrap(JSONSerialization.jsonObject(with: written) as? [String: Any])
        XCTAssertEqual(generationMap(stored["generations"])["history"], 2)
        XCTAssertEqual((stored["countedSessions"] as? [Any])?.count ?? 0, 0, "The history clear dropped the counted session")
        let sidecar = await storage.raw(name, "outbox-clear"); XCTAssertNil(sidecar)
    }

    // Round 5, Option A: an earlier helper's close() (an app downgraded and signing out) writes, without reading,
    // an empty retired version 1 journal over the version 2 one: generations, epochs, pending lower refusals and
    // edits are gone. The scope is signed out for good (the session contract rotates scope.account after a
    // sign-out). This helper folds that journal, finds it retired and throws `closed` before any write: nothing
    // queued is replayed, no answer to a request made before is stored, and the bytes stay as the earlier helper
    // left them, also for a new instance. The next sign-in is a new scope: it starts empty and relearns its
    // generations from a fresh status read.
    func testAnEarlierHelpersCloseLeavesTheScopeSignedOut() async throws {
        let auth = try authority(), shared = ClearScriptStorage(), name = try storageName(scope), wire = HeldSyncFixtureRequests(), calls = CallCounter()
        let box = try AccountSyncOutbox(scope: scope, storage: shared)
        let one = revision("1"), two = revision("2"), listB = AccountSyncTarget(kind: .playlist, id: "list-b"), other = AccountSyncTarget(kind: .history, id: "scene-b")
        _ = try await box.adoptNow([.history: 5, .playlists: 1])
        _ = try await box.enqueue(target: playlistTarget, value: ["name": .string("A")], observedRevision: one, clearGeneration: 1, authority: auth, now: 1000)
        _ = try await box.enqueue(target: listB, value: ["name": .string("B")], observedRevision: one, clearGeneration: 1, authority: auth, now: 1000)
        let refusal = try await box.adoptNow([.history: 2], refused: .history); XCTAssertEqual(refusal.lowerRefusals, [.history: 2])
        // A read and a send are in flight when the earlier helper closes.
        let read = Task { try await box.refresh(target: other, transport: { _ in try await wire.send() }, authority: { auth }, clock: { 1001 }) }
        for _ in 0..<300 { if await wire.count() >= 1 { break }; try await Task.sleep(for: .milliseconds(10)) }
        let send = Task { try await box.flush(transport: { _ in try await wire.send() }, authority: { auth }, clock: { 1001 }, maximum: 1) }
        for _ in 0..<300 { if await wire.count() >= 2 { break }; try await Task.sleep(for: .milliseconds(10)) }
        let count = await wire.count(); XCTAssertEqual(count, 2)
        // The earlier helper's close: an empty retired version 1 journal, written over the current one unread.
        let retired = Data(#"{"version":1,"retired":true,"scope":{"server":"https://velvet.example","environment":"production","account":"actor-a"},"nextSequence":0,"lastTime":0,"entries":[],"observations":[],"countedSessions":[]}"#.utf8)
        let current = try await shared.read(scope: name, collection: "outbox")
        let written = try await shared.replace(scope: name, collection: "outbox", revision: current.revision, data: retired, payloads: [:], livePayloads: [])
        XCTAssertTrue(written)
        let closedAt = try await shared.read(scope: name, collection: "outbox").revision
        await wire.finish(0, .success(AccountSyncResult(clearGenerations: ["history": 5, "playlists": 1], status: .read, revision: two, value: ["server": .string("stale")])))
        await wire.finish(1, .success(AccountSyncResult(clearGenerations: ["history": 5, "playlists": 1], status: .applied, revision: two)))
        await expectClosed("the read in flight") { _ = try await read.value }
        await expectClosed("the send in flight") { _ = try await send.value }
        for helper in [box, try AccountSyncOutbox(scope: scope, storage: shared)] {
            await expectClosed("pending") { _ = try await helper.pending(authority: auth, now: 1002) }
            await expectClosed("flush") { _ = try await helper.flush(transport: { _ in await calls.add(); throw AccountSyncTransportError(.network) }, authority: { auth }, clock: { 1002 }) }
            await expectClosed("refresh") { _ = try await helper.refresh(target: other, transport: { _ in await calls.add(); throw AccountSyncTransportError(.network) }, authority: { auth }, clock: { 1002 }) }
            await expectClosed("enqueue") { _ = try await helper.enqueue(target: playlistTarget, value: ["name": .string("C")], observedRevision: one, clearGeneration: 1, authority: auth, now: 1002) }
            await expectClosed("clearGenerations") { _ = try await helper.clearGenerations() }
            await expectClosed("clearEpochs") { _ = try await helper.clearEpochs() }
            await expectClosed("pendingLowerRefusals") { _ = try await helper.pendingLowerRefusals() }
            await expectClosed("adoptClearGenerations") { _ = try await helper.adoptClearGenerations([.history: 7], epochs: [:]) }
            await expectClosed("adoptConfirmedLowerGeneration") { _ = try await helper.adoptConfirmedLowerGeneration(.history, 2, expectedHeld: 5, expectedEpoch: 1) }
        }
        let called = await calls.value; XCTAssertEqual(called, 0, "A transport was called on a closed scope")
        var after = try await shared.read(scope: name, collection: "outbox")
        XCTAssertEqual(after.data, retired, "The retired journal was rewritten"); XCTAssertEqual(after.revision, closedAt)
        // The next sign-in: a new scope starts empty and relearns its generations from a fresh status read.
        let next = try AccountSyncOutbox(scope: OfflineScope(server: scope.server, environment: scope.environment, account: "actor-a-next"), storage: shared)
        var held = try await next.clearGenerations(); XCTAssertTrue(held.isEmpty)
        let epochs = try await next.clearEpochs(); XCTAssertTrue(epochs.values.allSatisfy { $0 == 0 })
        let pending = try await next.pendingLowerRefusals(); XCTAssertTrue(pending.isEmpty)
        var rows = try await next.pending(authority: auth, now: 1003); XCTAssertTrue(rows.isEmpty)
        let learned = try await next.adoptClearGenerations([.history: 2, .playlists: 1], epochs: epochs); XCTAssertTrue(learned.isEmpty)
        held = try await next.clearGenerations(); XCTAssertEqual(held, [.history: 2, .playlists: 1])
        let edit = try await next.enqueue(target: historyTarget, value: view(1, 10), observedRevision: one, clearGeneration: 2, authority: auth, now: 1004, playbackSession: "session-a")
        do { _ = try await next.enqueue(target: historyTarget, value: view(1, 20), observedRevision: one, clearGeneration: 5, authority: auth, now: 1004); XCTFail("An edit under the signed-out scope's generation was queued") }
        catch { XCTAssertEqual(error as? AccountSyncError, .cleared) }
        rows = try await next.pending(authority: auth, now: 1005); XCTAssertEqual(rows.map(\.id), [edit])
        after = try await shared.read(scope: name, collection: "outbox"); XCTAssertEqual(after.data, retired)
    }
    private func expectClosed(_ label: String, _ body: () async throws -> Void) async {
        do { try await body(); XCTFail("\(label) ran on a closed scope") } catch { XCTAssertEqual(error as? AccountSyncError, .closed, label) }
    }

    // Round 5 (review): a fresh status read naming the generation a pending lower refusal came against, or more,
    // settles the refusal in the same write: Core does not hold the lower value. A status read sent before the
    // refusal (its epochs older) is fenced and settles nothing; a lower value settles nothing (the app confirms it).
    func testAFreshStatusReadNamingTheHeldGenerationSettlesALowerRefusal() async throws {
        let auth = try authority(), shared = OfflineFixtureDocumentStorage(), box = try AccountSyncOutbox(scope: scope, storage: shared), one = revision("1")
        _ = try await box.adoptNow([.history: 5, .playlists: 1])
        let early = try await box.clearEpochs()
        _ = try await box.adoptNow([.history: 2], refused: .history)
        let refusal = AccountSyncLowerRefusal(category: .history, generation: 2, expectedHeld: 5, epoch: 1)
        var pending = try await box.pendingLowerRefusals(); XCTAssertEqual(pending, [refusal])
        // A status read sent before the refusal names 5: fenced, it settles nothing.
        var adoption = try await box.adoptClearGenerations([.history: 5, .playlists: 1], epochs: early); XCTAssertTrue(adoption.isEmpty)
        pending = try await box.pendingLowerRefusals(); XCTAssertEqual(pending, [refusal], "A status read from before the refusal settled it")
        // A fresh one naming a lower value settles nothing: the app confirms that one.
        let fresh = try await box.clearEpochs()
        adoption = try await box.adoptClearGenerations([.history: 3], epochs: fresh); XCTAssertTrue(adoption.isEmpty)
        pending = try await box.pendingLowerRefusals(); XCTAssertEqual(pending, [refusal], "A lower status value settled the refusal")
        // A fresh one naming the held generation settles it, durably.
        adoption = try await box.adoptClearGenerations([.history: 5, .playlists: 1], epochs: fresh); XCTAssertTrue(adoption.isEmpty)
        pending = try await box.pendingLowerRefusals(); XCTAssertTrue(pending.isEmpty, "A fresh status read naming the held generation left the refusal pending")
        let restarted = try AccountSyncOutbox(scope: scope, storage: shared)
        pending = try await restarted.pendingLowerRefusals(); XCTAssertTrue(pending.isEmpty)
        var held = try await restarted.clearGenerations(); XCTAssertEqual(held, [.history: 5, .playlists: 1])
        let epochs = try await restarted.clearEpochs(); XCTAssertEqual(epochs[.history], 1, "Settling moved the epoch")
        // A read answer is a fresh status too: naming the held generation, it settles a new refusal.
        _ = try await restarted.adoptNow([.history: 3], refused: .history)
        pending = try await restarted.pendingLowerRefusals(); XCTAssertEqual(pending, [AccountSyncLowerRefusal(category: .history, generation: 3, expectedHeld: 5, epoch: 2)])
        let other = AccountSyncTarget(kind: .history, id: "scene-b")
        _ = try await restarted.refresh(target: other, transport: { _ in AccountSyncResult(clearGenerations: ["history": 5, "playlists": 1], status: .read, revision: one, value: ["server": .string("fresh")]) },
            authority: { auth }, clock: { 1000 })
        pending = try await restarted.pendingLowerRefusals(); XCTAssertTrue(pending.isEmpty, "A fresh read answer naming the held generation left the refusal pending")
        // One naming more raises the category and settles it.
        _ = try await restarted.adoptNow([.history: 1], refused: .history)
        let raised = try await restarted.adoptNow([.history: 6]); XCTAssertEqual(raised.changes, [.history: 6])
        pending = try await restarted.pendingLowerRefusals(); XCTAssertTrue(pending.isEmpty)
        held = try await restarted.clearGenerations(); XCTAssertEqual(held[.history], 6)
    }

    // Round 5 (review): two loads of the send gate's memo overlap and the one whose read is older finishes last. The
    // memo keeps the view with the higher revision, and the late load answers from it, not from its older read.
    func testOverlappingMemoLoadsKeepAndReturnTheNewerView() async throws {
        let storage = StaleReadStorage(), name = "memo", memo = AccountSyncGenerationMemo()
        var put = try await storage.replace(scope: name, collection: "outbox", revision: 0, data: Data(#"{"version":2,"generations":{"history":5},"epochs":{"history":1}}"#.utf8), payloads: [:], livePayloads: [])
        XCTAssertTrue(put)
        await storage.arm()
        let late = Task { try await memo.load(storage: storage, scope: name) }
        for _ in 0..<300 { if await storage.holding { break }; try await Task.sleep(for: .milliseconds(10)) }
        put = try await storage.replace(scope: name, collection: "outbox", revision: 1, data: Data(#"{"version":2,"generations":{"history":5},"epochs":{"history":2}}"#.utf8), payloads: [:], livePayloads: [])
        XCTAssertTrue(put)
        let newer = try await memo.load(storage: storage, scope: name); XCTAssertEqual(newer?.epochs?["history"], 2)
        await storage.release()
        let older = try await late.value; XCTAssertEqual(older?.epochs?["history"], 2, "A load whose read was older answered from it")
        let cached = try await memo.load(storage: storage, scope: name); XCTAssertEqual(cached?.epochs?["history"], 2)
    }

    // Round 6 (review interleaving): a confirmation A reads Core's lower value and is delayed; a later status read B
    // finds Core at the held value and settles the refusal (the epoch unchanged); the user queues a fresh edit. A's
    // confirmation then names a refusal that is no longer pending: it returns false and changes nothing, and the
    // fresh edit stays.
    func testADelayedConfirmationCannotUndoASettlement() async throws {
        let auth = try authority(), box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage()), one = revision("1")
        _ = try await box.adoptNow([.playlists: 5])
        _ = try await box.adoptNow([.playlists: 2], refused: .playlists)
        var pending = try await box.pendingLowerRefusals(); XCTAssertEqual(pending, [AccountSyncLowerRefusal(category: .playlists, generation: 2, expectedHeld: 5, epoch: 1)])
        // Confirmation A: its epochs read, Core answers 2; A is delayed.
        let sentA = try await box.clearEpochs(); XCTAssertEqual(sentA[.playlists], 1)
        // Status B, sent later, finds Core at 5: it settles the refusal.
        let sentB = try await box.clearEpochs()
        let settled = try await box.adoptClearGenerations([.playlists: 5], epochs: sentB); XCTAssertTrue(settled.isEmpty)
        pending = try await box.pendingLowerRefusals(); XCTAssertTrue(pending.isEmpty)
        let fresh = try await box.enqueue(target: playlistTarget, value: ["name": .string("Fresh")], observedRevision: one, clearGeneration: 5, authority: auth, now: 1000)
        // A lands.
        let lowered = try await box.adoptConfirmedLowerGeneration(.playlists, 2, expectedHeld: 5, expectedEpoch: try XCTUnwrap(sentA[.playlists]))
        XCTAssertFalse(lowered, "A confirmation undid a settlement")
        let held = try await box.clearGenerations(); XCTAssertEqual(held, [.playlists: 5])
        let epochs = try await box.clearEpochs(); XCTAssertEqual(epochs[.playlists], 1)
        let rows = try await box.pending(authority: auth, now: 1001); XCTAssertEqual(rows.map(\.id), [fresh], "The fresh edit was deleted")
    }

    // Round 6: a confirmation needs exactly its refusal still pending. One for a refusal since replaced by a newer
    // refusal fails, also at the current epoch; the confirmation of the pending refusal lowers.
    func testAConfirmationNeedsItsRefusalStillPending() async throws {
        let box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage())
        _ = try await box.adoptNow([.history: 5])
        _ = try await box.adoptNow([.history: 2], refused: .history)
        _ = try await box.adoptNow([.history: 3], refused: .history)
        let replaced = AccountSyncLowerRefusal(category: .history, generation: 3, expectedHeld: 5, epoch: 2)
        var pending = try await box.pendingLowerRefusals(); XCTAssertEqual(pending, [replaced])
        let old = try await box.adoptConfirmedLowerGeneration(.history, 2, expectedHeld: 5, expectedEpoch: 1); XCTAssertFalse(old, "The replaced refusal was confirmed")
        let current = try await box.adoptConfirmedLowerGeneration(.history, 2, expectedHeld: 5, expectedEpoch: 2)
        XCTAssertFalse(current, "A value the pending refusal does not name was confirmed at the current epoch")
        var held = try await box.clearGenerations(); XCTAssertEqual(held[.history], 5)
        pending = try await box.pendingLowerRefusals(); XCTAssertEqual(pending, [replaced])
        let lowered = try await box.adoptConfirmedLowerGeneration(.history, 3, expectedHeld: 5, expectedEpoch: 2); XCTAssertTrue(lowered)
        held = try await box.clearGenerations(); XCTAssertEqual(held[.history], 3)
        pending = try await box.pendingLowerRefusals(); XCTAssertTrue(pending.isEmpty)
        let epochs = try await box.clearEpochs(); XCTAssertEqual(epochs[.history], 3)
    }

    // MARK: The journal revision and one consistent clear-state snapshot

    // Each committed change raises the revision exactly once, in its own write, and returns the state it wrote; a
    // read, a no-op (an adoption teaching nothing, a confirmation that fails, a pending() that only moves the
    // clock) and a failed write raise nothing.
    func testTheJournalRevisionRisesOncePerCommittedChange() async throws {
        let auth = try authority(), storage = ClearScriptStorage(), box = try AccountSyncOutbox(scope: scope, storage: storage), one = revision("1")
        var snapshot = try await box.clearStateSnapshot()
        XCTAssertEqual(snapshot, AccountSyncClearState(revision: 0, generations: [:], epochs: zeroEpochs, pendingRefusals: []))
        func expect(_ state: AccountSyncClearState?, _ revision: UInt64, _ label: String) async throws {
            let current = try await box.clearStateSnapshot()
            XCTAssertEqual(state?.revision, revision, label); XCTAssertEqual(state, current, "\(label): the returned state is not the committed one")
        }
        var adoption = try await box.adoptClearGenerations([.history: 5, .playlists: 1], epochs: snapshot.epochs)
        try await expect(adoption.state, 1, "adopt")
        XCTAssertEqual(adoption.state?.generations, [.history: 5, .playlists: 1])
        adoption = try await box.adoptClearGenerations([.history: 5, .playlists: 1], epochs: snapshot.epochs); XCTAssertTrue(adoption.isEmpty)
        try await expect(adoption.state, 1, "an adoption teaching nothing")
        _ = try await box.clearEpochs(); _ = try await box.clearGenerations(); _ = try await box.pendingLowerRefusals()
        _ = try await box.pending(authority: auth, now: 5000)
        snapshot = try await box.clearStateSnapshot(); XCTAssertEqual(snapshot.revision, 1, "A read or a clock move raised the revision")
        adoption = try await box.adoptClearGenerations([.history: 2], refused: .history, epochs: snapshot.epochs)
        try await expect(adoption.state, 2, "a lower refusal")
        let refusal = AccountSyncLowerRefusal(category: .history, generation: 2, expectedHeld: 5, epoch: 1)
        XCTAssertEqual(adoption.state?.pendingRefusals, [refusal]); XCTAssertEqual(adoption.state?.epochs, epochs([.history: 1]))
        var confirmation = try await box.adoptConfirmedLowerGenerationWithState(.history, 3, expectedHeld: 5, expectedEpoch: 1)
        XCTAssertFalse(confirmation.lowered); try await expect(confirmation.state, 2, "a failed confirmation")
        snapshot = try await box.clearStateSnapshot()
        adoption = try await box.adoptClearGenerations([.history: 5], epochs: snapshot.epochs)
        try await expect(adoption.state, 3, "a settlement"); XCTAssertEqual(adoption.state?.pendingRefusals, [])
        adoption = try await box.adoptClearGenerations([.history: 2], refused: .history, epochs: snapshot.epochs)
        try await expect(adoption.state, 4, "a second refusal")
        snapshot = try await box.clearStateSnapshot()
        adoption = try await box.adoptClearGenerations([.history: 1], refused: .history, epochs: snapshot.epochs)
        try await expect(adoption.state, 5, "a replacing refusal")
        XCTAssertEqual(adoption.state?.pendingRefusals, [AccountSyncLowerRefusal(category: .history, generation: 1, expectedHeld: 5, epoch: 3)])
        confirmation = try await box.adoptConfirmedLowerGenerationWithState(.history, 1, expectedHeld: 5, expectedEpoch: 3)
        XCTAssertTrue(confirmation.lowered); try await expect(confirmation.state, 6, "a confirmed lowering")
        XCTAssertEqual(confirmation.state.generations, [.history: 1, .playlists: 1]); XCTAssertEqual(confirmation.state.epochs[.history], 4)
        let forget = try await box.forgetClearGenerationWithState(.playlists)
        try await expect(forget.state, 7, "a forget"); XCTAssertEqual(forget.state.generations, [.history: 1]); XCTAssertTrue(forget.dropped.isEmpty)
        _ = try await box.enqueue(target: historyTarget, value: view(1, 10), observedRevision: one, clearGeneration: 1, authority: auth, now: 5001)
        snapshot = try await box.clearStateSnapshot(); XCTAssertEqual(snapshot.revision, 8, "An enqueue is a committed change of the journal")
        let cleared = try await box.clearWithState()
        try await expect(cleared, 9, "clear"); XCTAssertEqual(cleared.generations, [.history: 1])
        // A failed write commits nothing; its retry commits once.
        await storage.failNextOutboxReplace()
        do { _ = try await box.adoptClearGenerations([.history: 2], epochs: cleared.epochs); XCTFail("The failed write was reported as written") } catch {}
        snapshot = try await box.clearStateSnapshot(); XCTAssertEqual(snapshot.revision, 9); XCTAssertEqual(snapshot.generations[.history], 1)
        adoption = try await box.adoptClearGenerations([.history: 2], epochs: cleared.epochs)
        try await expect(adoption.state, 10, "the retried adoption")
    }

    // A helper whose compare-and-set lost to another helper's commit retries on the new journal: each commit raises
    // the revision once, and the loser's returned state is the one its retry wrote.
    func testALostCompareAndSetRaisesTheRevisionOnlyOnItsRetry() async throws {
        let shared = OfflineFixtureDocumentStorage(), paused = InterleavingStorage(shared)
        let first = try AccountSyncOutbox(scope: scope, storage: shared), second = try AccountSyncOutbox(scope: scope, storage: paused)
        _ = try await first.adoptNow([.history: 5])
        let epochs = try await first.clearEpochs()
        await paused.pause(beforeReplaceOf: "outbox")
        let adoption = Task { try await second.adoptClearGenerations([.playlists: 1], epochs: epochs) }
        try await waitPaused(paused)
        let forget = try await first.forgetClearGenerationWithState(.history); XCTAssertEqual(forget.state.revision, 2)
        await paused.resume()
        let retried = try await adoption.value
        XCTAssertEqual(retried.state?.revision, 3); XCTAssertEqual(retried.state?.generations, [.playlists: 1])
        let snapshot = try await first.clearStateSnapshot(); XCTAssertEqual(snapshot, retried.state)
    }

    // A journal an earlier SDK wrote (version 2, no revision) reads as revision 0 and is not rewritten by a read;
    // its first committed change writes revision 1 and version 3. A version 1 journal and sidecar are folded by
    // the first operation: that write is revision 1.
    func testAJournalWithoutARevisionReadsAsZeroAndUpgrades() async throws {
        let storage = ClearScriptStorage(), name = try storageName(scope)
        let box = try AccountSyncOutbox(scope: scope, storage: storage)
        _ = try await box.adoptNow([.history: 5])
        _ = try await box.adoptNow([.history: 2], refused: .history)
        try await rewriteJournal(storage, name) { $0["version"] = 2; $0.removeValue(forKey: "revision") }
        let restarted = try AccountSyncOutbox(scope: scope, storage: storage)
        let snapshot = try await restarted.clearStateSnapshot()
        XCTAssertEqual(snapshot, AccountSyncClearState(revision: 0, generations: [.history: 5], epochs: epochs([.history: 1]),
            pendingRefusals: [AccountSyncLowerRefusal(category: .history, generation: 2, expectedHeld: 5, epoch: 1)]))
        var stored = await storage.json(name, "outbox"); XCTAssertEqual(stored?["version"] as? Int, 2, "A read rewrote the journal")
        let adoption = try await restarted.adoptClearGenerations([.playlists: 1], epochs: snapshot.epochs)
        XCTAssertEqual(adoption.state?.revision, 1)
        stored = await storage.json(name, "outbox")
        XCTAssertEqual(stored?["version"] as? Int, 3); XCTAssertEqual((stored?["revision"] as? NSNumber)?.int64Value, 1)
        // Folding a version 1 sidecar is the first write.
        let legacy = ClearScriptStorage()
        let written = try await legacy.replace(scope: name, collection: "outbox-clear", revision: 0, data: Data(#"{"version":1,"generations":{"history":5,"playlists":1},"adopting":[]}"#.utf8), payloads: [:], livePayloads: [])
        XCTAssertTrue(written)
        let folded = try await AccountSyncOutbox(scope: scope, storage: legacy).clearStateSnapshot()
        XCTAssertEqual(folded.revision, 1); XCTAssertEqual(folded.generations, [.history: 5, .playlists: 1])
    }

    // The revision never goes back: clear() raises it, close() writes the retired journal one higher, and a new scope
    // starts at 0.
    func testTheRevisionNeverGoesBackAcrossClearAndClose() async throws {
        let auth = try authority(), storage = ClearScriptStorage(), name = try storageName(scope)
        let box = try AccountSyncOutbox(scope: scope, storage: storage)
        _ = try await box.adoptNow([.history: 5])
        _ = try await box.enqueue(target: historyTarget, value: view(1, 10), observedRevision: revision("1"), clearGeneration: 5, authority: auth, now: 1000)
        let cleared = try await box.clearWithState(); XCTAssertEqual(cleared.revision, 3); XCTAssertEqual(cleared.generations, [.history: 5])
        try await box.close()
        let stored = await storage.json(name, "outbox")
        XCTAssertEqual((stored?["revision"] as? NSNumber)?.int64Value, 4); XCTAssertEqual(stored?["retired"] as? Bool, true)
        do { _ = try await AccountSyncOutbox(scope: scope, storage: storage).clearStateSnapshot(); XCTFail("A closed scope was read") }
        catch { XCTAssertEqual(error as? AccountSyncError, .closed) }
        let next = try AccountSyncOutbox(scope: OfflineScope(server: scope.server, environment: scope.environment, account: "actor-a-next"), storage: storage)
        let fresh = try await next.clearStateSnapshot(); XCTAssertEqual(fresh.revision, 0)
    }

    // The ABA the apps hit reading generation, epoch and refusals in separate transactions: between two reads the
    // category is forgotten, learned again at the same value, refused and settled. Per-field reads see the same
    // generation and no refusal both times; the snapshot's revision tells the two states apart.
    func testTheRevisionTellsAnABAOfTheClearStateApart() async throws {
        let shared = OfflineFixtureDocumentStorage()
        let box = try AccountSyncOutbox(scope: scope, storage: shared), other = try AccountSyncOutbox(scope: scope, storage: shared)
        _ = try await box.adoptNow([.history: 5])
        let before = try await box.clearStateSnapshot()
        let generationsBefore = try await box.clearGenerations()
        _ = try await other.forgetClearGenerationWithState(.history)
        var epochs = try await other.clearEpochs()
        _ = try await other.adoptClearGenerations([.history: 5], epochs: epochs)
        _ = try await other.adoptClearGenerations([.history: 2], refused: .history, epochs: epochs)
        epochs = try await other.clearEpochs()
        let settled = try await other.adoptClearGenerations([.history: 5], epochs: epochs)
        let refusalsAfter = try await box.pendingLowerRefusals(), generationsAfter = try await box.clearGenerations()
        XCTAssertEqual(generationsBefore, before.generations); XCTAssertEqual(generationsAfter, before.generations)
        XCTAssertEqual(refusalsAfter, before.pendingRefusals, "Per-field reads see no change")
        let after = try await box.clearStateSnapshot()
        XCTAssertEqual(after, settled.state)
        XCTAssertEqual(after.generations, before.generations); XCTAssertEqual(after.pendingRefusals, before.pendingRefusals)
        XCTAssertEqual(after.revision, before.revision + 4, "Forget, relearn, refusal and settlement each raise the revision once")
        XCTAssertNotEqual(after, before)
    }

    // Flush and refresh hand the app the state each of their writes committed, when its clear state changed: a
    // lower refusal in a send's answer, a settlement in a read's answer. A write that leaves it unchanged calls
    // nothing.
    func testFlushAndRefreshReportTheClearStateTheyCommitted() async throws {
        let auth = try authority(), box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage()), one = revision("1")
        let other = AccountSyncTarget(kind: .history, id: "scene-b"), states = ClearStateLog()
        _ = try await box.adoptNow([.history: 5, .playlists: 1])
        _ = try await box.enqueue(target: historyTarget, value: view(1, 10), observedRevision: one, clearGeneration: 5, authority: auth, now: 1000)
        _ = try await box.flush(transport: { _ in throw AccountSyncTransportError(cleared: AccountSyncCleared(category: .history, generations: [.history: 2, .playlists: 1])) },
            authority: { auth }, clock: { 1001 }, onClearState: { await states.commit($0) })
        var reported = await states.committed, snapshot = try await box.clearStateSnapshot()
        XCTAssertEqual(reported, [snapshot]); XCTAssertEqual(snapshot.pendingRefusals, [AccountSyncLowerRefusal(category: .history, generation: 2, expectedHeld: 5, epoch: 1)])
        _ = try await box.refresh(target: other, transport: { _ in AccountSyncResult(clearGenerations: ["history": 5, "playlists": 1], status: .read, revision: one, value: ["server": .string("fresh")]) },
            authority: { auth }, clock: { 1002 }, onClearState: { await states.commit($0) })
        reported = await states.committed; snapshot = try await box.clearStateSnapshot()
        XCTAssertEqual(reported.count, 2); XCTAssertEqual(reported.last, snapshot); XCTAssertEqual(snapshot.pendingRefusals, [])
        XCTAssertGreaterThan(snapshot.revision, reported.first?.revision ?? .max)
        _ = try await box.refresh(target: other, transport: { _ in AccountSyncResult(clearGenerations: ["history": 5, "playlists": 1], status: .read, revision: one, value: ["server": .string("again")]) },
            authority: { auth }, clock: { 1003 }, onClearState: { await states.commit($0) })
        reported = await states.committed; XCTAssertEqual(reported.count, 2, "A write that left the clear state unchanged reported it")
    }

    // Writers on four helpers over one storage, starting from a version 2 journal an earlier SDK wrote, interleave
    // adoptions, forgets, lower refusals, settlements and confirmations while snapshots are read. The oracle is
    // independent of the helper: every journal payload the storage accepted, decoded from its JSON. Every returned
    // state and every snapshot is one of them, there is one per revision, and the revisions are exactly 0...n.
    func testEverySnapshotUnderConcurrentWritersIsACommittedState() async throws {
        let shared = RecordingJournalStorage(), log = ClearStateLog(), scope = self.scope, name = try storageName(scope)
        let seeded = try await shared.replace(scope: name, collection: "outbox", revision: 0,
            data: Data(#"{"version":2,"retired":false,"scope":{"server":"https://velvet.example","environment":"production","account":"actor-a"},"nextSequence":0,"lastTime":0,"entries":[],"generations":{"history":5,"playlists":5}}"#.utf8),
            payloads: [:], livePayloads: [])
        XCTAssertTrue(seeded)
        let seed = try AccountSyncOutbox(scope: scope, storage: shared)
        try await withThrowingTaskGroup(of: Void.self) { group in
            for worker in 0..<4 {
                group.addTask {
                    let box = try AccountSyncOutbox(scope: scope, storage: shared)
                    for step in 0..<40 {
                        let category: AccountSyncCategory = (step / 6 + worker) % 2 == 0 ? .history : .playlists
                        do {
                            let current = try await box.clearStateSnapshot(); await log.snapshot(current)
                            let held = current.generations[category]
                            switch (step + worker) % 6 {
                            case 0:
                                let adoption = try await box.adoptClearGenerations([category: (held ?? 0) + 1], epochs: current.epochs)
                                await log.commit(adoption.state!)
                            case 5:
                                await log.commit(try await box.forgetClearGenerationWithState(category).state)
                            case 1, 3:
                                guard let held, held > 0 else { continue }
                                let adoption = try await box.adoptClearGenerations([category: held - 1], refused: category, epochs: current.epochs)
                                await log.commit(adoption.state!)
                            case 4:
                                let adoption = try await box.adoptClearGenerations([category: held ?? 3], epochs: current.epochs)
                                await log.commit(adoption.state!)
                            default:
                                guard let refusal = current.pendingRefusals.first(where: { $0.category == category }) ?? current.pendingRefusals.first else { continue }
                                let confirmation = try await box.adoptConfirmedLowerGenerationWithState(refusal.category, refusal.generation,
                                    expectedHeld: refusal.expectedHeld, expectedEpoch: refusal.epoch)
                                await log.commit(confirmation.state)
                            }
                        } catch AccountSyncError.contention {}
                    }
                }
            }
            group.addTask {
                let reader = try AccountSyncOutbox(scope: scope, storage: shared)
                for _ in 0..<80 { await log.snapshot(try await reader.clearStateSnapshot()); await Task.yield() }
            }
            try await group.waitForAll()
        }
        var oracle: [UInt64: AccountSyncClearState] = [:]
        for data in await shared.accepted {
            let state = try independentState(data)
            if let known = oracle[state.revision] { XCTAssertEqual(known, state, "Two committed journals at revision \(state.revision)") }
            oracle[state.revision] = state
        }
        let last = try await seed.clearStateSnapshot(), committed = await log.committed, snapshots = await log.snapshots
        XCTAssertEqual(oracle[0]?.generations, [.history: 5, .playlists: 5], "The version 2 journal is not revision 0")
        XCTAssertTrue(oracle.values.contains { !$0.pendingRefusals.isEmpty }, "The run committed no pending lower refusal")
        XCTAssertTrue(oracle.values.contains { $0.generations.count < 2 }, "The run committed no forget")
        XCTAssertEqual(Set(oracle.keys), Set(0...last.revision), "A revision was skipped")
        for state in committed { XCTAssertEqual(oracle[state.revision], state, "A returned state that was never committed: \(state)") }
        for snapshot in snapshots + [last] { XCTAssertEqual(oracle[snapshot.revision], snapshot, "A snapshot that was never committed: \(snapshot)") }
        XCTAssertGreaterThan(last.revision, 40)
    }

    // The older call shapes of refresh and flush still bind onCleared, all labeled and (refresh)
    // with a trailing closure. (flush's trailing closure never bound onCleared: it binds admission, as before.)
    func testTheEarlierCallShapesOfRefreshAndFlushStillBindOnCleared() async throws {
        let auth = try authority(), box = try AccountSyncOutbox(scope: scope, storage: OfflineFixtureDocumentStorage()), one = revision("1"), calls = ClearedRecorder()
        let other = AccountSyncTarget(kind: .history, id: "scene-b"), value: [String: JSONValue] = ["server": .string("read")]
        _ = try await box.adoptNow([.history: 1, .playlists: 1])
        _ = try await box.refresh(target: other, transport: { _ in AccountSyncResult(clearGenerations: ["history": 2, "playlists": 1], status: .read, revision: one, value: value) },
            authority: { auth }, clock: { 1000 }, onCleared: { changes, dropped in await calls.record(changes, dropped) })
        _ = try await box.refresh(target: other, transport: { _ in AccountSyncResult(clearGenerations: ["history": 3, "playlists": 1], status: .read, revision: one, value: value) },
            authority: { auth }, clock: { 1001 }) { changes, dropped in await calls.record(changes, dropped) }
        _ = try await box.enqueue(target: playlistTarget, value: ["name": .string("A")], observedRevision: one, clearGeneration: 1, authority: auth, now: 1002)
        _ = try await box.flush(transport: { _ in throw AccountSyncTransportError(cleared: AccountSyncCleared(category: .playlists, generations: [.playlists: 2, .history: 3])) },
            authority: { auth }, clock: { 1002 }, maximum: 100, admission: nil, onAcknowledged: { _ in }, onLowerRefusal: { _ in },
            onCleared: { changes, dropped in await calls.record(changes, dropped) })
        let changes = await calls.calls.map(\.changes)
        XCTAssertEqual(changes, [[.history: 2], [.history: 3], [.playlists: 2]])
    }

    // A version 2 journal (an earlier SDK) is not upgraded by a write that changes nothing: a pending()
    // whose clock is not newer, an idle flush, a target snapshot, a resume with nothing suspended, a clear of an
    // empty journal, and a clock-only move. It stays version 2 without a revision; the first real change writes
    // version 3 and revision 1.
    func testAVersionTwoJournalStaysVersionTwoUntilARealChange() async throws {
        let auth = try authority(), storage = ClearScriptStorage(), name = try storageName(scope)
        let put = try await storage.replace(scope: name, collection: "outbox", revision: 0,
            data: Data(#"{"version":2,"retired":false,"scope":{"server":"https://velvet.example","environment":"production","account":"actor-a"},"nextSequence":0,"lastTime":5000,"entries":[],"generations":{"history":5}}"#.utf8),
            payloads: [:], livePayloads: [])
        XCTAssertTrue(put)
        let box = try AccountSyncOutbox(scope: scope, storage: storage)
        func unchanged(_ label: String) async {
            let json = await storage.json(name, "outbox")
            XCTAssertEqual(json?["version"] as? Int, 2, "\(label) upgraded the journal"); XCTAssertNil(json?["revision"], "\(label) wrote a revision")
        }
        _ = try await box.pending(authority: auth, now: 4000); await unchanged("pending with an older clock")
        _ = try await box.flush(transport: { _ in throw AccountSyncTransportError(.network) }, authority: { auth }, clock: { 4000 }); await unchanged("an idle flush")
        _ = try await box.snapshot(target: historyTarget, authority: auth, now: 4000); await unchanged("a target snapshot")
        try await box.resume(authority: auth, now: 4000); await unchanged("a resume with nothing suspended")
        let cleared = try await box.clearWithState(); XCTAssertEqual(cleared.revision, 0); await unchanged("a clear of an empty journal")
        _ = try await box.pending(authority: auth, now: 6000); await unchanged("a clock-only move")
        let snapshot = try await box.clearStateSnapshot(); XCTAssertEqual(snapshot.revision, 0); XCTAssertEqual(snapshot.generations, [.history: 5])
        let adoption = try await box.adoptClearGenerations([.playlists: 1], epochs: snapshot.epochs); XCTAssertEqual(adoption.state?.revision, 1)
        let json = await storage.json(name, "outbox")
        XCTAssertEqual(json?["version"] as? Int, 3); XCTAssertEqual((json?["revision"] as? NSNumber)?.int64Value, 1)
    }

    // The 8 MiB trim of observations is part of the change decision. The trim runs only above 8 MiB (a
    // journal of exactly 8 MiB is kept). A clock-only write that stays under the cap changes nothing; one that goes over
    // it drops the oldest observation, and that is a committed change: the revision rises once.
    func testAnObservationTrimAtTheByteCapIsACommittedChange() async throws {
        var policy = try authority().policy; policy.expiresAt = Date(timeIntervalSince1970: 4_102_444_800)
        let auth = AccountSyncAuthority(policy: policy, serverStorage: true)
        let storage = ClearScriptStorage(), name = try storageName(scope), cap = 8 * 1024 * 1024, read = revision("1")
        func journal(_ last: Int) -> Data {
            let observations = (0..<34).map { index in
                #"{"target":{"kind":"history","id":"scene-\#(index)"},"revision":"\#(read)","value":{"pad":"\#(String(repeating: "a", count: index == 33 ? last : 250_000))"},"valueKnown":true,"observedAt":\#(1000 + index)}"#
            }.joined(separator: ",")
            return Data(#"{"version":3,"revision":5,"retired":false,"scope":{"server":"https://velvet.example","environment":"production","account":"actor-a"},"nextSequence":0,"lastTime":1,"entries":[],"observations":[\#(observations)],"generations":{"history":5}}"#.utf8)
        }
        func put(_ data: Data) async throws {
            let record = try await storage.read(scope: name, collection: "outbox")
            let written = try await storage.replace(scope: name, collection: "outbox", revision: record.revision, data: data, payloads: [:], livePayloads: [])
            XCTAssertTrue(written)
        }
        func stored() async throws -> (size: Int, revision: Int64?, observations: Int) {
            let bytes = await storage.raw(name, "outbox"), json = await storage.json(name, "outbox"), raw = try XCTUnwrap(bytes)
            return (raw.count, (json?["revision"] as? NSNumber)?.int64Value, (json?["observations"] as? [Any])?.count ?? 0)
        }
        try await put(journal(100_000))
        let box = try AccountSyncOutbox(scope: scope, storage: storage)
        _ = try await box.pending(authority: auth, now: 1)
        // The helper's own encoding, 10 bytes under the cap.
        try await put(journal(100_000 + cap - 10 - (try await stored()).size))
        _ = try await box.pending(authority: auth, now: 1)
        var now = try await stored(); XCTAssertEqual(now.size, cap - 10); XCTAssertEqual(now.revision, 5)
        // lastTime 1 -> 100000: 5 bytes more, still under the cap.
        _ = try await box.pending(authority: auth, now: 100_000)
        now = try await stored(); XCTAssertEqual(now.size, cap - 5); XCTAssertEqual(now.revision, 5); XCTAssertEqual(now.observations, 34)
        // 7 bytes more (1000000000000): over the cap, so the oldest observation goes, and that is a change.
        _ = try await box.pending(authority: auth, now: 1_000_000_000_000)
        now = try await stored()
        XCTAssertLessThanOrEqual(now.size, cap); XCTAssertEqual(now.observations, 33); XCTAssertEqual(now.revision, 6, "A trim dropped an observation at the same revision")
        let snapshot = try await box.clearStateSnapshot(); XCTAssertEqual(snapshot.revision, 6)
    }

    // An empty version 2 journal exactly as an older SDK wrote it after clear()
    // and after purge(keepUnsentEdits: false), in Swift (`"observations":[]`, `"countedSessions":[]`) and in Kotlin
    // (also `"epochs":{}`, `"suspended":false`, `"lowerRefusals":[]`), is not upgraded by a clear or a purge that
    // finds nothing to remove, nor by a pending(): it stays version 2 without a revision.
    func testAnEmptyVersionTwoJournalFromThePreviousSDKSurvivesAnEmptyClearAndPurge() async throws {
        let auth = try authority(), name = try storageName(scope)
        let seeds = [("swift clear", #"{"generations":{"history":5,"playlists":1},"scope":{"environment":"production","account":"actor-a","server":"https:\/\/velvet.example"},"lastTime":1000,"retired":false,"version":2,"entries":[],"nextSequence":2,"observations":[],"countedSessions":[]}"#), ("swift purge", #"{"lastTime":2000,"nextSequence":2,"scope":{"server":"https:\/\/velvet.example","account":"actor-a","environment":"production"},"generations":{"history":5,"playlists":1},"version":2,"observations":[],"countedSessions":[],"entries":[],"retired":false}"#), ("kotlin clear", #"{"version":2,"retired":false,"scope":{"server":"https://velvet.example","environment":"production","account":"actor-a"},"nextSequence":2,"lastTime":1000,"entries":[],"observations":[],"countedSessions":[],"generations":{"history":5,"playlists":1},"epochs":{},"suspended":false,"lowerRefusals":[]}"#), ("kotlin purge", #"{"version":2,"retired":false,"scope":{"server":"https://velvet.example","environment":"production","account":"actor-a"},"nextSequence":2,"lastTime":2000,"entries":[],"observations":[],"countedSessions":[],"generations":{"history":5,"playlists":1},"epochs":{},"suspended":false,"lowerRefusals":[]}"#)]
        for (label, seed) in seeds {
            let storage = ClearScriptStorage()
            let put = try await storage.replace(scope: name, collection: "outbox", revision: 0, data: Data(seed.utf8), payloads: [:], livePayloads: [])
            XCTAssertTrue(put, label)
            let box = try AccountSyncOutbox(scope: scope, storage: storage)
            func unchanged(_ step: String) async {
                let json = await storage.json(name, "outbox")
                XCTAssertEqual(json?["version"] as? Int, 2, "\(label): \(step) upgraded the journal"); XCTAssertNil(json?["revision"], "\(label): \(step) wrote a revision")
            }
            let cleared = try await box.clearWithState(); XCTAssertEqual(cleared.revision, 0, label); await unchanged("an empty clear")
            try await box.purge(policy: nil, now: 3000, keepUnsentEdits: false); await unchanged("an empty purge")
            _ = try await box.pending(authority: auth, now: 500); await unchanged("pending")
            let snapshot = try await box.clearStateSnapshot()
            XCTAssertEqual(snapshot, AccountSyncClearState(revision: 0, generations: [.history: 5, .playlists: 1], epochs: zeroEpochs, pendingRefusals: []), label)
        }
    }
}
#endif
