package app.velvet.sdk

import app.velvet.sdk.apis.DefaultApi
import app.velvet.sdk.infrastructure.ApiClient
import app.velvet.sdk.models.CanonicalScene
import app.velvet.sdk.models.EffectiveClientPolicy
import app.velvet.sdk.models.OfflineAuthorizationContext
import com.fasterxml.jackson.annotation.JsonValue
import com.fasterxml.jackson.module.kotlin.jacksonObjectMapper
import com.fasterxml.jackson.module.kotlin.readValue
import okhttp3.Call
import okhttp3.Request
import java.io.Closeable
import java.io.InputStream
import java.net.URI
import java.security.KeyFactory
import java.security.MessageDigest
import java.security.spec.X509EncodedKeySpec
import java.util.Base64
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong

class OfflineDownloadException(val code: String) : IllegalStateException("Offline download: $code")
enum class OfflineDownloadState(@get:JsonValue val value: String) {
    QUEUED("queued"), DOWNLOADING("downloading"), PAUSED("paused"), FAILED("failed"), COMPLETE("complete"),
    EXPIRED("expired"), DENIED("denied"), RENEWAL_REQUIRED("renewalRequired")
}
enum class OfflinePlaybackMode { THEATER, IMMERSIVE, PASSTHROUGH, MIXED_REALITY }
/** [playbackGrantExpiresAt] is when the held offline playback grant ends (epoch ms); null
 * without one. Local playback needs a grant; refresh it online with [OfflineDownloadManager.refreshPlaybackGrants]. */
data class OfflineDownloadStatus(val id: String, val media: OfflineMediaIdentity, val state: OfflineDownloadState,
    val downloadedBytes: Long, val expiresAt: Long, val failure: String?, val scene: CanonicalScene?, val playbackGrantExpiresAt: Long? = null)
/** A grant's state as the server reports it (`checkOfflinePlaybackGrants`). Map any other value to [UNKNOWN]. */
enum class OfflinePlaybackGrantState { ACTIVE, REVOKED, EXPIRED, UNKNOWN }
/** Calls the generated status operation for this installation's grant ids. */
fun interface OfflinePlaybackGrantStatusCheck { fun check(installationId: String, grantIds: List<String>): Map<String,OfflinePlaybackGrantState> }
/** Calls the generated issue operation (`issueOfflinePlaybackGrant`) and returns its token. */
fun interface OfflinePlaybackGrantIssuer { fun issue(media: OfflineMediaIdentity, installationId: String): String }
data class OfflineDownloadRequest(val media: OfflineMediaIdentity, val offset: Long, val length: Int, val etag: String?)
class OfflineDownloadResponse(val status: Int, val contentRange: String?, val contentLength: Long?, val etag: String?,
    val body: InputStream, private val cleanup: ()->Unit = {}) : Closeable {
    private val closed=AtomicBoolean(false)
    override fun close() { if(closed.compareAndSet(false,true))try {body.close()} finally {cleanup()} }
}
fun interface OfflineDownloadTransport { fun fetch(request: OfflineDownloadRequest, cancellation: AccountSyncCancellation): OfflineDownloadResponse }
/** The current policy for the exact library, or null when none is known. Missing
 * or expired policy stops transfers; local bytes then play only under the download's
 * offline playback grant. */
typealias OfflineDownloadAuthority = (String)->EffectiveClientPolicy?

/** Generated routing and the same account-bound token provider as the rest of
 * the SDK. The caller's HTTP factory retains refresh, TLS and redirect policy. */
class OfflineDownloadHttpTransport(private val scope: OfflineScope, private val api: DefaultApi,
    private val client: Call.Factory = ApiClient.defaultClient,
    /** Sees each answer's status and headers before any of its body is read. False refuses the answer
     * as `accountMismatch` (an app names an answer made for another account than the one it signed
     * in as; Core's `Velvet-Account`), and none of its bytes are kept. */
    private val answerCheck: (okhttp3.Response) -> Boolean = { true }) : OfflineDownloadTransport {
    override fun fetch(request: OfflineDownloadRequest, cancellation: AccountSyncCancellation): OfflineDownloadResponse {
        val config=api.downloadRenditionOriginalRequestConfig(UUID.fromString(request.media.sceneId),UUID.fromString(request.media.renditionId),DefaultApi.VelvetAPIVersionDownloadRenditionOriginal.v1)
        val builder=Request.Builder().url(scope.server.trimEnd('/')+config.path)
        config.headers.forEach { (name,value)->builder.header(name,value) }
        api.accessTokenProvider()?.takeIf {it.isNotBlank()}?.let {builder.header("Authorization","Bearer $it")}
        builder.header("Range","bytes=${request.offset}-${request.offset+request.length-1}")
        request.etag?.let {builder.header("If-Range",it)}
        val call=client.newCall(builder.build());val registration=cancellation.onCancel {call.cancel()}
        try {
            val response=call.execute()
            if(!answerCheck(response)) {response.close();registration.close();throw OfflineDownloadException("accountMismatch")}
            // Never deserialize an optional/truncated error body before honoring status.
            if(!response.isSuccessful) {
                val status=response.code;response.close();registration.close()
                return OfflineDownloadResponse(status,null,null,null,java.io.ByteArrayInputStream(byteArrayOf()))
            }
            val body=response.body ?: run {response.close();throw OfflineDownloadException("range")}
            return OfflineDownloadResponse(response.code,response.header("Content-Range"),body.contentLength().takeIf {it>=0},response.header("ETag"),body.byteStream()) {
                response.close();registration.close()
            }
        } catch(error: Exception) {registration.close();throw error}
    }
}

/** Opaque, bounded local bytes. Hook onInvalidated to stop the platform player;
 * callbacks can arrive on the scheduler/worker thread. No bearer or remote URL. */
class OfflineLocalMedia internal constructor(val progress: OfflineProgressPermit?, val media: OfflineMediaIdentity, val sizeBytes: Long, val expiresAt: Long, val scene: CanonicalScene?,
    private val reader: (Long,Int)->ByteArray, private val closer: ()->Unit) : Closeable {
    fun read(offset: Long, length: Int): ByteArray = reader(offset,length)
    override fun close() = closer()
}

/** Preserve the server's rendering metadata for this exact signed resource. */
internal object OfflineSceneSelection {
    private val mapper = jacksonObjectMapper().findAndRegisterModules()
    fun select(scene: CanonicalScene, media: OfflineMediaIdentity): CanonicalScene {
        if (mapper.writeValueAsBytes(scene).size > 512 * 1024 || scene.title.isEmpty() || scene.title.codePointCount(0, scene.title.length) > 500) throw OfflineDownloadException("invalid")
        val editions=scene.editions.filter {it.id.toString().equals(media.editionId,true)}
        val presentations=editions.firstOrNull()?.presentations?.filter {it.id.toString().equals(media.presentationId,true)}.orEmpty()
        val renditions=presentations.firstOrNull()?.renditions?.filter {it.id.toString().equals(media.renditionId,true)}.orEmpty()
        if (!scene.id.toString().equals(media.sceneId,true) || !scene.library.id.toString().equals(media.libraryId,true) || editions.size!=1 || presentations.size!=1 || renditions.size!=1 ||
            renditions[0].blob.sha256!=media.sha256 || renditions[0].blob.sizeBytes!=media.sizeBytes) throw OfflineDownloadException("identity")
        val selected=scene.copy(editions=listOf(editions[0].copy(presentations=listOf(presentations[0].copy(renditions=renditions)))))
        // Generated models contain nested Lists/Maps supplied by the caller.
        return mapper.readValue(mapper.writeValueAsBytes(selected))
    }
}

/** SDK owns persistence, resume/integrity, admission and expiry. Apps provide
 * protected storage, account-scoped transport, scheduling and player adapters.
 * All times are epoch milliseconds. Local playback always needs a valid offline
 * playback grant; a fresh policy, when there is one, applies as well. Missing or
 * expired policy stops network work. A fresh policy that disallows downloads purges them.
 * [account] is the session's account pin. [installationId], when given, is the random
 * lowercase UUID playback grants are bound to; otherwise one is created and kept in the
 * downloads document. Changing it drops held playback grants. */
class OfflineDownloadManager(scope: OfflineScope, private val storage: OfflineDocumentStorage,
    private val clock: ()->Long = System::currentTimeMillis, private val maximumBytes: Long = 64L*1024*1024*1024, private val maximumItems: Int = 100,
    private val account: OfflineAccountPin = OfflineAccountPin(), private val configuredInstallation: String? = null) : Closeable {
    private data class Chunk(val id: String, val size: Int, val sha256: String)
    private data class Limits(val width: Long, val height: Long, val bitrate: Long)
    private data class Job(val id: String, val media: OfflineMediaIdentity, var token: String, var state: OfflineDownloadState,
        var chunks: MutableList<Chunk> = mutableListOf(), var etag: String? = null, var authorizedAt: Long, var expiresAt: Long,
        var permissions: OfflinePlaybackPermissions, var limits: Limits, var lease: String? = null, var leaseUntil: Long = 0, var failure: String? = null, var scene: CanonicalScene? = null,
        // The offline playback grant (verified when attached) and its id and times in ms.
        var grant: String? = null, var grantId: String? = null, var grantExpiresAt: Long? = null, var grantRefreshAt: Long? = null,
        // Set by a revoked answer and never cleared: the job's bytes are gone and it takes no
        // grant again. Downloading the media again makes a new job.
        var revoked: Boolean? = null) {
        fun dropGrant() {grant=null;grantId=null;grantExpiresAt=null;grantRefreshAt=null}
        fun revoke() {dropGrant();revoked=true;state=OfflineDownloadState.DENIED;failure="authorization";scene=null;chunks.clear();etag=null;lease=null;leaseUntil=0}
    }
    /** [installationId] is the random id playback grants are bound to; created on first use.
     * [revokedGrants] holds revoked grant ids and their expiry (ms), kept until then: no job
     * attaches them again, across restarts, renewals and new jobs for the same media.
     * [validating] is the validation fence: grant ids whose status request is out or whose answer
     * is not written yet. An entry goes only in the write that records its grant's answer, when a
     * request its owner sent fails, or once the grant has expired. A grant under an entry another
     * owner wrote (a process that exited, or whose answer write failed) is unplayable and cannot be
     * attached until an answer about it is written, so a crash or a failed write cannot restore a
     * grant the server already reported revoked. */
    private data class Document(val version: Int = 1, var retired: Boolean = false, val scope: OfflineScope, var lastTime: Long = 0,
        var context: OfflineAuthorizationContext? = null, var jobs: MutableList<Job> = mutableListOf(), var installationId: String? = null,
        var revokedGrants: MutableMap<String,Long>? = null, var validating: MutableMap<String,Fence>? = null)
    /** A fence entry: the job that held the grant, the grant's expiry (ms) and the owner (a random
     * id per manager instance) that wrote it. */
    private data class Fence(val job: String, val expiresAt: Long, val owner: String)
    /** A grant in a status request; [orphan] when no job holds it any more. */
    private data class Asked(val job: String, val grant: String, val expiresAt: Long, val orphan: Boolean)
    /** [stop] closes the reader once (true for the call that closed it). [marked] runs a callback
     * under the reentrancy marker. */
    private class Reader(@Volatile var job: Job, val mode: OfflinePlaybackMode, private val stop: ()->Boolean, private val onInvalidated: ()->Unit,
        private val marked: (()->Unit)->Unit, private val retired: AtomicBoolean) {
        /** Calls back on this thread, under the marker: a manager call from the callback throws
         * `reentrantOperation` instead of nesting inside the operation that stopped the reader. */
        fun invalidate() {if(stop()) marked {runCatching {onInvalidated()}}}
        /** From the timer thread: the app's callback runs on the bounded callback pool, so a callback
         * that blocks delays no other reader's stop; one still queued when the manager is retired is
         * not delivered. */
        fun invalidateDetached() {if(stop()) callbackExecutor.execute {if(!retired.get()) runCatching {onInvalidated()}}}
    }
    private val mapper=jacksonObjectMapper().findAndRegisterModules()
    private val scope: OfflineScope
    private val name: String
    @Volatile private var retired=false
    @Volatile private var knownContext: OfflineAuthorizationContext?=null
    private val lastObserved=AtomicLong(0)
    private val requests=ConcurrentHashMap<String,Pair<String,AccountSyncCancellation>>()
    private val readers=ConcurrentHashMap<String,Reader>()
    /** Jobs a revoked answer has reached in this process. Set the moment the answer returns,
     * before any lock or storage call, and never cleared: a revoked job never plays again. */
    private val revokedJobs: MutableSet<String> = ConcurrentHashMap.newKeySet()
    /** Revoked grants (id to job and expiry ms) whose tombstone and job deletion are not written
     * yet. Written under [stateLock] by every refresh, reconcile and list until it succeeds. */
    private val pendingRevocations=ConcurrentHashMap<String,Pair<String,Long>>()
    /** Grants answered `expired` or `unknown`, or left out of an answer (id to expiry ms). They
     * stop playing at once, until the drop is written; the bytes stay for a new grant. */
    private val droppedGrants=ConcurrentHashMap<String,Long>()
    private val pendingDrops=ConcurrentHashMap<String,String>()
    /** Revoked grant ids (to expiry ms), set with [revokedJobs]: any job holding one is denied,
     * whichever job the answer was about (a job canceled and re-added under the same grant). */
    private val revokedGrantIds=ConcurrentHashMap<String,Long>()
    /** This manager's fence owner id, decided inside the write that adds an entry. Its own entries
     * stay playable here while its request is out; [unvalidated] is every entry another owner wrote. */
    private val fenceOwner=UUID.randomUUID().toString()
    @Volatile private var unvalidated: Set<String> = emptySet()
    /** Answered grants whose fence entries the next write clears together with the answers, and
     * grants of a failed request whose entries it clears only if this manager wrote them. */
    private val pendingClears: MutableSet<String> = ConcurrentHashMap.newKeySet()
    private val pendingOwnClears: MutableSet<String> = ConcurrentHashMap.newKeySet()
    /** Set by [retire]; a timer callback still queued then is not delivered. */
    private val retiredFlag=AtomicBoolean(false)
    /** Callbacks running now, on whatever thread. A refresh started while one runs, from any
     * thread, throws `reentrantOperation` instead of waiting on [refreshLock]. */
    private val callbacksActive=AtomicInteger(0)
    /** Every grant-state change (writing answers, attaching a grant, public reconciles) holds
     * [stateLock]; it is never held across a status or issue call. Refreshes also hold
     * [refreshLock], so they never overlap. Neither is taken by applying an answer in memory,
     * by an open reader's expiry timer or by its per-read check. */
    private val stateLock=java.util.concurrent.locks.ReentrantLock(true)
    private val refreshLock=java.util.concurrent.locks.ReentrantLock(true)
    private inline fun <T> grantOperation(block: ()->T): T {rejectReentry();stateLock.lock();try {return block()} finally {stateLock.unlock()}}
    private fun rejectReentry() {if(callbackOwner.get()===this)fail("reentrantOperation")}
    private fun <T> callback(block: ()->T): T {
        val previous=callbackOwner.get();callbackOwner.set(this);callbacksActive.incrementAndGet()
        try {return block()} finally {callbacksActive.decrementAndGet();callbackOwner.set(previous)}
    }
    private fun isRevoked(job: Job)=job.revoked==true || job.id in revokedJobs
    /** Whether the job may not play now: revoked, or its grant was dropped by an answer. */
    private fun denied(job: Job)=isRevoked(job) || job.grantId?.let {revokedGrantIds.containsKey(it) || droppedGrants.containsKey(it) || it in unvalidated}==true
    /** Whether the job is revoked or holds a revoked grant: it may not play or download. */
    private fun revokedGrant(job: Job)=isRevoked(job) || job.grantId?.let {revokedGrantIds.containsKey(it)}==true
    private val registryKey: Pair<String?,String>
    init {
        val uri=runCatching {URI(scope.server)}.getOrElse {throw OfflineDownloadException("invalid")}
        if(uri.scheme?.lowercase() !in listOf("http","https") || uri.host.isNullOrEmpty() || uri.rawUserInfo!=null || uri.rawQuery!=null || uri.rawFragment!=null ||
            scope.account.isEmpty() || scope.account.length>2048 || scope.environment !in listOf("production","demo") || maximumBytes !in 1..512L*1024*1024*1024 || maximumItems !in 1..1000 ||
            configuredInstallation!=null && !OfflineAuthorization.uuid(configuredInstallation)) throw OfflineDownloadException("invalid")
        val port=if(uri.scheme.equals("https",true)&&uri.port==443 || uri.scheme.equals("http",true)&&uri.port==80) -1 else uri.port
        this.scope=scope.copy(server=URI(uri.scheme.lowercase(),null,uri.host.lowercase(),port,uri.path.trimEnd('/'),null,null).toASCIIString())
        name=mapper.writeValueAsString(listOf(this.scope.server,this.scope.environment,this.scope.account))
        registryKey=storage.offlineNamespace to name
        if(!claim(storage,registryKey,this))fail("alreadyOpen")
    }
    /** Pin only an independently authenticated context, never a token-provided key. */
    fun pinContext(context: OfflineAuthorizationContext, authority: OfflineDownloadAuthority) {
        rejectReentry()
        if(context.version.value!="v1" || context.environment.value!=scope.environment || !hex(context.serverId) || !hex(context.subject) || context.maximumLifetimeSeconds !in 1..2592000 || context.publicKey.length>2048) fail("identity")
        val der=runCatching {Base64.getUrlDecoder().decode(context.publicKey)}.getOrElse {fail("identity")}
        if(hash(der)!=context.serverId) fail("identity")
        val key=runCatching {KeyFactory.getInstance("EC").generatePublic(X509EncodedKeySpec(der)) as java.security.interfaces.ECPublicKey}.getOrElse {fail("identity")}
        if(key.params.curve.field.fieldSize!=256) fail("identity")
        // The context's account is this session's account; another one is refused.
        if(!account.bindDurably(context.subject)) fail("identity")
        if(knownContext!=null && knownContext!=context) invalidate()
        val changed=mutate { doc,_->val changed=doc.context!=null && doc.context!=context;if(changed)doc.jobs.clear();doc.context=context;changed }
        if(changed) invalidate()
        reconcile(authority)
    }
    fun add(media: OfflineMediaIdentity, token: String, authority: OfflineDownloadAuthority, scene: CanonicalScene? = null): String {
        rejectReentry()
        val selection=scene?.let {OfflineSceneSelection.select(it,media)}
        val snapshot=document();val context=snapshot.context ?: fail("identity")
        val grant=OfflineAuthorization.verify(token,context,media,clock()/1000,snapshot.lastTime/1000)
        if(grant.exp>9007199254740L)fail("invalid")
        return mutate { doc,now->
            if(doc.context!=context) fail("identity")
            val policy=networkPolicy(media.libraryId,authority,now)
            doc.jobs.firstOrNull {it.media==media}?.let {
                // A revoked job is never resumed: downloading the media again makes a new job,
                // and the revoked grant stays refused for it too.
                if(isRevoked(it)) doc.jobs.remove(it) else {if(selection!=null)it.scene=selection;return@mutate it.id}
            }
            reserve(doc,media,policy);if(doc.jobs.size>=1000)fail("quota")
            val id=UUID.randomUUID().toString()
            doc.jobs+=Job(id,media,token,OfflineDownloadState.QUEUED,authorizedAt=grant.iat*1000,
                expiresAt=minOf(grant.exp*1000,grant.iat*1000+policy.rules.downloadRetentionHours.toLong()*3600000),permissions=grant.permissions,limits=limits(policy),scene=selection)
            id
        }
    }
    fun renew(id: String, token: String, authority: OfflineDownloadAuthority) {
        rejectReentry()
        val snapshot=document();val old=job(snapshot,id);if(isRevoked(old))fail("denied");val context=snapshot.context ?: fail("identity")
        val grant=OfflineAuthorization.verify(token,context,old.media,clock()/1000,snapshot.lastTime/1000)
        if(grant.exp>9007199254740L)fail("invalid")
        mutate { doc,now->
            val job=job(doc,id);if(isRevoked(job))fail("denied");val policy=networkPolicy(job.media.libraryId,authority,now)
            if(doc.context!=context || job.token!=old.token) fail("identity")
            reserve(doc,job.media,policy,id)
            if(job.state==OfflineDownloadState.DOWNLOADING) {job.state=OfflineDownloadState.PAUSED;job.lease=null;job.leaseUntil=0}
            job.token=token;job.authorizedAt=grant.iat*1000;job.expiresAt=minOf(grant.exp*1000,grant.iat*1000+policy.rules.downloadRetentionHours.toLong()*3600000)
            job.permissions=grant.permissions;job.limits=limits(policy)
            if(job.state==OfflineDownloadState.RENEWAL_REQUIRED) job.state=if(received(job)==job.media.sizeBytes) OfflineDownloadState.COMPLETE else OfflineDownloadState.PAUSED
            if(job.state in listOf(OfflineDownloadState.EXPIRED,OfflineDownloadState.DENIED)) {job.state=OfflineDownloadState.PAUSED;job.failure=null}
        }
        abortRequests(id);reconcile(authority)
    }
    /** Ids, state and progress. The catalog snapshot (`scene`: title, library, renditions)
     * is included while [authority] gives a fresh policy for the job's library that allows
     * offline storage, or while the job holds an unexpired playback grant (the grant
     * authorizes playing that one rendition, and the player needs its geometry); else null. */
    fun list(authority: OfflineDownloadAuthority? = null): List<OfflineDownloadStatus> = grantOperation {
        writeRevocations();sweep(authority);val now=clock()
        document().jobs.map {
            val playable=holdsGrant(it,now) && !denied(it) && it.state==OfflineDownloadState.COMPLETE
            val policy=authority?.invoke(it.media.libraryId);val shown=(fresh(policy,now) && requireNotNull(policy).rules.offlineStorageAllowed || holdsGrant(it,now) && !denied(it)) && !isRevoked(it)
            OfflineDownloadStatus(it.id,it.media,it.state,received(it),it.expiresAt,it.failure,if(shown) it.scene?.let {value->OfflineSceneSelection.select(value,it.media)} else null,
                if(playable) it.grantExpiresAt else null)
        }
    }
    /** The random id this account's playback grants are bound to on this device. Send it
     * with `issueOfflinePlaybackGrant` and `checkOfflinePlaybackGrants`. */
    fun installationId(): String {rejectReentry();return currentInstallation()}
    private fun currentInstallation(): String = mutate {doc,_->requireNotNull(doc.installationId)}
    /** Verifies a playback grant from `issueOfflinePlaybackGrant` against the pinned context,
     * this installation and the job's exact media, and keeps it with the job. */
    fun attachPlaybackGrant(id: String, token: String) = grantOperation {attachLocked(id,token)}
    /** Refuses a revoked, denied or expired job, and a grant that was revoked (durably or in
     * memory) or is under another owner's fence (its answer is still owed), whichever job it is
     * offered to. */
    private fun attachRefused(doc: Document, job: Job, grantId: String): Boolean =
        isRevoked(job) || job.state in listOf(OfflineDownloadState.DENIED,OfflineDownloadState.EXPIRED) || doc.revokedGrants?.containsKey(grantId)==true || pendingRevocations.containsKey(grantId) ||
            revokedGrantIds.containsKey(grantId) || doc.validating?.get(grantId)?.let {it.owner!=fenceOwner}==true
    private fun attachLocked(id: String, token: String) {
        val snapshot=document();val current=job(snapshot,id)
        val context=snapshot.context ?: fail("identity");val installation=snapshot.installationId ?: fail("identity")
        val grant=OfflineAuthorization.verifyPlaybackGrant(token,context,current.media,installation,clock()/1000,snapshot.lastTime/1000)
        if(grant.exp>9007199254740L)fail("invalid")
        if(attachRefused(snapshot,current,grant.jti)) fail("denied")
        val updated=mutate {doc,_->val job=job(doc,id)
            if(doc.context!=context || doc.installationId!=installation || job.media!=current.media) fail("identity")
            // Checked again where the grant is stored.
            if(attachRefused(doc,job,grant.jti)) fail("denied")
            job.grant=token;job.grantId=grant.jti;job.grantExpiresAt=grant.exp*1000;job.grantRefreshAt=(grant.iat+(grant.exp-grant.iat)/2)*1000
            job.copy(chunks=job.chunks.toMutableList())
        }
        // A dropped grant attached again plays until the next answer about it.
        droppedGrants.remove(grant.jti);pendingDrops.remove(grant.jti)
        // A revocation that returned while the write was out stops the job here too.
        if(denied(updated)) {invalidate(id);fail("denied")}
        readers.values.filter {it.job.id==id}.forEach {it.job=updated}
    }
    /** Run whenever the device is online. Asks the server about every held grant.
     *
     * Before the request, the grants asked about are added to a validation fence (no fence, no
     * request; the refresh fails). Fenced grants no job holds any more are asked about too, in
     * requests of at most 1000 ids, each batch written before the next is sent. An
     * entry goes only in the write that records its answer, after a failed request of the manager
     * that wrote it, or when its grant expires. An entry another manager instance wrote keeps its
     * grant unplayable and refused for attaching until an answer about it is written.
     *
     * A `revoked` answer is terminal for the download and follows the grant (every reader of it,
     * in any job, stops): the moment the answer returns, before
     * any lock or storage call, the job stops playing and downloading. Then a tombstone for the
     * grant is written and the job's bytes are deleted (state `denied`, failure `authorization`);
     * a failed write is retried by every later refresh, reconcile and list. The job never takes
     * a grant again, and the revoked grant is refused for any job until it expires, across
     * restarts. Downloading the media again makes a new job.
     *
     * An `expired` or `unknown` answer, or a grant a successful answer leaves out, drops that
     * grant: its readers stop at once, the bytes stay, and a new grant makes them playable.
     * A failed status call changes nothing.
     *
     * Then asks for a new grant for every download that has none or is past its refresh time,
     * while a fresh policy for its library allows offline downloads. A grant issued here plays
     * until the next successful status check, even if the server revoked it meanwhile.
     *
     * Neither callback runs under any manager lock, so `open`, `list` and [attachPlaybackGrant]
     * keep working (from other threads) while a request is out; refreshes do not overlap. The
     * callbacks must not call back into this manager or its session: from the callback's own
     * thread any operation throws `reentrantOperation`, and a refresh started from any thread
     * while a callback runs throws it too. Every download is attempted; the first failure is thrown. */
    fun refreshPlaybackGrants(status: OfflinePlaybackGrantStatusCheck, issue: OfflinePlaybackGrantIssuer, authority: OfflineDownloadAuthority) {
        rejectReentry()
        if(callbacksActive.get()>0) fail("reentrantOperation")
        refreshLock.lock()
        try {
            var failure: Exception?=null
            val (installation,asked)=grantOperation {
                writeRevocations();sweep(authority)
                val installation=currentInstallation()
                // Grants under another owner's fence are asked about too: only an answer lifts it. So
                // are fenced grants no job holds any more (canceled, replaced): their answer is owed.
                val snapshot=document()
                val held=snapshot.jobs.filter {!isRevoked(it) && it.grantId!=null && !revokedGrantIds.containsKey(it.grantId) && !droppedGrants.containsKey(it.grantId)}
                    .map {job->Asked(job.id,requireNotNull(job.grantId),job.grantExpiresAt ?: 0L,false)}
                val heldIds=held.map {it.grant}.toSet()
                val orphans=snapshot.validating.orEmpty().filter {(grant,_)->grant !in heldIds && !revokedGrantIds.containsKey(grant) && !droppedGrants.containsKey(grant) && grant !in pendingClears}
                    .toSortedMap().map {(grant,fence)->Asked(fence.job,grant,fence.expiresAt,true)}
                val asked=held+orphans
                if(asked.isNotEmpty()) writeFence(asked)
                installation to asked
            }
            // At most [STATUS_BATCH_LIMIT] distinct ids per request (the server refuses more). Each
            // batch's answers are written, with its fence removals, before the next batch is sent; a
            // failed batch keeps its unanswered entries (another owner's) and the others still apply.
            for(batch in asked.map {it.grant}.distinct().chunked(STATUS_BATCH_LIMIT)) {
                // A retired manager sends no further batch; their fence entries stay unanswered.
                if(retired) {if(failure==null)failure=OfflineDownloadException("closed");break}
                val members=batch.toSet()
                try {
                    val reported=callback {status.check(installation,batch)}
                    // Applied in memory first: no lock, no storage call. App callbacks for the readers
                    // this stops run under the reentrancy marker, so they cannot nest a manager call.
                    for(item in asked.filter {it.grant in members}) {
                        val (jobId,grantId,expiresAt,orphan)=item
                        when(reported[grantId] ?: OfflinePlaybackGrantState.UNKNOWN) {
                            // No job holds an orphaned grant any more: it is refused, no job is revoked by id.
                            OfflinePlaybackGrantState.REVOKED-> if(orphan) {revokedGrantIds[grantId]=expiresAt;pendingRevocations[grantId]="" to expiresAt;invalidateGrant(grantId)}
                                else {revokedGrantIds[grantId]=expiresAt;revokedJobs.add(jobId);pendingRevocations[grantId]=jobId to expiresAt
                                    abortRequests(jobId);invalidate(jobId);invalidateGrant(grantId)}
                            OfflinePlaybackGrantState.ACTIVE-> {}
                            else-> {droppedGrants[grantId]=expiresAt;if(!orphan)pendingDrops[grantId]=jobId;invalidateGrant(grantId)}
                        }
                        pendingClears.add(grantId)
                    }
                } catch(error: Exception) {
                    // Nothing was learned: entries this manager wrote go; another owner's stay.
                    if(failure==null)failure=error;pendingOwnClears.addAll(batch)
                }
                try {grantOperation {writeRevocations()}} catch(error: Exception) {if(failure==null)failure=error}
            }
            // New grants are asked for outside every lock, and stored one by one under the state lock.
            val due=try {grantOperation {
                writeRevocations();sweep(authority);val now=clock()
                document().jobs.filter {job->
                    val policy=authority(job.media.libraryId)
                    job.state !in listOf(OfflineDownloadState.DENIED,OfflineDownloadState.EXPIRED) && !isRevoked(job) && (job.grant==null || denied(job) || (job.grantRefreshAt ?: 0)<=now) &&
                        fresh(policy,now) && permitted(requireNotNull(policy))
                }
            }} catch(error: Exception) {if(failure==null)failure=error;emptyList()}
            for(job in due) {
                // A retired manager asks for no further grant, so none is issued after a sign-out's revocation.
                if(retired) {if(failure==null)failure=OfflineDownloadException("closed");break}
                try {
                    val token=callback {issue.issue(job.media,installation)}
                    grantOperation {attachLocked(job.id,token)}
                } catch(error: Exception) {if(failure==null)failure=error}
            }
            failure?.let {throw it}
        } finally {refreshLock.unlock()}
    }
    fun pause(id: String) {
        rejectReentry()
        abortRequests(id);mutate {doc,_->val job=job(doc,id)
            if(job.state in listOf(OfflineDownloadState.QUEUED,OfflineDownloadState.DOWNLOADING,OfflineDownloadState.FAILED)) {job.state=OfflineDownloadState.PAUSED;job.lease=null;job.leaseUntil=0}
        }
    }
    fun retry(id: String, authority: OfflineDownloadAuthority) {
        rejectReentry()
        reconcile(authority);mutate {doc,now->val job=job(doc,id);if(isRevoked(job))fail("denied");networkPolicy(job.media.libraryId,authority,now)
            if(job.state !in listOf(OfflineDownloadState.PAUSED,OfflineDownloadState.FAILED,OfflineDownloadState.QUEUED))fail("unavailable")
            job.state=OfflineDownloadState.QUEUED;job.failure=null;job.lease=null;job.leaseUntil=0
        }
    }
    /** Removes the job and its bytes. A revoked grant's tombstone stays until the grant expires. */
    fun cancel(id: String) = grantOperation {abortRequests(id);invalidate(id);writeRevocations();mutate(ignoreClock=true) {doc,_->doc.jobs.removeAll {it.id==id};Unit};Unit}
    /** Writes what answers decided: a tombstone for every revoked grant (kept until it expires),
     * every revoked job marked revoked with its bytes deleted, and every dropped grant removed
     * from the job still holding it. Pending entries stay, and keep blocking, while the write fails. */
    private fun writeRevocations() {
        val revocations=HashMap(pendingRevocations);val drops=HashMap(pendingDrops);val clears=pendingClears.toSet();val ownClears=pendingOwnClears.toSet();val now=clock()
        droppedGrants.entries.removeIf {it.value<=now};revokedGrantIds.entries.removeIf {it.value<=now}
        if(revocations.isEmpty() && drops.isEmpty() && clears.isEmpty() && ownClears.isEmpty())return
        mutate {doc,time->
            // The answers and the lifting of their fence entries are one write.
            clears.forEach {doc.validating?.remove(it)}
            ownClears.forEach {if(doc.validating?.get(it)?.owner==fenceOwner)doc.validating?.remove(it)}
            if(doc.validating?.isEmpty()==true)doc.validating=null
            val tombstones=HashMap((doc.revokedGrants ?: emptyMap()).filterValues {it>time})
            for((grant,revocation) in revocations) tombstones[grant]=maxOf(tombstones[grant] ?: 0L,revocation.second)
            val jobs=revocations.values.map {it.first}.toSet()
            for(job in doc.jobs) {
                if(job.id in jobs || job.grantId?.let {tombstones.containsKey(it)}==true) job.revoke()
                else if(job.grantId!=null && drops[job.grantId]==job.id) job.dropGrant()
            }
            doc.revokedGrants=tombstones.filterValues {it>time}.toMutableMap().takeIf {it.isNotEmpty()}
        }
        revocations.values.forEach {abortRequests(it.first);invalidate(it.first)}
        revocations.keys.forEach {pendingRevocations.remove(it)}
        drops.keys.forEach {pendingDrops.remove(it)}
        pendingClears.removeAll(clears);pendingOwnClears.removeAll(ownClears)
    }
    /** Adds the grants about to be asked about to the fence. Entries already there keep their
     * owner; new ones are this manager's, decided inside the write. Without it no request is sent. */
    private fun writeFence(asked: List<Asked>) {
        mutate {doc,_->
            val fence=doc.validating ?: mutableMapOf()
            for(item in asked) fence.putIfAbsent(item.grant,Fence(item.job,item.expiresAt,fenceOwner))
            if(fence.size>100000)fail("quota")
            doc.validating=fence
        }
    }
    fun run(id: String, transport: OfflineDownloadTransport, authority: OfflineDownloadAuthority) {
        rejectReentry()
        reconcile(authority);val lease=UUID.randomUUID().toString()
        val claimed=mutate {doc,now->val job=job(doc,id);networkPolicy(job.media.libraryId,authority,now)
            if(job.state!=OfflineDownloadState.QUEUED && !(job.state==OfflineDownloadState.DOWNLOADING && job.leaseUntil<=now))return@mutate false
            if(job.expiresAt<=now)fail("expired")
            job.state=OfflineDownloadState.DOWNLOADING;job.lease=lease;job.leaseUntil=now+120000;true
        }
        if(!claimed)return
        abortRequests(id)
        val cancellation=AccountSyncCancellation();requests[lease]=id to cancellation
        try {
            while(true) {
                val snapshot=document();val current=job(snapshot,id)
                if(current.state!=OfflineDownloadState.DOWNLOADING || current.lease!=lease)return
                if(revokedGrant(current))fail("denied")
                networkPolicy(current.media.libraryId,authority,clock());if(current.expiresAt<=clock())fail("expired")
                OfflineAuthorization.verify(current.token,snapshot.context ?: fail("identity"),current.media,clock()/1000,snapshot.lastTime/1000)
                val offset=received(current)
                if(offset==current.media.sizeBytes) {
                    val digest=MessageDigest.getInstance("SHA-256");current.chunks.forEach {digest.update(chunk(it))}
                    if(digest.digest().joinToString("") {"%02x".format(it)}!=current.media.sha256)fail("integrity")
                    mutate {doc,now->val latest=job(doc,id);networkPolicy(latest.media.libraryId,authority,now);if(latest.expiresAt<=now)fail("expired")
                        if(latest.lease==lease && latest.state==OfflineDownloadState.DOWNLOADING && latest.token==current.token) {latest.state=OfflineDownloadState.COMPLETE;latest.lease=null;latest.leaseUntil=0;latest.failure=null}
                    };return
                }
                val length=minOf(CHUNK_BYTES.toLong(),current.media.sizeBytes-offset).toInt()
                val response=transport.fetch(OfflineDownloadRequest(current.media,offset,length,current.etag),cancellation)
                val bytes: ByteArray;val etag=response.etag
                val bodyCancellation=cancellation.onCancel {response.close()}
                try {response.use {
                    if(it.status !in 200..299)fail(when {it.status==401->"authentication";it.status==403->"permission";it.status>=500||it.status==429->"server";else->"range"})
                    if(it.status!=206 && !(it.status==200 && offset==0L && length.toLong()==current.media.sizeBytes) ||
                        it.status==206 && it.contentRange!="bytes $offset-${offset+length-1}/${current.media.sizeBytes}" ||
                        current.etag!=null && current.etag!=etag || etag!=null && !etag.matches(Regex("\"[^\"\\r\\n]{1,200}\"")) || it.contentLength!=null && it.contentLength!=length.toLong())fail("range")
                    bytes=body(it.body,length,cancellation)
                }} finally {bodyCancellation.close()}
                val blob=Chunk(UUID.randomUUID().toString(),bytes.size,hash(bytes))
                val published=mutate(mapOf(blob.id to bytes)) {doc,now->val latest=job(doc,id);networkPolicy(latest.media.libraryId,authority,now)
                    if(latest.expiresAt<=now)fail("expired")
                    if(latest.state!=OfflineDownloadState.DOWNLOADING || latest.lease!=lease || latest.token!=current.token || received(latest)!=offset || cancellation.isCancelled)return@mutate false
                    latest.chunks+=blob;latest.etag=etag;latest.leaseUntil=now+120000;true
                }
                if(!published)return
            }
        } catch(error: Exception) {
            if(retired)return
            val code=when(error) {is OfflineDownloadException->error.code;is OfflineAuthorizationException->when(error.code) {"expired"->"expired";"clock"->"clock";else->"authorization"};is OfflineStorageException->"storage";else->"network"}
            mutate {doc,_->val job=doc.jobs.firstOrNull {it.id==id} ?: return@mutate
                if(job.lease!=lease || job.state!=OfflineDownloadState.DOWNLOADING)return@mutate
                job.lease=null;job.leaseUntil=0
                if(code=="denied") {job.state=OfflineDownloadState.PAUSED;return@mutate}
                job.state=if(code=="expired") OfflineDownloadState.EXPIRED else OfflineDownloadState.FAILED
                job.failure=if(code in listOf("authentication","permission","server","range","integrity","expired","authorization","clock","storage","accountMismatch"))code else "network"
                if(code in listOf("integrity","expired","authorization")) {job.chunks.clear();job.etag=null}
            }
        } finally {requests.remove(lease)}
    }
    fun reconcile(authority: OfflineDownloadAuthority) = grantOperation {writeRevocations();sweep(authority)}
    fun progressPermit(id: String, authority: OfflineDownloadAuthority): OfflineProgressPermit? {
        reconcile(authority)
        val snapshot=document()
        val initial=job(snapshot,id)
        val permit=admitLocal(snapshot,initial,OfflinePlaybackMode.THEATER)
        if(retired)fail("closed")
        checkLocalPolicy(initial,OfflinePlaybackMode.THEATER,authority)
        return permit
    }
    fun open(id: String, mode: OfflinePlaybackMode, onInvalidated: ()->Unit, authority: OfflineDownloadAuthority): OfflineLocalMedia {
        reconcile(authority);val snapshot=document();val initial=job(snapshot,id);val progress=admitLocal(snapshot,initial,mode)
        // A revocation or dropped grant that landed during the loads above refuses the open here.
        if(retired)fail("closed");checkLocalPolicy(initial,mode,authority)
        // The reader keeps the job as admitted; a refreshed grant updates it (attachPlaybackGrant).
        val key=UUID.randomUUID().toString();val closed=AtomicBoolean(false)
        val buffered=linkedMapOf<String,ByteArray>()
        val stop={if(closed.compareAndSet(false,true)) {readers.remove(key);synchronized(buffered){buffered.clear()};true} else false}
        val reader=Reader(initial,mode,stop,onInvalidated,{block->callback(block)},retiredFlag);readers[key]=reader
        val invalidate={reader.invalidate()}
        // Revocations mark the job before they stop its readers, so one landing after the check
        // above is seen here or stops this reader.
        if(denied(reader.job)) {invalidate();fail("denied")}
        expiryTick(java.lang.ref.WeakReference(this),key,0)
        return OfflineLocalMedia(progress,initial.media,initial.media.sizeBytes,initial.expiresAt,initial.scene?.let {OfflineSceneSelection.select(it,initial.media)},{offset,length->
            if(closed.get())fail("unavailable")
            if(offset<0 || length !in 0..CHUNK_BYTES || offset>initial.media.sizeBytes-length)fail("invalid")
            try {
                // The playback grant and any fresh server policy gate every read, before any
                // stored byte is touched.
                checkLocalPolicy(job(document(),id),mode,authority)
                // Not the locked reconcile: a read never waits for grant operations. This sweep reads
                // and writes the document (clock high-water mark, expired grants, policy denials)
                // but never writes answers or stores grants.
                sweep(authority);val current=document();val latest=job(current,id);admitLocal(current,latest,mode)
                if(closed.get() || latest.media!=initial.media)fail("identity")
                val result=ByteArray(length);var position=0L;var written=0
                for(part in latest.chunks) {
                    if(position+part.size>offset && position<offset+length) {
                        val data=synchronized(buffered){buffered[part.id]} ?: chunk(part)
                        if(closed.get())fail("unavailable")
                        synchronized(buffered){
                            if(!closed.get()) {buffered.remove(part.id);buffered[part.id]=data;while(buffered.size>2)buffered.remove(buffered.keys.first())}
                        }
                        val start=maxOf(0L,offset-position).toInt();val end=minOf(part.size.toLong(),offset+length-position).toInt()
                        data.copyInto(result,written,start,end);written+=end-start
                    };position+=part.size
                }
                val final=document();val finalJob=job(final,id);admitLocal(final,finalJob,mode)
                if(closed.get() || written!=length)fail("integrity")
                checkLocalPolicy(finalJob,mode,authority);result
            } catch(error: Exception) {
                invalidate()
                if(error is OfflineDownloadException && error.code=="integrity") {
                    invalidate(id);mutate {doc,_->doc.jobs.firstOrNull {it.id==id}?.let {it.state=OfflineDownloadState.FAILED;it.failure="integrity";it.chunks.clear();it.etag=null};Unit}
                };throw error
            }
        },{if(closed.compareAndSet(false,true)){readers.remove(key);synchronized(buffered){buffered.clear()}};Unit})
    }
    /** One step of a reader's expiry timer: stops it when its grant or download expires, when
     * the job is revoked or its grant dropped, or when the clock is behind the highest time seen.
     * It takes no lock and does no storage or network work, and returns the next delay (at most
     * one second), or null once the reader is gone. */
    private fun readerDelay(key: String): Long? {
        val reader=readers[key] ?: return null
        val now=clock()
        if(now<0 || now<lastObserved.get()) {reader.invalidateDetached();return null}
        lastObserved.accumulateAndGet(now,::maxOf)
        val until=minOf(reader.job.expiresAt,reader.job.grantExpiresAt ?: 0)
        if(now>=until || denied(reader.job)) {reader.invalidateDetached();return null}
        return (until-now).coerceIn(1,1000)
    }
    /** Storage denial for the account: every job, its bytes and the pinned context go.
     * Downloads need [pinContext] again afterwards. */
    internal fun purgeAll() = grantOperation {
        requests.values.forEach {it.second.cancel()};invalidate()
        mutate(ignoreClock=true) {doc,_->doc.jobs.clear();doc.context=null;doc.installationId=null}
    }
    /** The account of the offline context a previous session pinned, read without changing
     * anything; null when there is none or the scope was retired. */
    internal fun persistedAccount(): String? {
        val data=storage.read(name,"downloads").data ?: return null
        val doc=try {mapper.readValue<Document>(data)} catch(_: Exception) {fail("corrupt")}
        if(doc.scope!=scope || doc.retired) return null
        val subject=doc.context?.subject ?: return null
        if(!OfflineAccountPin.valid(subject)) fail("corrupt")
        return subject
    }
    /** Throws `reentrantOperation` from inside one of this manager's callbacks; lifecycle calls
     * (here, [close] and the session's) check it before changing anything. */
    internal fun checkReentry() = rejectReentry()
    internal fun retire() {rejectReentry();retiredFlag.set(true);retired=true;requests.values.forEach {it.second.cancel()};invalidate();release(registryKey,this)}
    override fun close() {
        retire()
        mutate(ignoreClock=true,clearing=true) {doc,_->doc.jobs.clear();doc.context=null;doc.retired=true}
    }
    private fun sweep(authority: OfflineDownloadAuthority?=null) {
        val now=clock();if(now<0 || now<lastObserved.get()) {invalidate();fail("clock")}
        readers.values.toList().forEach {reader->
            try {
                if(reader.job.expiresAt<=now)fail("expired");if(!holdsGrant(reader.job,now) || denied(reader.job))fail("authorization")
                if(authority!=null)checkLocalPolicy(reader.job,reader.mode,authority)
            } catch(_: Exception) {reader.invalidate()}
        }
        val states=mutate {doc,time->
            // A fresh policy that disallows offline storage removes the jobs entirely: bytes,
            // grants and catalog snapshot.
            doc.jobs.removeAll {job->val policy=authority?.invoke(job.media.libraryId);fresh(policy,time) && !requireNotNull(policy).rules.offlineStorageAllowed}
            // An expired playback grant goes; the bytes stay for a new grant.
            doc.jobs.filter {!holdsGrant(it,time)}.forEach {it.dropGrant()}
            // Without a fresh policy, what was read from the server goes (the catalog snapshot)
            // unless the job holds a playback grant, which authorizes playing that rendition
            // and needs its geometry. Identity, state, grants and chunks stay; the app passes
            // the scene to add again under a fresh policy.
            // No authority at all (a plain list()) is no fresh policy.
            doc.jobs.filter {!fresh(authority?.invoke(it.media.libraryId),time) && !holdsGrant(it,time)}.forEach {it.scene=null}
            for(job in doc.jobs) {
                // A revoked job stays denied, whatever a policy or the clock says later.
                if(job.revoked==true) {job.revoke();continue}
                val policy=authority?.invoke(job.media.libraryId)
                if(fresh(policy,time)) {
                    val rules=requireNotNull(policy).rules
                    if(!permitted(policy))job.state=OfflineDownloadState.DENIED
                    else {
                        job.expiresAt=minOf(job.expiresAt,job.authorizedAt+rules.downloadRetentionHours.toLong()*3600000)
                        if(rules.maxPlaybackWidth<job.limits.width || rules.maxPlaybackHeight<job.limits.height || rules.maxPlaybackBitrate<job.limits.bitrate)job.state=OfflineDownloadState.RENEWAL_REQUIRED
                        job.permissions=OfflinePlaybackPermissions(job.permissions.immersive && rules.spatialSensingAllowed && rules.immersivePlaybackAllowed,
                            job.permissions.passthrough && rules.spatialSensingAllowed && rules.passthroughAllowed,job.permissions.mixedReality && rules.spatialSensingAllowed && rules.mixedRealityAllowed)
                    }
                }
                if(job.expiresAt<=time){job.state=OfflineDownloadState.EXPIRED;job.failure="expired"}
                if(job.state in listOf(OfflineDownloadState.EXPIRED,OfflineDownloadState.DENIED)){job.chunks.clear();job.etag=null;job.lease=null;job.leaseUntil=0;job.dropGrant()}
            };doc.jobs.map {it.copy(chunks=mutableListOf())}
        }
        readers.values.toList().forEach {reader->val job=states.firstOrNull {it.id==reader.job.id}
            if(job==null || job.state!=OfflineDownloadState.COMPLETE || !modeAllowed(reader.mode,job.permissions) || !holdsGrant(job,now))reader.invalidate()}
        requests.values.forEach {(id,request)->if(states.none {it.id==id && it.state==OfflineDownloadState.DOWNLOADING})request.cancel()}
    }
    private fun admitLocal(doc: Document, job: Job, mode: OfflinePlaybackMode): OfflineProgressPermit? {
        if(denied(job))fail("denied")
        if(job.state!=OfflineDownloadState.COMPLETE || received(job)!=job.media.sizeBytes || job.expiresAt<=clock())fail("unavailable")
        val context=doc.context ?: fail("identity")
        val grant=OfflineAuthorization.verify(job.token,context,job.media,clock()/1000,doc.lastTime/1000)
        // Local playback always needs a valid offline playback grant for this installation.
        val playback=try {
            OfflineAuthorization.verifyPlaybackGrant(job.grant ?: fail("authorization"),context,job.media,doc.installationId ?: fail("authorization"),clock()/1000,doc.lastTime/1000)
        } catch(error: OfflineAuthorizationException) {fail(if(error.code=="clock") "clock" else "authorization")}
        if(playback.jti!=job.grantId || !modeAllowed(mode,grant.permissions) || !modeAllowed(mode,playback.permissions) || !modeAllowed(mode,job.permissions))fail("denied")
        val latest=document();val current=job(latest,job.id)
        if(current.state!=OfflineDownloadState.COMPLETE || current.token!=job.token || current.grant==null || latest.context!=doc.context || latest.installationId!=doc.installationId ||
            current.expiresAt<=clock() || !holdsGrant(current,clock()) || !modeAllowed(mode,current.permissions))fail("unavailable")
        return if(current.grant==job.grant) playback.permit() else null
    }
    /** The playback grant gates every local read. A fresh policy for the library, when
     * there is one, applies as well; without one the grant alone admits theater playback
     * and the XR modes the grants carry. */
    private fun checkLocalPolicy(job: Job, mode: OfflinePlaybackMode, authority: OfflineDownloadAuthority) {
        val policy=authority(job.media.libraryId);val now=clock();if(job.expiresAt<=now)fail("expired")
        if(!holdsGrant(job,now))fail("authorization")
        if(denied(job))fail("denied")
        if(!fresh(policy,now))return
        val rules=requireNotNull(policy).rules
        if(!permitted(policy) || job.authorizedAt+rules.downloadRetentionHours.toLong()*3600000<=now || rules.maxPlaybackWidth<job.limits.width || rules.maxPlaybackHeight<job.limits.height || rules.maxPlaybackBitrate<job.limits.bitrate ||
            mode!=OfflinePlaybackMode.THEATER && (!rules.spatialSensingAllowed || !when(mode){OfflinePlaybackMode.IMMERSIVE->rules.immersivePlaybackAllowed;OfflinePlaybackMode.PASSTHROUGH->rules.passthroughAllowed;OfflinePlaybackMode.MIXED_REALITY->rules.mixedRealityAllowed;else->true}))fail("denied")
    }
    private fun networkPolicy(library: String, authority: OfflineDownloadAuthority, now: Long): EffectiveClientPolicy {
        val policy=authority(library);if(!fresh(policy,now) || !permitted(requireNotNull(policy)))fail("denied")
        if(policy.rules.maxDownloadItems<=0 || policy.rules.maxDownloadBytes<=0 || policy.rules.downloadRetentionHours<=0)fail("quota")
        return policy
    }
    /** A policy for another account than the session's is never fresh. */
    private fun fresh(policy: EffectiveClientPolicy?, now: Long) = policy!=null && policy.version.value=="v1" && policy.environment.value==scope.environment && policy.revision>=0 && policy.cacheTtlSeconds in 1..300 && policy.expiresAt.toInstant().toEpochMilli()>now && account.admits(policy)
    private fun holdsGrant(job: Job, now: Long) = job.grant!=null && (job.grantExpiresAt ?: 0)>now
    private fun permitted(policy: EffectiveClientPolicy) = policy.rules.let {it.downloadsAllowed && it.offlineStorageAllowed && it.originalMediaAllowed && it.downloadRetentionHours in 1..8760 && it.allowedRenditionClasses.map {value->value.value}.containsAll(listOf("original","offline"))}
    private fun limits(policy: EffectiveClientPolicy)=Limits(policy.rules.maxPlaybackWidth,policy.rules.maxPlaybackHeight,policy.rules.maxPlaybackBitrate)
    private fun reserve(doc: Document, media: OfflineMediaIdentity, policy: EffectiveClientPolicy, replacing: String?=null) {
        val allocated=doc.jobs.filter {it.id!=replacing && it.state !in listOf(OfflineDownloadState.EXPIRED,OfflineDownloadState.DENIED)}
        if(allocated.size+1>minOf(maximumItems.toLong(),policy.rules.maxDownloadItems) || allocated.sumOf {it.media.sizeBytes}+media.sizeBytes>minOf(maximumBytes,policy.rules.maxDownloadBytes) ||
            allocated.sumOf {(it.media.sizeBytes+CHUNK_BYTES-1)/CHUNK_BYTES}+(media.sizeBytes+CHUNK_BYTES-1)/CHUNK_BYTES>100000)fail("quota")
    }
    private fun body(input: InputStream, expected: Int, cancellation: AccountSyncCancellation): ByteArray {
        val result=ByteArray(expected);var count=0
        while(count<expected) {if(cancellation.isCancelled)fail("network");val length=input.read(result,count,expected-count);if(length<0)fail("range");count+=length}
        if(input.read()!=-1)fail("range");return result
    }
    private fun chunk(chunk: Chunk): ByteArray {
        val data=storage.payload(name,"downloads",chunk.id,CHUNK_BYTES.toLong()) ?: fail("integrity")
        if(data.size!=chunk.size || hash(data)!=chunk.sha256)fail("integrity");return data
    }
    private fun modeAllowed(mode: OfflinePlaybackMode, permissions: OfflinePlaybackPermissions)=when(mode){OfflinePlaybackMode.THEATER->true;OfflinePlaybackMode.IMMERSIVE->permissions.immersive;OfflinePlaybackMode.PASSTHROUGH->permissions.passthrough;OfflinePlaybackMode.MIXED_REALITY->permissions.mixedReality}
    private fun job(doc: Document,id: String)=doc.jobs.firstOrNull {it.id==id} ?: fail("unavailable")
    private fun received(job: Job)=job.chunks.sumOf {it.size.toLong()}
    private fun abortRequests(id: String) {requests.values.filter {it.first==id}.forEach {it.second.cancel()} }
    private fun invalidate(id: String?=null) {readers.values.toList().filter {id==null || it.job.id==id}.forEach {it.invalidate()} }
    /** Stops every reader playing [grant], whichever job it belongs to. */
    private fun invalidateGrant(grant: String) {readers.values.toList().filter {it.job.grantId==grant}.forEach {it.invalidate()} }
    private fun document(): Document = mutate {doc,_->mapper.readValue(mapper.writeValueAsBytes(doc))}
    @Synchronized private fun <T> mutate(payloads: Map<String,ByteArray> = emptyMap(), ignoreClock: Boolean=false, clearing: Boolean=false, action: (Document,Long)->T): T {
        repeat(32) {
            if(retired&&!clearing)fail("closed")
            val record=storage.read(name,"downloads");if(retired&&!clearing)fail("closed")
            val doc=if(clearing || record.data==null)Document(scope=scope) else try {mapper.readValue<Document>(record.data)} catch(_: Exception) {fail("corrupt")}
            if(record.revision<0 || doc.version!=1 || doc.scope!=scope || doc.lastTime<0 || doc.jobs.size>1000)fail("corrupt")
            if(doc.retired&&!clearing)fail("closed")
            val ids=mutableSetOf<String>();val blobs=mutableSetOf<String>();var count=0
            for(job in doc.jobs) {
                if(job.scene!=null)try {OfflineSceneSelection.select(requireNotNull(job.scene),job.media)} catch(_: Exception) {fail("corrupt")}
                if(!ids.add(job.id) || !job.id.matches(Regex("[a-f0-9-]{36}")) || job.token.length>8192 || !hex(job.media.sha256) || job.media.sizeBytes<=0 || job.media.sizeBytes>512L*1024*1024*1024 ||
                    listOf(job.media.libraryId,job.media.sceneId,job.media.editionId,job.media.presentationId,job.media.renditionId).any {it.isEmpty()||it.length>64} || job.authorizedAt !in 0..9007199254740000L || job.expiresAt !in 0..9007199254740000L || job.leaseUntil<0)fail("corrupt")
                count+=job.chunks.size
                for(chunk in job.chunks)if(!blobs.add(chunk.id) || !chunk.id.matches(Regex("[a-f0-9-]{36}")) || chunk.size !in 1..CHUNK_BYTES || !hex(chunk.sha256))fail("corrupt")
                if(received(job)>job.media.sizeBytes)fail("corrupt")
                if((job.grant?.length ?: 0)>8192 || job.grantId?.let {!OfflineAuthorization.uuid(it)}==true || (job.grant==null)!=(job.grantId==null) ||
                    (job.grant==null)!=(job.grantExpiresAt==null) || (job.grantExpiresAt ?: 0) !in 0..9007199254740000L)fail("corrupt")
            }
            if(count>100000 || doc.installationId?.let {!OfflineAuthorization.uuid(it)}==true || (doc.revokedGrants?.size ?: 0)>100000 ||
                doc.revokedGrants?.any {!OfflineAuthorization.uuid(it.key) || it.value !in 0..9007199254740000L}==true ||
                (doc.validating?.size ?: 0)>100000 || doc.validating?.any {!OfflineAuthorization.uuid(it.key) || it.value.job.length>64 ||
                    !it.value.owner.matches(Regex("[a-f0-9-]{36}")) || it.value.expiresAt !in 0..9007199254740000L}==true)fail("corrupt")
            // A stored context belongs to this session's account.
            if(!clearing && doc.context!=null && !account.bind(requireNotNull(doc.context).subject))fail("identity")
            // Playback grants are bound to the installation id; a different one drops them.
            if(configuredInstallation!=null && doc.installationId!=configuredInstallation) {doc.jobs.forEach {it.dropGrant()};doc.installationId=configuredInstallation}
            if(doc.installationId==null)doc.installationId=UUID.randomUUID().toString()
            lastObserved.accumulateAndGet(doc.lastTime,::maxOf);knownContext=doc.context
            val now=clock();if(!ignoreClock && (now<0 || now<doc.lastTime))fail("clock")
            if(now>=0)doc.lastTime=maxOf(now,doc.lastTime);lastObserved.accumulateAndGet(doc.lastTime,::maxOf)
            val result=action(doc,now)
            // Every write prunes expired tombstones.
            doc.revokedGrants=doc.revokedGrants?.filterValues {it>doc.lastTime}?.toMutableMap()?.takeIf {it.isNotEmpty()}
            // Fence entries of expired grants go with them.
            doc.validating=doc.validating?.filterValues {it.expiresAt>doc.lastTime}?.toMutableMap()?.takeIf {it.isNotEmpty()}
            val data=mapper.writeValueAsBytes(doc);if(data.size>16*1024*1024)fail("quota")
            if(storage.replace(name,"downloads",record.revision,data,payloads,doc.jobs.flatMap {job->job.chunks.map {it.id}}.toSet())) {
                unvalidated=doc.validating.orEmpty().filterValues {it.owner!=fenceOwner}.keys
                if(retired&&!clearing)fail("closed");return result
            }
        };fail("contention")
    }
    private fun hash(bytes: ByteArray)=MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") {"%02x".format(it)}
    private fun hex(value: String)=value.matches(Regex("[a-f0-9]{64}"))
    private fun fail(code: String): Nothing=throw OfflineDownloadException(code)
    companion object {
        private const val CHUNK_BYTES=4*1024*1024
        /** The most grant ids one status request carries (the server's limit for `checkOfflinePlaybackGrants`). */
        internal const val STATUS_BATCH_LIMIT=1000
        /** One daemon thread runs every reader's expiry timer. A timer holds its manager only
         * weakly: a manager the app dropped is collected, and its namespace freed, even with a
         * reader still open, and the timer stops. */
        private val expiryScheduler=Executors.newSingleThreadScheduledExecutor { action->Thread(action,"velvet-offline-expiry").apply {isDaemon=true} }
        /** Runs the app's invalidation callbacks for reader timers: at most four at a time, the rest
         * queued in order (never dropped), so callbacks that block cannot grow threads without bound. */
        private val callbackExecutor=java.util.concurrent.ThreadPoolExecutor(4,4,0L,TimeUnit.MILLISECONDS,java.util.concurrent.LinkedBlockingQueue()) {action->
            Thread(action,"velvet-offline-invalidated").apply {isDaemon=true}}
        private fun expiryTick(manager: java.lang.ref.WeakReference<OfflineDownloadManager>, key: String, delay: Long) {
            expiryScheduler.schedule({
                val next=manager.get()?.readerDelay(key)
                if(next!=null) expiryTick(manager,key,next)
            },delay,TimeUnit.MILLISECONDS)
        }
        /** Set on the thread running one of a manager's status or issue callbacks. */
        private val callbackOwner=ThreadLocal<OfflineDownloadManager?>()
        /** One download manager per storage namespace and scope in the process: a second
         * construction throws `alreadyOpen` until the first is retired (or collected). A storage
         * without [OfflineDocumentStorage.offlineNamespace] is its own namespace. */
        private class Owner(val namespace: String?, val storage: java.lang.ref.WeakReference<OfflineDocumentStorage>, val name: String, val manager: java.lang.ref.WeakReference<OfflineDownloadManager>)
        private val owners=mutableListOf<Owner>()
        private fun claim(storage: OfflineDocumentStorage, key: Pair<String?,String>, manager: OfflineDownloadManager): Boolean = synchronized(owners) {
            owners.removeAll {it.manager.get()==null}
            if(owners.any {it.name==key.second && (if(key.first!=null) it.namespace==key.first else it.namespace==null && it.storage.get()===storage)}) return false
            owners+=Owner(key.first,java.lang.ref.WeakReference(storage),key.second,java.lang.ref.WeakReference(manager));true
        }
        private fun release(key: Pair<String?,String>, manager: OfflineDownloadManager) = synchronized(owners) {owners.removeAll {it.manager.get()==null || it.manager.get()===manager}}
    }
}
