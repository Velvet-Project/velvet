package app.velvet.sdk

import app.velvet.sdk.models.OfflineAuthorizationContext
import com.fasterxml.jackson.module.kotlin.jacksonObjectMapper
import com.fasterxml.jackson.module.kotlin.readValue
import java.math.BigInteger
import java.security.KeyFactory
import java.security.MessageDigest
import java.security.Signature
import java.security.spec.X509EncodedKeySpec
import java.util.Base64

data class OfflineMediaIdentity(val libraryId: String, val sceneId: String, val editionId: String, val presentationId: String, val renditionId: String, val sha256: String, val sizeBytes: Long)
data class OfflinePlaybackPermissions(val immersive: Boolean, val passthrough: Boolean, val mixedReality: Boolean)
/** The download authorization: authority to transfer and keep the exact bytes. */
data class OfflineGrant(val version: String, val iss: String, val sub: String, val environment: String,
    val libraryId: String, val sceneId: String, val editionId: String, val presentationId: String, val renditionId: String,
    val sha256: String, val sizeBytes: Long, val policyRevision: Long, val iat: Long, val exp: Long, val permissions: OfflinePlaybackPermissions) {
    val media get() = OfflineMediaIdentity(libraryId, sceneId, editionId, presentationId, renditionId, sha256, sizeBytes)
}
/** The offline playback grant: authority to play the downloaded bytes on one installation
 * until [exp], revocable by its id ([jti]) when the device is online. */
class OfflineProgressPermit internal constructor(val libraryId: String, val sceneId: String, val resume: Long, val history: Long,
    internal val subject: String, internal val installation: String, internal val environment: String, internal val issued: Long, internal val expires: Long)

data class OfflineProgressGenerations(val resume: Long?, val history: Long?)

data class OfflinePlaybackGrantClaims(val version: String, val jti: String, val iss: String, val sub: String, val installation: String, val environment: String,
    val libraryId: String, val sceneId: String, val editionId: String, val presentationId: String, val renditionId: String,
    val sha256: String, val sizeBytes: Long, val policyRevision: Long, val iat: Long, val exp: Long, val permissions: OfflinePlaybackPermissions,
    val progress: OfflineProgressGenerations? = null) {
    internal fun permit() = progress?.let { OfflineProgressPermit(libraryId,sceneId,it.resume!!,it.history!!,sub,installation,environment,iat,exp) }
    val media get() = OfflineMediaIdentity(libraryId, sceneId, editionId, presentationId, renditionId, sha256, sizeBytes)
}
class OfflineAuthorizationException(val code: String) : IllegalStateException("Offline authorization: $code")

/** Pin trusted through this account's authenticated server connection, independently
 * of the token. Verify at local playback admission and enforce expiry while playing.
 * An observed online denial or sign-out retires the trusted context immediately. */
object OfflineAuthorization {
    private val mapper = jacksonObjectMapper()
    internal const val DOWNLOAD_TYPE = "velvet-offline+jwt"
    internal const val PLAYBACK_GRANT_TYPE = "velvet-offline-grant+jwt"

    /** Verifies a download authorization (`typ` velvet-offline+jwt). */
    fun verify(token: String, trusted: OfflineAuthorizationContext, media: OfflineMediaIdentity, now: Long, lastObservedTime: Long = 0): OfflineGrant {
        val payload = verifiedPayload(token, DOWNLOAD_TYPE, trusted, now, lastObservedTime)
        val grant: OfflineGrant = try { mapper.readValue(payload) } catch (_: Exception) { fail("invalid") }
        if (grant.version != "v1") fail("invalid")
        checkIdentity(grant.iss, grant.sub, grant.environment, grant.media, media, trusted)
        checkTimes(grant.policyRevision, grant.iat, grant.exp, trusted, now)
        return grant
    }

    /** Verifies an offline playback grant (`typ` velvet-offline-grant+jwt) for this exact
     * media on this installation. A download authorization is never accepted here. */
    fun verifyPlaybackGrant(token: String, trusted: OfflineAuthorizationContext, media: OfflineMediaIdentity, installationId: String, now: Long, lastObservedTime: Long = 0): OfflinePlaybackGrantClaims {
        val payload = verifiedPayload(token, PLAYBACK_GRANT_TYPE, trusted, now, lastObservedTime)
        val grant: OfflinePlaybackGrantClaims = try { mapper.readValue(payload) } catch (_: Exception) { fail("invalid") }
        if (grant.version != "v1" || !uuid(grant.jti) || !uuid(grant.installation)) fail("invalid")
        checkIdentity(grant.iss, grant.sub, grant.environment, grant.media, media, trusted)
        if (!uuid(installationId) || grant.installation != installationId) fail("identity")
        checkTimes(grant.policyRevision, grant.iat, grant.exp, trusted, now)
        grant.progress?.let {
            val fields = mapper.readTree(payload)["progress"]
            for (key in listOf("resume","history")) {
                val number = fields.path(key)
                if (!number.isIntegralNumber || !number.canConvertToLong() || number.longValue() !in 0..AccountSyncClearGenerations.MAXIMUM) fail("invalid")
            }
        }
        return grant
    }

    /** Checks the clock, the pinned context, the protected header and the ES256 signature;
     * returns the payload bytes. Claims are checked by the caller. */
    fun verifyProgress(token: String, trusted: OfflineAuthorizationContext, media: OfflineMediaIdentity, installationId: String,
        now: Long, lastObservedTime: Long = 0) = verifyPlaybackGrant(token,trusted,media,installationId,now,lastObservedTime).permit()

    private fun verifiedPayload(token: String, type: String, trusted: OfflineAuthorizationContext, now: Long, lastObservedTime: Long): ByteArray {
        if (now < 0 || lastObservedTime < 0 || now < lastObservedTime) fail("clock")
        if (token.toByteArray().size > 8192 || trusted.version.value != "v1" || trusted.environment.value !in listOf("production", "demo") ||
            !hex(trusted.serverId) || !hex(trusted.subject) || trusted.maximumLifetimeSeconds !in 1..2592000) fail("invalid")
        val parts = token.split('.')
        if (parts.size != 3) fail("invalid")
        val header: Map<String, Any?>
        val payload: ByteArray
        try { header = mapper.readValue(decode(parts[0])); payload = decode(parts[1]) }
        catch (_: Exception) { fail("invalid") }
        if (header["alg"] != "ES256" || header["typ"] != type || header["kid"] != trusted.serverId || header.containsKey("crit") || header.containsKey("b64")) fail("invalid")
        val publicDER = decode(trusted.publicKey)
        if (MessageDigest.getInstance("SHA-256").digest(publicDER).joinToString("") { "%02x".format(it) } != trusted.serverId) fail("identity")
        // P-256 SubjectPublicKeyInfo has this exact algorithm/curve prefix. Reject
        // other EC curves before handing the key to the platform provider.
        val p256 = byteArrayOf(0x30,0x59,0x30,0x13,0x06,0x07,0x2a,0x86.toByte(),0x48,0xce.toByte(),0x3d,0x02,0x01,0x06,0x08,0x2a,0x86.toByte(),0x48,0xce.toByte(),0x3d,0x03,0x01,0x07,0x03,0x42,0x00,0x04)
        if (publicDER.size != 91 || !publicDER.copyOf(p256.size).contentEquals(p256)) fail("signature")
        try {
            val key = KeyFactory.getInstance("EC").generatePublic(X509EncodedKeySpec(publicDER))
            val signature = decode(parts[2])
            if (signature.size != 64) fail("signature")
            val r = BigInteger(1, signature.copyOfRange(0,32)).toByteArray()
            val s = BigInteger(1, signature.copyOfRange(32,64)).toByteArray()
            val der = byteArrayOf(0x30,(r.size+s.size+4).toByte(),0x02,r.size.toByte()) + r + byteArrayOf(0x02,s.size.toByte()) + s
            val verifier = Signature.getInstance("SHA256withECDSA")
            verifier.initVerify(key); verifier.update((parts[0]+"."+parts[1]).toByteArray(Charsets.US_ASCII))
            if (!verifier.verify(der)) fail("signature")
        } catch (_: Exception) { fail("signature") }
        return payload
    }
    private fun checkIdentity(iss: String, sub: String, environment: String, media: OfflineMediaIdentity, expected: OfflineMediaIdentity, trusted: OfflineAuthorizationContext) {
        if (iss != trusted.serverId || sub != trusted.subject || environment != trusted.environment.value || media != expected ||
            listOf(media.libraryId, media.sceneId, media.editionId, media.presentationId, media.renditionId).any { it.isEmpty() || it.toByteArray().size > 64 } || !hex(media.sha256) || media.sizeBytes <= 0) fail("identity")
    }
    private fun checkTimes(policyRevision: Long, iat: Long, exp: Long, trusted: OfflineAuthorizationContext, now: Long) {
        if (policyRevision < 0 || iat < 0 || exp <= iat || exp-iat > trusted.maximumLifetimeSeconds) fail("invalid")
        if (iat > now) fail("clock")
        if (exp <= now) fail("expired")
    }
    internal fun uuid(value: String) = value.matches(Regex("[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}"))
    private fun hex(value: String) = value.matches(Regex("[0-9a-f]{64}"))
    private fun decode(value: String): ByteArray {
        if (!value.matches(Regex("[A-Za-z0-9_-]+"))) fail("invalid")
        return try { Base64.getUrlDecoder().decode(value) } catch (_: Exception) { fail("invalid") }
    }
    private fun fail(code: String): Nothing = throw OfflineAuthorizationException(code)
}
