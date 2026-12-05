import Foundation
import Testing
@testable import VelvetServerSDK

@Test func typeaheadRequestAsksForTheBestOfEachKindWithoutBlockedContent() throws {
    let library = try #require(UUID(uuidString: "00000000-0000-4000-8000-000000000001"))
    let blocked = try #require(UUID(uuidString: "00000000-0000-4000-8000-0000000000b1"))
    let builder = DefaultAPI.searchCatalogWithRequestBuilder(libraryId: library, limit: 24, q: "ana lopez",
        kind: [.scene], sort: .RELEVANCE, perKindLimit: 6, category: .straight, excludeTagId: [blocked])
    let query = try #require(URLComponents(string: builder.URLString)?.queryItems)
    #expect(query.contains(URLQueryItem(name: "sort", value: "relevance")))
    #expect(query.contains(URLQueryItem(name: "perKindLimit", value: "6")))
    #expect(query.contains(URLQueryItem(name: "category", value: "straight")))
    #expect(query.contains(URLQueryItem(name: "excludeTagId", value: blocked.uuidString)))
}
