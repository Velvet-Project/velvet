package httpapi_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

func TestSceneRatingsForwardTypedOperations(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	provider := &userDataForwarder{}
	routes := accountCollectionsHandler(t, database, provider, alicePrincipal, true)
	alice := extensions.ActorSubject(true, "https://issuer.example", "alice")
	path := "/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID + "/rating"
	before := time.Now().UTC()
	at := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	unrated := performJSONRequest(t, routes, http.MethodGet, path, nil, http.StatusOK)
	if provider.request.Operation != userdata.OpGetRating || provider.request.LibraryID != library.ID ||
		provider.request.SceneID != scene.ID || provider.subject != alice {
		t.Fatalf("get_rating was forwarded wrongly: %#v", provider)
	}
	if unrated["rating"] != nil || unrated["updatedAt"] != nil || len(unrated) != 2 {
		t.Fatalf("an unrated scene answers nulls: %#v", unrated)
	}

	stored := userdata.SceneRating{LibraryID: library.ID, SceneID: scene.ID, Value: 4.5, UpdatedAt: at}
	provider.result = userdata.Result{RatingItem: &stored}
	saved := performJSONRequest(t, routes, http.MethodPut, withGeneration(path), map[string]any{"rating": 4.5},
		http.StatusOK)
	sent := provider.request
	if sent.Operation != userdata.OpPutRating || sent.Rating == nil || *sent.Rating != 4.5 ||
		sent.ClearGeneration == nil || sent.At.Before(before) || sent.SceneID != scene.ID {
		t.Fatalf("put_rating was forwarded wrongly: %#v", sent)
	}
	if saved["rating"] != 4.5 || saved["updatedAt"] != at.Format(time.RFC3339) {
		t.Fatalf("the stored rating was not answered: %#v", saved)
	}
	if read := performJSONRequest(t, routes, http.MethodGet, path, nil, http.StatusOK); read["rating"] != 4.5 {
		t.Fatalf("the rating was not read back: %#v", read)
	}

	performJSONRequest(t, routes, http.MethodDelete, withGeneration(path), nil, http.StatusNoContent)
	if provider.request.Operation != userdata.OpDeleteRating || provider.request.ClearGeneration == nil {
		t.Fatalf("delete_rating was forwarded wrongly: %#v", provider.request)
	}
}

func TestSceneRatingsListOnlyScenesStillInTheLibrary(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	provider := &userDataForwarder{}
	routes := accountCollectionsHandler(t, database, provider, alicePrincipal, true)
	at := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	gone := "11111111-1111-4111-8111-999999999999"
	provider.result = userdata.Result{HasMore: true, Ratings: []userdata.SceneRating{
		{LibraryID: library.ID, SceneID: scene.ID, Value: 3, UpdatedAt: at},
		{LibraryID: library.ID, SceneID: gone, Value: 5, UpdatedAt: at.Add(-time.Hour)},
	}}
	page := performJSONRequest(t, routes, http.MethodGet, "/api/v1/libraries/"+library.ID+"/ratings?limit=2", nil,
		http.StatusOK)
	sent := provider.request
	if sent.Operation != userdata.OpListRatings || sent.Limit != 2 || len(sent.LibraryIDs) != 1 ||
		sent.LibraryIDs[0] != library.ID {
		t.Fatalf("list_ratings was forwarded wrongly: %#v", sent)
	}
	items, _ := page["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["sceneId"] != scene.ID || items[0].(map[string]any)["rating"] != 3.0 {
		t.Fatalf("only scenes still in this library are listed: %#v", page)
	}
	cursor, _ := page["nextCursor"].(string)
	if cursor == "" {
		t.Fatalf("a full page names the next cursor: %#v", page)
	}
	performJSONRequest(t, routes, http.MethodGet, "/api/v1/libraries/"+library.ID+"/ratings?cursor="+cursor, nil,
		http.StatusOK)
	if after := provider.request.After; after == nil || after.SceneID != gone || !after.Time.Equal(at.Add(-time.Hour)) {
		t.Fatalf("the cursor follows the plugin's last row: %#v", provider.request.After)
	}
}

func TestSceneRatingsRefuseBadInputBeforeThePlugin(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	provider := &userDataForwarder{}
	routes := accountCollectionsHandler(t, database, provider, alicePrincipal, true)
	path := "/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID + "/rating"
	for _, body := range []map[string]any{{"rating": 0}, {"rating": 4.3}, {"rating": 5.5}, {"rating": "4"}, {},
		{"rating": 4, "extra": true}} {
		answer := performJSONRequest(t, routes, http.MethodPut, withGeneration(path), body, http.StatusBadRequest)
		if apiErrorCode(answer) != "invalid_request" || provider.request.Operation != "" {
			t.Fatalf("%v must be refused before the plugin: %#v", body, answer)
		}
	}
	performJSONRequest(t, routes, http.MethodPut, path, map[string]any{"rating": 4}, http.StatusPreconditionRequired)
	missing := "/api/v1/libraries/" + library.ID + "/scenes/22222222-2222-4222-8222-999999999999/rating"
	if body := performJSONRequest(t, routes, http.MethodGet, missing, nil, http.StatusNotFound); apiErrorCode(body) != "scene_not_found" {
		t.Fatalf("a missing scene: %#v", body)
	}
	if body := performJSONRequest(t, routes, http.MethodPut, withGeneration(missing), map[string]any{"rating": 4},
		http.StatusNotFound); apiErrorCode(body) != "scene_not_found" {
		t.Fatalf("a missing scene: %#v", body)
	}
	performJSONRequest(t, routes, http.MethodGet, "/api/v1/libraries/33333333-3333-4333-8333-999999999999/ratings", nil,
		http.StatusNotFound)
	if provider.request.Operation != "" {
		t.Fatalf("nothing reached the plugin: %#v", provider.request)
	}
}

func TestSceneRatingsNeedAnUpgradedPlugin(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	outdated := accountCollectionsHandler(t, database, &userDataForwarder{err: userdata.ErrUpgradeRequired},
		alicePrincipal, true)
	for _, path := range []string{"/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID + "/rating",
		"/api/v1/libraries/" + library.ID + "/ratings"} {
		body := performJSONRequest(t, outdated, http.MethodGet, path, nil, http.StatusServiceUnavailable)
		if apiErrorCode(body) != "user_data_upgrade_required" {
			t.Fatalf("%s under an older plugin: %#v", path, body)
		}
	}
	full := accountCollectionsHandler(t, database, &userDataForwarder{err: &userdata.ErrLimitReached{
		Category: userdata.CategoryRatings, Limit: userdata.MaximumRatings, ClearGenerations: forwarderGenerations()}},
		alicePrincipal, true)
	body := performJSONRequest(t, full, http.MethodPut,
		withGeneration("/api/v1/libraries/"+library.ID+"/scenes/"+scene.ID+"/rating"), map[string]any{"rating": 4},
		http.StatusConflict)
	if apiErrorCode(body) != "rating_limit_reached" {
		t.Fatalf("a full account answers rating_limit_reached: %#v", body)
	}
}

func TestSceneRatingReadsInAnUnlistedLibraryReadAsMissing(t *testing.T) {
	fixture := newAccountScopeFixture(t)
	routes, recorder := fixture.recordedRoutes(t)
	for _, path := range []string{
		"/api/v1/libraries/" + fixture.hidden.ID + "/scenes/" + fixture.sceneOut.ID + "/rating",
		"/api/v1/libraries/" + fixture.hidden.ID + "/ratings",
	} {
		body := performJSONRequest(t, routes, http.MethodGet, path, nil, http.StatusNotFound)
		if apiErrorCode(body) != "library_not_found" {
			t.Fatalf("%s: %#v", path, body)
		}
	}
	if len(recorder.requests) != 0 {
		t.Fatalf("nothing reached the plugin: %v", recorder.operations())
	}
}
