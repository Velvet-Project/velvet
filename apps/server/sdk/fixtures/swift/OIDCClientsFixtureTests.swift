import Foundation
import Testing
@testable import VelvetServerSDK

private let base = #""methods":["oidc_bearer","device_token"],"roles":["user","admin"],"catalogReadScope":"catalog:read","catalogWriteScope":"catalog:write","catalogReadAuthorization":true,"commandAuthorization":true,"oidcConfigured":true,"deviceTokenConfigured":false,"oidcIssuer":"https://auth.example.com/application/o/velvet-web/""#

// An app discovers the issuer listed with its own client ID, else oidcIssuer.
private func issuer(for clientID: String, in capabilities: AuthenticationCapabilities) -> String? {
    capabilities.oidcClients?.first { $0.clientId == clientID }?.issuer ?? capabilities.oidcIssuer
}

@Test func eachNativeClientDiscoversTheIssuerListedWithItsClientID() throws {
    let wire = Data(("{" + base + #","oidcClients":[{"clientId":"velvet-web","issuer":"https://auth.example.com/application/o/velvet-web/"},{"clientId":"velvet-quest","issuer":"https://auth.example.com/application/o/velvet-quest/"}]}"#).utf8)
    let decoded = try JSONDecoder().decode(AuthenticationCapabilities.self, from: wire)
    #expect(decoded.oidcClients?.map(\.clientId) == ["velvet-web", "velvet-quest"])
    #expect(issuer(for: "velvet-quest", in: decoded) == "https://auth.example.com/application/o/velvet-quest/")
    #expect(issuer(for: "velvet-ios", in: decoded) == "https://auth.example.com/application/o/velvet-web/")
}

@Test func anOlderServerWithoutOIDCClientsFallsBackToThePrimaryIssuer() throws {
    let decoded = try JSONDecoder().decode(AuthenticationCapabilities.self, from: Data(("{" + base + "}").utf8))
    #expect(decoded.oidcClients == nil)
    #expect(issuer(for: "velvet-quest", in: decoded) == "https://auth.example.com/application/o/velvet-web/")
}
