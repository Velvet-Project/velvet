package app.velvet.sdk

import app.velvet.sdk.apis.DefaultApi
import app.velvet.sdk.models.ContentCategory
import app.velvet.sdk.models.DiscoveryKind
import io.kotlintest.shouldBe
import io.kotlintest.specs.StringSpec
import java.util.UUID

class CatalogSearchFixtureTest : StringSpec({
    "a typeahead request asks for the best of each kind without blocked content" {
        val blocked = UUID.fromString("00000000-0000-4000-8000-0000000000b1")
        val request = DefaultApi().searchCatalogRequestConfig(UUID.fromString("00000000-0000-4000-8000-000000000001"),
            null, 24, "ana lopez", null, null, null, null, null, setOf(DiscoveryKind.scene),
            DefaultApi.SortSearchCatalog.RELEVANCE, null, 6, ContentCategory.straight, null, null, null,
            listOf(blocked), null)
        request.query["sort"] shouldBe listOf("relevance")
        request.query["perKindLimit"] shouldBe listOf("6")
        request.query["category"] shouldBe listOf("straight")
        request.query["excludeTagId"] shouldBe listOf(blocked.toString())
    }
})
