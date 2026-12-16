import Foundation
#if canImport(CryptoKit)
import CryptoKit
#endif

public struct OfflineMediaIdentity: Codable, Sendable, Equatable {
    public var libraryId: String
    public var sceneId: String
    public var editionId: String
    public var presentationId: String
    public var renditionId: String
    public var sha256: String
    public var sizeBytes: Int64
    public init(libraryId: String, sceneId: String, editionId: String, presentationId: String, renditionId: String, sha256: String, sizeBytes: Int64) {
        self.libraryId = libraryId; self.sceneId = sceneId; self.editionId = editionId; self.presentationId = presentationId
        self.renditionId = renditionId; self.sha256 = sha256; self.sizeBytes = sizeBytes
    }
}
public struct OfflinePlaybackPermissions: Codable, Sendable {
    public let immersive: Bool
    public let passthrough: Bool
    public let mixedReality: Bool
}
/// The download authorization: authority to transfer and keep the exact bytes.
public struct OfflineGrant: Codable, Sendable {
    public let version: String
    public let iss: String
    public let sub: String
    public let environment: String
    public let libraryId: String
    public let sceneId: String
    public let editionId: String
    public let presentationId: String
    public let renditionId: String
    public let sha256: String
    public let sizeBytes: Int64
    public let policyRevision: Int64
    public let iat: Int64
    public let exp: Int64
    public let permissions: OfflinePlaybackPermissions
    public var media: OfflineMediaIdentity {
        OfflineMediaIdentity(libraryId: libraryId, sceneId: sceneId, editionId: editionId, presentationId: presentationId, renditionId: renditionId, sha256: sha256, sizeBytes: sizeBytes)
    }
}
/// Only signature verification creates this capability. It is not a policy,
/// a network credential or a general-purpose account cache permission.
public struct OfflineProgressPermit: Sendable {
    public let libraryId: String
    public let sceneId: String
    public let resume: Int64
    public let history: Int64
    let subject: String
    let installation: String
    let environment: String
    let issued: Int64
    let expires: Int64
}

/// The offline playback grant: authority to play the downloaded bytes on one
/// installation until `exp`, revocable by its id (`jti`) when the device is online.
public struct OfflinePlaybackGrantClaims: Codable, Sendable {
    struct Progress: Codable, Sendable {
        let resume: Int64
        let history: Int64
    }
    let progress: Progress?
    var permit: OfflineProgressPermit? {
        guard let progress else { return nil }
        return OfflineProgressPermit(libraryId: libraryId, sceneId: sceneId, resume: progress.resume,
            history: progress.history, subject: sub, installation: installation, environment: environment, issued: iat, expires: exp)
    }
    public let version: String
    public let jti: String
    public let iss: String
    public let sub: String
    public let installation: String
    public let environment: String
    public let libraryId: String
    public let sceneId: String
    public let editionId: String
    public let presentationId: String
    public let renditionId: String
    public let sha256: String
    public let sizeBytes: Int64
    public let policyRevision: Int64
    public let iat: Int64
    public let exp: Int64
    public let permissions: OfflinePlaybackPermissions
    public var media: OfflineMediaIdentity {
        OfflineMediaIdentity(libraryId: libraryId, sceneId: sceneId, editionId: editionId, presentationId: presentationId, renditionId: renditionId, sha256: sha256, sizeBytes: sizeBytes)
    }
}
public enum OfflineAuthorizationError: Error, Sendable { case invalid, expired, identity, signature, clock, unsupported }

/// Pin `trusted` using this account's authenticated server connection, independently
/// of the token. Verify at each local playback admission and enforce expiry while
/// playing. Observed online denial or sign-out retires the pinned context immediately.
public enum OfflineAuthorization {
    static let downloadType = "velvet-offline+jwt"
    static let playbackGrantType = "velvet-offline-grant+jwt"

    /// Verifies a download authorization (`typ` velvet-offline+jwt).
    public static func verify(token: String, trusted: OfflineAuthorizationContext, media: OfflineMediaIdentity, now: Int64, lastObservedTime: Int64 = 0) throws -> OfflineGrant {
        let grant = try JSONDecoderPayload.decode(OfflineGrant.self, from: verifiedPayload(token: token, type: downloadType, trusted: trusted, now: now, lastObservedTime: lastObservedTime))
        guard grant.version == "v1" else { throw OfflineAuthorizationError.invalid }
        try check(iss: grant.iss, sub: grant.sub, environment: grant.environment, media: grant.media, expected: media, trusted: trusted)
        try check(policyRevision: grant.policyRevision, iat: grant.iat, exp: grant.exp, trusted: trusted, now: now)
        return grant
    }

    /// Verifies an offline playback grant (`typ` velvet-offline-grant+jwt) for this exact
    /// media on this installation. A download authorization is never accepted here.
    public static func verifyPlaybackGrant(token: String, trusted: OfflineAuthorizationContext, media: OfflineMediaIdentity, installationId: String,
        now: Int64, lastObservedTime: Int64 = 0) throws -> OfflinePlaybackGrantClaims {
        let grant = try JSONDecoderPayload.decode(OfflinePlaybackGrantClaims.self, from: verifiedPayload(token: token, type: playbackGrantType, trusted: trusted, now: now, lastObservedTime: lastObservedTime))
        guard grant.version == "v1", uuid(grant.jti), uuid(grant.installation) else { throw OfflineAuthorizationError.invalid }
        try check(iss: grant.iss, sub: grant.sub, environment: grant.environment, media: grant.media, expected: media, trusted: trusted)
        guard uuid(installationId), grant.installation == installationId else { throw OfflineAuthorizationError.identity }
        try check(policyRevision: grant.policyRevision, iat: grant.iat, exp: grant.exp, trusted: trusted, now: now)
        if let progress = grant.progress {
            let valid = 0...AccountSyncClearGenerations.maximum
            guard valid.contains(progress.resume), valid.contains(progress.history) else { throw OfflineAuthorizationError.invalid }
        }
        return grant
    }

    /// For platform-managed packages, after local playback admission.
    public static func verifyProgress(token: String, trusted: OfflineAuthorizationContext, media: OfflineMediaIdentity,
        installationId: String, now: Int64, lastObservedTime: Int64 = 0) throws -> OfflineProgressPermit? {
        try verifyPlaybackGrant(token: token, trusted: trusted, media: media, installationId: installationId,
                                now: now, lastObservedTime: lastObservedTime).permit
    }

    /// Checks the clock, the pinned context, the protected header and the ES256 signature;
    /// returns the payload bytes. Claims are checked by the caller.
    private static func verifiedPayload(token: String, type: String, trusted: OfflineAuthorizationContext, now: Int64, lastObservedTime: Int64) throws -> Data {
        guard now >= 0, lastObservedTime >= 0, now >= lastObservedTime else { throw OfflineAuthorizationError.clock }
        guard token.utf8.count <= 8192, trusted.version.rawValue == "v1", ["production", "demo"].contains(trusted.environment.rawValue),
              hexDigest(trusted.serverId), hexDigest(trusted.subject), (1...2592000).contains(trusted.maximumLifetimeSeconds) else { throw OfflineAuthorizationError.invalid }
        let parts = token.split(separator: ".", omittingEmptySubsequences: false).map(String.init)
        guard parts.count == 3 else { throw OfflineAuthorizationError.invalid }
        struct Header: Decodable { let alg: String; let typ: String; let kid: String; let crit: [String]?; let b64: Bool? }
        let header: Header, payload: Data
        do {
            header = try JSONDecoder().decode(Header.self, from: decode(parts[0]))
            payload = try decode(parts[1])
        } catch { throw OfflineAuthorizationError.invalid }
        guard header.alg == "ES256", header.typ == type, header.kid == trusted.serverId, header.crit == nil, header.b64 == nil else { throw OfflineAuthorizationError.invalid }
        #if canImport(CryptoKit)
        let publicDER = try decode(trusted.publicKey)
        guard SHA256.hash(data: publicDER).map({ String(format: "%02x", $0) }).joined() == trusted.serverId else { throw OfflineAuthorizationError.identity }
        do {
            let key = try P256.Signing.PublicKey(derRepresentation: publicDER)
            let signature = try P256.Signing.ECDSASignature(rawRepresentation: decode(parts[2]))
            guard key.isValidSignature(signature, for: Data((parts[0] + "." + parts[1]).utf8)) else { throw OfflineAuthorizationError.signature }
        } catch { throw OfflineAuthorizationError.signature }
        #else
        throw OfflineAuthorizationError.unsupported
        #endif
        return payload
    }
    private static func check(iss: String, sub: String, environment: String, media: OfflineMediaIdentity, expected: OfflineMediaIdentity, trusted: OfflineAuthorizationContext) throws {
        guard iss == trusted.serverId, sub == trusted.subject, environment == trusted.environment.rawValue, media == expected,
              [media.libraryId, media.sceneId, media.editionId, media.presentationId, media.renditionId].allSatisfy({ !$0.isEmpty && $0.utf8.count <= 64 }),
              hexDigest(media.sha256), media.sizeBytes > 0 else { throw OfflineAuthorizationError.identity }
    }
    private static func check(policyRevision: Int64, iat: Int64, exp: Int64, trusted: OfflineAuthorizationContext, now: Int64) throws {
        guard policyRevision >= 0, iat >= 0, exp > iat, exp - iat <= trusted.maximumLifetimeSeconds else { throw OfflineAuthorizationError.invalid }
        guard iat <= now else { throw OfflineAuthorizationError.clock }
        guard exp > now else { throw OfflineAuthorizationError.expired }
    }
    private enum JSONDecoderPayload {
        static func decode<T: Decodable>(_ type: T.Type, from data: Data) throws -> T {
            do { return try JSONDecoder().decode(type, from: data) } catch { throw OfflineAuthorizationError.invalid }
        }
    }
    static func uuid(_ value: String) -> Bool {
        value.range(of: "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", options: .regularExpression) != nil
    }
    private static func hexDigest(_ value: String) -> Bool { value.utf8.count == 64 && value.utf8.allSatisfy { (48...57).contains($0) || (97...102).contains($0) } }
    private static func decode(_ value: String) throws -> Data {
        guard !value.isEmpty, value.utf8.allSatisfy({ (65...90).contains($0) || (97...122).contains($0) || (48...57).contains($0) || $0 == 45 || $0 == 95 }) else { throw OfflineAuthorizationError.invalid }
        let base64 = value.replacingOccurrences(of: "-", with: "+").replacingOccurrences(of: "_", with: "/")
        guard let data = Data(base64Encoded: base64 + String(repeating: "=", count: (4 - base64.count % 4) % 4)) else { throw OfflineAuthorizationError.invalid }
        return data
    }
}
