import Foundation

/// A user-data category with its own clear generation. `allCases` is the canonical order used
/// in JSON, the `Velvet-Clear-Generations` header and the shared fixture.
public enum AccountSyncCategory: String, Sendable, Codable, CaseIterable {
    case resume
    case sceneFavorites = "scene_favorites"
    case entityFavoritesPerformers = "entity_favorites.performers"
    case entityFavoritesStudios = "entity_favorites.studios"
    case entityFavoritesTags = "entity_favorites.tags"
    case playlists
    case history
    case settings
    case recommendationFeedback = "recommendation_feedback"
    case releaseFollowing = "release_following"
    case savedSearches = "saved_searches"
    case clips = "clips"
    case ratings = "ratings"

    /// The category of a sync target. An entity favorite needs its `entityKind`; without one it has none.
    public init?(target: AccountSyncTarget) {
        switch target.kind {
        case .resume: self = .resume
        case .sceneFavorite: self = .sceneFavorites
        case .entityFavorite:
            switch target.entityKind {
            case .performers?: self = .entityFavoritesPerformers
            case .studios?: self = .entityFavoritesStudios
            case .tags?: self = .entityFavoritesTags
            case nil: return nil
            }
        case .playlist: self = .playlists
        case .history: self = .history
        case .setting: self = .settings
        }
    }

    /// The category whose `clearGeneration` a direct REST write sends, by its operation ID and what
    /// decides it: `kind` (entity favorites: performers, studios or tags), `action` (recommendation
    /// feedback) or `operation` (release following). Nil for reads and clears, which send none
    /// (feedback `reset` and release-following `erase` are clears).
    public init?(operationId: String, kind: String? = nil, action: String? = nil, operation: String? = nil) {
        switch operationId {
        case "putSceneResume", "deleteSceneResume", "hideContinueItem": self = .resume
        case "putSceneFavorite", "deleteSceneFavorite": self = .sceneFavorites
        case "putEntityFavorite", "deleteEntityFavorite":
            switch kind {
            case "performers": self = .entityFavoritesPerformers
            case "studios": self = .entityFavoritesStudios
            case "tags": self = .entityFavoritesTags
            default: return nil
            }
        case "putUserSettings", "deleteUserSettings": self = .settings
        case "putPlaylist", "deletePlaylist": self = .playlists
        case "recordViewingHistory", "removeViewingHistoryEntry": self = .history
        case "putSavedSearch", "deleteSavedSearch": self = .savedSearches
        case "putClip", "deleteClip": self = .clips
        case "putSceneRating", "deleteSceneRating": self = .ratings
        case "putRecommendationFeedback":
            guard let action, action != "reset" else { return nil }
            self = .recommendationFeedback
        case "updateReleaseFollowing", "putReleaseFollowing":
            guard let operation, ["follow", "unfollow", "state"].contains(operation) else { return nil }
            self = .releaseFollowing
        default: return nil
        }
    }
}

/// Core refused a write made against another generation (409 `user_data_erased`): `category` is the
/// refused write's category and `generations` the account's generations after the refusal.
public struct AccountSyncCleared: Sendable, Equatable {
    public let category: AccountSyncCategory
    public let generations: [AccountSyncCategory: Int64]
    public init(category: AccountSyncCategory, generations: [AccountSyncCategory: Int64]) { self.category = category; self.generations = generations }
}

/// What an adoption changed: each changed category's new generation, and the journal entries it
/// dropped (queued edits of those categories in every state, plus a refused write). `lowerRefusals`
/// holds each refused category whose refusal named a generation lower than the journal's: it was not
/// adopted. Confirm it with a fresh status read (`GET /api/v1/user-data`), then call
/// `adoptConfirmedLowerGeneration` with the value read and the generation held when the refusal came.
public struct AccountSyncClearAdoption: Sendable {
    public let changes: [AccountSyncCategory: Int64]
    public let dropped: [AccountSyncEntry]
    public let lowerRefusals: [AccountSyncCategory: Int64]
    /// The journal's clear state as the adoption's own write committed it (or, when it changed nothing, as
    /// that transaction read it). Set by `AccountSyncOutbox.adoptClearGenerations`; nil for an adoption made
    /// elsewhere (the pure rule, an app's own value).
    public var state: AccountSyncClearState?
    public init(changes: [AccountSyncCategory: Int64], dropped: [AccountSyncEntry], lowerRefusals: [AccountSyncCategory: Int64] = [:]) {
        self.changes = changes; self.dropped = dropped; self.lowerRefusals = lowerRefusals
    }
    public var isEmpty: Bool { changes.isEmpty && dropped.isEmpty && lowerRefusals.isEmpty }
}

/// The question an app's admission answers before an edit is queued, claimed or sent. A clearing
/// flag for the category (set while the app clears it) is the usual reason to refuse.
public struct AccountSyncAdmissionRequest: Sendable {
    public enum Phase: Sendable { case enqueue, claim, send }
    public let phase: Phase
    public let target: AccountSyncTarget
    public let category: AccountSyncCategory
    public let operationId: String?
    public let clearGeneration: Int64
    public init(phase: Phase, target: AccountSyncTarget, category: AccountSyncCategory, operationId: String?, clearGeneration: Int64) {
        self.phase = phase; self.target = target; self.category = category; self.operationId = operationId; self.clearGeneration = clearGeneration
    }
}
/// Synchronous and non-blocking: it runs inside the journal's mutation and under the request's lock.
public typealias AccountSyncAdmission = @Sendable (AccountSyncAdmissionRequest) -> Bool

/// The rules of `api/fixtures/clear-generation-cases.json`.
public enum AccountSyncClearGenerations {
    public static let header = "Velvet-Clear-Generations"
    public static let maximum: Int64 = 999_999_999_999_999

    /// Parses a `Velvet-Clear-Generations` value (an RFC 8941 Dictionary of key=integer). Nil means the
    /// header is invalid and teaches nothing: a member that is not key=integer (1 to 15 digits, no
    /// sign or parameters), an empty member, or spaces around "=". Unknown keys are ignored, a
    /// missing known key is not learned, and a repeated key's last value wins. Spaces and tabs may
    /// surround the commas and the value.
    public static func parse(_ value: String) -> [AccountSyncCategory: Int64]? {
        let trimmed = trim(Substring(value))
        if trimmed.isEmpty { return [:] }
        var generations: [AccountSyncCategory: Int64] = [:]
        for member in trimmed.split(separator: ",", omittingEmptySubsequences: false) {
            let item = trim(member)
            guard let equals = item.firstIndex(of: "=") else { return nil }
            let key = item[item.startIndex..<equals], digits = item[item.index(after: equals)...]
            guard let first = key.unicodeScalars.first, first == "*" || ("a"..."z").contains(first),
                  key.unicodeScalars.allSatisfy({ ("a"..."z").contains($0) || ("0"..."9").contains($0) || "_.*-".unicodeScalars.contains($0) }),
                  (1...15).contains(digits.count), digits.unicodeScalars.allSatisfy({ ("0"..."9").contains($0) }), let number = Int64(digits) else { return nil }
            if let category = AccountSyncCategory(rawValue: String(key)) { generations[category] = number }
        }
        return generations
    }
    private static func trim(_ value: Substring) -> Substring {
        var value = value
        while let first = value.first, first == " " || first == "\t" { value.removeFirst() }
        while let last = value.last, last == " " || last == "\t" { value.removeLast() }
        return value
    }
    /// Writes the categories held, in canonical order, as Core does.
    public static func serialize(_ generations: [AccountSyncCategory: Int64]) -> String {
        AccountSyncCategory.allCases.compactMap { category in generations[category].map { "\(category.rawValue)=\($0)" } }.joined(separator: ", ")
    }
    /// The known categories of a body map (`clearGenerations`); unknown keys are ignored. Nil when a
    /// value is out of range, which teaches nothing.
    public static func categories(_ map: [String: Int64]) -> [AccountSyncCategory: Int64]? {
        var generations: [AccountSyncCategory: Int64] = [:]
        for (key, value) in map {
            guard (0...maximum).contains(value) else { return nil }
            if let category = AccountSyncCategory(rawValue: key) { generations[category] = value }
        }
        return generations
    }
    /// Rule 3. A category is adopted when its learned value is greater than the held one, or not held
    /// yet; nothing is ever lowered here. `changed` lists, in canonical order, the held categories
    /// whose value changed: those drop their queued edits and server copies. From a refusal
    /// (`refused`), a value of the refused category lower than the held one is not adopted but
    /// returned in `lowerRefusals`: the namespace may have been reset or restored, or the refusal may
    /// be late. The app confirms it with a fresh status read and lowers the journal with
    /// `AccountSyncOutbox.adoptConfirmedLowerGeneration`.
    public static func adopt(held: [AccountSyncCategory: Int64], learned: [AccountSyncCategory: Int64], refused: AccountSyncCategory? = nil)
        -> (generations: [AccountSyncCategory: Int64], changed: [AccountSyncCategory], lowerRefusals: [AccountSyncCategory: Int64]) {
        var result = held
        var changed: Set<AccountSyncCategory> = []
        var lower: [AccountSyncCategory: Int64] = [:]
        for (category, value) in learned {
            guard let current = held[category] else { result[category] = value; continue }
            if value > current { result[category] = value; changed.insert(category) }
            else if category == refused, value < current { lower[category] = value }
        }
        return (result, AccountSyncCategory.allCases.filter(changed.contains), lower)
    }
}


/// The journal's clear state, read or written in one journal transaction: the generations it holds (a category
/// it does not hold is absent), every category's epoch, the pending lower refusals (canonical order) and the
/// journal's `revision`. The revision rises by exactly one in the same compare-and-set as every committed change
/// of the journal (clear state, queued operations, observations; not a read, a no-op or a failed write), never
/// goes down (also across `clear()` and `close()`), and starts at 0 for a new scope or a journal an earlier SDK
/// wrote. Mirror it by revision: publish a state only when its revision is strictly greater than the one
/// published last; never assemble one from separate reads.
public struct AccountSyncClearState: Sendable, Equatable {
    public let revision: UInt64
    public let generations: [AccountSyncCategory: Int64]
    public let epochs: [AccountSyncCategory: Int64]
    public let pendingRefusals: [AccountSyncLowerRefusal]
    public init(revision: UInt64, generations: [AccountSyncCategory: Int64], epochs: [AccountSyncCategory: Int64], pendingRefusals: [AccountSyncLowerRefusal]) {
        self.revision = revision; self.generations = generations; self.epochs = epochs; self.pendingRefusals = pendingRefusals
    }
    /// Whether `other` holds the same generations, epochs and pending refusals, whatever its revision.
    public func sameValues(as other: AccountSyncClearState) -> Bool {
        generations == other.generations && epochs == other.epochs && pendingRefusals == other.pendingRefusals
    }
}

/// What `AccountSyncOutbox.forgetClearGenerationWithState` did: the dropped entries (oldest first) and the
/// clear state its write committed.
public struct AccountSyncClearForget: Sendable {
    public let dropped: [AccountSyncEntry]
    public let state: AccountSyncClearState
    public init(dropped: [AccountSyncEntry], state: AccountSyncClearState) { self.dropped = dropped; self.state = state }
}

/// What `AccountSyncOutbox.adoptConfirmedLowerGenerationWithState` did: whether it lowered, and the clear
/// state its transaction committed (unchanged, with the same revision, when it did not lower).
public struct AccountSyncLowerConfirmation: Sendable {
    public let lowered: Bool
    public let state: AccountSyncClearState
    public init(lowered: Bool, state: AccountSyncClearState) { self.lowered = lowered; self.state = state }
}

/// A refusal that named a generation of its category lower than the journal's, kept in the journal until
/// the app confirms it (`AccountSyncOutbox.adoptConfirmedLowerGeneration`) or the journal's generation or
/// epoch for the category changes. `generation` is the refusal's value, `expectedHeld` the journal's
/// generation when it came, `epoch` the category's epoch after it.
public struct AccountSyncLowerRefusal: Codable, Sendable, Equatable {
    public let category: AccountSyncCategory
    public let generation: Int64
    public let expectedHeld: Int64
    public let epoch: Int64
    public init(category: AccountSyncCategory, generation: Int64, expectedHeld: Int64, epoch: Int64) {
        self.category = category; self.generation = generation; self.expectedHeld = expectedHeld; self.epoch = epoch
    }
}

/// The `outbox-clear` sidecar of the helpers before journal version 2 (version 1 and 2 sidecars), read
/// only to fold it into the journal once. Version 2 journals keep all clear state themselves; after the
/// fold the sidecar is replaced by a tombstone (version 3, `movedTo`), which every earlier helper refuses
/// as corrupt.
struct AccountSyncLegacySidecar: Decodable, Sendable {
    static let collection = "outbox-clear"
    static let tombstone = Data(#"{"version":3,"movedTo":"outbox"}"#.utf8)
    var version: Int
    var generations: [String: Int64]?
    var adopting: [String]?
    var suspended: Bool?
    var epochs: [String: Int64]?
    var lowerRefusals: [AccountSyncLowerRefusal]?
    var dropping: [String]?
    var movedTo: String?
    var isTombstone: Bool { version == 3 && movedTo == "outbox" }
    var adoptingCategories: Set<AccountSyncCategory> { Set((adopting ?? []).compactMap(AccountSyncCategory.init(rawValue:))) }
    var droppingCategories: Set<AccountSyncCategory> { Set((dropping ?? []).compactMap(AccountSyncCategory.init(rawValue:))) }
    static func decode(_ data: Data) throws -> AccountSyncLegacySidecar {
        let sidecar: AccountSyncLegacySidecar
        do { sidecar = try JSONDecoder().decode(AccountSyncLegacySidecar.self, from: data) } catch { throw AccountSyncError.corrupt }
        guard sidecar.isTombstone || (1...2).contains(sidecar.version),
              (sidecar.generations ?? [:]).values.allSatisfy({ (0...AccountSyncClearGenerations.maximum).contains($0) }),
              (sidecar.epochs ?? [:]).values.allSatisfy({ $0 >= 0 }) else { throw AccountSyncError.corrupt }
        return sidecar
    }
}

/// What the send gate reads of the journal: its version, retirement, generations and epochs, and which
/// operation is claimed under which lease. Decoded without the rest of the document.
struct AccountSyncJournalView: Decodable, Sendable {
    struct Claim: Decodable, Sendable { let id: String; let state: String; let leaseOwner: String? }
    let version: Int
    let retired: Bool?
    let generations: [String: Int64]?
    let epochs: [String: Int64]?
    let entries: [Claim]?
    /// Whether the operation `id`, claimed under `lease` with `category` at `generation` and `epoch`, may
    /// still go out: still claimed under that lease, the generation still held and the epoch unchanged.
    func admits(_ id: String, lease: String, _ category: AccountSyncCategory, generation: Int64, epoch: Int64) -> Bool {
        version == 3 && retired != true && generations?[category.rawValue] == generation && (epochs?[category.rawValue] ?? 0) == epoch
            && (entries ?? []).contains { $0.id == id && $0.state == AccountSyncState.sending.rawValue && $0.leaseOwner == lease }
    }
}

/// The journal view as last read, keyed by its storage revision, so the send gate decodes only a journal
/// that changed; and whether the outbox is retired.
final class AccountSyncGenerationMemo: @unchecked Sendable {
    private let lock = NSLock()
    private var revision: Int64 = -1
    private var view: AccountSyncJournalView?
    private var retired = false
    func retire() { lock.lock(); retired = true; lock.unlock() }
    var isRetired: Bool { lock.lock(); defer { lock.unlock() }; return retired }
    /// Reads the journal's current revision from storage and decodes its view only when it changed.
    func load(storage: any OfflineDocumentStorage, scope: String) async throws -> AccountSyncJournalView? {
        let stored = try await storage.read(scope: scope, collection: "outbox")
        let cached: AccountSyncJournalView?? = lock.withLock { stored.revision == revision ? .some(view) : .none }
        if let cached { return cached }
        let view: AccountSyncJournalView?
        do { view = try stored.data.map { try JSONDecoder().decode(AccountSyncJournalView.self, from: $0) } } catch { throw AccountSyncError.corrupt }
        // Overlapping loads: whichever view has the higher revision wins, and is what this load returns, so a
        // load whose older read finishes last never answers from that older journal.
        return lock.withLock { () -> AccountSyncJournalView? in
            if stored.revision >= revision { revision = stored.revision; self.view = view; return view }
            return self.view
        }
    }
}

/// Decides, immediately before a claimed mutation goes on the wire, whether it may still be sent, from a
/// fresh read of the journal (shared by every outbox instance and process of the account): the operation
/// is still claimed under its lease, its category still holds the generation and the epoch it was claimed
/// under (a forget and a relearn of the same value move the epoch), the outbox is not retired, and the
/// app's `admission(.send)` agrees. A refusal before anything was sent is `withheld`: the operation goes
/// back to the queue unsent, with no backoff. Once a request of the mutation passed the gate (`sent`), a
/// later refusal is an uncertain send, handled as a network failure.
///
/// A send that passed the gate before a forget, a lower refusal or an adoption landed may still reach Core:
/// no client can take back bytes already on the way. Its answer is never stored, because the journal
/// write that would store it checks the epoch and the claim in the same compare-and-set.
///
/// `flush` checks it before calling the transport and binds it to `current` for the call.
/// `AccountSyncHTTPTransport` calls `prepare()` after `authorize` resolves and `admitsSend()` under its
/// task lock, immediately before `resume()`. A custom transport does the same right before its request.
public final class AccountSyncSendGate: @unchecked Sendable {
    public let request: AccountSyncAdmissionRequest
    private let memo: AccountSyncGenerationMemo
    private let storage: any OfflineDocumentStorage
    private let scope: String
    private let admission: AccountSyncAdmission?
    private let lease: String
    private let epoch: Int64
    private let lock = NSLock()
    private var stored: Bool?
    private var passed = false
    init(request: AccountSyncAdmissionRequest, lease: String, epoch: Int64, memo: AccountSyncGenerationMemo, storage: any OfflineDocumentStorage, scope: String,
        admission: AccountSyncAdmission?) {
        self.request = request; self.lease = lease; self.epoch = epoch; self.memo = memo; self.storage = storage; self.scope = scope; self.admission = admission
    }
    /// Reads the journal from storage (decoding its view only when its revision changed). A failed read
    /// refuses.
    public func prepare() async {
        let current: Bool
        do {
            current = try await memo.load(storage: storage, scope: scope)?.admits(request.operationId ?? "", lease: lease, request.category,
                generation: request.clearGeneration, epoch: epoch) ?? false
        } catch { current = false }
        lock.withLock { stored = current }
    }
    /// The decision, without recording a send: refused until `prepare()` has read the journal.
    public func admits() -> Bool {
        lock.lock(); let stored = self.stored; lock.unlock()
        return stored == true && !memo.isRetired && (admission?(request) ?? true)
    }
    /// `admits()`, recording that a request goes on the wire when it does. Synchronous and non-blocking.
    public func admitsSend() -> Bool {
        guard admits() else { return false }
        lock.lock(); passed = true; lock.unlock()
        return true
    }
    /// Whether a request of this mutation passed the gate.
    public var sent: Bool { lock.lock(); defer { lock.unlock() }; return passed }
    /// The gate of the mutation `flush` is sending, for the transport it calls.
    @TaskLocal public static var current: AccountSyncSendGate?
}
