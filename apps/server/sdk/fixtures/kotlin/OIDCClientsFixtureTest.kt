package app.velvet.sdk

import app.velvet.sdk.models.AuthenticationCapabilities
import com.fasterxml.jackson.databind.ObjectMapper
import com.fasterxml.jackson.module.kotlin.registerKotlinModule
import io.kotlintest.shouldBe
import io.kotlintest.specs.StringSpec

private const val BASE = """"methods":["oidc_bearer","device_token"],"roles":["user","admin"],"catalogReadScope":"catalog:read","catalogWriteScope":"catalog:write","catalogReadAuthorization":true,"commandAuthorization":true,"oidcConfigured":true,"deviceTokenConfigured":false,"oidcIssuer":"https://auth.example.com/application/o/velvet-web/""""

// An app discovers the issuer listed with its own client ID, else oidcIssuer.
private fun issuerFor(clientId: String, capabilities: AuthenticationCapabilities): String? =
    (capabilities.oidcClients?.firstOrNull { it.clientId == clientId }?.issuer ?: capabilities.oidcIssuer)?.toString()

class OIDCClientsFixtureTest : StringSpec({
    val mapper = ObjectMapper().registerKotlinModule()

    "each native client discovers the issuer listed with its client ID" {
        val decoded = mapper.readValue(
            "{" + BASE + ""","oidcClients":[{"clientId":"velvet-web","issuer":"https://auth.example.com/application/o/velvet-web/"},{"clientId":"velvet-quest","issuer":"https://auth.example.com/application/o/velvet-quest/"}]}""",
            AuthenticationCapabilities::class.java,
        )
        decoded.oidcClients?.map { it.clientId } shouldBe listOf("velvet-web", "velvet-quest")
        issuerFor("velvet-quest", decoded) shouldBe "https://auth.example.com/application/o/velvet-quest/"
        issuerFor("velvet-ios", decoded) shouldBe "https://auth.example.com/application/o/velvet-web/"
    }

    "an older server without oidcClients falls back to the primary issuer" {
        val decoded = mapper.readValue("{$BASE}", AuthenticationCapabilities::class.java)
        decoded.oidcClients shouldBe null
        issuerFor("velvet-quest", decoded) shouldBe "https://auth.example.com/application/o/velvet-web/"
    }
})
