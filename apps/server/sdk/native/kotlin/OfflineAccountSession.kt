package app.velvet.sdk

import app.velvet.sdk.models.EffectiveClientPolicy
import java.io.Closeable

class OfflineAccountException(val code: String = "cleanupFailed") : IllegalStateException(when (code) {
    "cleanupFailed" -> "Offline account cleanup did not finish"
    else -> "Offline account: $code"
})

/** One retained owner per authenticated sign-in generation. Keep scope.account
 * stable through refresh/restart and rotate it after sign-out. Device-only data
 * never enters sync. Normal policy expiry is not account retirement: completed
 * downloads retain only their separately signed, bounded playback grants.
 *
 * Construction restores the account binding from storage before any store is returned: the
 * session's own binding document, else the offline context pinned by an earlier session.
 * [accountId] is the signed-in account's `EffectiveClientPolicy.accountId` (the offline
 * context's `subject`) as the app learned it over this sign-in's authenticated connection; it
 * must match a stored binding (code `accountMismatch` otherwise). Without either, the session
 * stays unbound and refuses every policy until `downloads.pinContext` pins the authenticated
 * offline context. [installationId] is a random lowercase UUID the app keeps for this account
 * on this device, if it keeps one; otherwise the SDK creates and keeps it. */
class OfflineAccountSession(private val scope: OfflineScope, storage: OfflineDocumentStorage, clock: ()->Long = System::currentTimeMillis,
    cacheBytes: Long = 64L*1024*1024, cacheEntries: Int = 2000, downloadBytes: Long = 64L*1024*1024*1024, downloadItems: Int = 100,
    accountId: String? = null, installationId: String? = null) : Closeable {
    /** The server account this session belongs to; see [OfflineAccountPin]. */
    val account = OfflineAccountPin(strict = true)
    val downloads = OfflineDownloadManager(scope,storage,clock,downloadBytes,downloadItems,account,installationId)
    init {
        try {
            if(accountId!=null && !OfflineAccountPin.valid(accountId)) throw OfflineAccountException("invalid")
            val binding=OfflineAccountBinding(scope,storage)
            val stored=binding.read();val pinned=downloads.persistedAccount()
            if(stored!=null && pinned!=null && stored!=pinned) throw OfflineAccountException("accountMismatch")
            val known=stored ?: pinned
            if(accountId!=null && known!=null && accountId!=known) throw OfflineAccountException("accountMismatch")
            (accountId ?: known)?.let {id-> account.bind(id);if(stored==null) binding.write(id);account.markDurable()}
            account.persist={id->binding.write(id)}
        } catch(error: Exception) {downloads.retire();throw error} // A session that failed to open owns nothing.
    }
    val cache = OfflineCache(scope,OfflineDocumentCacheStorage(storage),cacheBytes,cacheEntries,account)
    val sync = AccountSyncOutbox(scope,storage,account)
    @Volatile private var retired = false
    val isActive get() = !retired
    /** Only while the download remains admitted. No authority to read other targets or send edits. */
    fun offlineResume(permit: OfflineProgressPermit, now: Long): Long? {
        if(retired || downloads.installationId()!=permit.installation || retired) throw OfflineAccountException("denied")
        return sync.offlineResume(permit,now)
    }
    fun recordOfflineProgress(permit: OfflineProgressPermit, positionMs: Long, durationMs: Long, finished: Boolean,
        historySession: String? = null, now: Long, admission: AccountSyncAdmission) {
        if(retired || downloads.installationId()!=permit.installation || retired) throw OfflineAccountException("denied")
        sync.progressIntent(permit,positionMs,durationMs,finished,historySession,now,admission)
    }
    companion object {
        /** Whether a missing or expired policy keeps the user's own sync data sealed (plaintext,
         * unreadable until a fresh policy admits it). Decided by the owner on 2026-11-10: keep.
         * Setting it to false makes a lapsed policy purge the whole journal. */
        const val KEEPS_UNSENT_EDITS_WHEN_POLICY_LAPSES = true
    }
    /** Returns [policy] when it is fresh, for this environment, and for this session's account.
     * It never binds the account: an unbound session throws code `unbound`, and a policy for
     * another account, or naming none, throws `accountMismatch`; a missing or stale one throws
     * `denied`. Times are epoch ms. */
    fun admit(policy: EffectiveClientPolicy?, now: Long): EffectiveClientPolicy {
        if(policy==null || policy.version.value!="v1" || policy.environment.value!=scope.environment || policy.revision<0 || policy.cacheTtlSeconds !in 1..300 ||
            policy.expiresAt.toInstant().toEpochMilli()<=now) throw OfflineAccountException("denied")
        val bound=account.accountId ?: throw OfflineAccountException("unbound")
        if(policy.accountId!=bound) throw OfflineAccountException("accountMismatch")
        return policy
    }
    /** Purges everything the current policy no longer allows. Call it on every policy
     * change and when the held policy expires; pass null when no policy is known.
     * [policy] is the account's effective policy (sync journal); [libraries] gives each
     * library's policy for cached entries and downloads and defaults to [policy].
     * Downloads: readers stop; a fresh policy that disallows offline downloads deletes
     * the files; without a fresh policy a download plays only under its playback grant.
     * Cache: entries the policy does not allow are deleted (all of them when it is missing
     * or expired). Sync: see [AccountSyncOutbox.purge]. Only a policy [admit] returns is
     * enforced as a policy: any other (stale, another environment, malformed, another
     * account's, or any while the session is unbound) is treated as no policy, so it never
     * deletes downloads, the pinned context or the user's own sync data. Another account's
     * policy also throws `accountMismatch` afterwards. Every step is attempted; the first
     * failure is thrown afterwards. */
    fun enforcePolicy(policy: EffectiveClientPolicy?, now: Long, libraries: OfflineDownloadAuthority? = null,
        keepUnsentEdits: Boolean = KEEPS_UNSENT_EDITS_WHEN_POLICY_LAPSES) {
        var effective: EffectiveClientPolicy?=null;var mismatch=false
        if(policy!=null) try {effective=admit(policy,now)} catch(error: OfflineAccountException) {mismatch=error.code=="accountMismatch"}
        val admitted=effective
        val given: OfflineDownloadAuthority=libraries ?: {admitted}
        val authority: OfflineDownloadAuthority={library->given(library)?.takeIf {account.admits(it)}}
        val denied=admitted!=null && !admitted.rules.offlineStorageAllowed
        val results=listOf<()->Unit>({account.ensureDurable()},{downloads.reconcile(authority)},{if(denied) downloads.purgeAll()},{sync.purge(admitted,now,keepUnsentEdits)},{cache.purge(authority,now)}).map {runCatching(it)}
        results.firstNotNullOfOrNull {it.exceptionOrNull()}?.let {throw it}
        if(mismatch) throw OfflineAccountException("accountMismatch")
    }
    /** No I/O precedes invalidating the player, cache and pending publication. From inside one of
     * the download manager's callbacks (including an inline invalidation callback) this and [close]
     * throw `reentrantOperation` before changing anything. */
    fun retire() {downloads.checkReentry();retired=true;downloads.retire();sync.retire();cache.retire()}
    /** Attempt every cleanup even when one protected store is unavailable. The
     * caller retains this retired owner for retry, never reopening its scope. */
    override fun close() {
        retire()
        val results=listOf<()->Unit>({downloads.close()},{sync.close()},{cache.close()}).map {runCatching(it)}
        if(results.any {it.isFailure})throw OfflineAccountException()
    }
}
