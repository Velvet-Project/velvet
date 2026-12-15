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
        val request = DefaultApi().searchCatalogRequestConfig(
            libraryId = UUID.fromString("00000000-0000-4000-8000-000000000001"),
            cursor = null,
            resultMode = null,
            limit = 24,
            q = "ana lopez",
            targetId = null,
            qMode = null,
            description = null,
            parentId = null,
            includeDescendants = null,
            kind = setOf(DiscoveryKind.scene),
            sort = DefaultApi.SortSearchCatalog.RELEVANCE,
            direction = null,
            perKindLimit = 6,
            category = ContentCategory.straight,
            excludeSceneId = null,
            excludePerformerId = null,
            excludeStudioId = null,
            excludeTagId = listOf(blocked),
            velvetAPIVersion = null,
        )
        request.query["resultMode"] shouldBe null
        request.query["q"] shouldBe listOf("ana lopez")
        request.query["sort"] shouldBe listOf("relevance")
        request.query["perKindLimit"] shouldBe listOf("6")
        request.query["category"] shouldBe listOf("straight")
        request.query["excludeTagId"] shouldBe listOf(blocked.toString())
    }
})
