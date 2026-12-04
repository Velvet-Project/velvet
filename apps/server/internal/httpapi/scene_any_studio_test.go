package httpapi_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// anyStudioId keeps scenes of at least one of the studios; studioId requires each.
func TestSceneListAnyStudioIDMatchesAnyOfTheStudios(t *testing.T) {
	db, library, first := createHTTPCatalogFixture(t)
	second := createHTTPCatalogScene(t, db, library, "second")
	third := createHTTPCatalogScene(t, db, library, "third")
	ctx := context.Background()
	studio := func(name string) storage.CatalogEntity {
		entity, err := db.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID,
			Kind: storage.CatalogEntityStudio, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return entity
	}
	north, south := studio("North"), studio("South")
	for sceneID, studioID := range map[string]string{first.ID: north.ID, second.ID: south.ID} {
		if err := db.SetSceneCatalogEntities(ctx, sceneID, storage.CatalogEntityStudio, []string{studioID}); err != nil {
			t.Fatal(err)
		}
	}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identityResolverStub{principal: alicePrincipal},
		Scenes: db, Audit: db, Entities: db, Libraries: db}).Routes()
	path := "/api/v1/libraries/" + library.ID + "/scenes?limit=10"
	list := func(query string) []string {
		return sceneListIDs(performJSONRequest(t, routes, http.MethodGet, path+query, nil, http.StatusOK))
	}
	both := list("&anyStudioId=" + north.ID + "&anyStudioId=" + south.ID)
	if len(both) != 2 || !containsAll(both, first.ID, second.ID) || slices.Contains(both, third.ID) {
		t.Fatalf("any of the studios = %v", both)
	}
	if got := list("&studioId=" + north.ID + "&studioId=" + south.ID); len(got) != 0 {
		t.Fatalf("each of the studios = %v", got)
	}
	if got := list("&anyStudioId=" + north.ID); !slices.Equal(got, []string{first.ID}) {
		t.Fatalf("one studio = %v", got)
	}
	// Over the published bound answers 400, not 500.
	many := ""
	for range 51 {
		many += "&anyStudioId=" + north.ID
	}
	performJSONRequest(t, routes, http.MethodGet, path+many, nil, http.StatusBadRequest)
}
