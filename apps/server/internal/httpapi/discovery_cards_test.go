package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/catalogread"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// searchItem finds one result of a search answer by ID.
func searchItem(t *testing.T, page map[string]any, id string) map[string]any {
	t.Helper()
	for _, item := range page["items"].([]any) {
		if result := item.(map[string]any); result["id"] == id {
			return result
		}
	}
	t.Fatalf("search did not answer %s: %#v", id, page)
	return nil
}

func TestCatalogSearchCardsMatchTheListsAndFollowImagePolicy(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	ctx := context.Background()
	create := func(kind storage.CatalogEntityKind, name string) storage.CatalogEntity {
		entity, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID, Kind: kind, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return entity
	}
	performer, studio, tag := create(storage.CatalogEntityPerformer, "Card Performer"),
		create(storage.CatalogEntityStudio, "Card Studio"), create(storage.CatalogEntityTag, "Card Tag")
	for kind, id := range map[storage.CatalogEntityKind]string{storage.CatalogEntityPerformer: performer.ID,
		storage.CatalogEntityStudio: studio.ID, storage.CatalogEntityTag: tag.ID} {
		if err := database.SetSceneCatalogEntities(ctx, scene.ID, kind, []string{id}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := database.SetMetadataOverride(ctx, storage.SetMetadataOverrideParams{EntityID: performer.ID,
		Field: "gender", Actor: "test", ValueJSON: json.RawMessage(`"female"`)}); err != nil {
		t.Fatal(err)
	}
	releaseDate := "2024-05-06"
	film := "film"
	if _, err := database.UpdateScene(ctx, scene.ID, storage.UpdateSceneParams{Title: "Card Scene", Actor: "test", ContentTypeOverride: &film,
		SceneMetadataPatch: storage.SceneMetadataPatch{ReleaseDate: &releaseDate}}); err != nil {
		t.Fatal(err)
	}
	graph, err := database.GetCanonicalSceneGraph(ctx, scene.ID)
	if err != nil {
		t.Fatal(err)
	}
	rendition := graph.Editions[0].Presentations[0].Renditions[0].Rendition
	asset, job, _, err := database.RequestSeekAsset(ctx, library.ID, rendition.BlobID, "search-card-preview",
		storage.SeekAssetParameters{Kind: storage.SeekAssetPreview, RenditionID: rendition.ID, Width: 320, Height: 180,
			DurationMS: 2000})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (instantGeneratedAssetRunner{database: database}).Run(ctx, asset.ID, job.ID); err != nil {
		t.Fatal(err)
	}

	user := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Discovery: database, ClientPolicies: database, Scenes: database, Entities: database,
		Catalog: catalogread.New(database),
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "catalog-user", Roles: []string{"user"},
		}},
	})
	routes := user.Routes()
	searchURL := "/api/v1/libraries/" + library.ID + "/search?q=Card&limit=50"
	page := performJSONRequest(t, routes, http.MethodGet, searchURL, nil, http.StatusOK)
	listedScene := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/scenes?ids="+scene.ID, nil, http.StatusOK)["items"].([]any)[0].(map[string]any)
	sceneCard := searchItem(t, page, scene.ID)
	if sceneCard["contentType"] != "film" || sceneCard["previewUrl"] == nil || sceneCard["previewUrl"] != listedScene["previewUrl"] ||
		sceneCard["artworkUrl"] != nonEmpty(listedScene["artworkUrl"]) || sceneCard["studioName"] != "Card Studio" ||
		sceneCard["releaseDate"] != releaseDate || sceneCard["gender"] != nil || sceneCard["sceneCount"] != nil {
		t.Fatalf("scene card %#v, scene list %#v", sceneCard, listedScene)
	}
	listedEntities := map[string]map[string]any{}
	for _, kind := range []string{"performer", "studio", "tag"} {
		listed := performJSONRequest(t, routes, http.MethodGet,
			"/api/v1/libraries/"+library.ID+"/entities?kind="+kind+"&limit=50", nil, http.StatusOK)
		for _, item := range listed["items"].([]any) {
			entity := item.(map[string]any)
			listedEntities[entity["id"].(string)] = entity
		}
	}
	performerCard := searchItem(t, page, performer.ID)
	if performerCard["gender"] != "female" || performerCard["sceneCount"] != listedEntities[performer.ID]["sceneCount"] ||
		performerCard["sceneCount"] != float64(1) || performerCard["artworkUrl"] != nonEmpty(listedEntities[performer.ID]["artworkUrl"]) {
		t.Fatalf("performer card %#v, entity list %#v", performerCard, listedEntities[performer.ID])
	}
	for _, id := range []string{studio.ID, tag.ID} {
		card := searchItem(t, page, id)
		if card["artworkUrl"] != nonEmpty(listedEntities[id]["artworkUrl"]) || card["gender"] != nil ||
			card["sceneCount"] != nil || card["previewUrl"] != nil {
			t.Fatalf("%s card %#v, entity list %#v", card["kind"], card, listedEntities[id])
		}
	}

	// A policy that forbids images keeps every card field but the imagery.
	admin := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Discovery: database, ClientPolicies: database, Audit: database,
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "policy-admin", Roles: []string{"admin"},
		}},
	})
	performJSONRequest(t, admin.Routes(), http.MethodPut, "/api/v1/client-policy/scopes/library/"+library.ID,
		map[string]any{"expectedRevision": 0, "policy": map[string]any{"imagesAllowed": false}}, http.StatusOK)
	denied := performJSONRequest(t, routes, http.MethodGet, searchURL, nil, http.StatusOK)
	for _, item := range denied["items"].([]any) {
		if card := item.(map[string]any); card["artworkUrl"] != nil || card["previewUrl"] != nil {
			t.Fatalf("a card kept imagery the policy forbids: %#v", card)
		}
	}
	if card := searchItem(t, denied, scene.ID); card["studioName"] != "Card Studio" || card["releaseDate"] != releaseDate {
		t.Fatalf("scene card lost its text under the image policy: %#v", card)
	}
	if card := searchItem(t, denied, performer.ID); card["gender"] != "female" || card["sceneCount"] != float64(1) {
		t.Fatalf("performer card lost its text under the image policy: %#v", card)
	}
}

// nonEmpty is a list URL as a card answers it: absent when empty.
func nonEmpty(value any) any {
	if value == "" {
		return nil
	}
	return value
}
