package app.velvet.sdk

import app.velvet.sdk.models.AccountSyncMutation
import app.velvet.sdk.models.AccountSyncResult
import app.velvet.sdk.models.AccountSyncTarget
import app.velvet.sdk.models.EffectiveClientPolicy
import com.fasterxml.jackson.annotation.JsonValue
import com.fasterxml.jackson.databind.JsonNode
import com.fasterxml.jackson.module.kotlin.jacksonObjectMapper
import com.fasterxml.jackson.module.kotlin.readValue
import java.net.URI
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap

/** Codes include `cleared` (the edit's clear generation is not the journal's for its category, or the
 * category is being adopted: adopt what the app learned and enqueue again with the current generation)
 * and `refused` (the app's admission refused the edit). */
class AccountSyncException(val code: String) : IllegalStateException("Account outbox: $code")
/** Codes include `withheld` (the send gate refused the mutation before it went on the wire) and
 * `cleared` (409 user_data_erased; [cleared] names the refused category and the account's
 * generations). Neither is ever stored in the journal: a withheld operation goes back to the queue,
 * a cleared one is dropped. */
class AccountSyncTransportException(val code: String, val retryAfterMs: Long = 0, val cleared: AccountSyncCleared? = null) : IllegalStateException("Account sync: $code")
/** Core refused a request whose `expectedAccount` names another account than the signed-in one. */
private const val ACCOUNT_MISMATCH = "accountMismatch"
data class AccountSyncAuthority(val policy: EffectiveClientPolicy, val serverStorage: Boolean)
enum class AccountSyncState(@get:JsonValue val value: String) { PENDING("pending"), SENDING("sending"), CONFLICT("conflict"), BLOCKED("blocked"), EXPIRED("expired") }
data class AccountSyncEntry(
    var id: String, val target: AccountSyncTarget, val value: Map<String,Any?>?, var expectedRevision: String?, var predecessor: String?,
    val sequence: Long, var createdAt: Long, var attempts: Int = 0, var nextAttemptAt: Long,
    var state: AccountSyncState = AccountSyncState.PENDING, var leaseOwner: String? = null, var leaseUntil: Long = 0,
    var failure: String? = null, var remoteRevision: String? = null, var remoteValue: Map<String,Any?>? = null,
)

/** Canonical value and this device's latest intent are separate: an applied
 * receipt supplies a revision but no canonical server timestamps.
 *
 * [value] is the last canonical value read (or received with a conflict), in the
 * server's read shape. It can be older than [revision] after this device's own write
 * was applied; [needsRefresh] is then true. [hasLocalIntent] means [localValue] is this
 * device's latest value for the target, in the mutation input shape: either still
 * queued ([hasPendingIntent]) or applied by the server but not yet read back. Present
 * [localValue] when it is set, so a read during an outage shows the last value this
 * device synced, not absence. History is an increment, not a value, so an applied
 * history write leaves no local value. */
data class AccountSyncSnapshot(val target: AccountSyncTarget, val revision: String, val value: Map<String,Any?>?, val valueKnown: Boolean,
    val observedAt: Long, val hasLocalIntent: Boolean, val localValue: Map<String,Any?>?, val needsRefresh: Boolean, val hasPendingIntent: Boolean = hasLocalIntent)

/** Sent after a mutation's applied receipt is durably committed and its operation
 * left the journal. Apps that keep their own projections of account data (a cached
 * playlist list, favorites shelf, continue-watching row) update or invalidate them
 * here; the journal stops overlaying this intent once it is acknowledged. [value] is
 * the intent that was applied (null is a deletion). It carries no canonical server
 * timestamps; read the resource again for those. */
data class AccountSyncAcknowledgement(val target: AccountSyncTarget, val operationId: String, val revision: String, val value: Map<String,Any?>?)

/** Cancels the actual HTTP request. The outbox cancels it on retirement; a caller
 * cancels the one it passes to [AccountSyncOutbox.flush] when its job or worker
 * stops (for a coroutine: `coroutineContext.job.invokeOnCompletion { signal.cancel() }`). */
class AccountSyncCancellation {
    @Volatile var isCancelled = false
        private set
    /** The send gate of the mutation [AccountSyncOutbox.flush] sends with this signal; the HTTP
     * transport checks it before the request goes on the wire. */
    @Volatile var sendGate: AccountSyncSendGate? = null
        internal set
    private val listeners = mutableMapOf<String,()->Unit>()
    fun onCancel(action: ()->Unit): AutoCloseable {
        val id = UUID.randomUUID().toString()
        val invoke = synchronized(listeners) { if (isCancelled) true else { listeners[id]=action;false } }
        if (invoke) action()
        return AutoCloseable { synchronized(listeners) { listeners.remove(id) };Unit }
    }
    fun cancel() {
        val actions = synchronized(listeners) {
            if (isCancelled) return
            isCancelled=true;val values=listeners.values.toList();listeners.clear();values
        }
        actions.forEach { runCatching { it() } }
    }
}

/** Server-account intent only. Device-only collections never enter this journal.
 * Callers bind the generated transport and current account/policy authority. */
/** [account] is the session's account pin; a policy for another account (or any policy,
 * while the session has no authenticated account) is refused. Without one, as on its own,
 * the outbox checks no account. */
class AccountSyncOutbox(scope: OfflineScope, private val storage: OfflineDocumentStorage, private val account: OfflineAccountPin? = null) {
    /** [valueRevision] is the revision [value] was read at (null in older journals means
     * [revision]); [acknowledged] holds this device's write applied at [revision] until
     * the target is read again. */
    private data class Observation(val target: AccountSyncTarget, var revision: String? = null, var value: Map<String,Any?>? = null,
        var valueKnown: Boolean = false, var observedAt: Long, var readID: String? = null, var valueRevision: String? = null,
        var acknowledged: Boolean = false, var acknowledgedValue: Map<String,Any?>? = null,
        var progressExpiry: Long? = null, var progressPosition: Long? = null) {
        fun rememberPosition() {
            if(progressExpiry!=null) progressPosition=if(value==null) 0L else value?.get("positionMs")?.toString()?.toLongOrNull()?.takeIf { it>=0 }
        }
        /** A canonical value at [revision] replaces anything this device inferred. */
        fun adopt(revision: String?, value: Map<String,Any?>?, time: Long) {
            this.revision=revision;this.value=value;rememberPosition();valueKnown=true;valueRevision=revision;observedAt=time;readID=null;acknowledged=false;acknowledgedValue=null
        }
        fun forget() {progressPosition=null;forgetServerValue();acknowledged=false;acknowledgedValue=null}
        /** Drops what was read from the server; this device's own applied write stays. */
        fun forgetServerValue() {value=null;valueKnown=false;valueRevision=null;readID=null}
        /** A clear of the category erased the server copy and this device's applied writes. The opaque
         * revision stays (an edit against it answers a conflict). A read in flight loses its ticket: its
         * answer may have been made before the clear, whatever generation it names. Only [keeping], the read
         * whose own answer taught the clear, keeps it. */
        fun forgetCleared(keeping: String? = null) {
            progressPosition=null;progressExpiry=null
            value=null;valueKnown=false;valueRevision=null;acknowledged=false;acknowledgedValue=null
            if(readID!=keeping) readID=null
        }
    }
    /** One counted playback session, so a restarted process never counts a view twice. */
    private data class CountedSession(val target: String, val session: String, val at: Long)
    /** The journal: one document, version 3, holding the queued operations, observations, counted sessions, all
     * clear-generation state ([generations], [epochs], the account refusal [suspended], pending [lowerRefusals]) and
     * the journal's [revision]. Every operation reads it, decides and writes it with one compare-and-set, retried on
     * a conflict, so no check can be separated from the write it guards and no change is ever half made. Version 1
     * journals (and the `outbox-clear` sidecar of the helpers before) are folded into version 3 by the first
     * operation; a version 2 journal (an earlier SDK, no revision) reads as revision 0 and becomes version 3 at its
     * first committed change. Earlier helpers refuse version 3 as corrupt and never rewrite it (their `close()`
     * excepted, as for version 2).
     *
     * [epochs]: each category's epoch (0 when absent), raised by a forget, a lower refusal and a confirmed lowering
     * in the same write as the change, never lowered or removed. A request records the epochs it read; its answer
     * may teach a category or store anything of it only while that category's epoch is still exactly the
     * recorded one. */
    private data class Document(var version: Int = VERSION, var retired: Boolean = false, val scope: OfflineScope,
        var nextSequence: Long = 0, var lastTime: Long = 0, var entries: MutableList<AccountSyncEntry> = mutableListOf(), var observations: MutableList<Observation> = mutableListOf(),
        var countedSessions: MutableList<CountedSession> = mutableListOf(), var generations: MutableMap<String,Long> = mutableMapOf(),
        var epochs: MutableMap<String,Long> = mutableMapOf(), var suspended: Boolean = false, var lowerRefusals: MutableList<AccountSyncLowerRefusal> = mutableListOf(),
        /** Raised by one in the same write as every committed change; 0 for a journal an earlier SDK wrote. Not written
         * while 0, so a version 2 journal written back unchanged stays as an earlier SDK reads it. */
        @get:com.fasterxml.jackson.annotation.JsonInclude(com.fasterxml.jackson.annotation.JsonInclude.Include.NON_DEFAULT)
        var revision: Long = 0) {
        @get:com.fasterxml.jackson.annotation.JsonIgnore val held: Map<AccountSyncCategory,Long>
            get() = generations.entries.mapNotNull { (key,value) -> AccountSyncCategory.fromKey(key)?.let { it to value } }.toMap()
        fun epoch(category: AccountSyncCategory): Long = epochs[category.key] ?: 0L
        fun advance(category: AccountSyncCategory) {epochs[category.key]=epoch(category)+1}
        /** The lower refusals still pending: the journal still holds what each came against, at its epoch. */
        fun pendingRefusals(): List<AccountSyncLowerRefusal> = lowerRefusals.filter { held[it.category]==it.expectedHeld && epoch(it.category)==it.epoch }
        companion object { const val VERSION = 3 }
    }
    private val mapper = jacksonObjectMapper()
    private val scope: OfflineScope
    private val name: String
    @Volatile private var retired = false
    private val requests = ConcurrentHashMap.newKeySet<AccountSyncCancellation>()
    init {
        val uri = runCatching { URI(scope.server) }.getOrElse { throw AccountSyncException("invalid") }
        if (uri.scheme?.lowercase() !in listOf("http","https") || uri.host.isNullOrBlank() || uri.rawUserInfo!=null || uri.rawQuery!=null || uri.rawFragment!=null ||
            scope.account.isEmpty() || scope.account.length>2048 || scope.environment !in listOf("production","demo")) throw AccountSyncException("invalid")
        val port = if (uri.scheme.equals("https",true) && uri.port==443 || uri.scheme.equals("http",true) && uri.port==80) -1 else uri.port
        this.scope=scope.copy(server=URI(uri.scheme.lowercase(),null,uri.host.lowercase(),port,uri.path.trimEnd('/'),null,null).toASCIIString())
        name=mapper.writeValueAsString(listOf(this.scope.server,this.scope.environment,this.scope.account))
    }
    private fun open() { if (retired) throw AccountSyncException("closed") }
    // Clear generations, in the journal document.
    /** The journal view the send gate read last (its cache), and retirement. */
    private val memo = AccountSyncGenerationMemo()
    /** A claimed operation, its category and generation, and the epochs its claim read. */
    private data class Claim(val entry: AccountSyncEntry, val category: AccountSyncCategory, val generation: Long, val fence: Map<String,Long>)
    /** What one journal write stored of a send's answer. */
    private class Outcome(val acknowledged: Boolean, val adoption: AccountSyncClearAdoption, val refused: List<AccountSyncEntry>)
    /** Drops what a clear of [categories] erased: their entries in every state (a sending one's lease no longer
     * matches, so its answer stores nothing), their observations' server values, applied values and reads in
     * flight (only [keeping], the read whose own answer taught the clear, keeps its ticket) and, for history, the
     * counted sessions. Returns the dropped entries, oldest first. */
    private fun drop(doc: Document, categories: Set<AccountSyncCategory>, keeping: String? = null): List<AccountSyncEntry> {
        if(categories.isEmpty()) return emptyList()
        fun inside(target: AccountSyncTarget) = AccountSyncCategory.of(target)?.let { it in categories } ?: false
        val gone=doc.entries.filter { inside(it.target) }.sortedBy { it.sequence }
        val ids=gone.map { it.id }.toSet();doc.entries.removeAll { it.id in ids }
        doc.observations.filter { inside(it.target) }.forEach { it.forgetCleared(keeping) }
        if(AccountSyncCategory.HISTORY in categories) doc.countedSessions.clear()
        return gone.map(::copy)
    }
    /** After a lower refusal: Core may have been reset, so everything read of [categories] goes: observations'
     * values and read tickets, and the conflict copies (`remoteValue`, `remoteRevision`) of their entries, a
     * conflict going back to pending against its old revision (the next send asks Core again). Queued edits and
     * applied values stay: the refusal may be late, and Core refuses an edit the reset made stale anyway. */
    private fun dropServerValues(doc: Document, categories: Set<AccountSyncCategory>) {
        fun inside(target: AccountSyncTarget) = AccountSyncCategory.of(target)?.let { it in categories } ?: false
        doc.observations.filter { inside(it.target) }.forEach { it.forgetServerValue() }
        doc.entries.filter { inside(it.target) }.forEach {
            if(it.state==AccountSyncState.CONFLICT) {it.state=AccountSyncState.PENDING;it.nextAttemptAt=doc.lastTime;it.failure=null}
            it.remoteRevision=null;it.remoteValue=null
        }
    }
    /** Adopts what the app or an answer taught (rule 3), in the caller's journal write: changed categories drop
     * what a clear erased; a forgotten category is learned as new, at any value. [fence] is the epochs the answer's
     * request recorded: a category whose epoch is not exactly the recorded one teaches nothing. A lower refusal
     * raises its category's epoch, is kept as pending and drops the category's server values, all in the same
     * write. A fresh answer naming at least the generation a pending lower refusal came against settles that refusal,
     * in the same write. */
    private fun apply(doc: Document, learned: Map<AccountSyncCategory,Long>, refused: AccountSyncCategory?, fence: Map<String,Long>?,
        keeping: String? = null): AccountSyncClearAdoption {
        val held=doc.held
        val teachable=if(fence==null) learned else learned.filterKeys { (fence[it.key] ?: 0L)==doc.epoch(it) }
        val adopted=AccountSyncClearGenerations.adopt(held,teachable,refused)
        adopted.generations.forEach { (category,value) -> doc.generations[category.key]=value }
        val dropped=drop(doc,adopted.changed.toSet(),keeping)
        val recorded=AccountSyncCategory.entries.mapNotNull { category ->
            val value=adopted.lowerRefusals[category] ?: return@mapNotNull null
            val expected=held[category] ?: return@mapNotNull null
            doc.advance(category);AccountSyncLowerRefusal(category,value,expected,doc.epoch(category))
        }
        if(adopted.lowerRefusals.isNotEmpty()) dropServerValues(doc,adopted.lowerRefusals.keys)
        // A fresh answer (its category's epoch still the one its request recorded) naming the generation a pending lower
        // refusal came against, or more, settles that refusal: Core does not hold the lower value.
        val settled=doc.pendingRefusals().filter { refusal -> teachable[refusal.category]?.let { it>=refusal.expectedHeld } ?: false }
        doc.lowerRefusals=(doc.pendingRefusals().filterNot { it in settled }+recorded).toMutableList()
        return AccountSyncClearAdoption(adopted.changed.associateWith { adopted.generations.getValue(it) },dropped,adopted.lowerRefusals)
    }
    /** Adopts generations the app learned (from `GET /api/v1/user-data`, a `Velvet-Clear-Generations`
     * header or a direct write's 409 `user_data_erased`, passing its category as [refused]). Each
     * changed category's queued edits, server values, reads in flight and (history) counted sessions are
     * dropped; nothing else, and no device-only data. A generation is only ever raised (or learned when
     * not held, as after [forgetClearGeneration]): a refusal naming a lower one is returned in
     * `lowerRefusals`, recorded ([pendingLowerRefusals]) and not adopted; its category's epoch rises and its
     * server values go. Confirm it and call [adoptConfirmedLowerGeneration]. [epochs] is required: what
     * [clearEpochs] returned immediately before the app sent the request this answers. A category whose epoch is
     * no longer exactly that (a forget, a lower refusal, a confirmed lowering since) is not taught by it. An app
     * with no request to fence reads [clearEpochs] itself first. All of it is one journal write. It needs no
     * authority: it only removes. */
    fun adoptClearGenerations(generations: Map<AccountSyncCategory,Long>, refused: AccountSyncCategory? = null,
        epochs: Map<AccountSyncCategory,Long>): AccountSyncClearAdoption {
        open()
        if(generations.values.any { it !in 0..AccountSyncClearGenerations.MAXIMUM } || epochs.values.any { it<0 }) throw AccountSyncException("invalid")
        val fence=epochs.mapKeys { it.key.key }
        val committed=commit(null,false) { doc ->
            val before=doc.held;val refusals=doc.lowerRefusals.toList()
            val adoption=apply(doc,generations,refused,fence)
            // A first learn changes no category (nothing to drop) but is still written.
            adoption to (!adoption.isEmpty || doc.held!=before || doc.lowerRefusals!=refusals)
        }
        return committed.value.copy(state=committed.state)
    }
    /** Records that [category] was cleared at a generation the app could not learn (a 409 refusal without a
     * generation map, a status read that failed). In one journal write, as [adoptClearGenerations] does for a
     * changed category, it drops the category's queued edits in every state (a sending one's answer is then
     * ignored), its observations' server values, applied values and reads in flight and, for history, the
     * counted sessions; it removes the category's generation, so it is unknown, and raises its epoch. Until a
     * generation is learned, [enqueue] for the category throws `cleared` (it does not learn the edit's token) and
     * [flush] claims none of it. The next adoption that names it (from `GET /api/v1/user-data` or any answer to a
     * request made after this call) is a first learn: Core's value is taken as it is, lower or higher than before,
     * and drops nothing. The epoch is never removed, so an answer to a request made before this call never teaches
     * the category, also after it was learned again. A send that passed the send gate before this call may still
     * reach Core (no client can recall bytes on the way); its answer is never stored. Other categories keep their
     * generations and rules. It needs no authority: it only removes. Returns the dropped entries, oldest first. */
    fun forgetClearGeneration(category: AccountSyncCategory): List<AccountSyncEntry> = forgetClearGenerationWithState(category).dropped
    /** [forgetClearGeneration], returning also the clear state its write committed. */
    fun forgetClearGenerationWithState(category: AccountSyncCategory): AccountSyncClearForget {
        open()
        val committed=mutateCommitting(null) { doc ->
            doc.generations.remove(category.key);doc.advance(category)
            val dropped=drop(doc,setOf(category))
            doc.lowerRefusals=doc.pendingRefusals().toMutableList()
            dropped
        }
        return AccountSyncClearForget(committed.value,committed.state)
    }
    /** The journal's clear state (generations, epochs, pending lower refusals) and its revision, all from one read of
     * one document. Use it instead of reading [clearGenerations], [clearEpochs] and [pendingLowerRefusals] one after
     * the other: between separate reads the journal can move and come back, and their combination may never have
     * existed. Every change returns the state it committed too. */
    fun clearStateSnapshot(): AccountSyncClearState {open();return commit(null,false) { Unit to false }.state}
    /** The clear state of [doc] as it stands. */
    private fun clearState(doc: Document): AccountSyncClearState {
        val pending=doc.pendingRefusals()
        return AccountSyncClearState(doc.revision,doc.held,AccountSyncCategory.entries.associateWith { doc.epoch(it) },
            AccountSyncCategory.entries.mapNotNull { category -> pending.lastOrNull { it.category==category } })
    }
    /** Lowers [category] to [generation], confirmed by a fresh status read after a refusal reported it in
     * `lowerRefusals` (and [pendingLowerRefusals]), only while that refusal is still pending, exactly ([generation],
     * [expectedHeld] and epoch all the same), the journal still holds [expectedHeld] for the category and its epoch
     * is exactly [expectedEpoch] (compare-and-set on all of it, in one journal write): pass the epoch [clearEpochs]
     * returned when the confirming status read was sent. When the journal holds anything else (the refusal was
     * settled by a fresh answer naming [expectedHeld] or more, or replaced by a newer refusal; a newer clear was
     * learned meanwhile, the category is unknown, it was forgotten and learned again even at the same value, or
     * [expectedEpoch] is not the current epoch, lower or higher) it changes nothing and returns false: there is
     * nothing to do. Lowering
     * raises the category's epoch, so no answer to a request made before it can raise it back, and drops the
     * category as an adoption does: its queued edits in every state, its observations' server values, applied
     * values and reads in flight and, for history, the counted sessions. [generation] must be lower than
     * [expectedHeld] (`invalid` otherwise). It needs no authority: it only removes. */
    fun adoptConfirmedLowerGeneration(category: AccountSyncCategory, generation: Long, expectedHeld: Long, expectedEpoch: Long): Boolean =
        adoptConfirmedLowerGenerationWithState(category,generation,expectedHeld,expectedEpoch).lowered
    /** [adoptConfirmedLowerGeneration], returning also the clear state its transaction committed (when it did not
     * lower, the state it read, at the same revision). */
    fun adoptConfirmedLowerGenerationWithState(category: AccountSyncCategory, generation: Long, expectedHeld: Long, expectedEpoch: Long): AccountSyncLowerConfirmation {
        open()
        if(generation !in 0..AccountSyncClearGenerations.MAXIMUM || generation>=expectedHeld || expectedEpoch<0) throw AccountSyncException("invalid")
        val committed=commit(null,false) { doc ->
            if(doc.held[category]!=expectedHeld || doc.epoch(category)!=expectedEpoch ||
                AccountSyncLowerRefusal(category,generation,expectedHeld,expectedEpoch) !in doc.pendingRefusals()) return@commit false to false
            doc.generations[category.key]=generation;doc.advance(category)
            drop(doc,setOf(category))
            doc.lowerRefusals=doc.pendingRefusals().toMutableList()
            true to true
        }
        return AccountSyncLowerConfirmation(committed.value,committed.state)
    }
    /** Each category's epoch (0 until its first forget, lower refusal or confirmed lowering). Read it immediately
     * before sending a request whose answer the app will adopt, and pass it to [adoptClearGenerations] (or, for a
     * confirming status read, its value to [adoptConfirmedLowerGeneration]). */
    fun clearEpochs(): Map<AccountSyncCategory,Long> {
        open();return transact(null,false) { doc -> AccountSyncCategory.entries.associateWith { doc.epoch(it) } to false }
    }
    /** The lower refusals not yet confirmed (the journal still holds what each came against), in canonical
     * order. They survive a restart: confirm each again at launch. */
    fun pendingLowerRefusals(): List<AccountSyncLowerRefusal> {
        open()
        return transact(null,false) { doc ->
            val pending=doc.pendingRefusals()
            AccountSyncCategory.entries.mapNotNull { category -> pending.lastOrNull { it.category==category } } to false
        }
    }
    /** The generations this journal holds; [enqueue] needs the edit's category's one. */
    fun clearGenerations(): Map<AccountSyncCategory,Long> {open();return transact(null,false) { doc -> doc.held to false }}
    private fun revision(value: String?) = value?.matches(Regex("v1:[a-f0-9]{32}:[a-f0-9]{64}")) == true
    private fun key(target: AccountSyncTarget) = mapper.writeValueAsString(listOf(target.kind.value,target.id,target.libraryId ?: "",target.entityKind?.value ?: ""))
    private fun valid(target: AccountSyncTarget): Boolean {
        if (!target.id.matches(Regex("[A-Za-z0-9][A-Za-z0-9-]{0,63}"))) return false
        return when(target.kind.value) {
            "resume","scene_favorite" -> target.libraryId?.matches(Regex("[A-Za-z0-9][A-Za-z0-9-]{0,63}")) == true && target.entityKind==null
            "entity_favorite" -> target.entityKind!=null && target.libraryId==null
            "setting" -> target.id in listOf("visual","preferences") && target.libraryId==null && target.entityKind==null
            "playlist","history" -> target.libraryId==null && target.entityKind==null
            else -> false
        }
    }
    private fun copyValue(value: Map<String,Any?>?): Map<String,Any?>? {
        val bytes=runCatching { mapper.writeValueAsBytes(value) }.getOrElse { throw AccountSyncException("invalid") }
        if (bytes.size>256*1024) throw AccountSyncException("capacity")
        return if (value==null) null else mapper.readValue(bytes)
    }
    private fun copy(entry: AccountSyncEntry): AccountSyncEntry = mapper.readValue(mapper.writeValueAsBytes(entry))
    private fun admit(authority: AccountSyncAuthority, now: Long) {
        open();if (now<0) throw AccountSyncException("clock")
        val p=authority.policy
        if (p.version.value!="v1" || p.environment.value!=scope.environment || p.revision<0 || p.cacheTtlSeconds !in 1..300 ||
            p.expiresAt.toInstant().toEpochMilli()<=now || !p.rules.offlineStorageAllowed || account?.admits(p)==false) throw AccountSyncException("denied")
    }
    /** Queues an absolute intent (null deletes). Resume and history coalesce: a new value
     * replaces this target's queued, never-sent operation (history adds the queued
     * `plays`). An operation already sent once may have been applied, so it is never
     * replaced; the new value queues behind it and later values replace that one, which
     * keeps at most two operations per target. At the journal cap a resume still
     * replaces its target's queued operation rather than being dropped.
     *
     * [playbackSession] (history only) makes play counting durable: the first enqueue
     * for a target and session keeps its `plays`; any later one for the same pair is
     * queued with `plays` 0, even after a process restart. Sessions are kept 7 days.
     *
     * [clearGeneration] is the generation the app holds for the target's category: the edit was made
     * under it. Inside the journal's one write, the edit is refused with `cleared` when the token is not the
     * journal's generation for its category; then [admission] (phase ENQUEUE) runs immediately before the
     * append (a refusal throws `refused`). A storage retry repeats all of it. A category the journal does not
     * hold yet learns the token in the same write (nothing is dropped), except one whose generation was
     * forgotten ([forgetClearGeneration]): that edit throws `cleared` until a generation is learned. */
    fun enqueue(target: AccountSyncTarget, value: Map<String,Any?>?, observedRevision: String?, clearGeneration: Long, authority: AccountSyncAuthority, now: Long,
        playbackSession: String? = null, admission: AccountSyncAdmission? = null): String {
        admit(authority,now)
        if (!authority.serverStorage) throw AccountSyncException("denied")
        return appendIntent(target,value,observedRevision,clearGeneration,now,playbackSession,admission)
    }

    private fun checkProgress(permit: OfflineProgressPermit, now: Long) {
        open()
        if(account?.accountId!=permit.subject || scope.environment!=permit.environment || now<0 ||
            now/1000 !in permit.issued until permit.expires) throw AccountSyncException("denied")
    }
    private fun checkProgressDocument(doc: Document, category: AccountSyncCategory, generation: Long) {
        if(doc.suspended || doc.held[category]!=generation || doc.pendingRefusals().any { it.category==category })
            throw AccountSyncException("cleared")
    }
    internal fun offlineResume(permit: OfflineProgressPermit, now: Long): Long? {
        checkProgress(permit,now)
        val target=AccountSyncTarget(AccountSyncTarget.Kind.resume,permit.sceneId,libraryId=permit.libraryId)
        return mutate(now) { doc ->
            checkProgressDocument(doc,AccountSyncCategory.RESUME,permit.resume)
            val state=project(doc,target) ?: throw AccountSyncException("unobserved")
            if(!state.hasLocalIntent) {
                val observation=doc.observations.first { key(it.target)==key(target) }
                if(!state.valueKnown) {
                    val ms=observation.progressPosition
                    if(now/1000 >= (observation.progressExpiry ?: 0L) || ms==null || ms<0) throw AccountSyncException("unobserved")
                    return@mutate ms.takeIf { it>0 }
                }
                observation.progressExpiry=permit.expires
                observation.rememberPosition()
            }
            val value=(if(state.hasLocalIntent) state.localValue else state.value) ?: return@mutate null
            value["positionMs"]?.toString()?.toLongOrNull()?.takeIf { it>=0 } ?: throw AccountSyncException("invalid")
        }
    }
    internal fun progressIntent(permit: OfflineProgressPermit, positionMs: Long, durationMs: Long, finished: Boolean,
                               historySession: String?, now: Long, admission: AccountSyncAdmission) {
        checkProgress(permit,now)
        if(durationMs<=0 || positionMs !in 0..durationMs) throw AccountSyncException("invalid")
        val history=historySession!=null
        val target=if(history) AccountSyncTarget(AccountSyncTarget.Kind.history,permit.sceneId)
            else AccountSyncTarget(AccountSyncTarget.Kind.resume,permit.sceneId,libraryId=permit.libraryId)
        val value=if(history) mapOf("plays" to 1,"watchedSeconds" to minOf(1_000_000.0,positionMs/1000.0),
            "durationSeconds" to minOf(1_000_000.0,durationMs/1000.0))
            else if(finished) null else mapOf("positionMs" to positionMs,"durationMs" to durationMs)
        appendIntent(target,value,null,if(history) permit.history else permit.resume,now,historySession,admission,true)
    }
    private fun appendIntent(target: AccountSyncTarget, value: Map<String,Any?>?, observedRevision: String?, clearGeneration: Long,
        now: Long, playbackSession: String?, admission: AccountSyncAdmission?, progress: Boolean = false): String {
        val category=AccountSyncCategory.of(target)
        if (!valid(target) || category==null || clearGeneration !in 0..AccountSyncClearGenerations.MAXIMUM || observedRevision!=null && !revision(observedRevision) ||
            playbackSession!=null && (target.kind.value!="history" || !playbackSession.matches(Regex("[A-Za-z0-9][A-Za-z0-9-]{0,63}")))) throw AccountSyncException("invalid")
        val input=copyValue(value);val id=UUID.randomUUID().toString()
        return mutate(now) { doc ->
            if(progress) checkProgressDocument(doc,category,clearGeneration)
            if(category !in doc.held && doc.epoch(category)==0L) doc.generations[category.key]=clearGeneration
            if(doc.held[category]!=clearGeneration) throw AccountSyncException("cleared")
            val observation=observe(doc,target,now)
            val base=observedRevision ?: observation.revision
            val tail=tail(doc,target)
            if(tail==null && !revision(base)) throw AccountSyncException("unobserved")
            observation.readID=null
            if(tail==null && observedRevision!=null && observation.revision!=observedRevision) {observation.forget();observation.revision=observedRevision}
            var intent=input
            if(playbackSession!=null && (plays(intent) ?: 0)>0) {
                doc.countedSessions.removeAll { now-it.at>=EXPIRY_MS }
                if(doc.countedSessions.any { it.target==key(target) && it.session==playbackSession }) intent=intent!!+("plays" to 0)
                else {
                    if(doc.countedSessions.size>=CAPACITY) doc.countedSessions.removeAt(0)
                    doc.countedSessions+=CountedSession(key(target),playbackSession,now)
                }
            }
            var predecessor=tail?.id;var expected=if(tail==null) base else null
            var replaced=false // A replacement adds no net entry, so the cap never refuses it.
            if (target.kind.value in listOf("resume","history") && tail?.state==AccountSyncState.PENDING && tail.attempts==0) {
                if(target.kind.value=="history") intent=mergedHistory(tail.value,intent)
                doc.entries.removeAll { it.id==tail.id };predecessor=tail.predecessor;expected=tail.expectedRevision;replaced=true
            }
            // Expired records are only kept for display; they give way first.
            while(doc.entries.size>=CAPACITY) {
                val oldest=doc.entries.filter { it.state==AccountSyncState.EXPIRED }.minByOrNull { it.sequence } ?: break
                doc.entries.remove(oldest)
            }
            val queued=tail(doc,target)
            if(doc.entries.size>=CAPACITY && target.kind.value=="resume" && queued!=null && queued.state!=AccountSyncState.SENDING) {
                // Never drop the newest position: it replaces the queued one. If that one
                // was applied after all, this write conflicts and the server keeps both.
                doc.entries.remove(queued);predecessor=queued.predecessor
                expected=if(queued.predecessor!=null) null else if(queued.state==AccountSyncState.CONFLICT) queued.remoteRevision else queued.expectedRevision
                replaced=true
            }
            // A resume always keeps one successor behind an in-flight operation, even at the cap:
            // at most one per target, so the journal stays within CAPACITY + RESUME_HEADROOM.
            val successor=target.kind.value=="resume" && tail(doc,target)?.state==AccountSyncState.SENDING
            if (doc.entries.size>=CAPACITY && !replaced && !successor || doc.nextSequence==Long.MAX_VALUE) throw AccountSyncException("capacity")
            if (admission!=null && !admission(AccountSyncAdmissionRequest(AccountSyncAdmissionRequest.Phase.ENQUEUE,target,category,id,clearGeneration)))
                throw AccountSyncException("refused")
            doc.entries +=AccountSyncEntry(id,target,intent,expected,predecessor,doc.nextSequence++,now,nextAttemptAt=now)
            id
        }
    }
    /** Adds a queued history increment's plays to a newer one; the newer fields win. */
    private fun mergedHistory(older: Map<String,Any?>?, newer: Map<String,Any?>?): Map<String,Any?>? {
        if(older==null || newer==null) return newer
        val queued=plays(older) ?: return newer;val added=plays(newer) ?: return newer
        return newer+("plays" to minOf(1_000_000L,queued+added))
    }
    private fun plays(value: Map<String,Any?>?): Long? = when(val count=value?.get("plays")) {
        is Int, is Long, is Short -> (count as Number).toLong()
        is Number -> count.toDouble().takeIf { it>=0 && it<=1_000_000 && it==Math.rint(it) }?.toLong()
        else -> null
    }
    /** The newest live (not expired) operation for a target. */
    private fun tail(doc: Document, target: AccountSyncTarget) =
        doc.entries.filter { it.state!=AccountSyncState.EXPIRED && key(it.target)==key(target) }.maxByOrNull { it.sequence }
    /** Removes one operation and closes the chain behind it: its follower takes its
     * predecessor, or, when it was the head, [rebase] (default: its expected revision). */
    private fun unlink(doc: Document, entry: AccountSyncEntry, rebase: String?=null) {
        doc.entries.filter { it.predecessor==entry.id }.forEach {
            it.predecessor=entry.predecessor
            if(entry.predecessor==null) it.expectedRevision=rebase ?: entry.expectedRevision
        }
        doc.entries.removeAll { it.id==entry.id }
    }
    /** Operations older than seven days stop. Each stays as an expired record for display,
     * detached so the operations queued behind it can still be sent. */
    private fun expire(doc: Document, now: Long) {
        val due=doc.entries.filter { it.state!=AccountSyncState.EXPIRED && now-it.createdAt>=EXPIRY_MS && !(it.state==AccountSyncState.SENDING && it.leaseUntil>now) }
        for(record in due.sortedBy { it.sequence }) {
            detach(doc,record)
            record.state=AccountSyncState.EXPIRED;record.leaseOwner=null;record.leaseUntil=0
        }
    }
    /** Takes one operation out of its chain without removing it: its follower takes its
     * predecessor, or, when it was the head, its expected revision. */
    private fun detach(doc: Document, record: AccountSyncEntry) {
        doc.entries.filter { it.predecessor==record.id }.forEach {
            it.predecessor=record.predecessor
            if(record.predecessor==null) it.expectedRevision=record.expectedRevision
        }
        record.predecessor=null
    }
    /** Older journals kept expired operations in their chains, which wedged
     * every edit queued behind them. Detach them on load, oldest first. */
    private fun migrateExpired(doc: Document) {
        for(record in doc.entries.filter { it.state==AccountSyncState.EXPIRED }.sortedBy { it.sequence })
            if(record.predecessor!=null || doc.entries.any { it.predecessor==record.id }) detach(doc,record)
    }
    /** Generated transport read, fenced across foreground/background owners. The answer's
     * `clearGenerations` are adopted where greater ([onCleared] reports what that dropped), and its
     * value is kept only when it was read under the journal's generation for the target's category, no
     * adoption of that category happened while it was out and its epoch is the one the read recorded: a read
     * that started before a clear can't bring back what it erased. A category whose epoch moved while it was
     * out (a forget, a lower refusal, a confirmed lowering) is not taught by its answer. */
    fun refresh(target: AccountSyncTarget, transport: (AccountSyncTarget,AccountSyncCancellation)->AccountSyncResult,
        authority: ()->AccountSyncAuthority, clock: ()->Long = System::currentTimeMillis,
        onCleared: (Map<AccountSyncCategory,Long>,List<AccountSyncEntry>)->Unit = {_,_->}): AccountSyncSnapshot? =
        refresh(target,transport,authority,clock,onCleared,onClearState={})
    /** [refresh], also calling [onClearState] with the clear state its answer's write committed, when that write changed
     * it (an adoption, a settlement), before [onCleared]. [onClearState] is required and last, in its own overload, so
     * every call written for the signature above (positional, named or with a trailing lambda) binds as it did. */
    fun refresh(target: AccountSyncTarget, transport: (AccountSyncTarget,AccountSyncCancellation)->AccountSyncResult,
        authority: ()->AccountSyncAuthority, clock: ()->Long = System::currentTimeMillis,
        onCleared: (Map<AccountSyncCategory,Long>,List<AccountSyncEntry>)->Unit = {_,_->},
        onClearState: (AccountSyncClearState)->Unit): AccountSyncSnapshot? {
        val now=clock();val current=authority();admit(current,now)
        val category=AccountSyncCategory.of(target)
        if(!current.serverStorage || !valid(target) || category==null) throw AccountSyncException("denied")
        val readID=UUID.randomUUID().toString()
        val fence=mutate(now) { doc -> observe(doc,target,now).readID=readID;doc.epochs.toMap() }
        admit(authority(),clock())
        val cancellation=AccountSyncCancellation();requests.add(cancellation)
        val result=try {transport(target,cancellation)} finally {requests.remove(cancellation)}
        val completedAt=clock();val latest=authority();admit(latest,completedAt)
        if(!latest.serverStorage) throw AccountSyncException("denied")
        if(result.status.value!="read" || !revision(result.revision)) throw AccountSyncTransportException("invalid")
        val value=copyValue(result.value)
        val learned=AccountSyncClearGenerations.categories(result.clearGenerations)
        val committed=mutateCommitting(completedAt) { doc ->
            val adoption=learned?.let { apply(doc,it,null,fence,readID) } ?: AccountSyncClearAdoption(emptyMap(),emptyList())
            // Fresh only when the answer names the category, its generation is the journal's, the category's epoch
            // is exactly the one the read recorded, and the read still holds its ticket.
            val fresh=learned?.get(category)!=null && learned[category]==doc.held[category] && doc.epoch(category)==(fence[category.key] ?: 0L)
            val observation=doc.observations.firstOrNull { key(it.target)==key(target) }
            if(fresh && observation?.readID==readID) observation.adopt(result.revision,value,completedAt)
            adoption to project(doc,target)
        }
        val (adoption,snapshot)=committed.value
        if(!committed.state.sameValues(committed.prior)) onClearState(committed.state)
        if(!adoption.isEmpty) onCleared(adoption.changes,adoption.dropped)
        return snapshot
    }
    /** Local admitted read: no network or capability probe. Times are epoch milliseconds. */
    fun snapshot(target: AccountSyncTarget, authority: AccountSyncAuthority, now: Long): AccountSyncSnapshot? {
        admit(authority,now)
        if(!authority.serverStorage || !valid(target)) throw AccountSyncException("denied")
        return mutate(now) { project(it,target) }
    }
    /** Drops this one operation. Later operations for the target stay queued as newer
     * intent: the next one takes its place in the chain. Discarding a conflict accepts the
     * server's value for that edit (as [resolve] with keepLocal false). An operation that
     * was sent may have been applied, so its target needs a new canonical read before the
     * next edit when nothing else is queued for it. */
    fun discard(id: String, authority: AccountSyncAuthority, now: Long) {
        admit(authority,now)
        if (!authority.serverStorage) throw AccountSyncException("denied");mutate(now) { doc ->
            val entry=doc.entries.firstOrNull { it.id==id } ?: throw AccountSyncException("invalid")
            if(entry.state==AccountSyncState.SENDING) throw AccountSyncException("invalid")
            if(entry.state==AccountSyncState.CONFLICT && revision(entry.remoteRevision)) {useServer(doc,entry,now);return@mutate}
            unlink(doc,entry)
            // A sent operation may have been applied, so its target needs a new read, but only
            // while nothing newer is queued. An expired record is detached: the operations after
            // it already carry that risk and may have been acknowledged since.
            if(entry.attempts>0 && entry.state!=AccountSyncState.EXPIRED && tail(doc,entry.target)==null) {
                val observation=observe(doc,entry.target,now);observation.forget();observation.revision=null
            }
        }
    }
    /** Accepts a conflict's server value for this edit only. Later operations for the
     * target rebase on the server revision and still apply, as newer intent. */
    private fun useServer(doc: Document, entry: AccountSyncEntry, now: Long) {
        observe(doc,entry.target,now).adopt(entry.remoteRevision,copyValue(entry.remoteValue),now)
        unlink(doc,entry,entry.remoteRevision)
    }
    private fun observe(doc: Document, target: AccountSyncTarget, now: Long): Observation =
        doc.observations.firstOrNull { key(it.target)==key(target) } ?: Observation(target,revision=doc.entries.firstOrNull { it.state!=AccountSyncState.EXPIRED && key(it.target)==key(target) && it.expectedRevision!=null }?.expectedRevision,observedAt=now).also { doc.observations+=it }
    private fun project(doc: Document, target: AccountSyncTarget): AccountSyncSnapshot? {
        val observation=doc.observations.firstOrNull { key(it.target)==key(target) } ?: return null
        val revision=observation.revision ?: return null
        val tail=tail(doc,target)
        return AccountSyncSnapshot(observation.target,revision,copyValue(observation.value),observation.valueKnown,observation.observedAt,
            tail!=null || observation.acknowledged,copyValue(if(tail!=null) tail.value else observation.acknowledgedValue),
            !observation.valueKnown || (observation.valueRevision ?: revision)!=revision,tail!=null)
    }
    fun pending(authority: AccountSyncAuthority, now: Long): List<AccountSyncEntry> {
        admit(authority,now)
        if (!authority.serverStorage) throw AccountSyncException("denied");return mutate(now) { it.entries.sortedBy { entry->entry.sequence }.map(::copy) }
    }
    fun retry(id: String, authority: AccountSyncAuthority, now: Long) {
        admit(authority,now)
        if (!authority.serverStorage) throw AccountSyncException("denied")
        mutate(now) { doc ->
            val entry=doc.entries.firstOrNull { it.id==id } ?: throw AccountSyncException("invalid")
            if(entry.state !in listOf(AccountSyncState.PENDING,AccountSyncState.BLOCKED)) throw AccountSyncException("invalid")
            // Retrying the refused operation ends the account refusal, as resume does.
            if(entry.failure==ACCOUNT_MISMATCH) doc.suspended=false
            entry.state=AccountSyncState.PENDING;entry.nextAttemptAt=now;entry.failure=null
        }
    }
    /** Settles one conflict. keepLocal false (use the server version) drops only this edit
     * and adopts the server value; later edits for the target rebase on it and still apply.
     * keepLocal true sends this edit again, as a new operation against the server revision. */
    fun resolve(id: String, keepLocal: Boolean, authority: AccountSyncAuthority, now: Long) {
        admit(authority,now)
        if (!authority.serverStorage) throw AccountSyncException("denied");mutate(now) { doc ->
            val entry=doc.entries.firstOrNull { it.id==id } ?: throw AccountSyncException("invalid")
            if(entry.state!=AccountSyncState.CONFLICT || !revision(entry.remoteRevision)) throw AccountSyncException("invalid")
            if(!keepLocal) {useServer(doc,entry,now);return@mutate}
            val replacement=UUID.randomUUID().toString()
            doc.entries.filter { it.predecessor==id }.forEach { it.predecessor=replacement }
            entry.id=replacement;entry.expectedRevision=entry.remoteRevision;entry.state=AccountSyncState.PENDING;entry.createdAt=now
            entry.attempts=0;entry.nextAttemptAt=now;entry.leaseOwner=null;entry.leaseUntil=0;entry.remoteRevision=null;entry.remoteValue=null;entry.failure=null
        }
    }
    /** Sends due operations in order. Authority is checked before each claim and again
     * immediately before each transport call. Canceling [cancellation] or interrupting
     * the calling thread cancels the in-flight request and stops before the next
     * operation, throwing [java.util.concurrent.CancellationException]; the interrupted
     * operation stays pending under the same identity. [onAcknowledged] runs after each
     * applied receipt is committed. An authentication, permission or upgrade failure stops
     * the flush. An `accountMismatch` (Core says the token now names another account) leaves
     * its operation pending, not blocked, and throws [AccountSyncTransportException] with code
     * `accountMismatch`: the app ends the sign-in. Until [resume] (or [retry] of that
     * operation), every flush of this outbox throws the same exception before sending anything.
     * The journal stores it as the entry's `failure` string, which earlier builds read as is.
     *
     * Clear generations: each claim (one journal write) skips operations [admission] (phase CLAIM) refuses (they
     * stay pending) and records its category's generation and epoch; the mutation is sent with that
     * `clearGeneration`. An [AccountSyncSendGate] reads the journal afresh before the transport is called and
     * again in the HTTP transport before the request goes on the wire (it is set on the request's
     * [AccountSyncCancellation.sendGate]): the operation must still be claimed under its lease, its category must
     * still hold that generation at exactly that epoch, the outbox must not be retired and [admission] (phase SEND)
     * must agree. A refusal is `withheld`: the operation goes back to the queue unsent (its attempt returned, no
     * backoff) and is skipped for the rest of this flush. A send that passed the gate before a forget, a lower
     * refusal or an adoption may still reach Core; its answer is stored only if the epoch and the claim are
     * unchanged in the journal write that stores it. A 409 `user_data_erased` adopts the refusal's greater generations (and
     * categories not held yet), drops the refused write and the changed categories' edits, calls
     * [onCleared] (changes, dropped) and carries on. A refusal naming a generation of its category lower
     * than the journal's never lowers it: the refused write is still dropped and [onLowerRefusal]
     * (lowerRefusals) reports the value, for the app to confirm with a status read and apply with
     * [adoptConfirmedLowerGeneration] (also [pendingLowerRefusals]); the category's epoch rises and its
     * server values and conflict copies go. Each claim records the epochs: the answer to a send whose
     * category's epoch moved meanwhile teaches nothing about it and stores nothing (no conflict copy, no
     * receipt, no acknowledgment); the operation goes back to the queue. Applied and conflict answers adopt
     * greater generations the same way. */
    fun flush(transport: (AccountSyncMutation,AccountSyncCancellation)->AccountSyncResult, authority: ()->AccountSyncAuthority,
        clock: ()->Long = System::currentTimeMillis, maximum: Int = 100, cancellation: AccountSyncCancellation = AccountSyncCancellation(),
        admission: AccountSyncAdmission? = null, onAcknowledged: (AccountSyncAcknowledgement)->Unit = {},
        onLowerRefusal: (Map<AccountSyncCategory,Long>)->Unit = {},
        onCleared: (Map<AccountSyncCategory,Long>,List<AccountSyncEntry>)->Unit = {_,_->}): Int =
        flush(transport,authority,clock,maximum,cancellation,admission,onAcknowledged,onLowerRefusal,onCleared,onClearState={})
    /** [flush], also calling [onClearState] with the clear state each answer's write committed, when that write changed
     * it (an adoption, a lower refusal, a settlement), before [onLowerRefusal] and [onCleared]. [onClearState] is
     * required and last, in its own overload, so every call written for the signature above (positional, named or
     * with a trailing lambda) binds as it did. */
    fun flush(transport: (AccountSyncMutation,AccountSyncCancellation)->AccountSyncResult, authority: ()->AccountSyncAuthority,
        clock: ()->Long = System::currentTimeMillis, maximum: Int = 100, cancellation: AccountSyncCancellation = AccountSyncCancellation(),
        admission: AccountSyncAdmission? = null, onAcknowledged: (AccountSyncAcknowledgement)->Unit = {},
        onLowerRefusal: (Map<AccountSyncCategory,Long>)->Unit = {},
        onCleared: (Map<AccountSyncCategory,Long>,List<AccountSyncEntry>)->Unit = {_,_->},
        onClearState: (AccountSyncClearState)->Unit): Int {
        if(maximum !in 1..1000) throw AccountSyncException("invalid")
        var applied=0
        val withheld=mutableSetOf<String>()
        for(iteration in 0 until maximum) {
            stopIfCancelled(cancellation)
            val now=clock();val current=authority();admit(current,now);if(!current.serverStorage) return applied
            val claimed=mutate(now) { doc ->
                // An account refusal suspends all replay until resume or retry.
                if(doc.suspended || doc.entries.any { it.failure==ACCOUNT_MISMATCH }) throw AccountSyncTransportException(ACCOUNT_MISMATCH)
                expire(doc,now)
                val due=doc.entries.filter { it.predecessor==null && it.nextAttemptAt<=now && it.id !in withheld &&
                    (it.state==AccountSyncState.PENDING || it.state==AccountSyncState.SENDING && it.leaseUntil<=now) }.sortedBy { it.sequence }
                for(item in due) {
                    val category=AccountSyncCategory.of(item.target) ?: continue
                    val generation=doc.held[category] ?: continue
                    if(admission!=null && !admission(AccountSyncAdmissionRequest(AccountSyncAdmissionRequest.Phase.CLAIM,item.target,category,item.id,generation))) continue
                    observe(doc,item.target,now).readID=null
                    item.state=AccountSyncState.SENDING;item.leaseOwner=UUID.randomUUID().toString();item.leaseUntil=now+30000;item.attempts++
                    return@mutate Claim(copy(item),category,generation,doc.epochs.toMap())
                }
                null
            } ?: return applied
            val (entry,category,generation,fence)=claimed
            val epoch=fence[category.key] ?: 0L
            val lease=requireNotNull(entry.leaseOwner)
            // The claim waited on storage. Admit again immediately before sending, so a
            // policy that expired or stopped allowing offline storage meanwhile, or a
            // canceled caller, never sends under the earlier admission.
            val sendAt=clock();val sending=authority()
            try {
                stopIfCancelled(cancellation);admit(sending,sendAt)
                if(!sending.serverStorage) {release(entry.id,lease,false,sendAt);return applied}
            } catch(error: Exception) {
                // A failed release is a storage error: report it with the refusal.
                if(!retired) runCatching {releaseUninterrupted(entry.id,lease,false,sendAt)}.exceptionOrNull()?.let {error.addSuppressed(it)}
                throw error
            }
            // The last check before the network, on a fresh read of the journal: still claimed under this lease (a
            // forget, an adoption or a purge drops it), the generation still held at exactly the claim's epoch.
            val gate=AccountSyncSendGate(AccountSyncAdmissionRequest(AccountSyncAdmissionRequest.Phase.SEND,entry.target,category,entry.id,generation),lease,epoch,
                memo,storage,name,admission)
            if(!gate.admits()) {
                if(!retired) releaseUninterrupted(entry.id,lease,false,sendAt)
                withheld+=entry.id;continue
            }
            val request=AccountSyncCancellation();request.sendGate=gate;requests.add(request);val link=cancellation.onCancel {request.cancel()}
            var result: AccountSyncResult?=null;var failure: AccountSyncTransportException?=null;var cancelled=false
            try {
                // JsonNode map values preserve explicit nulls inside client-defined
                // settings through the generated transport's optional-field policy.
                val value=entry.value?.mapValues { mapper.valueToTree<JsonNode>(it.value) }
                result=transport(AccountSyncMutation(target=entry.target,clearGeneration=generation,operationId=entry.id,
                    expectedRevision=requireNotNull(entry.expectedRevision),value=value),request)
                if(!revision(result.revision) || result.status.value !in listOf("applied","conflict")) throw AccountSyncTransportException("invalid")
            } catch(error: Exception) {
                cancelled=error is java.util.concurrent.CancellationException || error is InterruptedException
                failure=error as? AccountSyncTransportException ?: AccountSyncTransportException("network")
            }
            finally {link.close();requests.remove(request)}
            if(cancelled || cancellation.isCancelled || Thread.currentThread().isInterrupted) {
                // The outcome is unknown: keep the identity and its attempt for a later replay.
                // An interrupted thread can't take FileOfflineStorage's channel lock, so the
                // release runs with the flag cleared; a failure is thrown, not hidden.
                if(!retired) releaseUninterrupted(entry.id,lease,true,clock())
                stopIfCancelled(cancellation);throw java.util.concurrent.CancellationException("Account sync flush canceled")
            }
            if(failure?.code=="withheld") {
                if(gate.sent) {
                    // A request already passed the gate (an Authenticator's follow-up or a retry inside
                    // the transport was refused): the outcome is unknown, so it is a network failure,
                    // its attempt kept.
                    failure=AccountSyncTransportException("network")
                } else {
                    // Refused before anything went on the wire: not sent, no backoff, nothing stored.
                    if(!retired) releaseUninterrupted(entry.id,lease,false,clock())
                    withheld+=entry.id;continue
                }
            }
            // Authority lost while the request was out: the outcome is unknown, so the operation
            // goes back to the queue under the same identity rather than waiting out its lease.
            val completedAt=clock();val latest=authority()
            try {admit(latest,completedAt)} catch(error: Exception) {
                if(!retired) runCatching {releaseUninterrupted(entry.id,lease,true,completedAt)}.exceptionOrNull()?.let {error.addSuppressed(it)}
                throw error
            }
            if(!latest.serverStorage) {releaseUninterrupted(entry.id,lease,true,completedAt);return applied}
            val failed=failure
            if(failed?.code=="cleared" && failed.cleared==null) throw AccountSyncTransportException("invalid")
            val learned=result?.let { AccountSyncClearGenerations.categories(it.clearGenerations) }
            // The answer is stored in one journal write: its operation (only while still claimed under this lease and
            // at the claim's epoch), the generations it teaches (only for categories whose epoch is still the claim's)
            // and, for a 409 user_data_erased, the refusal.
            val committed=mutateCommitting(completedAt) { doc ->
                val item=doc.entries.firstOrNull { it.id==entry.id && it.state==AccountSyncState.SENDING && it.leaseOwner==lease }
                val none=AccountSyncClearAdoption(emptyMap(),emptyList())
                if(failed?.code=="cleared") {
                    val cleared=requireNotNull(failed.cleared)
                    val adoption=apply(doc,cleared.generations,cleared.category,fence)
                    // The refused write is dropped even when the generation it names is the one held.
                    val still=doc.entries.firstOrNull { it.id==entry.id && it.state==AccountSyncState.SENDING && it.leaseOwner==lease }
                        ?: return@mutateCommitting Outcome(false,adoption,emptyList())
                    val refused=copy(still);unlink(doc,still)
                    return@mutateCommitting Outcome(false,adoption,listOf(refused))
                }
                if(failed?.code==ACCOUNT_MISMATCH) doc.suspended=true
                if(item==null) return@mutateCommitting Outcome(false,learned?.let { apply(doc,it,null,fence) } ?: none,emptyList())
                item.leaseOwner=null;item.leaseUntil=0
                if(failed!=null) {
                    item.failure=failed.code
                    if(failed.code==ACCOUNT_MISMATCH) {
                        // Refused before the provider: nothing for the signed-in account was touched.
                        // The operation waits, due as soon as replay resumes; its failure suspends
                        // replay for this whole outbox until resume or retry.
                        item.state=AccountSyncState.PENDING;item.nextAttemptAt=completedAt;return@mutateCommitting Outcome(false,none,emptyList())
                    }
                    item.state=if(failed.code in listOf("network","server")) AccountSyncState.PENDING else AccountSyncState.BLOCKED
                    val delay=minOf(300000L,1000L shl minOf(item.attempts,8))
                    item.nextAttemptAt=completedAt+maxOf(delay,failed.retryAfterMs.coerceIn(0,86_400_000));return@mutateCommitting Outcome(false,none,emptyList())
                }
                val response=requireNotNull(result)
                val observation=observe(doc,item.target,completedAt)
                var acknowledged=false
                if(doc.epoch(category)!=epoch) {
                    // An answer made before an epoch change of the category (a lower refusal, a confirmed lowering, a
                    // forget) stores nothing, neither a conflict copy nor a receipt: the operation goes back to the
                    // queue under its identity for an answer under the current epoch, and what was read of the target
                    // goes.
                    item.state=AccountSyncState.PENDING;item.nextAttemptAt=completedAt;observation.forgetServerValue()
                } else if(response.status.value=="conflict") {
                    observation.adopt(response.revision,copyValue(response.value),completedAt)
                    item.state=AccountSyncState.CONFLICT;item.remoteRevision=response.revision;item.remoteValue=copyValue(response.value)
                } else {
                    // The server now holds this write. Keep it as this device's latest value
                    // until the target is read again (history is an increment, not a value).
                    if(observation.valueRevision==null && observation.valueKnown) observation.valueRevision=observation.revision
                    observation.revision=response.revision;observation.observedAt=completedAt;observation.readID=null
                    observation.acknowledged=item.target.kind.value!="history"
                    observation.acknowledgedValue=if(observation.acknowledged) copyValue(item.value) else null
                    unlink(doc,item,response.revision);acknowledged=true
                }
                Outcome(acknowledged,learned?.let { apply(doc,it,null,fence) } ?: none,emptyList())
            }
            val outcome=committed.value
            if(!committed.state.sameValues(committed.prior)) onClearState(committed.state)
            if(outcome.acknowledged) {
                applied++
                onAcknowledged(AccountSyncAcknowledgement(entry.target,entry.id,requireNotNull(result).revision,copyValue(entry.value)))
            }
            if(failed?.code=="cleared") {
                onCleared(outcome.adoption.changes,outcome.adoption.dropped+outcome.refused)
                if(outcome.adoption.lowerRefusals.isNotEmpty()) onLowerRefusal(outcome.adoption.lowerRefusals)
                continue
            }
            if(outcome.adoption.changes.isNotEmpty() || outcome.adoption.dropped.isNotEmpty()) onCleared(outcome.adoption.changes,outcome.adoption.dropped)
            if(failed?.code==ACCOUNT_MISMATCH) throw AccountSyncTransportException(ACCOUNT_MISMATCH)
            if(failed?.code in listOf("authentication","permission","upgrade")) return applied
        }
        return applied
    }
    /** Ends an account refusal: replay, suspended since Core answered `accountMismatch`, goes on
     * at the next [flush], starting with the refused operations. Call it once this outbox's
     * account is the signed-in one again. ([retry] of the refused operation also ends it.) */
    fun resume(authority: AccountSyncAuthority, now: Long) {
        admit(authority,now)
        if (!authority.serverStorage) throw AccountSyncException("denied");mutate(now) { doc ->
            doc.entries.filter { it.failure==ACCOUNT_MISMATCH }.forEach {
                it.failure=null;if(it.state==AccountSyncState.PENDING) it.nextAttemptAt=minOf(it.nextAttemptAt,now)
            }
            doc.suspended=false
        }
    }
    private fun stopIfCancelled(cancellation: AccountSyncCancellation) {
        if(cancellation.isCancelled || Thread.currentThread().isInterrupted) throw java.util.concurrent.CancellationException("Account sync flush canceled")
    }
    /** [release] with the thread's interrupt flag cleared, restoring it afterwards. */
    private fun releaseUninterrupted(id: String, lease: String, sent: Boolean, now: Long) {
        val interrupted=Thread.interrupted()
        try {release(id,lease,sent,now)} finally {if(interrupted) Thread.currentThread().interrupt()}
    }
    /** Returns a claimed operation to the queue; an unsent one gives its attempt back. */
    private fun release(id: String, lease: String, sent: Boolean, now: Long) {
        mutate(now) { doc ->
            val item=doc.entries.firstOrNull { it.id==id } ?: return@mutate
            if(item.state!=AccountSyncState.SENDING || item.leaseOwner!=lease) return@mutate
            item.state=AccountSyncState.PENDING;item.leaseOwner=null;item.leaseUntil=0
            if(!sent) item.attempts=maxOf(0,item.attempts-1)
        }
    }
    /** Removes what the current policy no longer allows the journal to keep. Call it
     * whenever the effective policy changes or expires ([OfflineAccountSession.enforcePolicy]
     * does). A fresh policy with offlineStorageAllowed=false removes every observation,
     * pending intent and counted playback session, and cancels in-flight requests. A missing or expired policy removes
     * the values read from the server (observed favorites, resume, history, playlists,
     * settings, and server values on records in every state); the user's own data stays
     * sealed, unreadable until a fresh policy admits it: unsent edits, applied writes not
     * yet read back, counted playback sessions and opaque revisions. A conflict whose server value is purged returns to pending
     * against its old revision, so the next flush asks the server again. Kept edits are
     * plaintext in protected app storage, guarded by admission, not encrypted;
     * [keepUnsentEdits] false makes a lapsed policy remove them too. */
    fun purge(policy: EffectiveClientPolicy?, now: Long, keepUnsentEdits: Boolean = true) {
        open();if(now<0) throw AccountSyncException("clock")
        val fresh=policy!=null && policy.version.value=="v1" && policy.environment.value==scope.environment && policy.revision>=0 &&
            policy.cacheTtlSeconds in 1..300 && policy.expiresAt.toInstant().toEpochMilli()>now && account?.admits(policy)!=false
        if(fresh && policy?.rules?.offlineStorageAllowed==false || !fresh && !keepUnsentEdits) {
            requests.forEach { it.cancel() }
            mutate(now) {it.entries.clear();it.observations.clear();it.countedSessions.clear()};return
        }
        if(fresh) return
        mutate(now) { doc ->
            // Values read from the server go; the user's own applied writes stay sealed with
            // the unsent edits.
            doc.observations.forEach {it.forgetServerValue()}
            // Server values go in every state, including conflicts that have since expired.
            doc.entries.forEach {
                if(it.state==AccountSyncState.CONFLICT) {it.state=AccountSyncState.PENDING;it.nextAttemptAt=now;it.failure=null}
                it.remoteRevision=null;it.remoteValue=null
            }
        }
    }
    fun clear() {clearWithState()}
    /** [clear], returning the clear state its write committed: generations, epochs and pending refusals unchanged, and the
     * revision one higher when the clear removed anything (a journal already empty keeps its revision, and a version 2
     * one its version). */
    fun clearWithState(): AccountSyncClearState {
        open();requests.forEach { it.cancel() }
        return mutateCommitting(null) {it.entries.clear();it.observations.clear();it.countedSessions.clear()}.state
    }
    internal fun retire() {retired=true;memo.retire();requests.forEach {it.cancel()}}
    fun close() {retire();mutate(null,clearing=true) {it.entries.clear();it.observations.clear();it.countedSessions.clear();it.retired=true} }
    private companion object { const val EXPIRY_MS=7*86_400_000L;const val CAPACITY=1000
        /** Resume successors behind in-flight operations may exceed [CAPACITY], one per observed target. */
        const val RESUME_HEADROOM=500 }
    private fun <T> mutate(now: Long?, clearing: Boolean=false, action: (Document)->T): T = transact(now,clearing) { doc -> action(doc) to true }
    /** [mutate], returning also the clear state it committed and the one it read. */
    private fun <T> mutateCommitting(now: Long?, action: (Document)->T): Committed<T> = commit(now,false) { doc -> action(doc) to true }
    /** A transaction's result, the clear state it committed (or, without a write, read) and the one it read. */
    private data class Committed<T>(val value: T, val state: AccountSyncClearState, val prior: AccountSyncClearState)
    /** Folds a version 1 journal and the `outbox-clear` sidecar of the helpers before into version 3, in the
     * caller's journal write: the larger of each generation and epoch, the union of the pending lower refusals, the
     * account refusal, an unfinished adoption (`adopting`: those categories are dropped) and an unfinished drop
     * (`dropping`). Without a sidecar, a version 1 journal's entries carry no generation and are dropped, as the
     * first open did. Returns the sidecar's revision when there is one to replace by a tombstone after the write. */
    private fun fold(doc: Document, journalExisted: Boolean): Long? {
        val stored=storage.read(name,AccountSyncLegacySidecar.COLLECTION)
        if(stored.revision<0) throw AccountSyncException("corrupt")
        val legacy=stored.data?.let { AccountSyncLegacySidecar.decode(it) }
        doc.version=Document.VERSION
        if(legacy==null || legacy.isTombstone) {
            if(journalExisted) drop(doc,AccountSyncCategory.entries.toSet())
            return null
        }
        legacy.generations.forEach { (key,value) -> if(AccountSyncCategory.fromKey(key)!=null) doc.generations[key]=maxOf(doc.generations[key] ?: value,value) }
        legacy.epochs.forEach { (key,value) -> doc.epochs[key]=maxOf(doc.epochs[key] ?: 0L,value) }
        if(legacy.suspended) doc.suspended=true
        drop(doc,legacy.adoptingCategories)
        dropServerValues(doc,legacy.droppingCategories)
        val union=doc.lowerRefusals+legacy.lowerRefusals
        doc.lowerRefusals=AccountSyncCategory.entries.mapNotNull { category ->
            union.lastOrNull { it.category==category && doc.held[category]==it.expectedHeld && doc.epoch(category)==it.epoch }
        }.toMutableList()
        return stored.revision
    }
    /** After a fold is written, the sidecar becomes a tombstone (version 3), which every earlier helper refuses as
     * corrupt. Best effort: the version 3 journal is what fences them. */
    private fun bury(revision: Long) {
        var current=revision
        repeat(4) {
            try {
                if(storage.replace(name,AccountSyncLegacySidecar.COLLECTION,current,AccountSyncLegacySidecar.TOMBSTONE,emptyMap(),emptySet())) return
                val stored=storage.read(name,AccountSyncLegacySidecar.COLLECTION)
                if(stored.data?.let { runCatching { AccountSyncLegacySidecar.decode(it) }.getOrNull()?.isTombstone }==true) return
                current=stored.revision
            } catch(_: Exception) {return}
        }
    }
    /** One compare-and-set of the journal: [action] returns its result and whether to write; an unwritten attempt
     * changes nothing (a version 1 journal is still written, folded). */
    private fun <T> transact(now: Long?, clearing: Boolean, action: (Document)->Pair<T,Boolean>): T = commit(now,clearing,action).value
    /** One journal transaction (see [transact]). Also returns the clear state it committed (or, without a write, the
     * state it read) and the clear state it read (`prior`). The revision rises by one in the write of a committed
     * change: a fold, a close, any change of the document the action made, or observations the size cap trims. A
     * clock-only move of `lastTime`, a write that changes nothing, a read and a failed write leave it, and leave a
     * version 2 journal version 2: it becomes version 3 with its first committed change. */
    @Synchronized private fun <T> commit(now: Long?, clearing: Boolean, action: (Document)->Pair<T,Boolean>): Committed<T> {
        repeat(32) {
            if(!clearing) open()
            val stored=storage.read(name,"outbox");if(!clearing) open()
            val doc=if(clearing || stored.data==null) Document(scope=scope) else try { mapper.readValue<Document>(stored.data) } catch(_: Exception) {throw AccountSyncException("corrupt")}
            // close() writes a fresh journal without decoding the one it replaces, but its revision still goes on.
            if(clearing) doc.revision=runCatching { stored.data?.let { mapper.readTree(it)?.get("revision") }?.takeIf { it.canConvertToLong() }?.asLong() }.getOrNull() ?: 0L
            var folded=false;var sidecar: Long?=null
            if(!clearing && (stored.data==null || doc.version==1)) {
                if(stored.data==null) doc.version=1
                sidecar=fold(doc,stored.data!=null);folded=stored.data!=null || sidecar!=null
            }
            if(stored.revision<0 || doc.version!=Document.VERSION && doc.version!=2 || doc.revision<0 || doc.revision==Long.MAX_VALUE || doc.scope!=scope || doc.nextSequence<0 || doc.lastTime<0 || doc.entries.size>CAPACITY+RESUME_HEADROOM || doc.observations.size>500 ||
                doc.countedSessions.size>CAPACITY || doc.generations.values.any { it !in 0..AccountSyncClearGenerations.MAXIMUM } || doc.epochs.values.any { it<0 } ||
                doc.countedSessions.any { it.at<0 || !it.session.matches(Regex("[A-Za-z0-9][A-Za-z0-9-]{0,63}")) }) throw AccountSyncException("corrupt")
            if(doc.retired && !clearing) throw AccountSyncException("closed")
            val before=if(clearing || folded) null else mapper.valueToTree<com.fasterxml.jackson.databind.node.ObjectNode>(doc);val prior=clearState(doc)
            migrateExpired(doc)
            val observed=mutableSetOf<String>()
            for(item in doc.observations) {
                if(!valid(item.target) || !observed.add(key(item.target)) || item.revision!=null && !revision(item.revision) || item.observedAt<0 || item.valueKnown && item.revision==null ||
                    item.valueRevision!=null && !revision(item.valueRevision)) throw AccountSyncException("corrupt")
                copyValue(item.value);copyValue(item.acknowledgedValue)
            }
            val ids=mutableSetOf<String>()
            for(entry in doc.entries) {
                if(!entry.id.matches(Regex("[0-9a-f-]{36}")) || !ids.add(entry.id) || !valid(entry.target) || entry.sequence<0 || entry.createdAt<0 || entry.attempts<0 ||
                    entry.nextAttemptAt<0 || entry.leaseUntil<0 || entry.expectedRevision!=null && !revision(entry.expectedRevision) || entry.predecessor==null && entry.expectedRevision==null && entry.state!=AccountSyncState.EXPIRED ||
                    entry.state==AccountSyncState.EXPIRED && entry.predecessor!=null) throw AccountSyncException("corrupt")
                copyValue(entry.value)
            }
            for(entry in doc.entries) if(entry.predecessor!=null) {
                val parent=doc.entries.firstOrNull { it.id==entry.predecessor } ?: throw AccountSyncException("corrupt")
                if(parent.sequence>=entry.sequence || key(parent.target)!=key(entry.target)) throw AccountSyncException("corrupt")
            }
            if(now!=null) {doc.lastTime=maxOf(now,doc.lastTime)}
            val (result,write)=action(doc)
            if(!write && !folded) {if(!clearing) open();return Committed(result,prior,prior)}
            var changed=before==null
            if(!changed) {
                val after=mapper.valueToTree<com.fasterxml.jackson.databind.node.ObjectNode>(doc)
                before?.remove("lastTime");after.remove("lastTime");changed=before!=after
            }
            if(changed) {doc.version=Document.VERSION;doc.revision++}
            var bytes=mapper.writeValueAsBytes(doc)
            while(doc.observations.size>500 || bytes.size>8*1024*1024) {
                val disposable=doc.observations.filter { observation->doc.entries.none { key(it.target)==key(observation.target) } }.minByOrNull { it.observedAt }
                    ?: throw AccountSyncException("capacity")
                doc.observations.remove(disposable)
                // Dropping an observation is a committed change too.
                if(!changed) {changed=true;doc.version=Document.VERSION;doc.revision++}
                bytes=mapper.writeValueAsBytes(doc)
            }
            if(storage.replace(name,"outbox",stored.revision,bytes,emptyMap(),emptySet())) {
                sidecar?.let { bury(it) }
                if(!clearing) open();return Committed(result,clearState(doc),prior)
            }
        }
        throw AccountSyncException("contention")
    }

}
