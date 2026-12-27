package app.velvet.sdk

import app.velvet.sdk.models.AccountSyncTarget
import com.fasterxml.jackson.annotation.JsonValue
import okhttp3.Interceptor
import okhttp3.Response
import java.io.IOException

/** A user-data category with its own clear generation. [entries] is the canonical order used
 * in JSON, the `Velvet-Clear-Generations` header and the shared fixture; [key] is the wire name. */
enum class AccountSyncCategory(@get:JsonValue val key: String) {
    RESUME("resume"), SCENE_FAVORITES("scene_favorites"), ENTITY_FAVORITES_PERFORMERS("entity_favorites.performers"),
    ENTITY_FAVORITES_STUDIOS("entity_favorites.studios"), ENTITY_FAVORITES_TAGS("entity_favorites.tags"), PLAYLISTS("playlists"),
    HISTORY("history"), SETTINGS("settings"), RECOMMENDATION_FEEDBACK("recommendation_feedback"), RELEASE_FOLLOWING("release_following"),
    SAVED_SEARCHES("saved_searches"), CLIPS("clips"), RATINGS("ratings");

    companion object {
        fun fromKey(key: String): AccountSyncCategory? = entries.firstOrNull { it.key == key }
        /** The category of a sync target. An entity favorite needs its `entityKind`; without one it has none. */
        fun of(target: AccountSyncTarget): AccountSyncCategory? = when(target.kind) {
            AccountSyncTarget.Kind.resume -> RESUME
            AccountSyncTarget.Kind.scene_favorite -> SCENE_FAVORITES
            AccountSyncTarget.Kind.entity_favorite -> when(target.entityKind) {
                AccountSyncTarget.EntityKind.performers -> ENTITY_FAVORITES_PERFORMERS
                AccountSyncTarget.EntityKind.studios -> ENTITY_FAVORITES_STUDIOS
                AccountSyncTarget.EntityKind.tags -> ENTITY_FAVORITES_TAGS
                null -> null
            }
            AccountSyncTarget.Kind.playlist -> PLAYLISTS
            AccountSyncTarget.Kind.history -> HISTORY
            AccountSyncTarget.Kind.setting -> SETTINGS
        }
        /** The category whose `clearGeneration` a direct REST write sends, by its operation ID and what
         * decides it: [kind] (entity favorites: performers, studios or tags), [action] (recommendation
         * feedback) or [operation] (release following). Null for reads and clears, which send none
         * (feedback `reset` and release-following `erase` are clears). */
        fun ofOperation(operationId: String, kind: String? = null, action: String? = null, operation: String? = null): AccountSyncCategory? = when(operationId) {
            "putSceneResume","deleteSceneResume","hideContinueItem" -> RESUME
            "putSceneFavorite","deleteSceneFavorite" -> SCENE_FAVORITES
            "putEntityFavorite","deleteEntityFavorite" -> when(kind) {
                "performers" -> ENTITY_FAVORITES_PERFORMERS; "studios" -> ENTITY_FAVORITES_STUDIOS; "tags" -> ENTITY_FAVORITES_TAGS; else -> null
            }
            "putUserSettings","deleteUserSettings" -> SETTINGS
            "putPlaylist","deletePlaylist" -> PLAYLISTS
            "recordViewingHistory","removeViewingHistoryEntry" -> HISTORY
            "putSavedSearch","deleteSavedSearch" -> SAVED_SEARCHES
            "putClip","deleteClip" -> CLIPS
            "putSceneRating","deleteSceneRating" -> RATINGS
            "putRecommendationFeedback" -> if(action!=null && action!="reset") RECOMMENDATION_FEEDBACK else null
            "updateReleaseFollowing","putReleaseFollowing" -> if(operation in listOf("follow","unfollow","state")) RELEASE_FOLLOWING else null
            else -> null
        }
    }
}

/** Core refused a write made against another clear generation (409 `user_data_erased`): [category] is
 * the refused write's category and [generations] the account's generations after the refusal. */
data class AccountSyncCleared(val category: AccountSyncCategory, val generations: Map<AccountSyncCategory,Long>)

/** What an adoption changed: each changed category's new generation, and the journal entries it
 * dropped (queued edits of those categories in every state, plus a refused write). [lowerRefusals] holds
 * each refused category whose refusal named a generation lower than the journal's: it was not adopted.
 * Confirm it with a fresh status read (`GET /api/v1/user-data`), then call
 * [AccountSyncOutbox.adoptConfirmedLowerGeneration] with the value read and the generation held when the
 * refusal came. */
data class AccountSyncClearAdoption(val changes: Map<AccountSyncCategory,Long>, val dropped: List<AccountSyncEntry>,
    val lowerRefusals: Map<AccountSyncCategory,Long> = emptyMap(),
    /** The journal's clear state as the adoption's own write committed it (or, when it changed nothing, as that
     * transaction read it). Set by [AccountSyncOutbox.adoptClearGenerations]; null for an adoption made elsewhere
     * (the pure rule, an app's own value). */
    val state: AccountSyncClearState? = null) {
    val isEmpty: Boolean get() = changes.isEmpty() && dropped.isEmpty() && lowerRefusals.isEmpty()
}

/** The question an app's admission answers before an edit is queued, claimed or sent. A clearing
 * flag for the category (set while the app clears it) is the usual reason to refuse. */
data class AccountSyncAdmissionRequest(val phase: Phase, val target: AccountSyncTarget, val category: AccountSyncCategory,
    val operationId: String?, val clearGeneration: Long) {
    enum class Phase { ENQUEUE, CLAIM, SEND }
}
/** Synchronous and non-blocking: it runs inside the journal's mutation and on OkHttp's thread. */
typealias AccountSyncAdmission = (AccountSyncAdmissionRequest)->Boolean

/** The rules of `api/fixtures/clear-generation-cases.json`. */
object AccountSyncClearGenerations {
    const val HEADER = "Velvet-Clear-Generations"
    const val MAXIMUM = 999_999_999_999_999L
    private val keyPattern = Regex("[a-z*][a-z0-9_.*-]*")
    private val integerPattern = Regex("[0-9]{1,15}")

    /** Parses a `Velvet-Clear-Generations` value (an RFC 8941 Dictionary of key=integer). Null means the
     * header is invalid and teaches nothing: a member that is not key=integer (1 to 15 digits, no sign
     * or parameters), an empty member, or spaces around "=". Unknown keys are ignored, a missing known
     * key is not learned, and a repeated key's last value wins. Spaces and tabs may surround the commas
     * and the value. */
    fun parse(value: String): Map<AccountSyncCategory,Long>? {
        val trimmed = value.trim(' ','\t')
        if(trimmed.isEmpty()) return emptyMap()
        val generations = linkedMapOf<AccountSyncCategory,Long>()
        for(member in trimmed.split(',')) {
            val item = member.trim(' ','\t')
            val equals = item.indexOf('=')
            if(equals<0) return null
            val key = item.substring(0,equals); val digits = item.substring(equals+1)
            if(!keyPattern.matches(key) || !integerPattern.matches(digits)) return null
            AccountSyncCategory.fromKey(key)?.let { generations[it]=digits.toLong() }
        }
        return generations
    }
    /** Writes the categories held, in canonical order, as Core does. */
    fun serialize(generations: Map<AccountSyncCategory,Long>): String =
        AccountSyncCategory.entries.mapNotNull { category -> generations[category]?.let { "${category.key}=$it" } }.joinToString(", ")
    /** The known categories of a body map (`clearGenerations`); unknown keys are ignored. Null when a
     * value is out of range, which teaches nothing. */
    fun categories(map: Map<String,Long>): Map<AccountSyncCategory,Long>? {
        if(map.values.any { it !in 0..MAXIMUM }) return null
        return map.entries.mapNotNull { (key,value) -> AccountSyncCategory.fromKey(key)?.let { it to value } }.toMap()
    }
    /** Rule 3. A category is adopted when its learned value is greater than the held one, or not held
     * yet; nothing is ever lowered here. `changed` lists, in canonical order, the held categories whose
     * value changed: those drop their queued edits and server copies. From a refusal ([refused]), a value
     * of the refused category lower than the held one is not adopted but returned in `lowerRefusals`: the
     * namespace may have been reset or restored, or the refusal may be late. The app confirms it with a
     * fresh status read and lowers the journal with [AccountSyncOutbox.adoptConfirmedLowerGeneration]. */
    fun adopt(held: Map<AccountSyncCategory,Long>, learned: Map<AccountSyncCategory,Long>, refused: AccountSyncCategory? = null): Adopted {
        val result = held.toMutableMap();val changed = mutableSetOf<AccountSyncCategory>();val lower = linkedMapOf<AccountSyncCategory,Long>()
        for((category,value) in learned) {
            val current = held[category]
            if(current==null) {result[category]=value;continue}
            if(value>current) {result[category]=value;changed+=category}
            else if(category==refused && value<current) lower[category]=value
        }
        return Adopted(result,AccountSyncCategory.entries.filter { it in changed },lower)
    }
    data class Adopted(val generations: Map<AccountSyncCategory,Long>, val changed: List<AccountSyncCategory>,
        val lowerRefusals: Map<AccountSyncCategory,Long> = emptyMap())
}

/** A refusal that named a generation of its category lower than the journal's, kept in the journal until the
 * app confirms it ([AccountSyncOutbox.adoptConfirmedLowerGeneration]) or the journal's generation or epoch for
 * the category changes. [generation] is the refusal's value, [expectedHeld] the journal's generation when it
 * came, [epoch] the category's epoch after it. */
/** The journal's clear state, read or written in one journal transaction: the generations it holds (a category it
 * does not hold is absent), every category's epoch, the pending lower refusals (canonical order) and the journal's
 * [revision]. The revision rises by exactly one in the same compare-and-set as every committed change of the journal
 * (clear state, queued operations, observations; not a read, a no-op or a failed write), never goes down (also
 * across [AccountSyncOutbox.clear] and [AccountSyncOutbox.close]), and starts at 0 for a new scope or a journal an
 * earlier SDK wrote. Mirror it by revision: publish a state only when its revision is strictly greater than the one
 * published last; never assemble one from separate reads. */
data class AccountSyncClearState(val revision: Long, val generations: Map<AccountSyncCategory,Long>, val epochs: Map<AccountSyncCategory,Long>,
    val pendingRefusals: List<AccountSyncLowerRefusal>) {
    /** Whether [other] holds the same generations, epochs and pending refusals, whatever its revision. */
    fun sameValues(other: AccountSyncClearState): Boolean = generations==other.generations && epochs==other.epochs && pendingRefusals==other.pendingRefusals
}

/** What [AccountSyncOutbox.forgetClearGenerationWithState] did: the dropped entries (oldest first) and the clear state
 * its write committed. */
data class AccountSyncClearForget(val dropped: List<AccountSyncEntry>, val state: AccountSyncClearState)

/** What [AccountSyncOutbox.adoptConfirmedLowerGenerationWithState] did: whether it lowered, and the clear state its
 * transaction committed (unchanged, with the same revision, when it did not lower). */
data class AccountSyncLowerConfirmation(val lowered: Boolean, val state: AccountSyncClearState)

data class AccountSyncLowerRefusal(val category: AccountSyncCategory, val generation: Long, val expectedHeld: Long, val epoch: Long)

/** The `outbox-clear` sidecar of the helpers before journal version 2 (version 1 and 2 sidecars), read only to
 * fold it into the journal once. Version 2 journals keep all clear state themselves; after the fold the
 * sidecar is replaced by a tombstone (version 3, `movedTo`), which every earlier helper refuses as corrupt. */
internal data class AccountSyncLegacySidecar(val version: Int = 0, val generations: Map<String,Long> = emptyMap(), val adopting: List<String> = emptyList(),
    val suspended: Boolean = false, val epochs: Map<String,Long> = emptyMap(), val lowerRefusals: List<AccountSyncLowerRefusal> = emptyList(),
    val dropping: List<String> = emptyList(), val movedTo: String? = null) {
    val isTombstone: Boolean get() = version==3 && movedTo=="outbox"
    val adoptingCategories: Set<AccountSyncCategory> get() = adopting.mapNotNull { AccountSyncCategory.fromKey(it) }.toSet()
    val droppingCategories: Set<AccountSyncCategory> get() = dropping.mapNotNull { AccountSyncCategory.fromKey(it) }.toSet()
    companion object {
        const val COLLECTION = "outbox-clear"
        val TOMBSTONE: ByteArray = "{\"version\":3,\"movedTo\":\"outbox\"}".toByteArray()
        val mapper: com.fasterxml.jackson.databind.ObjectMapper = com.fasterxml.jackson.module.kotlin.jacksonObjectMapper()
            .configure(com.fasterxml.jackson.databind.DeserializationFeature.FAIL_ON_UNKNOWN_PROPERTIES,false)
        fun decode(data: ByteArray): AccountSyncLegacySidecar {
            val sidecar=try {mapper.readValue(data,AccountSyncLegacySidecar::class.java)} catch(_: Exception) {throw AccountSyncException("corrupt")}
            if(!sidecar.isTombstone && sidecar.version !in 1..2 || sidecar.generations.values.any { it !in 0..AccountSyncClearGenerations.MAXIMUM } || sidecar.epochs.values.any { it<0 })
                throw AccountSyncException("corrupt")
            return sidecar
        }
    }
}

/** What the send gate reads of the journal: its version, retirement, generations and epochs, and which operation
 * is claimed under which lease. Decoded without the rest of the document. */
internal data class AccountSyncJournalView(val version: Int = 0, val retired: Boolean = false, val generations: Map<String,Long> = emptyMap(),
    val epochs: Map<String,Long> = emptyMap(), val entries: List<Claim> = emptyList()) {
    data class Claim(val id: String = "", val state: String = "", val leaseOwner: String? = null)
    /** Whether the operation [id], claimed under [lease] with [category] at [generation] and [epoch], may still go
     * out: still claimed under that lease, the generation still held and the epoch unchanged. */
    fun admits(id: String, lease: String, category: AccountSyncCategory, generation: Long, epoch: Long) =
        version==3 && !retired && generations[category.key]==generation && (epochs[category.key] ?: 0L)==epoch &&
            entries.any { it.id==id && it.state==AccountSyncState.SENDING.value && it.leaseOwner==lease }
    companion object {
        val mapper: com.fasterxml.jackson.databind.ObjectMapper = com.fasterxml.jackson.module.kotlin.jacksonObjectMapper()
            .configure(com.fasterxml.jackson.databind.DeserializationFeature.FAIL_ON_UNKNOWN_PROPERTIES,false)
    }
}

/** The journal view as last read, keyed by its storage revision, so the send gate decodes only a journal that
 * changed; and whether the outbox is retired. */
internal class AccountSyncGenerationMemo {
    private var revision = -1L
    private var view: AccountSyncJournalView?=null
    @Volatile var retired = false
        private set
    fun retire() {retired=true}
    /** Reads the journal's current revision from storage and decodes its view only when it changed. */
    fun load(storage: OfflineDocumentStorage, scope: String): AccountSyncJournalView? {
        val stored=storage.read(scope,"outbox")
        synchronized(this) { if(stored.revision==revision) return view }
        val decoded=try {stored.data?.let { AccountSyncJournalView.mapper.readValue(it,AccountSyncJournalView::class.java) }} catch(_: Exception) {throw AccountSyncException("corrupt")}
        // Overlapping loads: whichever view has the higher revision wins, and is what this load returns, so a load whose
        // older read finishes last never answers from that older journal.
        synchronized(this) {
            if(stored.revision>=revision) {revision=stored.revision;view=decoded}
            return view
        }
    }
}

/** Decides, immediately before a claimed mutation goes on the wire, whether it may still be sent, from a fresh read
 * of the journal (shared by every outbox instance and process of the account): the operation is still claimed
 * under its lease, its category still holds the generation and the epoch it was claimed under (a forget and a
 * relearn of the same value move the epoch), the outbox is not retired, and the app's `admission(SEND)` agrees.
 * A refusal before anything was sent is `withheld`: the operation goes back to the queue unsent, with no backoff.
 * Once a request of the mutation passed the gate ([sent]), a later refusal is an uncertain send, handled as a
 * network failure.
 *
 * A send that passed the gate before a forget, a lower refusal or an adoption landed may still reach Core: no
 * client can take back bytes already on the way. Its answer is never stored, because the journal write that
 * would store it checks the epoch and the claim in the same compare-and-set.
 *
 * [AccountSyncOutbox.flush] checks it before calling the transport and hands it to the transport on the
 * request's [AccountSyncCancellation]. [AccountSyncHttpTransport] tags the call with it: for an OkHttp
 * client a network interceptor checks it before every exchange of the call (an `Authenticator`'s or
 * other follow-up without the tag is refused), and for another client it is checked immediately before
 * `call.enqueue`. A custom transport calls [admitsSend] right before its request. */
class AccountSyncSendGate internal constructor(val request: AccountSyncAdmissionRequest, private val lease: String, private val epoch: Long,
    private val memo: AccountSyncGenerationMemo, private val storage: OfflineDocumentStorage, private val scope: String, private val admission: AccountSyncAdmission?) {
    /** Whether a request of this mutation passed the gate. */
    @Volatile var sent = false
        private set
    /** The decision, reading the journal from storage, without recording a send. A failed read refuses. */
    fun admits(): Boolean {
        val stored=try {memo.load(storage,scope)?.admits(request.operationId ?: "",lease,request.category,request.clearGeneration,epoch) ?: false} catch(_: Exception) {false}
        return stored && !memo.retired && (admission?.invoke(request) ?: true)
    }
    /** [admits], recording that a request goes on the wire when it does. */
    fun admitsSend(): Boolean {
        if(!admits()) return false
        sent=true;return true
    }
}

/** The send gate refused the request; OkHttp reports it as this I/O failure. */
class AccountSyncWithheldException : IOException("Account sync: withheld")

/** Checks the gate the call was made with (the original request's tag) before every exchange of the
 * call. A follow-up request that lost the tag, or carries another gate, is refused. */
internal object AccountSyncSendGateInterceptor : Interceptor {
    override fun intercept(chain: Interceptor.Chain): Response {
        val gate = chain.call().request().tag(AccountSyncSendGate::class.java) ?: return chain.proceed(chain.request())
        if(chain.request().tag(AccountSyncSendGate::class.java)!==gate || !gate.admitsSend()) throw AccountSyncWithheldException()
        return chain.proceed(chain.request())
    }
}
