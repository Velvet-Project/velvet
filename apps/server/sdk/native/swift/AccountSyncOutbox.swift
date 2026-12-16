import Foundation

public struct AccountSyncAuthority: Sendable {
    public let policy: EffectiveClientPolicy
    public let serverStorage: Bool
    public init(policy: EffectiveClientPolicy, serverStorage: Bool) { self.policy = policy; self.serverStorage = serverStorage }
}
/// `accountMismatch`: Core refused the request because its `expectedAccount` names another account
/// than the signed-in one (409 account_mismatch). Nothing was read or written.
/// `withheld`: the send gate refused the mutation before it went on the wire; `cleared`: Core refused
/// it as made against another clear generation (409 user_data_erased, see `cleared`). Neither is
/// ever stored in the journal: a withheld operation goes back to the queue, a cleared one is dropped.
public enum AccountSyncFailure: String, Codable, Sendable { case network, authentication, permission, upgrade, server, invalid, accountMismatch, withheld, cleared }
public struct AccountSyncTransportError: Error, Sendable {
    public let code: AccountSyncFailure
    public let retryAfterMs: Int64
    /// Set when `code` is `.cleared`.
    public let cleared: AccountSyncCleared?
    public init(_ code: AccountSyncFailure, retryAfterMs: Int64 = 0) { self.code = code; self.retryAfterMs = retryAfterMs; cleared = nil }
    public init(cleared: AccountSyncCleared) { code = .cleared; retryAfterMs = 0; self.cleared = cleared }
}
/// `cleared`: the edit's clear generation is not the journal's for its category (or the category is
/// being adopted); adopt what the app learned and enqueue again with the current generation.
/// `refused`: the app's admission refused the edit.
public enum AccountSyncError: Error, Sendable { case invalid, denied, closed, capacity, corrupt, contention, clock, unobserved, cleared, refused }
public enum AccountSyncState: String, Codable, Sendable { case pending, sending, conflict, blocked, expired }
public struct AccountSyncEntry: Codable, Sendable {
    public var id: String
    public let target: AccountSyncTarget
    public let value: [String: JSONValue]?
    public var expectedRevision: String?
    public var predecessor: String?
    public let sequence: Int64
    public var createdAt: Int64
    public var attempts: Int
    public var nextAttemptAt: Int64
    public var state: AccountSyncState
    public var leaseOwner: String?
    public var leaseUntil: Int64
    public var failure: AccountSyncFailure?
    public var remoteRevision: String?
    public var remoteValue: [String: JSONValue]?
}
/// The journal keeps `failure` decodable by earlier helpers, whose decoder knows only the original
/// cases and would read the whole journal as corrupt: `accountMismatch` is stored as
/// `"failure": "authentication"` plus `"refusal": "accountMismatch"`, which earlier decoders ignore.
/// An unknown stored failure reads as `invalid`.
extension AccountSyncEntry {
    private enum CodingKeys: String, CodingKey {
        case id, target, value, expectedRevision, predecessor, sequence, createdAt, attempts, nextAttemptAt, state, leaseOwner, leaseUntil, failure, remoteRevision, remoteValue, refusal
    }
    public init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        id = try container.decode(String.self, forKey: .id)
        target = try container.decode(AccountSyncTarget.self, forKey: .target)
        value = try container.decodeIfPresent([String: JSONValue].self, forKey: .value)
        expectedRevision = try container.decodeIfPresent(String.self, forKey: .expectedRevision)
        predecessor = try container.decodeIfPresent(String.self, forKey: .predecessor)
        sequence = try container.decode(Int64.self, forKey: .sequence)
        createdAt = try container.decode(Int64.self, forKey: .createdAt)
        attempts = try container.decode(Int.self, forKey: .attempts)
        nextAttemptAt = try container.decode(Int64.self, forKey: .nextAttemptAt)
        state = try container.decode(AccountSyncState.self, forKey: .state)
        leaseOwner = try container.decodeIfPresent(String.self, forKey: .leaseOwner)
        leaseUntil = try container.decode(Int64.self, forKey: .leaseUntil)
        let stored = try container.decodeIfPresent(String.self, forKey: .failure)
        let refusal = try container.decodeIfPresent(String.self, forKey: .refusal)
        failure = refusal == AccountSyncFailure.accountMismatch.rawValue ? .accountMismatch : stored.map { AccountSyncFailure(rawValue: $0) ?? .invalid }
        remoteRevision = try container.decodeIfPresent(String.self, forKey: .remoteRevision)
        remoteValue = try container.decodeIfPresent([String: JSONValue].self, forKey: .remoteValue)
    }
    public func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: CodingKeys.self)
        try container.encode(id, forKey: .id)
        try container.encode(target, forKey: .target)
        try container.encodeIfPresent(value, forKey: .value)
        try container.encodeIfPresent(expectedRevision, forKey: .expectedRevision)
        try container.encodeIfPresent(predecessor, forKey: .predecessor)
        try container.encode(sequence, forKey: .sequence)
        try container.encode(createdAt, forKey: .createdAt)
        try container.encode(attempts, forKey: .attempts)
        try container.encode(nextAttemptAt, forKey: .nextAttemptAt)
        try container.encode(state, forKey: .state)
        try container.encodeIfPresent(leaseOwner, forKey: .leaseOwner)
        try container.encode(leaseUntil, forKey: .leaseUntil)
        if failure == .accountMismatch {
            try container.encode(AccountSyncFailure.authentication, forKey: .failure)
            try container.encode(AccountSyncFailure.accountMismatch.rawValue, forKey: .refusal)
        } else {
            try container.encodeIfPresent(failure, forKey: .failure)
        }
        try container.encodeIfPresent(remoteRevision, forKey: .remoteRevision)
        try container.encodeIfPresent(remoteValue, forKey: .remoteValue)
    }
}

/// Canonical remote value and this device's latest intent remain distinguishable.
/// A write receipt retains its revision but cannot invent canonical timestamps.
///
/// - `value` is the last canonical value read (or received with a conflict), in the
///   server's read shape. It can be older than `revision` after this device's own
///   write was applied; `needsRefresh` is then true.
/// - `hasLocalIntent` means `localValue` is this device's latest value for the target,
///   in the mutation input shape: either still queued (`hasPendingIntent`) or applied
///   by the server but not yet read back. Present `localValue` when it is set, so a
///   read during an outage shows the last value this device synced, not absence.
///   History is an increment, not a value, so an applied history write leaves no
///   local value.
public struct AccountSyncSnapshot: Sendable {
    public let target: AccountSyncTarget
    public let revision: String
    public let value: [String: JSONValue]?
    public let valueKnown: Bool
    public let observedAt: Int64
    public let hasLocalIntent: Bool
    public let localValue: [String: JSONValue]?
    public let needsRefresh: Bool
    public let hasPendingIntent: Bool
}

/// Sent after a mutation's applied receipt is durably committed and its operation
/// left the journal. Apps that keep their own projections of account data (a cached
/// playlist list, favorites shelf, continue-watching row) update or invalidate them
/// here; the journal stops overlaying this intent once it is acknowledged.
/// `value` is the intent that was applied (null is a deletion). It carries no
/// canonical server timestamps; read the resource again for those.
public struct AccountSyncAcknowledgement: Sendable {
    public let target: AccountSyncTarget
    public let operationId: String
    public let revision: String
    public let value: [String: JSONValue]?
}

/// Durable server-account intent. Device-only collections never enter this journal.
/// Apps bind the generated transport, current authority and platform scheduling.
public actor AccountSyncOutbox {
    private struct Observation: Codable, Sendable {
        let target: AccountSyncTarget
        var revision: String?
        var value: [String: JSONValue]?
        var valueKnown = false
        var observedAt: Int64
        var readID: String?
        // Optional fields keep earlier version-one journals readable.
        /// The revision `value` was read at; nil in older journals means `revision`.
        var valueRevision: String?
        /// This device's write applied at `revision`, until the target is read again.
        var acknowledged: Bool?
        var acknowledgedValue: [String: JSONValue]?
        // Only a verified download can pin a position. This scalar is never projected by generic reads.
        var progressExpiry: Int64?
        var progressPosition: Int64?
        mutating func rememberPosition() {
            guard progressExpiry != nil else { return }
            if case let .int(ms)? = value?["positionMs"], ms >= 0 { progressPosition = Int64(ms) }
            else { progressPosition = value == nil ? 0 : nil }
        }
        init(target: AccountSyncTarget, revision: String?, observedAt: Int64) { self.target = target; self.revision = revision; self.observedAt = observedAt }
        /// A canonical value at `revision` replaces anything this device inferred.
        mutating func adopt(revision: String?, value: [String: JSONValue]?, at time: Int64) {
            self.revision = revision; self.value = value; valueKnown = true; valueRevision = revision
            rememberPosition()
            observedAt = time; readID = nil; acknowledged = nil; acknowledgedValue = nil
        }
        mutating func forget() { progressPosition = nil; forgetServerValue(); acknowledged = nil; acknowledgedValue = nil }
        /// Drops what was read from the server; this device's own applied write stays.
        mutating func forgetServerValue() { value = nil; valueKnown = false; valueRevision = nil; readID = nil }
        /// A clear of the category erased the server copy and this device's applied writes. The
        /// opaque revision stays (an edit against it answers a conflict). A read in flight loses its
        /// ticket: its answer may have been made before the clear, whatever generation it names. Only
        /// `keeping`, the read whose own answer taught the clear, keeps it.
        mutating func forgetCleared(keeping read: String? = nil) {
            progressPosition = nil; progressExpiry = nil
            value = nil; valueKnown = false; valueRevision = nil; acknowledged = nil; acknowledgedValue = nil
            if readID != read { readID = nil }
        }
    }
    /// One counted playback session, so a restarted process never counts a view twice.
    private struct CountedSession: Codable, Sendable { let target: [String]; let session: String; let at: Int64 }
    /// The journal: one document, version 3, holding the queued operations, observations, counted
    /// sessions, all clear-generation state (generations, epochs, the account refusal, pending lower
    /// refusals) and the journal's `revision`. Every operation reads it, decides and writes it with one
    /// compare-and-set, retried on a conflict, so no check can be separated from the write it guards and no
    /// change is ever half made. Version 1 journals (and the `outbox-clear` sidecar of the helpers before) are
    /// folded into version 3 by the first operation; a version 2 journal (an earlier SDK, no revision) reads as
    /// revision 0 and becomes version 3 at its first committed change. Earlier helpers refuse version 3 as
    /// corrupt and never rewrite it (their `close()` excepted, as for version 2).
    private struct Document: Codable, Sendable {
        static let version = 3
        var version = Document.version
        var retired = false
        let scope: OfflineScope
        var nextSequence: Int64 = 0
        var lastTime: Int64 = 0
        var entries: [AccountSyncEntry] = []
        // Optional backing preserves existing version-one journals.
        private var retainedObservations: [Observation]?
        var observations: [Observation] { get { retainedObservations ?? [] } set { retainedObservations = newValue.isEmpty ? nil : newValue } }
        private var retainedCounted: [CountedSession]?
        var counted: [CountedSession] { get { retainedCounted ?? [] } set { retainedCounted = newValue.isEmpty ? nil : newValue } }
        private var retainedGenerations: [String: Int64]?
        private var retainedEpochs: [String: Int64]?
        private var retainedSuspended: Bool?
        private var retainedRefusals: [AccountSyncLowerRefusal]?
        private var retainedRevision: UInt64?
        /// Raised by one in the same write as every committed change; 0 for a journal an earlier SDK wrote.
        var revision: UInt64 { get { retainedRevision ?? 0 } set { retainedRevision = newValue } }
        /// The generation of each category the journal holds; every live entry of a category was queued
        /// under it.
        var generations: [String: Int64] { get { retainedGenerations ?? [:] } set { retainedGenerations = newValue.isEmpty ? nil : newValue } }
        var held: [AccountSyncCategory: Int64] {
            Dictionary(uniqueKeysWithValues: generations.compactMap { key, value in AccountSyncCategory(rawValue: key).map { ($0, value) } })
        }
        /// Each category's epoch (0 when absent): raised by a forget, a lower refusal and a confirmed
        /// lowering, in the same write as the change, never lowered or removed. A request records the
        /// epochs it read; its answer may teach a category or store anything of it only while that
        /// category's epoch is still exactly the recorded one.
        var epochs: [String: Int64] { get { retainedEpochs ?? [:] } set { retainedEpochs = newValue.isEmpty ? nil : newValue } }
        func epoch(_ category: AccountSyncCategory) -> Int64 { epochs[category.rawValue] ?? 0 }
        mutating func advance(_ category: AccountSyncCategory) { epochs[category.rawValue] = epoch(category) + 1 }
        /// The account refusal: replay stays suspended until `resume` (or `retry` of the refused
        /// operation), even when an adoption dropped the refused entry.
        var suspended: Bool { get { retainedSuspended == true } set { retainedSuspended = newValue ? true : nil } }
        var refusals: [AccountSyncLowerRefusal] { get { retainedRefusals ?? [] } set { retainedRefusals = newValue.isEmpty ? nil : newValue } }
        /// The lower refusals still pending: the journal still holds what each came against, at its epoch.
        var pendingRefusals: [AccountSyncLowerRefusal] { refusals.filter { held[$0.category] == $0.expectedHeld && epoch($0.category) == $0.epoch } }
        enum CodingKeys: String, CodingKey {
            case version, retired, scope, nextSequence, lastTime, entries; case retainedObservations = "observations"; case retainedCounted = "countedSessions"
            case retainedGenerations = "generations"; case retainedEpochs = "epochs"; case retainedSuspended = "suspended"; case retainedRefusals = "lowerRefusals"
            case retainedRevision = "revision"
        }
        init(scope: OfflineScope) { self.scope = scope }
        /// Holds empty lists and maps (and a false `suspended`) as absent, as the setters store them, whatever the
        /// writer spelled (older SDKs write `"observations":[]` and `"countedSessions":[]` after a
        /// clear or a purge), so the change check compares what the journal holds, not how it was written.
        mutating func normalize() {
            observations = observations; counted = counted; generations = generations; epochs = epochs; refusals = refusals; suspended = suspended
        }
    }
    private static let expiryMs: Int64 = 7 * 86_400_000
    private static let capacity = 1000
    /// Resume successors behind in-flight operations may exceed `capacity`, one per observed target.
    private static let resumeHeadroom = 500
    private let scope: OfflineScope
    private let name: String
    private let storage: any OfflineDocumentStorage
    private let account: OfflineAccountPin?
    private var retired = false
    private var requests: [String: Task<AccountSyncResult, Error>] = [:]
    /// The journal view the send gate read last (its cache), and retirement.
    private nonisolated let memo = AccountSyncGenerationMemo()
    /// `account` is the session's account pin; a policy for another account (or any policy,
    /// while the session has no authenticated account) is refused. Without one, as on its own,
    /// the outbox checks no account.
    public init(scope: OfflineScope, storage: any OfflineDocumentStorage, account: OfflineAccountPin? = nil) throws {
        guard var parts = URLComponents(string: scope.server), let scheme = parts.scheme?.lowercased(), ["http", "https"].contains(scheme),
              let host = parts.host, !host.isEmpty, parts.user == nil, parts.password == nil, parts.query == nil, parts.fragment == nil,
              !scope.account.isEmpty, scope.account.utf16.count <= 2048, ["production", "demo"].contains(scope.environment) else { throw AccountSyncError.invalid }
        parts.scheme = scheme; parts.host = host.lowercased()
        if scheme == "https" && parts.port == 443 || scheme == "http" && parts.port == 80 { parts.port = nil }
        while parts.path.hasSuffix("/") { parts.path.removeLast() }
        guard let server = parts.string else { throw AccountSyncError.invalid }
        self.scope = OfflineScope(server: server, environment: scope.environment, account: scope.account)
        name = String(decoding: try JSONEncoder().encode([server, scope.environment, scope.account]), as: UTF8.self)
        self.storage = storage; self.account = account
    }
    private func open() throws { if retired { throw AccountSyncError.closed } }
    // MARK: Clear generations (in the journal document)
    /// Drops what a clear of `categories` erased: their entries in every state (a sending one's lease no
    /// longer matches, so its answer stores nothing), their observations' server values, applied values and
    /// reads in flight (only `keeping`, the read whose own answer taught the clear, keeps its ticket) and,
    /// for history, the counted sessions. Returns the dropped entries, oldest first.
    private func drop(_ document: inout Document, _ categories: Set<AccountSyncCategory>, keeping read: String? = nil) -> [AccountSyncEntry] {
        guard !categories.isEmpty else { return [] }
        func inside(_ target: AccountSyncTarget) -> Bool { AccountSyncCategory(target: target).map(categories.contains) ?? false }
        let gone = document.entries.filter { inside($0.target) }.sorted { $0.sequence < $1.sequence }
        let ids = Set(gone.map(\.id))
        document.entries.removeAll { ids.contains($0.id) }
        for index in document.observations.indices where inside(document.observations[index].target) { document.observations[index].forgetCleared(keeping: read) }
        if categories.contains(.history) { document.counted.removeAll() }
        return gone
    }
    /// After a lower refusal: Core may have been reset, so everything read of `categories` goes:
    /// observations' values and read tickets, and the conflict copies (`remoteValue`, `remoteRevision`) of
    /// their entries, a conflict going back to pending against its old revision (the next send asks Core
    /// again). Queued edits and applied values stay: the refusal may be late, and Core refuses an edit the
    /// reset made stale anyway.
    private func dropServerValues(_ document: inout Document, _ categories: Set<AccountSyncCategory>) {
        func inside(_ target: AccountSyncTarget) -> Bool { AccountSyncCategory(target: target).map(categories.contains) ?? false }
        for index in document.observations.indices where inside(document.observations[index].target) { document.observations[index].forgetServerValue() }
        for index in document.entries.indices where inside(document.entries[index].target) {
            if document.entries[index].state == .conflict {
                document.entries[index].state = .pending; document.entries[index].nextAttemptAt = document.lastTime; document.entries[index].failure = nil
            }
            document.entries[index].remoteRevision = nil; document.entries[index].remoteValue = nil
        }
    }
    /// Adopts what the app or an answer taught (rule 3), in the caller's journal write: changed categories
    /// drop what a clear erased; a forgotten category is learned as new, at any value. `fence` is the
    /// epochs the answer's request recorded (nil only inside this helper, for nothing): a category whose
    /// epoch is not exactly the recorded one teaches nothing. A lower refusal raises its category's epoch,
    /// is kept as pending and drops the category's server values, all in the same write. A fresh answer naming
    /// at least the generation a pending lower refusal came against settles that refusal, in the same write.
    private func apply(_ document: inout Document, _ learned: [AccountSyncCategory: Int64], refused: AccountSyncCategory?, fence: [String: Int64]?,
        keeping read: String? = nil) -> AccountSyncClearAdoption {
        let held = document.held
        let teachable = fence.map { fence in learned.filter { category, _ in (fence[category.rawValue] ?? 0) == document.epoch(category) } } ?? learned
        let (result, changed, lower) = AccountSyncClearGenerations.adopt(held: held, learned: teachable, refused: refused)
        for (category, value) in result { document.generations[category.rawValue] = value }
        let dropped = drop(&document, Set(changed), keeping: read)
        var recorded: [AccountSyncLowerRefusal] = []
        for category in AccountSyncCategory.allCases {
            guard let value = lower[category], let expected = held[category] else { continue }
            document.advance(category)
            recorded.append(AccountSyncLowerRefusal(category: category, generation: value, expectedHeld: expected, epoch: document.epoch(category)))
        }
        if !lower.isEmpty { dropServerValues(&document, Set(lower.keys)) }
        // A fresh answer (its category's epoch still the one its request recorded) naming the generation a pending
        // lower refusal came against, or more, settles that refusal: Core does not hold the lower value.
        let settled = document.pendingRefusals.filter { refusal in teachable[refusal.category].map { $0 >= refusal.expectedHeld } ?? false }
        document.refusals = document.pendingRefusals.filter { !settled.contains($0) } + recorded
        return AccountSyncClearAdoption(changes: Dictionary(uniqueKeysWithValues: changed.map { ($0, result[$0]!) }), dropped: dropped, lowerRefusals: lower)
    }
    /// Lowers `category` to `generation`, confirmed by a fresh status read after a refusal reported it in
    /// `lowerRefusals` (and `pendingLowerRefusals()`), only while that refusal is still pending, exactly
    /// (`generation`, `expectedHeld` and `epoch` all the same), the journal still holds `expectedHeld` for the
    /// category and its epoch is exactly `expectedEpoch` (compare-and-set on all of it, in one journal write):
    /// pass the epoch `clearEpochs()` returned when the confirming status read was sent. When the journal holds
    /// anything else (the refusal was settled by a fresh answer naming `expectedHeld` or more, or replaced by a
    /// newer refusal; a newer clear was learned meanwhile, the category is unknown, it was forgotten and
    /// learned again even at the same value, or `expectedEpoch` is not the current epoch, lower or higher)
    /// it changes nothing and returns false: there is nothing to do. Lowering raises the category's epoch, so no answer to a
    /// request made before it can raise it back, and drops the category as an adoption does: its queued
    /// edits in every state, its observations' server values, applied values and reads in flight and, for
    /// history, the counted sessions. `generation` must be lower than `expectedHeld` (`.invalid`
    /// otherwise). It needs no authority: it only removes.
    @discardableResult
    public func adoptConfirmedLowerGeneration(_ category: AccountSyncCategory, _ generation: Int64, expectedHeld: Int64, expectedEpoch: Int64) async throws -> Bool {
        try await adoptConfirmedLowerGenerationWithState(category, generation, expectedHeld: expectedHeld, expectedEpoch: expectedEpoch).lowered
    }
    /// `adoptConfirmedLowerGeneration`, returning also the clear state its transaction committed (when it did
    /// not lower, the state it read, at the same revision).
    @discardableResult
    public func adoptConfirmedLowerGenerationWithState(_ category: AccountSyncCategory, _ generation: Int64, expectedHeld: Int64,
        expectedEpoch: Int64) async throws -> AccountSyncLowerConfirmation {
        try open()
        guard (0...AccountSyncClearGenerations.maximum).contains(generation), generation < expectedHeld, expectedEpoch >= 0 else { throw AccountSyncError.invalid }
        let committed = try await commit(now: nil, clearing: false) { document in
            guard document.held[category] == expectedHeld, document.epoch(category) == expectedEpoch,
                  document.pendingRefusals.contains(AccountSyncLowerRefusal(category: category, generation: generation, expectedHeld: expectedHeld, epoch: expectedEpoch))
            else { return (false, false) }
            document.generations[category.rawValue] = generation
            document.advance(category)
            _ = drop(&document, [category])
            document.refusals = document.pendingRefusals
            return (true, true)
        }
        return AccountSyncLowerConfirmation(lowered: committed.value, state: committed.state)
    }
    /// Adopts generations the app learned (from `GET /api/v1/user-data`, a `Velvet-Clear-Generations`
    /// header or a direct write's 409 `user_data_erased`, passing its category as `refused`). Each
    /// changed category's queued edits, server values, reads in flight and (history) counted sessions
    /// are dropped; nothing else, and no device-only data. A generation is only ever raised (or learned
    /// when not held, as after `forgetClearGeneration`): a refusal naming a lower one is returned in
    /// `lowerRefusals`, recorded (`pendingLowerRefusals()`) and not adopted; its category's epoch rises
    /// and its server values go. Confirm it and call `adoptConfirmedLowerGeneration`. `epochs` is required:
    /// what `clearEpochs()` returned immediately before the app sent the request this answers. A category
    /// whose epoch is no longer exactly that (a forget, a lower refusal, a confirmed lowering since) is not
    /// taught by it. An app with no request to fence reads `clearEpochs()` itself first. All of it is one
    /// journal write. It needs no authority: it only removes.
    public func adoptClearGenerations(_ generations: [AccountSyncCategory: Int64], refused: AccountSyncCategory? = nil,
        epochs: [AccountSyncCategory: Int64]) async throws -> AccountSyncClearAdoption {
        try open()
        guard generations.values.allSatisfy({ (0...AccountSyncClearGenerations.maximum).contains($0) }), epochs.values.allSatisfy({ $0 >= 0 }) else { throw AccountSyncError.invalid }
        let fence = Dictionary(uniqueKeysWithValues: epochs.map { ($0.key.rawValue, $0.value) })
        let committed = try await commit(now: nil, clearing: false) { document in
            let before = document.held, refusals = document.refusals
            let adoption = apply(&document, generations, refused: refused, fence: fence)
            // A first learn changes no category (nothing to drop) but is still written.
            return (adoption, !adoption.isEmpty || document.held != before || document.refusals != refusals)
        }
        var adoption = committed.value; adoption.state = committed.state
        return adoption
    }
    /// Records that `category` was cleared at a generation the app could not learn (a 409 refusal
    /// without a generation map, a status read that failed). In one journal write, as
    /// `adoptClearGenerations` does for a changed category, it drops the category's queued edits in every
    /// state (a sending one's answer is then ignored), its observations' server values, applied values and
    /// reads in flight and, for history, the counted sessions; it removes the category's generation, so it
    /// is unknown, and raises its epoch. Until a generation is learned, `enqueue` for the category throws
    /// `.cleared` (it does not learn the edit's token) and `flush` claims none of it. The next adoption
    /// that names it (from `GET /api/v1/user-data` or any answer to a request made after this call) is a
    /// first learn: Core's value is taken as it is, lower or higher than before, and drops nothing. The
    /// epoch is never removed, so an answer to a request made before this call never teaches the
    /// category, also after it was learned again. A send that passed the send gate before this call may
    /// still reach Core (no client can recall bytes on the way); its answer is never stored. Other
    /// categories keep their generations and rules. It needs no authority: it only removes. Returns the
    /// dropped entries, oldest first.
    @discardableResult
    public func forgetClearGeneration(_ category: AccountSyncCategory) async throws -> [AccountSyncEntry] {
        try await forgetClearGenerationWithState(category).dropped
    }
    /// `forgetClearGeneration`, returning also the clear state its write committed.
    @discardableResult
    public func forgetClearGenerationWithState(_ category: AccountSyncCategory) async throws -> AccountSyncClearForget {
        try open()
        let committed = try await commit(now: nil, clearing: false) { document in
            document.generations[category.rawValue] = nil
            document.advance(category)
            let dropped = drop(&document, [category])
            document.refusals = document.pendingRefusals
            return (dropped, true)
        }
        return AccountSyncClearForget(dropped: committed.value, state: committed.state)
    }
    /// The journal's clear state (generations, epochs, pending lower refusals) and its revision, all from one
    /// read of one document. Use it instead of reading `clearGenerations()`, `clearEpochs()` and
    /// `pendingLowerRefusals()` one after the other: between separate reads the journal can move and come
    /// back, and their combination may never have existed. Every change returns the state it committed too.
    public func clearStateSnapshot() async throws -> AccountSyncClearState {
        try open()
        return try await commit(now: nil, clearing: false) { _ in ((), false) }.state
    }
    /// The clear state of `document` as it stands.
    private func clearState(_ document: Document) -> AccountSyncClearState {
        let pending = document.pendingRefusals
        return AccountSyncClearState(revision: document.revision, generations: document.held,
            epochs: Dictionary(uniqueKeysWithValues: AccountSyncCategory.allCases.map { ($0, document.epoch($0)) }),
            pendingRefusals: AccountSyncCategory.allCases.compactMap { category in pending.last { $0.category == category } })
    }
    /// Each category's epoch (0 until its first forget, lower refusal or confirmed lowering). Read it
    /// immediately before sending a request whose answer the app will adopt, and pass it to
    /// `adoptClearGenerations` (or, for a confirming status read, its value to
    /// `adoptConfirmedLowerGeneration`).
    public func clearEpochs() async throws -> [AccountSyncCategory: Int64] {
        try open()
        return try await transact(now: nil, clearing: false) { document in
            (Dictionary(uniqueKeysWithValues: AccountSyncCategory.allCases.map { ($0, document.epoch($0)) }), false)
        }
    }
    /// The lower refusals not yet confirmed (the journal still holds what each came against), in
    /// canonical order. They survive a restart: confirm each again at launch.
    public func pendingLowerRefusals() async throws -> [AccountSyncLowerRefusal] {
        try open()
        return try await transact(now: nil, clearing: false) { document in
            let pending = document.pendingRefusals
            return (AccountSyncCategory.allCases.compactMap { category in pending.last { $0.category == category } }, false)
        }
    }
    /// The generations this journal holds; `enqueue` needs the edit's category's one.
    public func clearGenerations() async throws -> [AccountSyncCategory: Int64] {
        try open()
        return try await transact(now: nil, clearing: false) { ($0.held, false) }
    }
    private func revision(_ value: String?) -> Bool { value?.range(of: "^v1:[a-f0-9]{32}:[a-f0-9]{64}$", options: .regularExpression) != nil }
    private func key(_ target: AccountSyncTarget) -> [String] { [target.kind.rawValue, target.id, target.libraryId ?? "", target.entityKind?.rawValue ?? ""] }
    private func valid(_ target: AccountSyncTarget) -> Bool {
        let id = "^[A-Za-z0-9][A-Za-z0-9-]{0,63}$"
        guard target.id.range(of: id, options: .regularExpression) != nil else { return false }
        switch target.kind {
        case .resume, .sceneFavorite: return target.libraryId?.range(of: id, options: .regularExpression) != nil && target.entityKind == nil
        case .entityFavorite: return target.entityKind != nil && target.libraryId == nil
        case .setting: return ["visual", "preferences"].contains(target.id) && target.libraryId == nil && target.entityKind == nil
        case .playlist, .history: return target.libraryId == nil && target.entityKind == nil
        }
    }
    private func validate(_ value: [String: JSONValue]?) throws {
        do { guard try JSONEncoder().encode(value).count <= 256 * 1024 else { throw AccountSyncError.capacity } }
        catch let error as AccountSyncError { throw error }
        catch { throw AccountSyncError.invalid }
    }
    private func admit(_ authority: AccountSyncAuthority, _ now: Int64) throws {
        try open(); guard now >= 0 else { throw AccountSyncError.clock }
        let policy = authority.policy
        guard policy.version.rawValue == "v1", policy.environment.rawValue == scope.environment, policy.revision >= 0,
              (1...300).contains(policy.cacheTtlSeconds), policy.expiresAt.timeIntervalSince1970 * 1000 > Double(now), policy.rules.offlineStorageAllowed,
              account?.admits(policy) ?? true else { throw AccountSyncError.denied }
    }
    /// Queues an absolute intent (null deletes). Resume and history coalesce: a new value
    /// replaces this target's queued, never-sent operation (history adds the queued
    /// `plays`). An operation already sent once may have been applied, so it is never
    /// replaced; the new value queues behind it and later values replace that one, which
    /// keeps at most two operations per target. At the journal cap a resume still
    /// replaces its target's queued operation rather than being dropped.
    ///
    /// `playbackSession` (history only) makes play counting durable: the first enqueue
    /// for a target and session keeps its `plays`; any later one for the same pair is
    /// queued with `plays` 0, even after a process restart. Sessions are kept 7 days.
    ///
    /// `clearGeneration` is the generation the app holds for the target's category: the edit was
    /// made under it. Inside the journal's one write, the edit is refused with `.cleared` when the token
    /// is not the journal's generation for its category; then `admission(.enqueue)` runs immediately
    /// before the append (a refusal throws `.refused`). A storage retry repeats all of it. A category
    /// the journal does not hold yet learns the token in the same write (nothing is dropped), except one
    /// whose generation was forgotten (`forgetClearGeneration`): that edit throws `.cleared` until a
    /// generation is learned.
    public func enqueue(target: AccountSyncTarget, value: [String: JSONValue]?, observedRevision: String? = nil, clearGeneration: Int64, authority: AccountSyncAuthority, now: Int64,
        playbackSession: String? = nil, admission: AccountSyncAdmission? = nil) async throws -> String {
        try admit(authority, now)
        guard authority.serverStorage else { throw AccountSyncError.denied }
        return try await appendIntent(target: target, value: value, observedRevision: observedRevision,
            clearGeneration: clearGeneration, now: now, playbackSession: playbackSession, admission: admission)
    }

    /// Pin only the position under this grant, never the rest of the server response.
    func offlineResume(_ permit: OfflineProgressPermit, now: Int64) async throws -> Int64? {
        try checkProgress(permit, now: now)
        let target = AccountSyncTarget(kind: .resume, id: permit.sceneId, libraryId: permit.libraryId)
        return try await mutate(now: now) { document in
            try checkProgressDocument(document, category: .resume, generation: permit.resume)
            guard let state = project(document, target),
                  let index = document.observations.firstIndex(where: { key($0.target) == key(target) }) else { throw AccountSyncError.unobserved }
            if !state.hasLocalIntent {
                if !state.valueKnown {
                    let saved = document.observations[index]
                    guard let expires = saved.progressExpiry, now / 1000 < expires,
                          let ms = saved.progressPosition, ms >= 0 else { throw AccountSyncError.unobserved }
                    return ms == 0 ? nil : ms
                }
                document.observations[index].progressExpiry = permit.expires
                document.observations[index].rememberPosition()
            }
            guard let value = state.hasLocalIntent ? state.localValue : state.value else { return nil }
            guard case let .int(position)? = value["positionMs"], position >= 0 else { throw AccountSyncError.invalid }
            return Int64(position)
        }
    }

    private func checkProgress(_ permit: OfflineProgressPermit, now: Int64) throws {
        try open()
        guard account?.accountId == permit.subject, scope.environment == permit.environment,
              now >= 0, now / 1000 >= permit.issued, now / 1000 < permit.expires else { throw AccountSyncError.denied }
    }

    private func checkProgressDocument(_ doc: Document, category: AccountSyncCategory, generation: Int64) throws {
        guard !doc.suspended, doc.held[category] == generation,
              !doc.pendingRefusals.contains(where: { $0.category == category }) else { throw AccountSyncError.cleared }
    }

    func progressIntent(_ permit: OfflineProgressPermit, positionMs: Int64, durationMs: Int64, finished: Bool,
                        historySession: String?, now: Int64, admission: @escaping AccountSyncAdmission) async throws {
        try checkProgress(permit, now: now)
        guard durationMs > 0, (0...durationMs).contains(positionMs) else { throw AccountSyncError.invalid }
        let history = historySession != nil
        let target = AccountSyncTarget(kind: history ? .history : .resume, id: permit.sceneId, libraryId: history ? nil : permit.libraryId)
        let value: [String: JSONValue]? = history
            ? ["plays": .int(1), "watchedSeconds": .double(min(1_000_000, Double(positionMs) / 1000)),
               "durationSeconds": .double(min(1_000_000, Double(durationMs) / 1000))]
            : finished ? nil : ["positionMs": .int(Int(positionMs)), "durationMs": .int(Int(durationMs))]
        _ = try await appendIntent(target: target, value: value, observedRevision: nil, clearGeneration: history ? permit.history : permit.resume,
            now: now, playbackSession: historySession, admission: admission, progress: true)
    }

    private func appendIntent(target: AccountSyncTarget, value: [String: JSONValue]?, observedRevision: String?, clearGeneration: Int64,
                              now: Int64, playbackSession: String?, admission: AccountSyncAdmission?, progress: Bool = false) async throws -> String {
        guard valid(target), let category = AccountSyncCategory(target: target), (0...AccountSyncClearGenerations.maximum).contains(clearGeneration),
              observedRevision == nil || revision(observedRevision),
              playbackSession == nil || target.kind == .history && playbackSession!.range(of: "^[A-Za-z0-9][A-Za-z0-9-]{0,63}$", options: .regularExpression) != nil else { throw AccountSyncError.invalid }
        try validate(value)
        let id = UUID().uuidString.lowercased()
        return try await mutate(now: now) { document in
            if progress { try checkProgressDocument(document, category: category, generation: clearGeneration) }
            if document.held[category] == nil, document.epoch(category) == 0 { document.generations[category.rawValue] = clearGeneration }
            guard document.held[category] == clearGeneration else { throw AccountSyncError.cleared }
            let observation = observe(&document, target, now)
            let base = observedRevision ?? document.observations[observation].revision
            let tail = self.tail(document, target)
            guard tail != nil || revision(base) else { throw AccountSyncError.unobserved }
            document.observations[observation].readID = nil
            if tail == nil, let observedRevision, document.observations[observation].revision != observedRevision {
                document.observations[observation].forget(); document.observations[observation].revision = observedRevision
            }
            var value = value
            if let playbackSession, let counted = self.plays(value), counted > 0 {
                document.counted.removeAll { now - $0.at >= Self.expiryMs }
                if document.counted.contains(where: { $0.target == key(target) && $0.session == playbackSession }) { value?["plays"] = .int(0) }
                else {
                    if document.counted.count >= Self.capacity { document.counted.removeFirst() }
                    document.counted.append(CountedSession(target: key(target), session: playbackSession, at: now))
                }
            }
            var predecessor = tail?.id
            var expected = tail == nil ? base : nil
            var replaced = false // A replacement adds no net entry, so the cap never refuses it.
            if [.resume, .history].contains(target.kind), let tail, tail.state == .pending, tail.attempts == 0 {
                if target.kind == .history { value = mergedHistory(tail.value, value) }
                document.entries.removeAll { $0.id == tail.id }; predecessor = tail.predecessor; expected = tail.expectedRevision; replaced = true
            }
            // Expired records are only kept for display; they give way first.
            while document.entries.count >= Self.capacity, let oldest = document.entries.filter({ $0.state == .expired }).min(by: { $0.sequence < $1.sequence }) {
                document.entries.removeAll { $0.id == oldest.id }
            }
            if document.entries.count >= Self.capacity, target.kind == .resume, let queued = self.tail(document, target), queued.state != .sending {
                // Never drop the newest position: it replaces the queued one. If that one
                // was applied after all, this write conflicts and the server keeps both.
                document.entries.removeAll { $0.id == queued.id }; predecessor = queued.predecessor
                expected = queued.predecessor == nil ? (queued.state == .conflict ? queued.remoteRevision : queued.expectedRevision) : nil
                replaced = true
            }
            // A resume always keeps one successor behind an in-flight operation, even at the cap:
            // at most one per target, so the journal stays within capacity + resumeHeadroom.
            let successor = target.kind == .resume && self.tail(document, target)?.state == .sending
            guard document.entries.count < Self.capacity || replaced || successor, document.nextSequence < Int64.max else { throw AccountSyncError.capacity }
            if let admission, !admission(AccountSyncAdmissionRequest(phase: .enqueue, target: target, category: category, operationId: id, clearGeneration: clearGeneration)) {
                throw AccountSyncError.refused
            }
            document.entries.append(AccountSyncEntry(id: id, target: target, value: value, expectedRevision: expected, predecessor: predecessor,
                sequence: document.nextSequence, createdAt: now, attempts: 0, nextAttemptAt: now, state: .pending, leaseOwner: nil, leaseUntil: 0))
            document.nextSequence += 1
            return id
        }
    }
    /// Adds a queued history increment's plays to a newer one; the newer fields win.
    private func mergedHistory(_ older: [String: JSONValue]?, _ newer: [String: JSONValue]?) -> [String: JSONValue]? {
        guard var merged = newer, let older else { return newer }
        if let queued = plays(older), let added = plays(merged) { merged["plays"] = .int(min(1_000_000, queued + added)) }
        return merged
    }
    private func plays(_ value: [String: JSONValue]?) -> Int? {
        switch value?["plays"] {
        case .int(let count)?: return count
        case .double(let count)? where count >= 0 && count <= 1_000_000 && count.rounded() == count: return Int(count)
        default: return nil
        }
    }
    /// The newest live (not expired) operation for a target.
    private func tail(_ document: Document, _ target: AccountSyncTarget) -> AccountSyncEntry? {
        document.entries.filter { $0.state != .expired && key($0.target) == key(target) }.max { $0.sequence < $1.sequence }
    }
    /// Removes one operation and closes the chain behind it: its follower takes its
    /// predecessor, or, when it was the head, `rebase` (default: its expected revision).
    private func unlink(_ document: inout Document, _ id: String, rebase: String? = nil) {
        guard let entry = document.entries.first(where: { $0.id == id }) else { return }
        for child in document.entries.indices where document.entries[child].predecessor == id {
            document.entries[child].predecessor = entry.predecessor
            if entry.predecessor == nil { document.entries[child].expectedRevision = rebase ?? entry.expectedRevision }
        }
        document.entries.removeAll { $0.id == id }
    }
    /// Operations older than seven days stop. Each stays as an expired record for display,
    /// detached so the operations queued behind it can still be sent.
    private func expire(_ document: inout Document, _ now: Int64) {
        let due = document.entries.filter { $0.state != .expired && now - $0.createdAt >= Self.expiryMs && !($0.state == .sending && $0.leaseUntil > now) }
        for entry in due.sorted(by: { $0.sequence < $1.sequence }) {
            guard let index = document.entries.firstIndex(where: { $0.id == entry.id }) else { continue }
            detach(&document, index)
            document.entries[index].state = .expired; document.entries[index].leaseOwner = nil; document.entries[index].leaseUntil = 0
        }
    }
    /// Takes one operation out of its chain without removing it: its follower takes its
    /// predecessor, or, when it was the head, its expected revision.
    private func detach(_ document: inout Document, _ index: Int) {
        let record = document.entries[index]
        for child in document.entries.indices where document.entries[child].predecessor == record.id {
            document.entries[child].predecessor = record.predecessor
            if record.predecessor == nil { document.entries[child].expectedRevision = record.expectedRevision }
        }
        document.entries[index].predecessor = nil
    }
    /// Older journals kept expired operations in their chains, which wedged
    /// every edit queued behind them. Detach them on load, oldest first.
    private func migrateExpired(_ document: inout Document) {
        let expired = document.entries.filter { $0.state == .expired }.sorted { $0.sequence < $1.sequence }
        for entry in expired {
            guard let index = document.entries.firstIndex(where: { $0.id == entry.id }),
                  document.entries[index].predecessor != nil || document.entries.contains(where: { $0.predecessor == entry.id }) else { continue }
            detach(&document, index)
        }
    }
    /// Calls the generated read transport. A durable ticket rejects late reads
    /// from another task/owner after a newer read, local edit or acknowledgment.
    /// The answer's `clearGenerations` are adopted where greater (`onCleared` reports what that
    /// dropped), and its value is kept only when it was read under the journal's generation for
    /// the target's category, no adoption of that category happened while it was out and its epoch is
    /// the one the read recorded: a read that started before a clear can't bring back what it erased.
    /// A category whose epoch moved while it was out (a forget, a lower refusal, a confirmed lowering)
    /// is not taught by its answer.
    public func refresh(target: AccountSyncTarget, transport: @escaping @Sendable (AccountSyncTarget) async throws -> AccountSyncResult,
        authority: @escaping @Sendable () async -> AccountSyncAuthority,
        clock: @escaping @Sendable () async -> Int64 = { Int64(Date().timeIntervalSince1970 * 1000) },
        onCleared: @Sendable ([AccountSyncCategory: Int64], [AccountSyncEntry]) async -> Void = { _, _ in }) async throws -> AccountSyncSnapshot? {
        try await refresh(target: target, transport: transport, authority: authority, clock: clock, onCleared: onCleared, onClearState: { _ in })
    }
    /// `refresh`, also calling `onClearState` with the clear state its answer's write committed, when that write
    /// changed it (an adoption, a settlement), before `onCleared`. `onClearState` is required and last, in its own
    /// overload, so every call written for the signature above binds as it did.
    public func refresh(target: AccountSyncTarget, transport: @escaping @Sendable (AccountSyncTarget) async throws -> AccountSyncResult,
        authority: @escaping @Sendable () async -> AccountSyncAuthority,
        clock: @escaping @Sendable () async -> Int64 = { Int64(Date().timeIntervalSince1970 * 1000) },
        onCleared: @Sendable ([AccountSyncCategory: Int64], [AccountSyncEntry]) async -> Void = { _, _ in },
        onClearState: @Sendable (AccountSyncClearState) async -> Void) async throws -> AccountSyncSnapshot? {
        let now = await clock(), current = await authority(); try admit(current, now)
        guard current.serverStorage, valid(target), let category = AccountSyncCategory(target: target) else { throw AccountSyncError.denied }
        let readID = UUID().uuidString.lowercased()
        let fence = try await mutate(now: now) { document in
            let index = observe(&document, target, now); document.observations[index].readID = readID
            return document.epochs
        }
        try admit(await authority(), await clock())
        let request = Task { try await transport(target) }; requests[readID] = request
        let result: AccountSyncResult
        do { result = try await withTaskCancellationHandler(operation: { try await request.value }, onCancel: { request.cancel() }) }
        catch { requests[readID] = nil; throw error }
        requests[readID] = nil; try Task.checkCancellation()
        let completedAt = await clock(), latest = await authority(); try admit(latest, completedAt)
        guard latest.serverStorage else { throw AccountSyncError.denied }
        guard result.status == .read, revision(result.revision) else { throw AccountSyncTransportError(.invalid) }
        try validate(result.value)
        let learned = AccountSyncClearGenerations.categories(result.clearGenerations)
        let committed: (value: (adoption: AccountSyncClearAdoption, snapshot: AccountSyncSnapshot?), state: AccountSyncClearState, prior: AccountSyncClearState)
            = try await mutateCommitting(now: completedAt) { document in
            let adoption = learned.map { apply(&document, $0, refused: nil, fence: fence, keeping: readID) } ?? AccountSyncClearAdoption(changes: [:], dropped: [])
            // Fresh only when the answer names the category, its generation is the journal's, the
            // category's epoch is exactly the one the read recorded, and the read still holds its ticket.
            let current = learned?[category] != nil && learned?[category] == document.held[category] && document.epoch(category) == (fence[category.rawValue] ?? 0)
            if current, let index = document.observations.firstIndex(where: { key($0.target) == key(target) }), document.observations[index].readID == readID {
                document.observations[index].adopt(revision: result.revision, value: result.value, at: completedAt)
            }
            return (adoption, project(document, target))
        }
        let outcome = committed.value
        if !committed.state.sameValues(as: committed.prior) { await onClearState(committed.state) }
        if !outcome.adoption.isEmpty { await onCleared(outcome.adoption.changes, outcome.adoption.dropped) }
        return outcome.snapshot
    }
    /// An admitted local read needs no capability probe. Times are epoch milliseconds.
    public func snapshot(target: AccountSyncTarget, authority: AccountSyncAuthority, now: Int64) async throws -> AccountSyncSnapshot? {
        try admit(authority, now)
        guard authority.serverStorage, valid(target) else { throw AccountSyncError.denied }
        return try await mutate(now: now) { project($0, target) }
    }
    /// Drops this one operation. Later operations for the target stay queued as newer
    /// intent: the next one takes its place in the chain. Discarding a conflict accepts
    /// the server's value for that edit (as `resolve` with keepLocal false). An operation
    /// that was sent may have been applied, so its target needs a new canonical read
    /// before the next edit when nothing else is queued for it.
    public func discard(id: String, authority: AccountSyncAuthority, now: Int64) async throws {
        try admit(authority, now)
        guard authority.serverStorage else { throw AccountSyncError.denied }
        try await mutate(now: now) { document in
            guard let entry = document.entries.first(where: { $0.id == id }), entry.state != .sending else { throw AccountSyncError.invalid }
            if entry.state == .conflict, revision(entry.remoteRevision) { useServer(&document, entry, now); return }
            unlink(&document, id)
            // A sent operation may have been applied, so its target needs a new read, but only
            // while nothing newer is queued. An expired record is detached: the operations after
            // it already carry that risk and may have been acknowledged since.
            if entry.attempts > 0, entry.state != .expired, tail(document, entry.target) == nil {
                let index = observe(&document, entry.target, now); document.observations[index].forget(); document.observations[index].revision = nil
            }
        }
    }
    /// Accepts a conflict's server value for this edit only. Later operations for the
    /// target rebase on the server revision and still apply, as newer intent.
    private func useServer(_ document: inout Document, _ entry: AccountSyncEntry, _ now: Int64) {
        let observation = observe(&document, entry.target, now)
        document.observations[observation].adopt(revision: entry.remoteRevision, value: entry.remoteValue, at: now)
        unlink(&document, entry.id, rebase: entry.remoteRevision)
    }
    private func observe(_ document: inout Document, _ target: AccountSyncTarget, _ now: Int64) -> Int {
        if let index = document.observations.firstIndex(where: { key($0.target) == key(target) }) { return index }
        document.observations.append(Observation(target: target, revision: document.entries.first(where: { $0.state != .expired && key($0.target) == key(target) && $0.expectedRevision != nil })?.expectedRevision, observedAt: now))
        return document.observations.count - 1
    }
    private func project(_ document: Document, _ target: AccountSyncTarget) -> AccountSyncSnapshot? {
        guard let observation = document.observations.first(where: { key($0.target) == key(target) }), let revision = observation.revision else { return nil }
        let tail = self.tail(document, target), acknowledged = observation.acknowledged == true
        return AccountSyncSnapshot(target: observation.target, revision: revision, value: observation.value, valueKnown: observation.valueKnown,
            observedAt: observation.observedAt, hasLocalIntent: tail != nil || acknowledged, localValue: tail != nil ? tail?.value : observation.acknowledgedValue,
            needsRefresh: !observation.valueKnown || (observation.valueRevision ?? revision) != revision, hasPendingIntent: tail != nil)
    }
    public func pending(authority: AccountSyncAuthority, now: Int64) async throws -> [AccountSyncEntry] {
        try admit(authority, now)
        guard authority.serverStorage else { throw AccountSyncError.denied }
        return try await mutate(now: now) { $0.entries.sorted { $0.sequence < $1.sequence } }
    }
    public func retry(id: String, authority: AccountSyncAuthority, now: Int64) async throws {
        try admit(authority, now)
        guard authority.serverStorage else { throw AccountSyncError.denied }
        try await mutate(now: now) { document in
            guard let index = document.entries.firstIndex(where: { $0.id == id }), [.pending, .blocked].contains(document.entries[index].state) else { throw AccountSyncError.invalid }
            // Retrying the refused operation ends the account refusal, as `resume` does.
            if document.entries[index].failure == .accountMismatch { document.suspended = false }
            document.entries[index].state = .pending; document.entries[index].nextAttemptAt = now; document.entries[index].failure = nil
        }
    }
    /// Settles one conflict. keepLocal false (use the server version) drops only this
    /// edit and adopts the server value; later edits for the target rebase on it and
    /// still apply. keepLocal true sends this edit again, as a new operation against
    /// the server revision.
    public func resolve(id: String, keepLocal: Bool, authority: AccountSyncAuthority, now: Int64) async throws {
        try admit(authority, now)
        guard authority.serverStorage else { throw AccountSyncError.denied }
        try await mutate(now: now) { document in
            guard let index = document.entries.firstIndex(where: { $0.id == id }), document.entries[index].state == .conflict,
                  revision(document.entries[index].remoteRevision) else { throw AccountSyncError.invalid }
            if !keepLocal { useServer(&document, document.entries[index], now); return }
            let replacement = UUID().uuidString.lowercased()
            for child in document.entries.indices where document.entries[child].predecessor == id { document.entries[child].predecessor = replacement }
            document.entries[index].id = replacement; document.entries[index].expectedRevision = document.entries[index].remoteRevision
            document.entries[index].state = .pending; document.entries[index].createdAt = now; document.entries[index].attempts = 0
            document.entries[index].nextAttemptAt = now; document.entries[index].leaseOwner = nil; document.entries[index].leaseUntil = 0
            document.entries[index].remoteRevision = nil; document.entries[index].remoteValue = nil; document.entries[index].failure = nil
        }
    }
    /// Sends due operations in order. Authority is checked before each claim and again
    /// immediately before each transport call. Canceling the calling task cancels the
    /// in-flight request (the HTTP transport cancels its URLSession task) and stops
    /// before the next operation, throwing CancellationError; the interrupted operation
    /// stays pending under the same identity. `onAcknowledged` runs after each applied
    /// receipt is committed. An authentication, permission or upgrade failure stops the
    /// flush. An `accountMismatch` (Core says the token now names another account) leaves
    /// its operation pending, not blocked, and throws `AccountSyncTransportError(.accountMismatch)`:
    /// the app ends the sign-in. Until `resume` (or `retry` of that operation), every flush of
    /// this outbox throws the same error before sending anything.
    ///
    /// Clear generations: each claim (one journal write) skips operations `admission(.claim)` refuses
    /// (they stay pending) and records its category's generation and epoch; the mutation is sent with
    /// that `clearGeneration`. An `AccountSyncSendGate` reads the journal afresh before the transport is
    /// called and again in the HTTP transport right before the request starts (it is bound to
    /// `AccountSyncSendGate.current` for the call): the operation must still be claimed under its lease,
    /// its category must still hold that generation at exactly that epoch, the outbox must not be retired
    /// and `admission(.send)` must agree. A refusal is `withheld`: the operation goes back to the queue
    /// unsent (its attempt returned, no backoff) and is skipped for the rest of this flush. A send that
    /// passed the gate before a forget, a lower refusal or an adoption may still reach Core; its answer is
    /// stored only if the epoch and the claim are unchanged in the journal write that stores it. A 409
    /// `user_data_erased` adopts the refusal's greater
    /// generations (and categories not held yet), drops the refused write and the changed categories'
    /// edits, calls `onCleared(changes, dropped)` and carries on. A refusal naming a generation of its
    /// category lower than the journal's never lowers it: the refused write is still dropped and
    /// `onLowerRefusal(lowerRefusals)` reports the value, for the app to confirm with a status read and
    /// apply with `adoptConfirmedLowerGeneration` (also `pendingLowerRefusals()`); the category's epoch
    /// rises and its server values and conflict copies go. Each claim records the epochs: the answer to
    /// a send whose category's epoch moved meanwhile teaches nothing about it and stores nothing (no
    /// conflict copy, no receipt, no acknowledgment); the operation goes back to the queue. Applied and
    /// conflict answers adopt greater generations the same way.
    public func flush(transport: @escaping @Sendable (AccountSyncMutation) async throws -> AccountSyncResult,
        authority: @escaping @Sendable () async -> AccountSyncAuthority,
        clock: @escaping @Sendable () async -> Int64 = { Int64(Date().timeIntervalSince1970 * 1000) }, maximum: Int = 100,
        admission: AccountSyncAdmission? = nil,
        onAcknowledged: @Sendable (AccountSyncAcknowledgement) async -> Void = { _ in },
        onLowerRefusal: @Sendable ([AccountSyncCategory: Int64]) async -> Void = { _ in },
        onCleared: @Sendable ([AccountSyncCategory: Int64], [AccountSyncEntry]) async -> Void = { _, _ in }) async throws -> Int {
        try await flush(transport: transport, authority: authority, clock: clock, maximum: maximum, admission: admission, onAcknowledged: onAcknowledged,
            onLowerRefusal: onLowerRefusal, onCleared: onCleared, onClearState: { _ in })
    }
    /// `flush`, also calling `onClearState` with the clear state each answer's write committed, when that write
    /// changed it (an adoption, a lower refusal, a settlement), before `onLowerRefusal` and `onCleared`.
    /// `onClearState` is required and last, in its own overload, so every call written for the signature above
    /// binds as it did.
    public func flush(transport: @escaping @Sendable (AccountSyncMutation) async throws -> AccountSyncResult,
        authority: @escaping @Sendable () async -> AccountSyncAuthority,
        clock: @escaping @Sendable () async -> Int64 = { Int64(Date().timeIntervalSince1970 * 1000) }, maximum: Int = 100,
        admission: AccountSyncAdmission? = nil,
        onAcknowledged: @Sendable (AccountSyncAcknowledgement) async -> Void = { _ in },
        onLowerRefusal: @Sendable ([AccountSyncCategory: Int64]) async -> Void = { _ in },
        onCleared: @Sendable ([AccountSyncCategory: Int64], [AccountSyncEntry]) async -> Void = { _, _ in },
        onClearState: @Sendable (AccountSyncClearState) async -> Void) async throws -> Int {
        guard (1...1000).contains(maximum) else { throw AccountSyncError.invalid }
        var applied = 0
        var withheld: Set<String> = []
        for _ in 0..<maximum {
            try Task.checkCancellation()
            let now = await clock(), current = await authority(); try admit(current, now)
            if !current.serverStorage { return applied }
            let skipped = withheld
            let claimed: (entry: AccountSyncEntry, generation: Int64, fence: [String: Int64])? = try await mutate(now: now) { document in
                // An account refusal suspends all replay until `resume` or `retry`.
                if document.suspended || document.entries.contains(where: { $0.failure == .accountMismatch }) { throw AccountSyncTransportError(.accountMismatch) }
                expire(&document, now)
                let due = document.entries.indices.filter({
                    let item = document.entries[$0]
                    return item.predecessor == nil && item.nextAttemptAt <= now && (item.state == .pending || item.state == .sending && item.leaseUntil <= now) && !skipped.contains(item.id)
                }).sorted(by: { document.entries[$0].sequence < document.entries[$1].sequence })
                for index in due {
                    let item = document.entries[index]
                    guard let category = AccountSyncCategory(target: item.target), let generation = document.held[category] else { continue }
                    if let admission, !admission(AccountSyncAdmissionRequest(phase: .claim, target: item.target, category: category, operationId: item.id, clearGeneration: generation)) { continue }
                    let observation = observe(&document, item.target, now); document.observations[observation].readID = nil
                    document.entries[index].state = .sending; document.entries[index].leaseOwner = UUID().uuidString.lowercased()
                    document.entries[index].leaseUntil = now + 30000; document.entries[index].attempts += 1
                    return (document.entries[index], generation, document.epochs)
                }
                return nil
            }
            guard let claimed, let expected = claimed.entry.expectedRevision, let lease = claimed.entry.leaseOwner,
                  let category = AccountSyncCategory(target: claimed.entry.target) else { return applied }
            let entry = claimed.entry, generation = claimed.generation, fence = claimed.fence, epoch = fence[category.rawValue] ?? 0
            // The claim awaited storage. Admit again immediately before sending, so a
            // policy that expired or stopped allowing offline storage meanwhile, or a
            // canceled task, never sends under the earlier admission.
            let sendAt = await clock(), sending = await authority()
            do {
                try Task.checkCancellation(); try admit(sending, sendAt)
                guard sending.serverStorage else { try await release(entry.id, lease, sent: false, sendAt); return applied }
            } catch {
                // The refusal is what the caller sees; a failed release is logged with it.
                if !retired { await releaseAfterRefusal(entry.id, lease, sent: false, sendAt, refusal: error) }
                throw error
            }
            // The last check before the network, on a fresh read of the journal: still claimed under this
            // lease (a forget, an adoption or a purge drops it), the generation still held at exactly the
            // claim's epoch.
            let gate = AccountSyncSendGate(request: AccountSyncAdmissionRequest(phase: .send, target: entry.target, category: category, operationId: entry.id,
                clearGeneration: generation), lease: lease, epoch: epoch, memo: memo, storage: storage, scope: name, admission: admission)
            await gate.prepare()
            guard gate.admits() else {
                if !retired { try await release(entry.id, lease, sent: false, sendAt) }
                withheld.insert(entry.id); continue
            }
            let input = AccountSyncMutation(target: entry.target, clearGeneration: generation, operationId: entry.id, expectedRevision: expected, value: entry.value)
            let request = Task { try await AccountSyncSendGate.$current.withValue(gate) { try await transport(input) } }
            requests[lease] = request
            var result: AccountSyncResult?, failure: AccountSyncTransportError?
            do {
                result = try await withTaskCancellationHandler(operation: { try await request.value }, onCancel: { request.cancel() })
                guard let result, revision(result.revision), [.applied, .conflict].contains(result.status) else { throw AccountSyncTransportError(.invalid) }
            } catch { failure = error as? AccountSyncTransportError ?? AccountSyncTransportError(.network) }
            requests[lease] = nil
            if Task.isCancelled {
                // The outcome is unknown: keep the identity and its attempt for a later replay.
                if !retired { let now = await clock(); try await release(entry.id, lease, sent: true, now) }
                throw CancellationError()
            }
            if let refusal = failure, refusal.code == .withheld {
                if gate.sent {
                    // A request already passed the gate (a retry inside the transport was refused):
                    // the outcome is unknown, so it is a network failure, its attempt kept.
                    failure = AccountSyncTransportError(.network)
                } else {
                    // Refused before anything went on the wire: not sent, no backoff, nothing stored.
                    if !retired { try await release(entry.id, lease, sent: false, await clock()) }
                    withheld.insert(entry.id); continue
                }
            }
            // Authority lost while the request was out: the outcome is unknown, so the operation
            // goes back to the queue under the same identity rather than waiting out its lease.
            let completedAt = await clock(), latest = await authority()
            do { try admit(latest, completedAt) }
            catch { if !retired { await releaseAfterRefusal(entry.id, lease, sent: true, completedAt, refusal: error) }; throw error }
            if !latest.serverStorage { try await release(entry.id, lease, sent: true, completedAt); return applied }
            if let failure, failure.code == .cleared, failure.cleared == nil { throw AccountSyncTransportError(.invalid) }
            let learned = result.flatMap { AccountSyncClearGenerations.categories($0.clearGenerations) }
            // The answer is stored in one journal write: its operation (only while still claimed under
            // this lease and at the claim's epoch), the generations it teaches (only for categories whose
            // epoch is still the claim's) and, for a 409 user_data_erased, the refusal.
            let committed: (value: (acknowledged: Bool, adoption: AccountSyncClearAdoption, refused: [AccountSyncEntry]), state: AccountSyncClearState,
                prior: AccountSyncClearState) = try await mutateCommitting(now: completedAt) { document in
                let claimedIndex = document.entries.firstIndex(where: { $0.id == entry.id && $0.state == .sending && $0.leaseOwner == lease })
                if let failure, failure.code == .cleared, let cleared = failure.cleared {
                    let adoption = apply(&document, cleared.generations, refused: cleared.category, fence: fence)
                    // The refused write is dropped even when the generation it names is the one held.
                    guard let item = document.entries.first(where: { $0.id == entry.id && $0.state == .sending && $0.leaseOwner == lease }) else { return (false, adoption, []) }
                    unlink(&document, item.id)
                    return (false, adoption, [item])
                }
                if let failure, failure.code == .accountMismatch { document.suspended = true }
                guard let index = claimedIndex else {
                    return (false, learned.map { apply(&document, $0, refused: nil, fence: fence) } ?? AccountSyncClearAdoption(changes: [:], dropped: []), [])
                }
                document.entries[index].leaseOwner = nil; document.entries[index].leaseUntil = 0
                if let failure {
                    document.entries[index].failure = failure.code
                    if failure.code == .accountMismatch {
                        // Refused before the provider: nothing for the signed-in account was touched.
                        // The operation waits, due as soon as replay resumes; its failure suspends
                        // replay for this whole outbox until `resume` or `retry`.
                        document.entries[index].state = .pending; document.entries[index].nextAttemptAt = completedAt
                        return (false, AccountSyncClearAdoption(changes: [:], dropped: []), [])
                    }
                    document.entries[index].state = [.network, .server].contains(failure.code) ? .pending : .blocked
                    let backoff = min(Int64(300000), Int64(1000) << min(document.entries[index].attempts, 8))
                    document.entries[index].nextAttemptAt = completedAt + max(backoff, min(86_400_000, max(0, failure.retryAfterMs)))
                    return (false, AccountSyncClearAdoption(changes: [:], dropped: []), [])
                }
                guard let result else { throw AccountSyncError.corrupt }
                let observation = observe(&document, entry.target, completedAt)
                var acknowledged = false
                if document.epoch(category) != epoch {
                    // An answer made before an epoch change of the category (a lower refusal, a confirmed
                    // lowering, a forget) stores nothing, neither a conflict copy nor a receipt: the
                    // operation goes back to the queue under its identity for an answer under the
                    // current epoch, and what was read of the target goes.
                    document.entries[index].state = .pending; document.entries[index].nextAttemptAt = completedAt
                    document.observations[observation].forgetServerValue()
                } else if result.status == .conflict {
                    try validate(result.value)
                    document.observations[observation].adopt(revision: result.revision, value: result.value, at: completedAt)
                    document.entries[index].state = .conflict; document.entries[index].remoteRevision = result.revision; document.entries[index].remoteValue = result.value
                } else {
                    // The server now holds this write. Keep it as this device's latest value
                    // until the target is read again (history is an increment, not a value).
                    var seen = document.observations[observation]
                    if seen.valueRevision == nil, seen.valueKnown { seen.valueRevision = seen.revision }
                    seen.revision = result.revision; seen.observedAt = completedAt; seen.readID = nil
                    seen.acknowledged = entry.target.kind == .history ? nil : true
                    seen.acknowledgedValue = entry.target.kind == .history ? nil : entry.value
                    document.observations[observation] = seen
                    unlink(&document, entry.id, rebase: result.revision)
                    acknowledged = true
                }
                let adoption = learned.map { apply(&document, $0, refused: nil, fence: fence) } ?? AccountSyncClearAdoption(changes: [:], dropped: [])
                return (acknowledged, adoption, [])
            }
            let outcome = committed.value
            if !committed.state.sameValues(as: committed.prior) { await onClearState(committed.state) }
            if outcome.acknowledged, let result {
                applied += 1
                await onAcknowledged(AccountSyncAcknowledgement(target: entry.target, operationId: entry.id, revision: result.revision, value: entry.value))
            }
            if let failure, failure.code == .cleared {
                await onCleared(outcome.adoption.changes, outcome.adoption.dropped + outcome.refused)
                if !outcome.adoption.lowerRefusals.isEmpty { await onLowerRefusal(outcome.adoption.lowerRefusals) }
                continue
            }
            if !outcome.adoption.changes.isEmpty || !outcome.adoption.dropped.isEmpty { await onCleared(outcome.adoption.changes, outcome.adoption.dropped) }
            if let failure, failure.code == .accountMismatch { throw failure }
            if let failure, [.authentication, .permission, .upgrade].contains(failure.code) { return applied }
        }
        return applied
    }
    /// Ends an account refusal: replay, suspended since Core answered `accountMismatch`, goes on
    /// at the next `flush`, starting with the refused operations. Call it once this outbox's
    /// account is the signed-in one again. (`retry` of the refused operation also ends it.)
    public func resume(authority: AccountSyncAuthority, now: Int64) async throws {
        try admit(authority, now)
        guard authority.serverStorage else { throw AccountSyncError.denied }
        try await mutate(now: now) { document in
            for index in document.entries.indices where document.entries[index].failure == .accountMismatch {
                document.entries[index].failure = nil
                if document.entries[index].state == .pending { document.entries[index].nextAttemptAt = min(document.entries[index].nextAttemptAt, now) }
            }
            document.suspended = false
        }
    }
    /// Releases after an authority refusal. The refusal is thrown by the caller (as Kotlin throws
    /// it with the release failure suppressed); a release failure is logged, and the operation is
    /// reclaimed when its lease ends.
    private func releaseAfterRefusal(_ id: String, _ lease: String, sent: Bool, _ now: Int64, refusal: Error) async {
        do { try await release(id, lease, sent: sent, now) }
        catch { NSLog("AccountSyncOutbox: releasing operation %@ after %@ failed: %@", id, String(describing: refusal), String(describing: error)) }
    }
    /// Returns a claimed operation to the queue; an unsent one gives its attempt back.
    private func release(_ id: String, _ lease: String, sent: Bool, _ now: Int64) async throws {
        try await mutate(now: now) { document in
            guard let index = document.entries.firstIndex(where: { $0.id == id }), document.entries[index].state == .sending,
                  document.entries[index].leaseOwner == lease else { return }
            document.entries[index].state = .pending; document.entries[index].leaseOwner = nil; document.entries[index].leaseUntil = 0
            if !sent { document.entries[index].attempts = max(0, document.entries[index].attempts - 1) }
        }
    }
    /// Removes what the current policy no longer allows the journal to keep. Call it
    /// whenever the effective policy changes or expires (OfflineAccountSession.enforcePolicy
    /// does). A fresh policy with offlineStorageAllowed=false removes every observation,
    /// pending intent and counted playback session, and cancels in-flight requests.
    /// A missing or expired policy removes the values read from the server (observed
    /// favorites, resume, history, playlists, settings, and server values on records in
    /// every state); the user's own data stays sealed, unreadable until a fresh policy
    /// admits it: unsent edits, applied writes not yet read back, counted playback
    /// sessions and opaque revisions.
    /// A conflict whose server value is purged returns to pending against its old
    /// revision, so the next flush asks the server again rather than overwriting it.
    /// Kept edits are plaintext in protected app storage, guarded by admission, not
    /// encrypted. `keepUnsentEdits` false makes a lapsed policy remove them too.
    public func purge(policy: EffectiveClientPolicy?, now: Int64, keepUnsentEdits: Bool = true) async throws {
        try open(); guard now >= 0 else { throw AccountSyncError.clock }
        let fresh = policy.map { $0.version.rawValue == "v1" && $0.environment.rawValue == scope.environment && $0.revision >= 0 &&
            (1...300).contains($0.cacheTtlSeconds) && $0.expiresAt.timeIntervalSince1970 * 1000 > Double(now) && (account?.admits($0) ?? true) } ?? false
        let denied = fresh && policy?.rules.offlineStorageAllowed == false
        if denied || !fresh && !keepUnsentEdits {
            for task in requests.values { task.cancel() }
            try await mutate(now: now) { $0.entries.removeAll(); $0.observations.removeAll(); $0.counted.removeAll() }
            return
        }
        if fresh { return }
        try await mutate(now: now) { document in
            // Values read from the server go; the user's own applied writes stay sealed with
            // the unsent edits.
            for index in document.observations.indices { document.observations[index].forgetServerValue() }
            // Server values go in every state, including conflicts that have since expired.
            for index in document.entries.indices {
                if document.entries[index].state == .conflict { document.entries[index].state = .pending; document.entries[index].nextAttemptAt = now; document.entries[index].failure = nil }
                document.entries[index].remoteRevision = nil; document.entries[index].remoteValue = nil
            }
        }
    }
    public func clear() async throws { try await clearWithState() }
    /// `clear()`, returning the clear state its write committed: generations, epochs and pending refusals
    /// unchanged, and the revision one higher when the clear removed anything (a journal already empty keeps
    /// its revision, and a version 2 one its version).
    @discardableResult
    public func clearWithState() async throws -> AccountSyncClearState {
        try open(); for task in requests.values { task.cancel() }
        return try await commit(now: nil, clearing: false) { document in
            document.entries.removeAll(); document.observations.removeAll(); document.counted.removeAll(); return ((), true)
        }.state
    }
    func retire() { retired = true; memo.retire(); for task in requests.values { task.cancel() } }
    public func close() async throws {
        retire()
        try await mutate(clearing: true) { $0.entries.removeAll(); $0.observations.removeAll(); $0.counted.removeAll(); $0.retired = true }
    }
    private func mutate<T: Sendable>(now: Int64? = nil, clearing: Bool = false, _ action: (inout Document) throws -> T) async throws -> T {
        try await transact(now: now, clearing: clearing) { document in (try action(&document), true) }
    }
    /// `mutate`, returning also the clear state it committed and the one it read.
    private func mutateCommitting<T: Sendable>(now: Int64?, _ action: (inout Document) throws -> T) async throws
        -> (value: T, state: AccountSyncClearState, prior: AccountSyncClearState) {
        try await commit(now: now, clearing: false) { document in (try action(&document), true) }
    }
    /// Folds a version 1 journal and the `outbox-clear` sidecar of the helpers before into version 3, in
    /// the caller's journal write: the larger of each generation and epoch, the union of the pending lower
    /// refusals, the account refusal, an unfinished adoption (`adopting`: those categories are dropped)
    /// and an unfinished drop (`dropping`). Without a sidecar, a version 1 journal's entries carry no
    /// generation and are dropped, as the first open did. Returns the sidecar's revision when there is one
    /// to replace by a tombstone after the write.
    private func fold(_ document: inout Document, journalExisted: Bool) async throws -> Int64? {
        let stored = try await storage.read(scope: name, collection: AccountSyncLegacySidecar.collection)
        guard stored.revision >= 0 else { throw AccountSyncError.corrupt }
        let legacy = try stored.data.map(AccountSyncLegacySidecar.decode)
        document.version = Document.version
        guard let legacy, !legacy.isTombstone else {
            if journalExisted { _ = drop(&document, Set(AccountSyncCategory.allCases)) }
            return nil
        }
        for (key, value) in legacy.generations ?? [:] where AccountSyncCategory(rawValue: key) != nil { document.generations[key] = max(document.generations[key] ?? value, value) }
        for (key, value) in legacy.epochs ?? [:] { document.epochs[key] = max(document.epochs[key] ?? 0, value) }
        if legacy.suspended == true { document.suspended = true }
        _ = drop(&document, legacy.adoptingCategories)
        dropServerValues(&document, legacy.droppingCategories)
        let union = document.refusals + (legacy.lowerRefusals ?? [])
        document.refusals = AccountSyncCategory.allCases.compactMap { category in
            union.filter { $0.category == category && document.held[category] == $0.expectedHeld && document.epoch(category) == $0.epoch }.last
        }
        return stored.revision
    }
    /// After a fold is written, the sidecar becomes a tombstone (version 3), which every earlier helper
    /// refuses as corrupt. Best effort: the version 3 journal is what fences them.
    private func bury(_ revision: Int64) async {
        var revision = revision
        for _ in 0..<4 {
            do {
                if try await storage.replace(scope: name, collection: AccountSyncLegacySidecar.collection, revision: revision, data: AccountSyncLegacySidecar.tombstone, payloads: [:], livePayloads: []) { return }
                let stored = try await storage.read(scope: name, collection: AccountSyncLegacySidecar.collection)
                if let data = stored.data, (try? AccountSyncLegacySidecar.decode(data))?.isTombstone == true { return }
                revision = stored.revision
            } catch { NSLog("AccountSyncOutbox: replacing the clear sidecar with a tombstone failed: %@", String(describing: error)); return }
        }
    }
    /// One compare-and-set of the journal: `action` returns its result and whether to write; an unwritten
    /// attempt changes nothing (a version 1 journal is still written, folded).
    private func transact<T: Sendable>(now: Int64?, clearing: Bool, _ action: (inout Document) throws -> (T, Bool)) async throws -> T {
        try await commit(now: now, clearing: clearing, action).value
    }
    /// The revision a journal (of any version) recorded, read leniently: `close()` writes a fresh journal
    /// without decoding the one it replaces, but its revision still goes on from there.
    private struct RevisionProbe: Decodable { let revision: UInt64? }
    /// One journal transaction (see `transact`). Also returns the clear state it committed (or, without a
    /// write, the state it read) and the clear state it read (`prior`). The revision rises by one in the write
    /// of a committed change: a fold, a close, any change of the document the action made, or observations the
    /// size cap trims. A clock-only move of `lastTime`, a write that changes nothing, a read and a failed write
    /// leave it, and leave a version 2 journal version 2: it becomes version 3 with its first committed change.
    private func commit<T: Sendable>(now: Int64?, clearing: Bool, _ action: (inout Document) throws -> (T, Bool)) async throws
        -> (value: T, state: AccountSyncClearState, prior: AccountSyncClearState) {
        for _ in 0..<32 {
            if !clearing { try open() }
            let stored = try await storage.read(scope: name, collection: "outbox")
            if !clearing { try open() }
            var document: Document
            do { document = !clearing ? try stored.data.map { try JSONDecoder().decode(Document.self, from: $0) } ?? Document(scope: scope) : Document(scope: scope) }
            catch { throw AccountSyncError.corrupt }
            if clearing { document.revision = stored.data.flatMap { try? JSONDecoder().decode(RevisionProbe.self, from: $0).revision } ?? 0 }
            document.normalize()
            var folded = false, sidecar: Int64?
            if !clearing, stored.data == nil || document.version == 1 {
                sidecar = try await fold(&document, journalExisted: stored.data != nil); folded = stored.data != nil || sidecar != nil
            }
            guard stored.revision >= 0, document.version == Document.version || document.version == 2, document.revision < UInt64.max,
                  document.scope == scope, document.nextSequence >= 0, document.lastTime >= 0,
                  document.entries.count <= Self.capacity + Self.resumeHeadroom, document.observations.count <= 500, document.counted.count <= Self.capacity,
                  document.generations.values.allSatisfy({ (0...AccountSyncClearGenerations.maximum).contains($0) }), document.epochs.values.allSatisfy({ $0 >= 0 }),
                  document.counted.allSatisfy({ $0.target.count == 4 && $0.at >= 0 && $0.session.range(of: "^[A-Za-z0-9][A-Za-z0-9-]{0,63}$", options: .regularExpression) != nil }) else { throw AccountSyncError.corrupt }
            if document.retired && !clearing { throw AccountSyncError.closed }
            let before = document, prior = clearState(document)
            migrateExpired(&document)
            var observed: Set<[String]> = []
            for item in document.observations {
                guard valid(item.target), observed.insert(key(item.target)).inserted, item.revision == nil || revision(item.revision), item.observedAt >= 0, !item.valueKnown || item.revision != nil,
                      item.valueRevision == nil || revision(item.valueRevision) else { throw AccountSyncError.corrupt }
                try validate(item.value); try validate(item.acknowledgedValue)
            }
            var ids: Set<String> = []
            for entry in document.entries {
                guard UUID(uuidString: entry.id) != nil, ids.insert(entry.id).inserted, valid(entry.target), entry.sequence >= 0, entry.createdAt >= 0,
                      entry.attempts >= 0, entry.nextAttemptAt >= 0, entry.leaseUntil >= 0,
                      entry.expectedRevision == nil || revision(entry.expectedRevision),
                      entry.predecessor != nil || entry.expectedRevision != nil || entry.state == .expired, entry.state != .expired || entry.predecessor == nil else { throw AccountSyncError.corrupt }
                try validate(entry.value)
            }
            for entry in document.entries {
                if let predecessor = entry.predecessor {
                    guard let parent = document.entries.first(where: { $0.id == predecessor }), parent.sequence < entry.sequence, key(parent.target) == key(entry.target) else { throw AccountSyncError.corrupt }
                }
            }
            // An older captured clock can resume after a concurrent newer write;
            // retain a high-water time without treating scheduling as rollback.
            if let now { document.lastTime = max(now, document.lastTime) }
            let (result, write) = try action(&document)
            if !write && !folded { if !clearing { try open() }; return (result, prior, prior) }
            var changed = folded || clearing
            if !changed {
                var unmoved = before; unmoved.lastTime = document.lastTime
                let canonical = JSONEncoder(); canonical.outputFormatting = .sortedKeys
                changed = try canonical.encode(unmoved) != canonical.encode(document)
            }
            if changed { document.version = Document.version; document.revision += 1 }
            var data = try JSONEncoder().encode(document)
            while document.observations.count > 500 || data.count > 8 * 1024 * 1024 {
                guard let disposable = document.observations.filter({ observation in !document.entries.contains(where: { key($0.target) == key(observation.target) }) }).min(by: { $0.observedAt < $1.observedAt }) else { throw AccountSyncError.capacity }
                document.observations.removeAll { key($0.target) == key(disposable.target) }
                // Dropping an observation is a committed change too.
                if !changed { changed = true; document.version = Document.version; document.revision += 1 }
                data = try JSONEncoder().encode(document)
            }
            if try await storage.replace(scope: name, collection: "outbox", revision: stored.revision, data: data, payloads: [:], livePayloads: []) {
                if let sidecar { await bury(sidecar) }
                if !clearing { try open() }
                return (result, clearState(document), prior)
            }
        }
        throw AccountSyncError.contention
    }

}
