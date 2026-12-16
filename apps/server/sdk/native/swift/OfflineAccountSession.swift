import Foundation
#if canImport(CryptoKit)
public enum OfflineAccountError: Error, Sendable {
    case cleanupFailed
    /// An account id that is not valid.
    case invalid
    /// No fresh policy for this environment.
    case denied
    /// The policy, or the account id given, belongs to another account than this session's.
    case accountMismatch
    /// The session has no authenticated account yet (no account id given and no offline
    /// context pinned), so it refuses every policy.
    case unbound
}

/// One retained owner per authenticated sign-in generation. Keep scope.account
/// stable through token refresh/restart and rotate it after sign-out. Device-only
/// collections never enter sync. Policy expiry is not account retirement; a
/// completed movie has only the authority of its separately bounded signed grants.
public actor OfflineAccountSession {
    public nonisolated let cache: OfflineCache
    public nonisolated let sync: AccountSyncOutbox
    public nonisolated let downloads: OfflineDownloadManager
    /// The server account this session belongs to; see `OfflineAccountPin`.
    public nonisolated let account: OfflineAccountPin
    private nonisolated let environment: String
    private var retired = false
    public var isActive: Bool { !retired }
    /// Whether a missing or expired policy keeps the user's own sync data sealed (plaintext,
    /// unreadable until a fresh policy admits it). Decided by the owner on 2026-11-10: keep.
    /// Setting it to false makes a lapsed policy purge the whole journal.
    public static let keepsUnsentEditsWhenPolicyLapses = true
    /// Opens the session for `scope`. The account binding is restored from storage before any
    /// store is returned: the session's own binding document, else the offline context pinned
    /// by an earlier session. `accountId` is the signed-in account's `EffectiveClientPolicy.accountId`
    /// (the offline context's `subject`) as the app learned it over this sign-in's authenticated
    /// connection; it must match a stored binding (`accountMismatch` otherwise). Without either,
    /// the session stays unbound and refuses every policy until `downloads.pinContext` pins the
    /// authenticated offline context. `installationId` is a random lowercase UUID the app keeps
    /// for this account on this device, if it keeps one; otherwise the SDK creates and keeps it.
    public init(scope: OfflineScope, storage: any OfflineDocumentStorage,
        clock: @escaping @Sendable () -> Int64 = { Int64(Date().timeIntervalSince1970 * 1000) },
        cacheBytes: Int64 = 64 * 1024 * 1024, cacheEntries: Int = 2000,
        downloadBytes: Int64 = 64 * 1024 * 1024 * 1024, downloadItems: Int = 100,
        accountId: String? = nil, installationId: String? = nil) async throws {
        if let accountId { guard OfflineAccountPin.valid(accountId) else { throw OfflineAccountError.invalid } }
        let account = OfflineAccountPin(strict: true)
        let binding = try OfflineAccountBinding(scope: scope, storage: storage)
        let downloads = try OfflineDownloadManager(scope: scope, storage: storage, clock: clock, maximumBytes: downloadBytes, maximumItems: downloadItems,
            account: account, installationId: installationId)
        let stored = try await binding.read(), pinned = try await downloads.persistedAccount()
        if let stored, let pinned, stored != pinned { throw OfflineAccountError.accountMismatch }
        let known = stored ?? pinned
        if let accountId, let known, accountId != known { throw OfflineAccountError.accountMismatch }
        if let id = accountId ?? known {
            _ = account.bind(id)
            if stored == nil { try await binding.write(id) }
            account.markDurable()
        }
        account.persist = { id in try await binding.write(id) }
        self.account = account; environment = scope.environment; self.downloads = downloads
        cache = try OfflineCache(scope: scope, storage: OfflineDocumentCacheStorage(storage: storage), maximumBytes: cacheBytes, maximumEntries: cacheEntries, account: account)
        sync = try AccountSyncOutbox(scope: scope, storage: storage, account: account)
    }
    /// Scoped to a still-admitted download. No cache, transport or flush access.
    public func offlineResume(_ permit: OfflineProgressPermit, now: Int64) async throws -> Int64? {
        guard !retired, try await downloads.installationId() == permit.installation, !retired else { throw OfflineAccountError.denied }
        return try await sync.offlineResume(permit, now: now)
    }

    /// A history session queues one counted play. Without it this queues only resume.
    public func recordOfflineProgress(_ permit: OfflineProgressPermit, positionMs: Int64, durationMs: Int64,
        finished: Bool, historySession: String? = nil, now: Int64, admission: @escaping AccountSyncAdmission) async throws {
        guard !retired, try await downloads.installationId() == permit.installation, !retired else { throw OfflineAccountError.denied }
        try await sync.progressIntent(permit, positionMs: positionMs, durationMs: durationMs, finished: finished,
                                      historySession: historySession, now: now, admission: admission)
    }

    /// Returns `policy` when it is fresh, for this environment, and for this session's account.
    /// It never binds the account: an unbound session throws `unbound`, and a policy for another
    /// account, or naming none, throws `accountMismatch`. Times are epoch ms.
    public nonisolated func admit(_ policy: EffectiveClientPolicy?, now: Int64) throws -> EffectiveClientPolicy {
        guard let policy, policy.version == .v1, policy.environment.rawValue == environment, policy.revision >= 0, (1...300).contains(policy.cacheTtlSeconds),
              policy.expiresAt.timeIntervalSince1970 * 1000 > Double(now) else { throw OfflineAccountError.denied }
        guard let bound = account.accountId else { throw OfflineAccountError.unbound }
        guard policy.accountId == bound else { throw OfflineAccountError.accountMismatch }
        return policy
    }
    /// Purges everything the current policy no longer allows. Call it on every policy
    /// change and when the held policy expires; pass nil when no policy is known.
    /// `policy` is the account's effective policy (sync journal); `libraries` gives each
    /// library's policy for cached entries and downloads and defaults to `policy`.
    /// Only a policy `admit` returns is enforced as a policy: any other (stale, another
    /// environment, malformed, another account's, or any while the session is unbound) is
    /// treated as no policy, so it never deletes downloads, the pinned context or the user's
    /// own sync data. Another account's policy also throws `accountMismatch` afterwards.
    /// Downloads: readers stop; a fresh policy that disallows offline downloads deletes
    /// the files; without a fresh policy a download plays only under its playback grant.
    /// Cache: entries the policy does not allow are deleted (all of them when it is missing
    /// or expired). Sync: see `AccountSyncOutbox.purge`. Every step is attempted; the first
    /// failure is thrown afterwards.
    public func enforcePolicy(_ policy: EffectiveClientPolicy?, now: Int64, libraries: OfflineDownloadAuthority? = nil,
        keepUnsentEdits: Bool = OfflineAccountSession.keepsUnsentEditsWhenPolicyLapses) async throws {
        var effective: EffectiveClientPolicy?, mismatch = false
        if policy != nil {
            do { effective = try admit(policy, now: now) }
            catch OfflineAccountError.accountMismatch { mismatch = true }
            catch {}
        }
        let given: OfflineDownloadAuthority = libraries ?? { [effective] _ in effective }
        let account = account
        let authority: OfflineDownloadAuthority = { library in given(library).flatMap { account.admits($0) ? $0 : nil } }
        var failure: Error?
        do { try await account.ensureDurable() } catch { failure = failure ?? error }
        do { try await downloads.reconcile(authority: authority) } catch { failure = failure ?? error }
        if let effective, !effective.rules.offlineStorageAllowed {
            do { try await downloads.purgeAll() } catch { failure = failure ?? error }
        }
        do { try await sync.purge(policy: effective, now: now, keepUnsentEdits: keepUnsentEdits) } catch { failure = failure ?? error }
        do { try await cache.purge(policy: authority, now: now) } catch { failure = failure ?? error }
        if let failure { throw failure }
        if mismatch { throw OfflineAccountError.accountMismatch }
    }
    /// Actor hops invalidate memory only; no store/network cleanup starts until
    /// every player, cache and pending publication owner has been retired.
    /// Exempt from the reentrancy check: it cannot throw, does no I/O, and an operation it
    /// interrupts then fails with `closed` and writes nothing more. `close` is checked.
    public func retire() async {
        retired = true
        await downloads.retire(); await sync.retire(); await cache.retire()
    }
    /// All cleanup attempts finish, even when one protected store is unavailable.
    /// Retain this retired owner for retry instead of reopening its scope.
    public func close() async throws {
        try await downloads.checkReentry()
        await retire()
        let cache = cache, sync = sync, downloads = downloads
        let success = await withTaskGroup(of: Bool.self) { group in
            group.addTask { do { try await downloads.close(); return true } catch { return false } }
            group.addTask { do { try await sync.close(); return true } catch { return false } }
            group.addTask { do { try await cache.close(); return true } catch { return false } }
            var success = true
            for await result in group { if !result { success = false } }
            return success
        }
        if !success { throw OfflineAccountError.cleanupFailed }
    }
}
#endif
