import Foundation
#if canImport(CryptoKit)
import CryptoKit

public enum OfflineDownloadError: String, Error, Codable, Sendable {
    case invalid, closed, corrupt, contention, clock, denied, quota, unavailable, identity
    case network, authentication, permission, server, range, integrity, storage, expired, authorization
    /// Another download manager already owns this storage namespace in this process.
    case alreadyOpen
    /// A manager operation was called from inside one of its own status or issue callbacks.
    case reentrantOperation
    /// The transport refused an answer made for another account than the one signed in.
    case accountMismatch
}
/// Runs the app's invalidation callbacks for reader timers: at most four at a time, the rest
/// queued in order (never dropped), so callbacks that block cannot grow threads without bound.
final class OfflineCallbackQueue: @unchecked Sendable {
    static let shared = OfflineCallbackQueue()
    private let queue: OperationQueue
    private init() { queue = OperationQueue(); queue.name = "velvet-offline-invalidated"; queue.maxConcurrentOperationCount = 4 }
    func run(_ body: @escaping @Sendable () -> Void) { queue.addOperation(body) }
}
/// A flag set once, read from any thread.
final class OfflineRetirement: @unchecked Sendable {
    private let lock = NSLock()
    private var value = false
    func set() { lock.lock(); value = true; lock.unlock() }
    var isSet: Bool { lock.lock(); defer { lock.unlock() }; return value }
}
/// One download manager per storage namespace (`OfflineDocumentStorage.offlineNamespace` and the
/// scope) in a process. A second construction throws `alreadyOpen` until the first is retired
/// (`retire`, `close`, or the session's) or released.
final class OfflineDownloadRegistry: @unchecked Sendable {
    static let shared = OfflineDownloadRegistry()
    private final class Entry { weak var manager: AnyObject?; init(_ manager: AnyObject) { self.manager = manager } }
    private let lock = NSLock()
    private var entries: [String: Entry] = [:]
    func claim(_ key: String, _ manager: AnyObject) -> Bool {
        lock.lock(); defer { lock.unlock() }
        if entries[key]?.manager != nil { return false }
        entries[key] = Entry(manager); return true
    }
    func release(_ key: String, _ manager: AnyObject?) {
        lock.lock(); defer { lock.unlock() }
        if let entry = entries[key], entry.manager == nil || entry.manager === manager { entries[key] = nil }
    }
}
public enum OfflineDownloadState: String, Codable, Sendable { case queued, downloading, paused, failed, complete, expired, denied, renewalRequired }
public enum OfflinePlaybackMode: String, Sendable { case theater, immersive, passthrough, mixedReality }
public struct OfflineDownloadStatus: Sendable {
    public let id: String
    public let media: OfflineMediaIdentity
    public let state: OfflineDownloadState
    public let downloadedBytes: Int64
    public let expiresAt: Int64
    public let failure: OfflineDownloadError?
    public let scene: CanonicalScene?
    /// When the held offline playback grant ends (epoch ms); nil without one. Local
    /// playback needs a grant; refresh it online with `refreshPlaybackGrants`.
    public let playbackGrantExpiresAt: Int64?
}
/// A grant's state as the server reports it (`checkOfflinePlaybackGrants`). Map any
/// other value to `unknown`.
public enum OfflinePlaybackGrantState: String, Sendable { case active, revoked, expired, unknown }
/// Calls the generated status operation for this installation's grant ids.
public typealias OfflinePlaybackGrantStatusCheck = @Sendable (_ installationId: String, _ grantIds: [String]) async throws -> [String: OfflinePlaybackGrantState]
/// Calls the generated issue operation (`issueOfflinePlaybackGrant`) and returns its token.
public typealias OfflinePlaybackGrantIssuer = @Sendable (_ media: OfflineMediaIdentity, _ installationId: String) async throws -> String
public struct OfflineDownloadRequest: Sendable {
    public let media: OfflineMediaIdentity
    public let offset: Int64
    public let length: Int
    public let etag: String?
}
/// One bounded range (at most four MiB). The HTTP adapter must enforce its size
/// while receiving, before buffering an ignored Range response.
public struct OfflineDownloadResponse: Sendable {
    public let status: Int
    public let contentRange: String?
    public let contentLength: Int64?
    public let etag: String?
    public let data: Data
    public init(status: Int, contentRange: String?, contentLength: Int64?, etag: String?, data: Data) {
        self.status = status; self.contentRange = contentRange; self.contentLength = contentLength; self.etag = etag; self.data = data
    }
}
public typealias OfflineDownloadTransport = @Sendable (OfflineDownloadRequest) async throws -> OfflineDownloadResponse
/// Supply a current thread-safe policy snapshot for the exact library. Reconcile
/// new policies on receipt. Missing or expired policy stops network work; local
/// bytes then play only under the download's offline playback grant. A fresh
/// policy that disallows offline downloads purges the files.
public typealias OfflineDownloadAuthority = @Sendable (String) -> EffectiveClientPolicy?

/// Opaque admitted bytes. Connect onInvalidated to stopping the platform player.
/// No local admission exposes a bearer or a remote playback URL.
public struct OfflineLocalMedia: Sendable {
    public let progress: OfflineProgressPermit?
    public let media: OfflineMediaIdentity
    public let sizeBytes: Int64
    public let expiresAt: Int64
    public let scene: CanonicalScene?
    private let reader: @Sendable (Int64, Int) async throws -> Data
    private let closer: @Sendable () async -> Void
    fileprivate init(progress: OfflineProgressPermit?, media: OfflineMediaIdentity, expiresAt: Int64, scene: CanonicalScene?, reader: @escaping @Sendable (Int64, Int) async throws -> Data, closer: @escaping @Sendable () async -> Void) {
        self.progress = progress
        self.media = media; self.sizeBytes = media.sizeBytes; self.expiresAt = expiresAt; self.scene = scene; self.reader = reader; self.closer = closer
    }
    public func read(offset: Int64, length: Int) async throws -> Data { try await reader(offset, length) }
    public func close() async { await closer() }
}

/// Preserve the server's rendering metadata for the exact signed resource.
enum OfflineSceneSelection {
    static func select(_ scene: CanonicalScene, media: OfflineMediaIdentity) throws -> CanonicalScene {
        guard try JSONEncoder().encode(scene).count <= 512 * 1024, !scene.title.isEmpty, scene.title.unicodeScalars.count <= 500 else { throw OfflineDownloadError.invalid }
        let editions = scene.editions.filter { $0.id.uuidString.lowercased() == media.editionId.lowercased() }
        let presentations = editions.first?.presentations.filter { $0.id.uuidString.lowercased() == media.presentationId.lowercased() } ?? []
        let renditions = presentations.first?.renditions.filter { $0.id.uuidString.lowercased() == media.renditionId.lowercased() } ?? []
        guard scene.id.uuidString.lowercased() == media.sceneId.lowercased(), scene.library.id.uuidString.lowercased() == media.libraryId.lowercased(),
            editions.count == 1, presentations.count == 1, renditions.count == 1,
            renditions[0].blob.sha256 == media.sha256, renditions[0].blob.sizeBytes == media.sizeBytes else { throw OfflineDownloadError.identity }
        var value = scene, edition = editions[0], presentation = presentations[0]
        presentation.renditions = renditions; edition.presentations = [presentation]; value.editions = [edition]
        return value
    }
}

/// SDK-owned managed originals. Apps provide protected storage, transport,
/// scheduling and player adapters. All times are epoch milliseconds.
public actor OfflineDownloadManager {
    private struct Chunk: Codable, Sendable { let id: String; let size: Int; let sha256: String }
    private struct Limits: Codable, Sendable { let width: Int64; let height: Int64; let bitrate: Int64 }
    private struct Job: Codable, Sendable {
        let id: String
        let media: OfflineMediaIdentity
        var scene: CanonicalScene? = nil
        var token: String
        var state: OfflineDownloadState
        var chunks: [Chunk] = []
        var etag: String?
        var authorizedAt: Int64
        var expiresAt: Int64
        var permissions: OfflinePlaybackPermissions
        var limits: Limits
        var lease: String?
        var leaseUntil: Int64 = 0
        var failure: OfflineDownloadError?
        // The offline playback grant (verified when attached) and its id and times in ms.
        var grant: String? = nil
        var grantId: String? = nil
        var grantExpiresAt: Int64? = nil
        var grantRefreshAt: Int64? = nil
        /// Set by a revoked answer and never cleared: the job's bytes are gone and it takes no
        /// grant again. Downloading the media again makes a new job.
        var revoked: Bool? = nil
        mutating func dropGrant() { grant = nil; grantId = nil; grantExpiresAt = nil; grantRefreshAt = nil }
        mutating func revoke() {
            dropGrant(); revoked = true; state = .denied; failure = .authorization; scene = nil
            chunks.removeAll(); etag = nil; lease = nil; leaseUntil = 0
        }
    }
    private struct Document: Codable, Sendable {
        var version = 1
        var retired = false
        let scope: OfflineScope
        var lastTime: Int64 = 0
        var context: OfflineAuthorizationContext?
        var jobs: [Job] = []
        /// The random id playback grants are bound to; created on first use.
        var installationId: String?
        /// Revoked grant ids and their expiry (ms), kept until then: no job attaches them again,
        /// across restarts, renewals and new jobs for the same media.
        var revokedGrants: [String: Int64]? = nil
        /// The validation fence: grant ids whose status request is out or whose answer is not
        /// written yet. An entry goes only in the write that records its grant's answer, when a
        /// request its owner sent fails, or once the grant has expired. A grant under an entry
        /// another owner wrote (a process that exited, or whose answer write failed) is unplayable
        /// and cannot be attached until an answer about it is written, so a crash or a failed
        /// write cannot restore a grant the server already reported revoked.
        var validating: [String: Fence]? = nil
    }
    /// A fence entry: the job that held the grant, the grant's expiry (ms) and the owner (a random
    /// id per manager instance) that wrote it.
    private struct Fence: Codable, Sendable { let job: String; let expiresAt: Int64; let owner: String }
    private struct Reader: Sendable {
        var job: Job
        let mode: OfflinePlaybackMode
        let onInvalidated: @Sendable () -> Void
        var task: Task<Void, Never>?
        var buffered: [String: Data] = [:]
        var bufferOrder: [String] = []
    }
    private static let chunkBytes = 4 * 1024 * 1024
    private let scope: OfflineScope
    private let name: String
    private let storage: any OfflineDocumentStorage
    private let clock: @Sendable () -> Int64
    private let maximumBytes: Int64
    private let maximumItems: Int
    private let account: OfflineAccountPin
    private let configuredInstallation: String?
    private var retired = false
    private var lastObserved: Int64 = 0
    private var knownContext: OfflineAuthorizationContext?
    private var requests: [String: (id: String, task: Task<OfflineDownloadResponse, Error>)] = [:]
    private var readers: [String: Reader] = [:]
    /// Jobs a revoked answer has reached in this process. Set the moment the answer returns,
    /// before any gate or storage call, and never cleared: a revoked job never plays again.
    private var revokedJobs: Set<String> = []
    /// Revoked grants (id to expiry ms) whose tombstone and job deletion are not written yet.
    /// Written under the state gate by every refresh, reconcile and list until it succeeds.
    private var pendingRevocations: [String: (job: String, expiresAt: Int64)] = [:]
    /// Grants answered `expired` or `unknown`, or left out of an answer (id to expiry ms). They
    /// stop playing at once, until the drop is written; the bytes stay for a new grant.
    private var droppedGrants: [String: Int64] = [:]
    private var pendingDrops: [String: String] = [:]
    /// Revoked grant ids (to expiry ms), set with `revokedJobs`: any job holding one is denied,
    /// whichever job the answer was about (a job canceled and re-added under the same grant).
    private var revokedGrantIds: [String: Int64] = [:]
    /// This manager's fence owner id, decided inside the write that adds an entry. Its own entries
    /// stay playable here while its request is out; `unvalidated` is every entry another owner wrote.
    private let fenceOwner = UUID().uuidString.lowercased()
    /// The most grant ids one status request carries (the server's limit for `checkOfflinePlaybackGrants`).
    static let statusBatchLimit = 1000
    private var unvalidated: Set<String> = []
    /// Answered grants whose fence entries the next write clears together with the answers, and
    /// grants of a failed request whose entries it clears only if this manager wrote them.
    private var pendingClears: Set<String> = []
    private var pendingOwnClears: Set<String> = []
    /// Set by `retire`; a timer callback still queued then is not delivered.
    private let retirement = OfflineRetirement()
    /// Every grant-state change (writing answers, attaching a grant, public reconciles) takes
    /// the state gate; it is never held across a status or issue call. Refreshes also take the
    /// refresh gate, so they never overlap. Neither is taken by applying an answer in memory,
    /// by an open reader's expiry timer or by its per-read check.
    private enum Gate: Hashable { case state, refresh }
    private var busyGates: Set<Gate> = []
    private var gateWaiters: [Gate: [CheckedContinuation<Void, Never>]] = [:]
    private func enter(_ gate: Gate) async {
        if !busyGates.contains(gate) { busyGates.insert(gate); return }
        await withCheckedContinuation { gateWaiters[gate, default: []].append($0) } // Ownership is handed over on resume.
    }
    private func leave(_ gate: Gate) {
        if var waiters = gateWaiters[gate], !waiters.isEmpty { let next = waiters.removeFirst(); gateWaiters[gate] = waiters; next.resume() }
        else { busyGates.remove(gate) }
    }
    /// Set while this manager runs a status or issue callback, in that callback's task (and the
    /// child tasks it inherits to). Any operation called there throws `reentrantOperation`.
    @TaskLocal static var callbackOwner: ObjectIdentifier?
    /// Callbacks running now, whatever task they hop to. A refresh started while one runs,
    /// from any task, throws `reentrantOperation` instead of waiting on the refresh gate.
    private var callbacksActive = 0
    private func rejectReentry() throws { if Self.callbackOwner == ObjectIdentifier(self) { throw OfflineDownloadError.reentrantOperation } }
    private func callback<T: Sendable>(_ body: @Sendable () async throws -> T) async throws -> T {
        callbacksActive += 1; defer { callbacksActive -= 1 }
        return try await Self.$callbackOwner.withValue(ObjectIdentifier(self)) { try await body() }
    }
    private func isRevoked(_ job: Job) -> Bool { job.revoked == true || revokedJobs.contains(job.id) }
    /// Whether the job may not play now: revoked, or its grant was dropped by an answer.
    private func denied(_ job: Job) -> Bool {
        isRevoked(job) || job.grantId.map { revokedGrantIds[$0] != nil || droppedGrants[$0] != nil || unvalidated.contains($0) } ?? false
    }
    /// Whether the job is revoked or holds a revoked grant: it may not play or download.
    private func revokedGrant(_ job: Job) -> Bool { isRevoked(job) || job.grantId.map { revokedGrantIds[$0] != nil } ?? false }
    private let registryKey: String
    /// `account` is the session's account pin. `installationId`, when given, is the
    /// random lowercase UUID playback grants are bound to; otherwise one is created
    /// and kept in the downloads document. Changing it drops held playback grants.
    public init(scope: OfflineScope, storage: any OfflineDocumentStorage,
        clock: @escaping @Sendable () -> Int64 = { Int64(Date().timeIntervalSince1970 * 1000) }, maximumBytes: Int64 = 64 * 1024 * 1024 * 1024, maximumItems: Int = 100,
        account: OfflineAccountPin = OfflineAccountPin(), installationId: String? = nil) throws {
        guard var parts = URLComponents(string: scope.server), let scheme = parts.scheme?.lowercased(), ["http", "https"].contains(scheme),
              let host = parts.host, !host.isEmpty, parts.user == nil, parts.password == nil, parts.query == nil, parts.fragment == nil,
              !scope.account.isEmpty, scope.account.utf16.count <= 2048, ["production", "demo"].contains(scope.environment),
              (1...512 * 1024 * 1024 * 1024).contains(maximumBytes), (1...1000).contains(maximumItems),
              installationId.map(OfflineAuthorization.uuid) ?? true else { throw OfflineDownloadError.invalid }
        self.account = account; configuredInstallation = installationId
        parts.scheme = scheme; parts.host = host.lowercased()
        if scheme == "https" && parts.port == 443 || scheme == "http" && parts.port == 80 { parts.port = nil }
        while parts.path.hasSuffix("/") { parts.path.removeLast() }
        guard let server = parts.string else { throw OfflineDownloadError.invalid }
        self.scope = OfflineScope(server: server, environment: scope.environment, account: scope.account)
        name = String(decoding: try JSONEncoder().encode([server, scope.environment, scope.account]), as: UTF8.self)
        self.storage = storage; self.clock = clock; self.maximumBytes = maximumBytes; self.maximumItems = maximumItems
        registryKey = storage.offlineNamespace + "\u{0}" + name
        guard OfflineDownloadRegistry.shared.claim(registryKey, self) else { throw OfflineDownloadError.alreadyOpen }
    }
    deinit { OfflineDownloadRegistry.shared.release(registryKey, nil) }
    /// Pin only the independently authenticated context, never a token-provided key.
    public func pinContext(_ context: OfflineAuthorizationContext, authority: @escaping OfflineDownloadAuthority) async throws {
        try rejectReentry()
        guard context.version == .v1, context.environment.rawValue == scope.environment, hex(context.serverId), hex(context.subject),
              (1...2592000).contains(context.maximumLifetimeSeconds), context.publicKey.utf8.count <= 2048 else { throw OfflineDownloadError.identity }
        let base = context.publicKey.replacingOccurrences(of: "-", with: "+").replacingOccurrences(of: "_", with: "/")
        guard let der = Data(base64Encoded: base + String(repeating: "=", count: (4 - base.count % 4) % 4)), hash(der) == context.serverId else { throw OfflineDownloadError.identity }
        _ = try P256.Signing.PublicKey(derRepresentation: der)
        // The context's account is this session's account; another one is refused.
        guard try await account.bindDurably(context.subject) else { throw OfflineDownloadError.identity }
        if let knownContext, knownContext != context { invalidate() }
        let changed = try await mutate { document, _ in
            let changed = document.context != nil && document.context != context
            if changed { document.jobs.removeAll() }
            document.context = context; return changed
        }
        if changed { invalidate() }
        try await reconcile(authority: authority)
    }
    public func add(media: OfflineMediaIdentity, token: String, authority: @escaping OfflineDownloadAuthority, scene: CanonicalScene? = nil) async throws -> String {
        try rejectReentry()
        let selection = try scene.map { try OfflineSceneSelection.select($0, media: media) }
        let snapshot = try await document()
        guard let context = snapshot.context else { throw OfflineDownloadError.identity }
        let grant = try OfflineAuthorization.verify(token: token, trusted: context, media: media, now: clock() / 1000, lastObservedTime: snapshot.lastTime / 1000)
        guard grant.exp <= 9_007_199_254_740 else { throw OfflineDownloadError.invalid }
        return try await mutate { document, now in
            guard document.context == context else { throw OfflineDownloadError.identity }
            let policy = try networkPolicy(media.libraryId, authority, now)
            if let index = document.jobs.firstIndex(where: { $0.media == media }) {
                // A revoked job is never resumed: downloading the media again makes a new job,
                // and the revoked grant stays refused for it too.
                if isRevoked(document.jobs[index]) { document.jobs.remove(at: index) }
                else { if let selection { document.jobs[index].scene = selection }; return document.jobs[index].id }
            }
            try reserve(document, media, policy)
            guard document.jobs.count < 1000 else { throw OfflineDownloadError.quota }
            let id = UUID().uuidString.lowercased()
            document.jobs.append(Job(id: id, media: media, scene: selection, token: token, state: .queued, authorizedAt: grant.iat * 1000,
                expiresAt: min(grant.exp * 1000, grant.iat * 1000 + policy.rules.downloadRetentionHours * 3600000), permissions: grant.permissions, limits: limits(policy)))
            return id
        }
    }
    public func renew(id: String, token: String, authority: @escaping OfflineDownloadAuthority) async throws {
        try rejectReentry()
        let snapshot = try await document(), old = try job(snapshot, id)
        guard !isRevoked(old) else { throw OfflineDownloadError.denied }
        guard let context = snapshot.context else { throw OfflineDownloadError.identity }
        let grant = try OfflineAuthorization.verify(token: token, trusted: context, media: old.media, now: clock() / 1000, lastObservedTime: snapshot.lastTime / 1000)
        guard grant.exp <= 9_007_199_254_740 else { throw OfflineDownloadError.invalid }
        try await mutate { document, now in
            let index = try index(document, id)
            guard !isRevoked(document.jobs[index]) else { throw OfflineDownloadError.denied }
            let policy = try networkPolicy(document.jobs[index].media.libraryId, authority, now)
            guard document.context == context, document.jobs[index].token == old.token else { throw OfflineDownloadError.identity }
            try reserve(document, old.media, policy, replacing: id)
            if document.jobs[index].state == .downloading { document.jobs[index].state = .paused; document.jobs[index].lease = nil; document.jobs[index].leaseUntil = 0 }
            document.jobs[index].token = token; document.jobs[index].authorizedAt = grant.iat * 1000
            document.jobs[index].expiresAt = min(grant.exp * 1000, grant.iat * 1000 + policy.rules.downloadRetentionHours * 3600000)
            document.jobs[index].permissions = grant.permissions; document.jobs[index].limits = limits(policy)
            if document.jobs[index].state == .renewalRequired { document.jobs[index].state = received(document.jobs[index]) == old.media.sizeBytes ? .complete : .paused }
            if [.expired, .denied].contains(document.jobs[index].state) { document.jobs[index].state = .paused; document.jobs[index].failure = nil }
        }
        abortRequests(id); try await reconcile(authority: authority)
    }
    /// Ids, state and progress. The catalog snapshot (`scene`: title, library, renditions)
    /// is included while `authority` gives a fresh policy for the job's library that allows
    /// offline storage, or while the job holds an unexpired playback grant (the grant
    /// authorizes playing that one rendition, and the player needs its geometry); else nil.
    public func list(authority: OfflineDownloadAuthority? = nil) async throws -> [OfflineDownloadStatus] {
        try rejectReentry()
        await enter(.state); defer { leave(.state) }
        try await writeRevocations()
        try await sweep(authority)
        let now = clock()
        return try await document().jobs.map { job in
            let playable = holdsGrant(job, now) && !denied(job) && job.state == .complete
            let shown = (authority.flatMap { $0(job.media.libraryId) }.map { fresh($0, now) && $0.rules.offlineStorageAllowed } ?? false) || holdsGrant(job, now) && !denied(job)
            return OfflineDownloadStatus(id: job.id, media: job.media, state: job.state, downloadedBytes: received(job), expiresAt: job.expiresAt, failure: job.failure,
                scene: shown && !isRevoked(job) ? job.scene : nil, playbackGrantExpiresAt: playable ? job.grantExpiresAt : nil)
        }
    }
    /// The random id this account's playback grants are bound to on this device. Send it
    /// with `issueOfflinePlaybackGrant` and `checkOfflinePlaybackGrants`.
    public func installationId() async throws -> String {
        try rejectReentry()
        return try await currentInstallation()
    }
    private func currentInstallation() async throws -> String { try await mutate { document, _ in document.installationId ?? "" } }
    /// Verifies a playback grant from `issueOfflinePlaybackGrant` against the pinned context,
    /// this installation and the job's exact media, and keeps it with the job.
    public func attachPlaybackGrant(id: String, token: String) async throws {
        try rejectReentry()
        await enter(.state); defer { leave(.state) }
        try await attachLocked(id: id, token: token)
    }
    /// Refuses a revoked, denied or expired job, and a grant that was revoked (durably or in
    /// memory) or is under another owner's fence (its answer is still owed), whichever job it is
    /// offered to.
    private func attachRefused(_ document: Document, _ job: Job, _ grantId: String) -> Bool {
        isRevoked(job) || [.denied, .expired].contains(job.state) || document.revokedGrants?[grantId] != nil || pendingRevocations[grantId] != nil || revokedGrantIds[grantId] != nil
            || document.validating?[grantId].map { $0.owner != fenceOwner } == true
    }
    private func attachLocked(id: String, token: String) async throws {
        let snapshot = try await document(), current = try job(snapshot, id)
        guard let context = snapshot.context, let installation = snapshot.installationId else { throw OfflineDownloadError.identity }
        let grant = try OfflineAuthorization.verifyPlaybackGrant(token: token, trusted: context, media: current.media, installationId: installation,
            now: clock() / 1000, lastObservedTime: snapshot.lastTime / 1000)
        guard grant.exp <= 9_007_199_254_740 else { throw OfflineDownloadError.invalid }
        guard !attachRefused(snapshot, current, grant.jti) else { throw OfflineDownloadError.denied }
        let updated = try await mutate { document, _ in
            let index = try index(document, id)
            guard document.context == context, document.installationId == installation, document.jobs[index].media == current.media else { throw OfflineDownloadError.identity }
            // Checked again where the grant is stored.
            guard !attachRefused(document, document.jobs[index], grant.jti) else { throw OfflineDownloadError.denied }
            document.jobs[index].grant = token; document.jobs[index].grantId = grant.jti; document.jobs[index].grantExpiresAt = grant.exp * 1000
            document.jobs[index].grantRefreshAt = (grant.iat + (grant.exp - grant.iat) / 2) * 1000
            return document.jobs[index]
        }
        // A dropped grant attached again plays until the next answer about it.
        droppedGrants[grant.jti] = nil; pendingDrops[grant.jti] = nil
        // A revocation that returned while the write was out stops the job here too.
        if denied(updated) { invalidate(id: id); throw OfflineDownloadError.denied }
        for key in readers.keys where readers[key]?.job.id == id { readers[key]?.job = updated }
    }
    /// Run whenever the device is online. Asks the server about every held grant.
    ///
    /// Before the request, the grants asked about are added to a validation fence (no fence, no
    /// request; the refresh fails). Fenced grants no job holds any more are asked about too, in
    /// requests of at most 1000 ids, each batch written before the next is sent. An
    /// entry goes only in the write that records its answer, after a failed request of the manager
    /// that wrote it, or when its grant expires. An entry another manager instance wrote keeps its
    /// grant unplayable and refused for attaching until an answer about it is written.
    ///
    /// A `revoked` answer is terminal for the download and follows the grant (every reader of it,
    /// in any job, stops): the moment the answer returns, before
    /// any lock or storage call, the job stops playing and downloading. Then a tombstone for the
    /// grant is written and the job's bytes are deleted (state `denied`, failure `authorization`);
    /// a failed write is retried by every later refresh, reconcile and list. The job never takes
    /// a grant again, and the revoked grant is refused for any job until it expires, across
    /// restarts. Downloading the media again makes a new job.
    ///
    /// An `expired` or `unknown` answer, or a grant a successful answer leaves out, drops that
    /// grant: its readers stop at once, the bytes stay, and a new grant makes them playable.
    /// A failed status call changes nothing.
    ///
    /// Then asks for a new grant for every download that has none or is past its refresh time,
    /// while a fresh policy for its library allows offline downloads. A grant issued here plays
    /// until the next successful status check, even if the server revoked it meanwhile.
    ///
    /// Neither callback holds any manager lock, so `open`, `list` and `attachPlaybackGrant` keep
    /// working while a request is out; refreshes do not overlap. The callbacks must not call back
    /// into this manager or its session: from the callback's own task any operation throws
    /// `reentrantOperation`, and a refresh started from any task while a callback runs throws it
    /// too. Every download is attempted; the first failure is thrown.
    public func refreshPlaybackGrants(status: @escaping OfflinePlaybackGrantStatusCheck, issue: @escaping OfflinePlaybackGrantIssuer, authority: @escaping OfflineDownloadAuthority) async throws {
        try rejectReentry()
        guard callbacksActive == 0 else { throw OfflineDownloadError.reentrantOperation }
        await enter(.refresh); defer { leave(.refresh) }
        var failure: Error?
        var asked: [(job: String, grant: String, expiresAt: Int64, orphan: Bool)] = []
        let installation: String
        do {
            await enter(.state); defer { leave(.state) }
            try await writeRevocations()
            try await sweep(authority)
            installation = try await currentInstallation()
            // Grants under another owner's fence are asked about too: only an answer lifts it. So are
            // fenced grants no job holds any more (canceled, replaced): their answer is still owed.
            let snapshot = try await document()
            asked = snapshot.jobs.compactMap { job in
                guard !isRevoked(job), let grant = job.grantId, revokedGrantIds[grant] == nil, droppedGrants[grant] == nil else { return nil }
                return (job: job.id, grant: grant, expiresAt: job.grantExpiresAt ?? 0, orphan: false)
            }
            let held = Set(asked.map(\.grant))
            asked += (snapshot.validating ?? [:]).filter { !held.contains($0.key) && revokedGrantIds[$0.key] == nil && droppedGrants[$0.key] == nil && pendingClears.contains($0.key) == false }
                .sorted { $0.key < $1.key }.map { (job: $0.value.job, grant: $0.key, expiresAt: $0.value.expiresAt, orphan: true) }
            if !asked.isEmpty { try await writeFence(asked) }
        }
        // At most `statusBatchLimit` distinct ids per request (the server refuses more). Each batch's
        // answers are written, with its fence removals, before the next batch is sent; a failed batch
        // keeps its unanswered entries (another owner's) and the batches that succeeded still apply.
        var grants: [String] = [], seen: Set<String> = []
        for item in asked where seen.insert(item.grant).inserted { grants.append(item.grant) }
        for start in stride(from: 0, to: grants.count, by: Self.statusBatchLimit) {
            // A retired manager sends no further batch; their fence entries stay unanswered.
            guard !retired else { failure = failure ?? OfflineDownloadError.closed; break }
            let batch = Array(grants[start..<min(start + Self.statusBatchLimit, grants.count)]), members = Set(batch)
            do {
                let reported = try await callback { try await status(installation, batch) }
                // Applied in memory first: no gate, no storage call.
                for item in asked where members.contains(item.grant) {
                    switch reported[item.grant] ?? .unknown {
                    case .revoked where item.orphan:
                        // No job holds it any more: the grant is refused, no job is revoked by id.
                        revokedGrantIds[item.grant] = item.expiresAt; pendingRevocations[item.grant] = (job: "", expiresAt: item.expiresAt)
                        invalidate(grant: item.grant)
                    case .revoked:
                        revokedGrantIds[item.grant] = item.expiresAt; revokedJobs.insert(item.job)
                        pendingRevocations[item.grant] = (job: item.job, expiresAt: item.expiresAt)
                        abortRequests(item.job); invalidate(id: item.job); invalidate(grant: item.grant)
                    case .active: break
                    case .expired, .unknown:
                        droppedGrants[item.grant] = item.expiresAt; if !item.orphan { pendingDrops[item.grant] = item.job }
                        invalidate(grant: item.grant)
                    }
                    pendingClears.insert(item.grant)
                }
            } catch {
                // Nothing was learned: entries this manager wrote go; another owner's stay.
                failure = failure ?? error; pendingOwnClears.formUnion(batch)
            }
            do { await enter(.state); defer { leave(.state) }; try await writeRevocations() } catch { failure = failure ?? error }
        }
        // New grants are asked for outside every lock, and stored one by one under the state gate.
        var due: [Job] = []
        do {
            await enter(.state); defer { leave(.state) }
            try await writeRevocations()
            try await sweep(authority)
            let now = clock()
            due = try await document().jobs.filter { job in
                guard ![.denied, .expired].contains(job.state), !isRevoked(job), job.grant == nil || denied(job) || (job.grantRefreshAt ?? 0) <= now,
                      let policy = authority(job.media.libraryId), fresh(policy, now), permitted(policy) else { return false }
                return true
            }
        } catch { failure = failure ?? error }
        for job in due {
            // A retired manager asks for no further grant, so none is issued after a sign-out's revocation.
            guard !retired else { failure = failure ?? OfflineDownloadError.closed; break }
            do {
                let token = try await callback { try await issue(job.media, installation) }
                await enter(.state); defer { leave(.state) }
                try await attachLocked(id: job.id, token: token)
            } catch { failure = failure ?? error }
        }
        if let failure { throw failure }
    }
    public func pause(id: String) async throws {
        try rejectReentry()
        abortRequests(id)
        try await mutate { document, _ in
            let index = try index(document, id)
            if [.queued, .downloading, .failed].contains(document.jobs[index].state) { document.jobs[index].state = .paused; document.jobs[index].lease = nil; document.jobs[index].leaseUntil = 0 }
        }
    }
    public func retry(id: String, authority: @escaping OfflineDownloadAuthority) async throws {
        try rejectReentry()
        try await reconcile(authority: authority)
        try await mutate { document, now in
            let index = try index(document, id)
            guard !isRevoked(document.jobs[index]) else { throw OfflineDownloadError.denied }
            _ = try networkPolicy(document.jobs[index].media.libraryId, authority, now)
            guard [.queued, .paused, .failed].contains(document.jobs[index].state) else { throw OfflineDownloadError.unavailable }
            document.jobs[index].state = .queued; document.jobs[index].failure = nil; document.jobs[index].lease = nil; document.jobs[index].leaseUntil = 0
        }
    }
    /// Removes the job and its bytes. A revoked grant's tombstone stays until the grant expires.
    public func cancel(id: String) async throws {
        try rejectReentry()
        await enter(.state); defer { leave(.state) }
        abortRequests(id); invalidate(id: id)
        try await writeRevocations()
        try await mutate(ignoreClock: true) { document, _ in document.jobs.removeAll { $0.id == id } }
    }
    /// Writes what answers decided: a tombstone for every revoked grant (kept until it expires),
    /// every revoked job marked revoked with its bytes deleted, and every dropped grant removed
    /// from the job still holding it. Pending entries stay, and keep blocking, while the write fails.
    private func writeRevocations() async throws {
        let revocations = pendingRevocations, drops = pendingDrops, clears = pendingClears, ownClears = pendingOwnClears
        let now = clock()
        droppedGrants = droppedGrants.filter { $0.value > now }; revokedGrantIds = revokedGrantIds.filter { $0.value > now }
        guard !revocations.isEmpty || !drops.isEmpty || !clears.isEmpty || !ownClears.isEmpty else { return }
        let owner = fenceOwner
        try await mutate { document, now in
            // The answers and the lifting of their fence entries are one write.
            for grant in clears { document.validating?[grant] = nil }
            for grant in ownClears where document.validating?[grant]?.owner == owner { document.validating?[grant] = nil }
            if document.validating?.isEmpty == true { document.validating = nil }
            var tombstones = (document.revokedGrants ?? [:]).filter { $0.value > now }
            for (grant, revocation) in revocations { tombstones[grant] = max(tombstones[grant] ?? 0, revocation.expiresAt) }
            let jobs = Set(revocations.values.map(\.job))
            for index in document.jobs.indices {
                let job = document.jobs[index]
                if jobs.contains(job.id) || job.grantId.map({ tombstones[$0] != nil }) == true { document.jobs[index].revoke() }
                else if let grant = job.grantId, drops[grant] == job.id { document.jobs[index].dropGrant() }
            }
            document.revokedGrants = tombstones.filter { $0.value > now }
            if document.revokedGrants?.isEmpty == true { document.revokedGrants = nil }
        }
        for revocation in revocations.values { abortRequests(revocation.job); invalidate(id: revocation.job) }
        for grant in revocations.keys { pendingRevocations[grant] = nil }
        for grant in drops.keys { pendingDrops[grant] = nil }
        pendingClears.subtract(clears); pendingOwnClears.subtract(ownClears)
    }
    /// Adds the grants about to be asked about to the fence. Entries already there keep their
    /// owner; new ones are this manager's, decided inside the write. Without it no request is sent.
    private func writeFence(_ asked: [(job: String, grant: String, expiresAt: Int64, orphan: Bool)]) async throws {
        let owner = fenceOwner
        try await mutate { document, _ in
            var fence = document.validating ?? [:]
            for item in asked where fence[item.grant] == nil { fence[item.grant] = Fence(job: item.job, expiresAt: item.expiresAt, owner: owner) }
            guard fence.count <= 100_000 else { throw OfflineDownloadError.quota }
            document.validating = fence
        }
    }
    public func run(id: String, transport: @escaping OfflineDownloadTransport, authority: @escaping OfflineDownloadAuthority) async throws {
        try rejectReentry()
        try await reconcile(authority: authority)
        let lease = UUID().uuidString.lowercased()
        let claimed = try await mutate { document, now in
            let index = try index(document, id); _ = try networkPolicy(document.jobs[index].media.libraryId, authority, now)
            guard document.jobs[index].state == .queued || document.jobs[index].state == .downloading && document.jobs[index].leaseUntil <= now else { return false }
            guard document.jobs[index].expiresAt > now else { throw OfflineDownloadError.expired }
            document.jobs[index].state = .downloading; document.jobs[index].lease = lease; document.jobs[index].leaseUntil = now + 120000; return true
        }
        guard claimed else { return }
        do {
            while true {
                try Task.checkCancellation()
                let snapshot = try await document(), current = try job(snapshot, id)
                guard current.state == .downloading, current.lease == lease else { return }
                guard !revokedGrant(current) else { throw OfflineDownloadError.denied }
                _ = try networkPolicy(current.media.libraryId, authority, clock())
                guard current.expiresAt > clock() else { throw OfflineDownloadError.expired }
                guard let context = snapshot.context else { throw OfflineDownloadError.identity }
                _ = try OfflineAuthorization.verify(token: current.token, trusted: context, media: current.media, now: clock() / 1000, lastObservedTime: snapshot.lastTime / 1000)
                let offset = received(current)
                if offset == current.media.sizeBytes {
                    var digest = SHA256()
                    for part in current.chunks { digest.update(data: try await chunk(part)) }
                    guard digest.finalize().map({ String(format: "%02x", $0) }).joined() == current.media.sha256 else { throw OfflineDownloadError.integrity }
                    try await mutate { document, now in
                        let index = try index(document, id); _ = try networkPolicy(document.jobs[index].media.libraryId, authority, now)
                        guard document.jobs[index].expiresAt > now else { throw OfflineDownloadError.expired }
                        if document.jobs[index].lease == lease, document.jobs[index].state == .downloading, document.jobs[index].token == current.token {
                            document.jobs[index].state = .complete; document.jobs[index].lease = nil; document.jobs[index].leaseUntil = 0; document.jobs[index].failure = nil
                        }
                    }; return
                }
                let length = Int(min(Int64(Self.chunkBytes), current.media.sizeBytes - offset))
                let request = Task { try await transport(OfflineDownloadRequest(media: current.media, offset: offset, length: length, etag: current.etag)) }
                abortRequests(id)
                requests[lease] = (id, request)
                let response: OfflineDownloadResponse
                do { response = try await withTaskCancellationHandler(operation: { try await request.value }, onCancel: { request.cancel() }) }
                catch { requests[lease] = nil; throw error }
                requests[lease] = nil
                try Task.checkCancellation()
                guard (200...299).contains(response.status) else {
                    throw response.status == 401 ? OfflineDownloadError.authentication : response.status == 403 ? .permission : response.status >= 500 || response.status == 429 ? .server : .range
                }
                guard response.status == 206 || response.status == 200 && offset == 0 && Int64(length) == current.media.sizeBytes,
                      response.status != 206 || response.contentRange == "bytes \(offset)-\(offset + Int64(length) - 1)/\(current.media.sizeBytes)",
                      current.etag == nil || current.etag == response.etag,
                      response.etag == nil || response.etag!.range(of: "^\"[^\"\\r\\n]{1,200}\"$", options: .regularExpression) != nil,
                      response.contentLength == nil || response.contentLength == Int64(length), response.data.count == length else { throw OfflineDownloadError.range }
                let part = Chunk(id: UUID().uuidString.lowercased(), size: length, sha256: hash(response.data))
                let published = try await mutate(payloads: [part.id: response.data]) { document, now in
                    let index = try index(document, id); _ = try networkPolicy(document.jobs[index].media.libraryId, authority, now)
                    guard document.jobs[index].expiresAt > now else { throw OfflineDownloadError.expired }
                    guard document.jobs[index].state == .downloading, document.jobs[index].lease == lease, document.jobs[index].token == current.token,
                          received(document.jobs[index]) == offset else { return false }
                    document.jobs[index].chunks.append(part); document.jobs[index].etag = response.etag; document.jobs[index].leaseUntil = now + 120000; return true
                }
                if !published { return }
            }
        } catch {
            if retired { return }
            let code: OfflineDownloadError
            if let failure = error as? OfflineDownloadError { code = failure }
            else if let failure = error as? OfflineAuthorizationError { code = failure == .expired ? .expired : failure == .clock ? .clock : .authorization }
            else if error is OfflineStorageError { code = .storage }
            else { code = .network }
            try await mutate { document, _ in
                guard let index = document.jobs.firstIndex(where: { $0.id == id }), document.jobs[index].lease == lease, document.jobs[index].state == .downloading else { return }
                document.jobs[index].lease = nil; document.jobs[index].leaseUntil = 0
                if code == .denied || error is CancellationError || Task.isCancelled { document.jobs[index].state = .paused; document.jobs[index].failure = nil; return }
                document.jobs[index].state = code == .expired ? .expired : .failed; document.jobs[index].failure = code
                if [.integrity, .expired, .authorization].contains(code) { document.jobs[index].chunks.removeAll(); document.jobs[index].etag = nil }
            }
            if error is CancellationError { throw error }
        }
    }
    public func reconcile(authority: @escaping OfflineDownloadAuthority) async throws {
        try rejectReentry()
        await enter(.state); defer { leave(.state) }
        try await writeRevocations()
        try await sweep(authority)
    }
    public func progressPermit(id: String, authority: @escaping OfflineDownloadAuthority) async throws -> OfflineProgressPermit? {
        try await reconcile(authority: authority)
        let snapshot = try await document(), current = try job(snapshot, id)
        let permit = try await admitLocal(snapshot, current, .theater)
        guard !retired else { throw OfflineDownloadError.closed }
        try checkLocalPolicy(current, .theater, authority)
        return permit
    }

    public func open(id: String, mode: OfflinePlaybackMode, onInvalidated: @escaping @Sendable () -> Void, authority: @escaping OfflineDownloadAuthority) async throws -> OfflineLocalMedia {
        try await reconcile(authority: authority)
        let snapshot = try await document(), current = try job(snapshot, id); let progress = try await admitLocal(snapshot, current, mode)
        guard !retired else { throw OfflineDownloadError.closed }
        // Nothing awaits from here to the reader's insertion, so a revocation or dropped grant
        // that landed during the loads above refuses the open here.
        try checkLocalPolicy(current, mode, authority)
        let key = UUID().uuidString.lowercased()
        // The reader keeps the job as admitted; a refreshed grant updates it (attachPlaybackGrant).
        readers[key] = Reader(job: current, mode: mode, onInvalidated: onInvalidated)
        // The expiry timer only stops readers: it takes no lock and does no storage or network work.
        readers[key]?.task = Task { [weak self] in
            while !Task.isCancelled {
                guard let self, let delay = await self.readerDelay(key) else { return }
                do { try await Task.sleep(nanoseconds: UInt64(delay) * 1_000_000); try Task.checkCancellation() }
                catch { await self.invalidateReader(key, detached: true); return }
            }
        }
        return OfflineLocalMedia(progress: progress, media: current.media, expiresAt: current.expiresAt, scene: current.scene,
            reader: { [self] offset, length in try await read(key, offset, length, authority) },
            closer: { [self] in await closeReader(key) })
    }
    /// Storage denial for the account: every job, its bytes and the pinned context go.
    /// Downloads need `pinContext` again afterwards.
    func purgeAll() async throws {
        try rejectReentry()
        await enter(.state); defer { leave(.state) }
        abortAll(); invalidate()
        try await mutate(ignoreClock: true) { document, _ in document.jobs.removeAll(); document.context = nil; document.installationId = nil }
    }
    /// The account of the offline context a previous session pinned, read without changing
    /// anything; nil when there is none or the scope was retired.
    func persistedAccount() async throws -> String? {
        guard let data = try await storage.read(scope: name, collection: "downloads").data else { return nil }
        let document: Document
        do { document = try JSONDecoder().decode(Document.self, from: data) } catch { throw OfflineDownloadError.corrupt }
        guard document.scope == scope, !document.retired, let subject = document.context?.subject else { return nil }
        guard OfflineAccountPin.valid(subject) else { throw OfflineDownloadError.corrupt }
        return subject
    }
    private func abortAll() { for request in requests.values { request.task.cancel() } }
    func retire() {
        retirement.set()
        retired = true; for request in requests.values { request.task.cancel() }; invalidate()
        OfflineDownloadRegistry.shared.release(registryKey, self)
    }
    /// Throws `reentrantOperation` from inside one of this manager's callbacks (the session's `close`
    /// checks it first).
    func checkReentry() throws { try rejectReentry() }
    public func close() async throws {
        try rejectReentry()
        retire()
        try await mutate(ignoreClock: true, clearing: true) { document, _ in document.jobs.removeAll(); document.context = nil; document.retired = true }
    }
    private func read(_ key: String, _ offset: Int64, _ length: Int, _ authority: @escaping OfflineDownloadAuthority) async throws -> Data {
        guard let reader = readers[key] else { throw OfflineDownloadError.unavailable }
        guard offset >= 0, (0...Self.chunkBytes).contains(length), offset <= reader.job.media.sizeBytes - Int64(length) else { throw OfflineDownloadError.invalid }
        do {
            // The playback grant and any fresh server policy gate every read, before any
            // stored byte is touched.
            try checkLocalPolicy(try job(try await document(), reader.job.id), reader.mode, authority)
            // Not the gated reconcile: a read never waits for grant operations. This sweep reads
            // and writes the document (clock high-water mark, expired grants, policy denials)
            // but never writes answers or stores grants.
            try await sweep(authority)
            let snapshot = try await document(), current = try job(snapshot, reader.job.id); try await admitLocal(snapshot, current, reader.mode)
            guard readers[key] != nil, current.media == reader.job.media else { throw OfflineDownloadError.identity }
            var result = Data(); result.reserveCapacity(length); var position: Int64 = 0
            for part in current.chunks {
                if position + Int64(part.size) > offset, position < offset + Int64(length) {
                    let bytes = try await bufferedChunk(part, reader: key), start = Int(max(0, offset - position)), end = Int(min(Int64(part.size), offset + Int64(length) - position))
                    result.append(bytes.subdata(in: start..<end))
                }
                position += Int64(part.size)
            }
            let final = try await document(), latest = try job(final, reader.job.id); try await admitLocal(final, latest, reader.mode)
            guard readers[key] != nil, result.count == length else { throw OfflineDownloadError.integrity }
            try checkLocalPolicy(latest, reader.mode, authority); return result
        } catch {
            invalidateReader(key)
            if error as? OfflineDownloadError == .integrity {
                invalidate(id: reader.job.id)
                try await mutate { document, _ in
                    if let index = document.jobs.firstIndex(where: { $0.id == reader.job.id }) { document.jobs[index].state = .failed; document.jobs[index].failure = .integrity; document.jobs[index].chunks.removeAll(); document.jobs[index].etag = nil }
                }
            }; throw error
        }
    }
    // At most two verified immutable chunks per admitted reader. Small player
    // requests still recheck policy/grant/retirement without rereading 4MiB.
    private func bufferedChunk(_ part: Chunk, reader key: String) async throws -> Data {
        let bytes: Data
        if let cached = readers[key]?.buffered[part.id] { bytes = cached }
        else { bytes = try await chunk(part) }
        guard readers[key] != nil else { throw OfflineDownloadError.unavailable }
        readers[key]?.bufferOrder.removeAll { $0 == part.id }
        readers[key]?.bufferOrder.append(part.id); readers[key]?.buffered[part.id] = bytes
        while (readers[key]?.bufferOrder.count ?? 0) > 2 {
            guard let oldest = readers[key]?.bufferOrder.removeFirst() else { break }
            readers[key]?.buffered.removeValue(forKey: oldest)
        }
        return bytes
    }
    private func readerDelay(_ key: String) -> Int64? {
        guard let reader = readers[key] else { return nil }
        let until = min(reader.job.expiresAt, reader.job.grantExpiresAt ?? 0)
        let now = clock()
        // A clock behind the high-water mark stops the reader, as an expired grant does.
        guard now >= 0, now >= lastObserved else { invalidateReader(key, detached: true); return nil }
        lastObserved = now
        if until <= now || denied(reader.job) { invalidateReader(key, detached: true); return nil }
        return max(1, min(1000, until - now))
    }
    private func closeReader(_ key: String) { readers.removeValue(forKey: key)?.task?.cancel() }
    /// Stops a reader. From the timer (`detached`), the app's callback runs on the shared callback
    /// queue (at most four at a time, the rest queued, none dropped unless the manager is retired
    /// first), so a callback that blocks cannot hold the manager or delay other readers' stops.
    private func invalidateReader(_ key: String, detached: Bool = false) {
        guard let reader = readers.removeValue(forKey: key) else { return }; reader.task?.cancel()
        if detached {
            let callback = reader.onInvalidated, retirement = retirement
            OfflineCallbackQueue.shared.run { if !retirement.isSet { callback() } }
        } else { reader.onInvalidated() }
    }
    private func abortRequests(_ id: String) { for request in requests.values where request.id == id { request.task.cancel() } }
    private func invalidate(id: String? = nil) { for (key, reader) in readers where id == nil || reader.job.id == id { invalidateReader(key) } }
    /// Stops the readers of job `id` that play `grant`.
    private func invalidate(grant: String) { for (key, reader) in readers where reader.job.grantId == grant { invalidateReader(key) } }
    private func sweep(_ authority: OfflineDownloadAuthority? = nil) async throws {
        let now = clock()
        guard now >= 0, now >= lastObserved else { invalidate(); throw OfflineDownloadError.clock }
        // Stop retained drivers before waiting for protected-storage cleanup.
        for (key, reader) in readers {
            do {
                guard reader.job.expiresAt > now else { throw OfflineDownloadError.expired }
                guard holdsGrant(reader.job, now), !denied(reader.job) else { throw OfflineDownloadError.authorization }
                if let authority { try checkLocalPolicy(reader.job, reader.mode, authority) }
            } catch { invalidateReader(key) }
        }
        let states = try await mutate { document, time in
            // A fresh policy that disallows offline storage removes the jobs entirely: bytes,
            // grants and catalog snapshot.
            document.jobs.removeAll { job in authority?(job.media.libraryId).map { fresh($0, time) && !$0.rules.offlineStorageAllowed } ?? false }
            // An expired playback grant goes; the bytes stay for a new grant.
            for index in document.jobs.indices where !holdsGrant(document.jobs[index], time) { document.jobs[index].dropGrant() }
            // Without a fresh policy, what was read from the server goes (the catalog snapshot)
            // unless the job holds a playback grant, which authorizes playing that rendition
            // and needs its geometry. Identity, state, grants and chunks stay; the app passes
            // the scene to `add` again under a fresh policy.
            // No authority at all (a plain `list()`) is no fresh policy.
            for index in document.jobs.indices where !(authority?(document.jobs[index].media.libraryId).map { fresh($0, time) } ?? false) && !holdsGrant(document.jobs[index], time) {
                document.jobs[index].scene = nil
            }
            for index in document.jobs.indices {
                // A revoked job stays denied, whatever a policy or the clock says later.
                if document.jobs[index].revoked == true { document.jobs[index].revoke(); continue }
                if let policy = authority?(document.jobs[index].media.libraryId), fresh(policy, time) {
                    if !permitted(policy) { document.jobs[index].state = .denied }
                    else {
                        let rules = policy.rules
                        document.jobs[index].expiresAt = min(document.jobs[index].expiresAt, document.jobs[index].authorizedAt + rules.downloadRetentionHours * 3600000)
                        if rules.maxPlaybackWidth < document.jobs[index].limits.width || rules.maxPlaybackHeight < document.jobs[index].limits.height || rules.maxPlaybackBitrate < document.jobs[index].limits.bitrate { document.jobs[index].state = .renewalRequired }
                        let permissions = document.jobs[index].permissions
                        document.jobs[index].permissions = OfflinePlaybackPermissions(immersive: permissions.immersive && rules.spatialSensingAllowed && rules.immersivePlaybackAllowed,
                            passthrough: permissions.passthrough && rules.spatialSensingAllowed && rules.passthroughAllowed,
                            mixedReality: permissions.mixedReality && rules.spatialSensingAllowed && rules.mixedRealityAllowed)
                    }
                }
                if document.jobs[index].expiresAt <= time { document.jobs[index].state = .expired; document.jobs[index].failure = .expired }
                if [.expired, .denied].contains(document.jobs[index].state) {
                    document.jobs[index].chunks.removeAll(); document.jobs[index].etag = nil; document.jobs[index].lease = nil; document.jobs[index].leaseUntil = 0
                    document.jobs[index].dropGrant()
                }
            }
            return document.jobs
        }
        for (key, reader) in readers {
            guard let job = states.first(where: { $0.id == reader.job.id }), job.state == .complete, modeAllowed(reader.mode, job.permissions), holdsGrant(job, now) else { invalidateReader(key); continue }
        }
        for request in requests.values where !states.contains(where: { $0.id == request.id && $0.state == .downloading }) { request.task.cancel() }
    }
    @discardableResult private func admitLocal(_ document: Document, _ job: Job, _ mode: OfflinePlaybackMode) async throws -> OfflineProgressPermit? {
        guard !denied(job) else { throw OfflineDownloadError.denied }
        guard job.state == .complete, received(job) == job.media.sizeBytes, job.expiresAt > clock(), let context = document.context else { throw OfflineDownloadError.unavailable }
        let grant = try OfflineAuthorization.verify(token: job.token, trusted: context, media: job.media, now: clock() / 1000, lastObservedTime: document.lastTime / 1000)
        // Local playback always needs a valid offline playback grant for this installation.
        let playback: OfflinePlaybackGrantClaims
        do {
            guard let token = job.grant, let installation = document.installationId else { throw OfflineDownloadError.authorization }
            playback = try OfflineAuthorization.verifyPlaybackGrant(token: token, trusted: context, media: job.media, installationId: installation,
                now: clock() / 1000, lastObservedTime: document.lastTime / 1000)
        } catch OfflineAuthorizationError.clock { throw OfflineDownloadError.clock }
        catch { throw OfflineDownloadError.authorization }
        guard playback.jti == job.grantId, modeAllowed(mode, grant.permissions), modeAllowed(mode, playback.permissions), modeAllowed(mode, job.permissions) else { throw OfflineDownloadError.denied }
        let latest = try await self.document(), current = try self.job(latest, job.id)
        guard current.state == .complete, current.token == job.token, current.grant != nil, latest.context == context, latest.installationId == document.installationId,
              current.expiresAt > clock(), holdsGrant(current, clock()), modeAllowed(mode, current.permissions) else { throw OfflineDownloadError.unavailable }
        return current.grant == job.grant ? playback.permit : nil
    }
    /// The playback grant gates every local read. A fresh policy for the library, when
    /// there is one, applies as well; without one the grant alone admits theater playback
    /// and the XR modes the grants carry.
    private func checkLocalPolicy(_ job: Job, _ mode: OfflinePlaybackMode, _ authority: OfflineDownloadAuthority) throws {
        let now = clock(); guard job.expiresAt > now else { throw OfflineDownloadError.expired }
        guard holdsGrant(job, now) else { throw OfflineDownloadError.authorization }
        guard !denied(job) else { throw OfflineDownloadError.denied }
        guard let policy = authority(job.media.libraryId), fresh(policy, now) else { return }
        let rules = policy.rules
        let modePermitted = mode == .theater || rules.spatialSensingAllowed && (mode == .immersive ? rules.immersivePlaybackAllowed : mode == .passthrough ? rules.passthroughAllowed : rules.mixedRealityAllowed)
        guard permitted(policy), job.authorizedAt + rules.downloadRetentionHours * 3600000 > now, rules.maxPlaybackWidth >= job.limits.width,
              rules.maxPlaybackHeight >= job.limits.height, rules.maxPlaybackBitrate >= job.limits.bitrate, modePermitted else { throw OfflineDownloadError.denied }
    }
    private func networkPolicy(_ library: String, _ authority: OfflineDownloadAuthority, _ now: Int64) throws -> EffectiveClientPolicy {
        guard let policy = authority(library), fresh(policy, now), permitted(policy) else { throw OfflineDownloadError.denied }
        guard policy.rules.maxDownloadItems > 0, policy.rules.maxDownloadBytes > 0 else { throw OfflineDownloadError.quota }; return policy
    }
    /// A policy for another account than the session's is never fresh.
    private func fresh(_ policy: EffectiveClientPolicy, _ now: Int64) -> Bool { policy.version == .v1 && policy.environment.rawValue == scope.environment && policy.revision >= 0 && (1...300).contains(policy.cacheTtlSeconds) && policy.expiresAt.timeIntervalSince1970 * 1000 > Double(now) && account.admits(policy) }
    private func holdsGrant(_ job: Job, _ now: Int64) -> Bool { job.grant != nil && (job.grantExpiresAt ?? 0) > now }
    private func permitted(_ policy: EffectiveClientPolicy) -> Bool { let rules = policy.rules; return rules.downloadsAllowed && rules.offlineStorageAllowed && rules.originalMediaAllowed && (1...8760).contains(rules.downloadRetentionHours) && rules.allowedRenditionClasses.contains(.original) && rules.allowedRenditionClasses.contains(.offline) }
    private func limits(_ policy: EffectiveClientPolicy) -> Limits { Limits(width: policy.rules.maxPlaybackWidth, height: policy.rules.maxPlaybackHeight, bitrate: policy.rules.maxPlaybackBitrate) }
    private func reserve(_ document: Document, _ media: OfflineMediaIdentity, _ policy: EffectiveClientPolicy, replacing: String? = nil) throws {
        let allocated = document.jobs.filter { $0.id != replacing && ![.expired, .denied].contains($0.state) }
        let chunkCount = allocated.reduce(Int64(0)) { $0 + ($1.media.sizeBytes + Int64(Self.chunkBytes) - 1) / Int64(Self.chunkBytes) }
        guard allocated.count + 1 <= min(maximumItems, Int(policy.rules.maxDownloadItems)), allocated.reduce(Int64(0), { $0 + $1.media.sizeBytes }) + media.sizeBytes <= min(maximumBytes, policy.rules.maxDownloadBytes),
              chunkCount + (media.sizeBytes + Int64(Self.chunkBytes) - 1) / Int64(Self.chunkBytes) <= 100000 else { throw OfflineDownloadError.quota }
    }
    private func chunk(_ chunk: Chunk) async throws -> Data {
        guard let bytes = try await storage.payload(scope: name, collection: "downloads", id: chunk.id, maximumBytes: Int64(Self.chunkBytes)), bytes.count == chunk.size, hash(bytes) == chunk.sha256 else { throw OfflineDownloadError.integrity }; return bytes
    }
    private func modeAllowed(_ mode: OfflinePlaybackMode, _ permissions: OfflinePlaybackPermissions) -> Bool { switch mode { case .theater: true; case .immersive: permissions.immersive; case .passthrough: permissions.passthrough; case .mixedReality: permissions.mixedReality } }
    private func index(_ document: Document, _ id: String) throws -> Int { guard let index = document.jobs.firstIndex(where: { $0.id == id }) else { throw OfflineDownloadError.unavailable }; return index }
    private func job(_ document: Document, _ id: String) throws -> Job { document.jobs[try index(document, id)] }
    private func received(_ job: Job) -> Int64 { job.chunks.reduce(0) { $0 + Int64($1.size) } }
    private func document() async throws -> Document { try await mutate { document, _ in document } }
    private func mutate<T: Sendable>(payloads: [String: Data] = [:], ignoreClock: Bool = false, clearing: Bool = false, _ action: (inout Document, Int64) throws -> T) async throws -> T {
        for _ in 0..<32 {
            if retired && !clearing { throw OfflineDownloadError.closed }
            let record = try await storage.read(scope: name, collection: "downloads")
            if retired && !clearing { throw OfflineDownloadError.closed }
            var document: Document
            do { document = !clearing ? try record.data.map { try JSONDecoder().decode(Document.self, from: $0) } ?? Document(scope: scope) : Document(scope: scope) }
            catch { throw OfflineDownloadError.corrupt }
            guard record.revision >= 0, document.version == 1, document.scope == scope, document.lastTime >= 0, document.jobs.count <= 1000 else { throw OfflineDownloadError.corrupt }
            if document.retired && !clearing { throw OfflineDownloadError.closed }
            var ids: Set<String> = [], blobs: Set<String> = []; var count = 0
            for job in document.jobs {
                if let scene = job.scene { do { _ = try OfflineSceneSelection.select(scene, media: job.media) } catch { throw OfflineDownloadError.corrupt } }
                guard UUID(uuidString: job.id) != nil, ids.insert(job.id).inserted, job.token.utf8.count <= 8192, hex(job.media.sha256), (1...512 * 1024 * 1024 * 1024).contains(job.media.sizeBytes),
                      [job.media.libraryId, job.media.sceneId, job.media.editionId, job.media.presentationId, job.media.renditionId].allSatisfy({ !$0.isEmpty && $0.utf8.count <= 64 }),
                      job.authorizedAt >= 0, job.authorizedAt <= 9_007_199_254_740_000, job.expiresAt >= 0, job.expiresAt <= 9_007_199_254_740_000, job.leaseUntil >= 0 else { throw OfflineDownloadError.corrupt }
                count += job.chunks.count
                for part in job.chunks { guard UUID(uuidString: part.id) != nil, blobs.insert(part.id).inserted, (1...Self.chunkBytes).contains(part.size), hex(part.sha256) else { throw OfflineDownloadError.corrupt } }
                guard received(job) <= job.media.sizeBytes else { throw OfflineDownloadError.corrupt }
                guard (job.grant?.utf8.count ?? 0) <= 8192, job.grantId.map(OfflineAuthorization.uuid) ?? true, (job.grant == nil) == (job.grantId == nil),
                      (job.grant == nil) == (job.grantExpiresAt == nil), (0...9_007_199_254_740_000).contains(job.grantExpiresAt ?? 0) else { throw OfflineDownloadError.corrupt }
            }
            guard count <= 100000, document.installationId.map(OfflineAuthorization.uuid) ?? true, (document.revokedGrants?.count ?? 0) <= 100000,
                  (document.revokedGrants ?? [:]).allSatisfy({ OfflineAuthorization.uuid($0.key) && (0...9_007_199_254_740_000).contains($0.value) }),
                  (document.validating?.count ?? 0) <= 100_000, (document.validating ?? [:]).allSatisfy({ OfflineAuthorization.uuid($0.key) && $0.value.job.utf8.count <= 64
                      && UUID(uuidString: $0.value.owner) != nil && (0...9_007_199_254_740_000).contains($0.value.expiresAt) }) else { throw OfflineDownloadError.corrupt }
            // A stored context belongs to this session's account.
            if !clearing, let context = document.context, !account.bind(context.subject) { throw OfflineDownloadError.identity }
            // Playback grants are bound to the installation id; a different one drops them.
            if let configuredInstallation, document.installationId != configuredInstallation {
                for index in document.jobs.indices { document.jobs[index].dropGrant() }
                document.installationId = configuredInstallation
            }
            if document.installationId == nil { document.installationId = UUID().uuidString.lowercased() }
            lastObserved = max(lastObserved, document.lastTime); knownContext = document.context
            let now = clock()
            guard ignoreClock || now >= 0 && now >= document.lastTime else { throw OfflineDownloadError.clock }
            if now >= 0 { document.lastTime = max(now, document.lastTime) }; lastObserved = max(lastObserved, document.lastTime)
            let result = try action(&document, now)
            document.revokedGrants = document.revokedGrants?.filter { $0.value > document.lastTime }
            if document.revokedGrants?.isEmpty == true { document.revokedGrants = nil }
            // Fence entries of expired grants go with them.
            document.validating = document.validating?.filter { $0.value.expiresAt > document.lastTime }
            if document.validating?.isEmpty == true { document.validating = nil }
            let data = try JSONEncoder().encode(document)
            guard data.count <= 16 * 1024 * 1024 else { throw OfflineDownloadError.quota }
            if try await storage.replace(scope: name, collection: "downloads", revision: record.revision, data: data, payloads: payloads, livePayloads: Set(document.jobs.flatMap { $0.chunks.map(\.id) })) {
                unvalidated = Set((document.validating ?? [:]).filter { $0.value.owner != fenceOwner }.keys)
                if retired && !clearing { throw OfflineDownloadError.closed }; return result
            }
        }; throw OfflineDownloadError.contention
    }
    private func hash(_ data: Data) -> String { SHA256.hash(data: data).map { String(format: "%02x", $0) }.joined() }
    private func hex(_ value: String) -> Bool { value.range(of: "^[a-f0-9]{64}$", options: .regularExpression) != nil }
}
#endif
