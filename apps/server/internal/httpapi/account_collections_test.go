package httpapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/catalogread"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

func accountCollectionsHandler(t *testing.T, database *storage.Database, provider httpapi.HomeRailsStore,
	principal httpapi.Principal, oidc bool) http.Handler {
	t.Helper()
	dependencies := httpapi.Dependencies{
		Scenes:       database,
		Catalog:      catalogread.New(database),
		Libraries:    database,
		AccountScope: database,
		Identity:     identityResolverStub{principal: principal},
		Authentication: httpapi.AuthenticationCapabilities{OIDCConfigured: oidc,
			OIDCIssuer: "https://default.example"},
	}
	if provider != nil {
		dependencies.HomeRails = provider
	}
	return httpapi.NewTestHandler(t, dependencies).Routes()
}

var alicePrincipal = httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Issuer: "https://issuer.example",
	Subject: "alice", Roles: []string{"user"}}

func TestAccountCollectionsForwardTypedOperations(t *testing.T) {
	database, _, scene := createHTTPCatalogFixture(t)
	provider := &userDataForwarder{}
	routes := accountCollectionsHandler(t, database, provider, alicePrincipal, true)
	alice := extensions.ActorSubject(true, "https://issuer.example", "alice")
	before := time.Now().UTC()
	// A favorite must name an entity in the caller's Account Scope.
	performer, err := database.CreateCatalogEntity(context.Background(), storage.CreateCatalogEntityParams{
		LibraryID: scene.LibraryID, Kind: storage.CatalogEntityPerformer, Name: "Ada"})
	if err != nil {
		t.Fatal(err)
	}

	for _, testCase := range []struct {
		method, path string
		body         any
		status       int
		check        func(userdata.Request) bool
	}{
		{http.MethodPut, withGeneration("/api/v1/favorites/performers/" + performer.ID), map[string]any{"name": "Ada", "imageUrl": "/ada.jpg"},
			http.StatusNoContent, func(r userdata.Request) bool {
				return r.Operation == userdata.OpPutEntityFavorite && r.Kind == "performers" && r.EntityID == performer.ID &&
					r.Name == "Ada" && r.ImageURL == "/ada.jpg" && !r.At.Before(before)
			}},
		{http.MethodDelete, withGeneration("/api/v1/favorites/tags/tag-1"), nil, http.StatusNoContent, func(r userdata.Request) bool {
			return r.Operation == userdata.OpDeleteEntityFavorite && r.Kind == "tags" && r.EntityID == "tag-1"
		}},
		{http.MethodDelete, "/api/v1/favorites/studios", nil, http.StatusNoContent, func(r userdata.Request) bool {
			return r.Operation == userdata.OpClearEntityFavorites && r.Kind == "studios"
		}},
		{http.MethodPut, withGeneration("/api/v1/user-settings/visual"), map[string]any{"value": map[string]any{"thumbnailSize": "large"}},
			http.StatusNoContent, func(r userdata.Request) bool {
				return r.Operation == userdata.OpPutSetting && r.Document == "visual" &&
					string(r.Value) == `{"thumbnailSize":"large"}` && !r.At.IsZero()
			}},
		{http.MethodDelete, withGeneration("/api/v1/user-settings/preferences"), nil, http.StatusNoContent, func(r userdata.Request) bool {
			return r.Operation == userdata.OpDeleteSetting && r.Document == "preferences"
		}},
		{http.MethodDelete, withGeneration("/api/v1/playlists/list-1"), nil, http.StatusNoContent, func(r userdata.Request) bool {
			return r.Operation == userdata.OpDeletePlaylist && r.PlaylistID == "list-1"
		}},
		{http.MethodPut, withGeneration("/api/v1/history/" + scene.ID), map[string]any{"plays": 1, "watchedSeconds": 42.5,
			"viewedAt": "2999-01-01T00:00:00Z", "performers": []map[string]any{{"id": "performer-1", "name": "Ada"}}},
			http.StatusNoContent, func(r userdata.Request) bool {
				return r.Operation == userdata.OpPutHistory && r.SceneID == scene.ID && r.History != nil &&
					r.History.Plays == 1 && r.History.WatchedSeconds == 42.5 && r.History.ViewedAt == nil &&
					len(r.History.Performers) == 1 && !r.At.IsZero()
			}},
		{http.MethodDelete, "/api/v1/history", nil, http.StatusNoContent, func(r userdata.Request) bool {
			return r.Operation == userdata.OpClearHistory
		}},
		{http.MethodDelete, "/api/v1/user-data", nil, http.StatusNoContent, func(r userdata.Request) bool {
			return r.Operation == userdata.OpEraseAll
		}},
	} {
		performJSONRequest(t, routes, testCase.method, testCase.path, testCase.body, testCase.status)
		checked := userdata.CheckedCategory(provider.request) != ""
		if !testCase.check(provider.request) || provider.subject != alice || provider.role != "user" ||
			checked != (provider.request.ClearGeneration != nil) || (checked && *provider.request.ClearGeneration != 0) {
			t.Fatalf("%s %s was forwarded wrongly: %#v", testCase.method, testCase.path, provider)
		}
	}

	at := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	// A listed favorite must name an entity in the caller's Account Scope.
	provider.result = userdata.Result{EntityFavorites: []userdata.EntityFavorite{
		{ID: performer.ID, Name: "Ada", CreatedAt: at}}}
	favorites := performJSONRequest(t, routes, http.MethodGet, "/api/v1/favorites/performers", nil, http.StatusOK)
	item := favorites["items"].([]any)[0].(map[string]any)
	if provider.request.Operation != userdata.OpListEntityFavorites || provider.request.Kind != "performers" ||
		item["id"] != performer.ID || item["createdAt"] != at.Format(time.RFC3339) || len(item) != 3 {
		t.Fatalf("entity favorites were not listed: %#v %#v", favorites, provider.request)
	}

	provider.result = userdata.Result{Setting: &userdata.Setting{
		Value: json.RawMessage(`{"thumbnailSize":"small"}`), UpdatedAt: at}}
	settings := performJSONRequest(t, routes, http.MethodGet, "/api/v1/user-settings/visual", nil, http.StatusOK)
	if settings["value"].(map[string]any)["thumbnailSize"] != "small" || settings["updatedAt"] != at.Format(time.RFC3339) {
		t.Fatalf("settings were not read: %#v", settings)
	}
	provider.result = userdata.Result{}
	if body := performJSONRequest(t, routes, http.MethodGet, "/api/v1/user-settings/visual", nil, http.StatusNotFound); apiErrorCode(body) != "settings_not_found" {
		t.Fatalf("an absent document must be not found: %#v", body)
	}

	description := "Short ones"
	stored := &userdata.Playlist{ID: "list-1", Name: "Evening", Description: &description, CreatedAt: at, UpdatedAt: at,
		Items: []userdata.PlaylistItem{{ID: "item-1", SceneID: scene.ID, AddedAt: at}}}
	provider.result = userdata.Result{Playlist: stored}
	playlist := performJSONRequest(t, routes, http.MethodPut, withGeneration("/api/v1/playlists/list-1"), map[string]any{"name": "Evening",
		"description": "Short ones", "items": []map[string]any{{"id": "item-1", "sceneId": scene.ID}}}, http.StatusOK)
	input := provider.request.Playlist
	if provider.request.Operation != userdata.OpPutPlaylist || provider.request.PlaylistID != "list-1" || input == nil ||
		input.Name != "Evening" || *input.Description != "Short ones" || len(input.Items) != 1 ||
		playlist["items"].([]any)[0].(map[string]any)["addedAt"] != at.Format(time.RFC3339) {
		t.Fatalf("put_playlist was not forwarded and answered: %#v %#v", playlist, provider.request)
	}
	performJSONRequest(t, routes, http.MethodGet, "/api/v1/playlists/list-1", nil, http.StatusOK)
	provider.result = userdata.Result{}
	if body := performJSONRequest(t, routes, http.MethodGet, "/api/v1/playlists/list-1", nil, http.StatusNotFound); apiErrorCode(body) != "playlist_not_found" {
		t.Fatalf("an absent playlist must be not found: %#v", body)
	}
	provider.result = userdata.Result{Playlists: []userdata.PlaylistSummary{{ID: "list-1", Name: "Evening",
		ItemCount: 1, CreatedAt: at, UpdatedAt: at}}}
	summaries := performJSONRequest(t, routes, http.MethodGet, "/api/v1/playlists", nil, http.StatusOK)
	summary := summaries["items"].([]any)[0].(map[string]any)
	if _, present := summary["firstSceneId"]; !present || summary["description"] != nil || summary["itemCount"] != float64(1) {
		t.Fatalf("playlist summaries must carry every field: %#v", summary)
	}

	provider.result = userdata.Result{History: []userdata.HistoryEntry{{SceneID: scene.ID, ViewedAt: at,
		WatchedSeconds: 30, PlayCount: 2}}}
	history := performJSONRequest(t, routes, http.MethodGet, "/api/v1/history", nil, http.StatusOK)
	if entry := history["items"].([]any)[0].(map[string]any); entry["playCount"] != float64(2) || entry["sceneId"] != scene.ID {
		t.Fatalf("history was not listed: %#v", history)
	}
	provider.result = userdata.Result{}
	for _, path := range []string{"/api/v1/favorites/tags", "/api/v1/playlists", "/api/v1/history"} {
		body := performJSONRequest(t, routes, http.MethodGet, path, nil, http.StatusOK)
		if items, ok := body["items"].([]any); !ok || len(items) != 0 {
			t.Fatalf("%s must answer an empty list, not null: %#v", path, body)
		}
	}
}

func TestAccountCollectionsRejectBeforeForwarding(t *testing.T) {
	database, _, _ := createHTTPCatalogFixture(t)
	provider := &userDataForwarder{}
	routes := accountCollectionsHandler(t, database, provider, alicePrincipal, true)
	body := performJSONRequest(t, routes, http.MethodPut, withGeneration("/api/v1/history/00000000-0000-4000-8000-000000000000"),
		map[string]any{"plays": 1, "watchedSeconds": 1}, http.StatusNotFound)
	if apiErrorCode(body) != "scene_not_found" || provider.request.Operation != "" {
		t.Fatalf("history for an unknown scene must not be forwarded: %#v %#v", body, provider.request)
	}
	request := httptest.NewRequest(http.MethodPut, withGeneration("/api/v1/user-settings/visual"), nil)
	request.Body = http.NoBody
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || provider.request.Operation != "" {
		t.Fatalf("a missing body must be rejected: %d", response.Code)
	}
	provider.err = userdata.ErrInvalid
	if body := performJSONRequest(t, routes, http.MethodGet, "/api/v1/favorites/scenes", nil, http.StatusBadRequest); apiErrorCode(body) != "invalid_request" {
		t.Fatalf("an invalid operation must be a bad request: %#v", body)
	}
}

func TestAccountCollectionsUnavailableAndUpgrade(t *testing.T) {
	database, _, scene := createHTTPCatalogFixture(t)
	performer, err := database.CreateCatalogEntity(context.Background(), storage.CreateCatalogEntityParams{
		LibraryID: scene.LibraryID, Kind: storage.CatalogEntityPerformer, Name: "Ada"})
	if err != nil {
		t.Fatal(err)
	}
	operations := []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/v1/favorites/performers", nil},
		{http.MethodDelete, "/api/v1/favorites/performers", nil},
		{http.MethodPut, withGeneration("/api/v1/favorites/performers/" + performer.ID), map[string]any{"name": "Ada"}},
		{http.MethodDelete, withGeneration("/api/v1/favorites/performers/performer-1"), nil},
		{http.MethodGet, "/api/v1/user-settings/visual", nil},
		{http.MethodPut, withGeneration("/api/v1/user-settings/visual"), map[string]any{"value": map[string]any{}}},
		{http.MethodDelete, withGeneration("/api/v1/user-settings/visual"), nil},
		{http.MethodGet, "/api/v1/playlists", nil},
		{http.MethodGet, "/api/v1/playlists/list-1", nil},
		{http.MethodPut, withGeneration("/api/v1/playlists/list-1"), map[string]any{"name": "List", "description": nil, "items": []any{}}},
		{http.MethodDelete, withGeneration("/api/v1/playlists/list-1"), nil},
		{http.MethodGet, "/api/v1/history", nil},
		{http.MethodPut, withGeneration("/api/v1/history/" + scene.ID), map[string]any{"plays": 1, "watchedSeconds": 1}},
		{http.MethodDelete, "/api/v1/history", nil},
		{http.MethodDelete, "/api/v1/user-data", nil},
	}
	withoutProvider := accountCollectionsHandler(t, database, nil, alicePrincipal, true)
	outdated := accountCollectionsHandler(t, database, &userDataForwarder{err: userdata.ErrUpgradeRequired}, alicePrincipal, true)
	device := accountCollectionsHandler(t, database, &userDataForwarder{}, httpapi.Principal{Kind: httpapi.PrincipalDeviceToken,
		Subject: "device-1", Scopes: []string{"catalog:read"}}, true)
	for _, operation := range operations {
		if body := performJSONRequest(t, withoutProvider, operation.method, operation.path, operation.body,
			http.StatusServiceUnavailable); apiErrorCode(body) != "user_data_unavailable" {
			t.Fatalf("%s %s without a provider: %#v", operation.method, operation.path, body)
		}
		if body := performJSONRequest(t, outdated, operation.method, operation.path, operation.body,
			http.StatusServiceUnavailable); apiErrorCode(body) != "user_data_upgrade_required" {
			t.Fatalf("%s %s with an outdated provider: %#v", operation.method, operation.path, body)
		}
		performJSONRequest(t, device, operation.method, operation.path, operation.body, http.StatusForbidden)
		request := httptest.NewRequest(operation.method, operation.path, nil)
		request.Header.Set("Velvet-API-Version", "v2")
		response := httptest.NewRecorder()
		withoutProvider.ServeHTTP(response, request)
		if response.Code != http.StatusUpgradeRequired {
			t.Fatalf("%s %s must negotiate the API version, got %d", operation.method, operation.path, response.Code)
		}
	}
}

func TestRecommendationFeedbackForwardsWithoutCatalogWriteAuthority(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	provider := &userDataForwarder{}
	routes := accountCollectionsHandler(t, database, provider, alicePrincipal, true)
	performJSONRequest(t, routes, http.MethodPut, withGeneration("/api/v1/account/recommendation-feedback"), map[string]any{"action": "dismiss", "kind": "scene", "id": scene.ID, "libraryId": library.ID}, http.StatusOK)
	if provider.request.Operation != userdata.OpPutRecommendationFeedback || provider.request.Feedback == nil || provider.request.Feedback.ID != scene.ID || provider.subject != extensions.ActorSubject(true, alicePrincipal.Issuer, alicePrincipal.Subject) {
		t.Fatalf("feedback forwarding: %#v", provider)
	}
	performJSONRequest(t, routes, http.MethodGet, "/api/v1/account/recommendation-feedback", nil, http.StatusOK)
	if provider.request.Operation != userdata.OpGetRecommendationFeedback {
		t.Fatal(provider.request)
	}
}

// Every destructive user-data request takes an optional expectedAccount query parameter.
// A session shared between tabs can switch account after the
// client last checked it; a removal made for another account is refused with 409
// account_mismatch before the plugin is invoked. A matching or absent one is forwarded as
// before, and a malformed one is refused before the plugin too.
func TestDestructiveUserDataRequestsForAnotherAccountNeverReachThePlugin(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	provider := &userDataForwarder{}
	routes := accountCollectionsHandler(t, database, provider, alicePrincipal, true)
	account := func(subject string) string {
		sum := sha256.Sum256([]byte(subject))
		return hex.EncodeToString(sum[:])
	}
	alice, bob := account("oidc\x00https://issuer.example\x00alice"), account("oidc\x00https://issuer.example\x00bob")
	scenePath := "/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID
	for _, removal := range []struct{ path, operation string }{
		{"/api/v1/user-data?", userdata.OpEraseAll},
		{"/api/v1/user-data?categories=history,playlists&", userdata.OpClearCategories},
		{"/api/v1/history?", userdata.OpClearHistory},
		{"/api/v1/history/" + scene.ID + "?clearGeneration=0&", userdata.OpRemoveHistory},
		{scenePath + "/favorite?clearGeneration=0&", userdata.OpDeleteFavorite},
		{scenePath + "/resume?clearGeneration=0&", userdata.OpDeleteResume},
		{"/api/v1/libraries/" + library.ID + "/continue/" + scene.ID + "?clearGeneration=0&", userdata.OpHideContinue},
		{scenePath + "/rating?clearGeneration=0&", userdata.OpDeleteRating},
		{"/api/v1/favorites/performers?", userdata.OpClearEntityFavorites},
		{"/api/v1/favorites/tags/tag-1?clearGeneration=0&", userdata.OpDeleteEntityFavorite},
		{"/api/v1/playlists/list-1?clearGeneration=0&", userdata.OpDeletePlaylist},
		{"/api/v1/user-settings/visual?clearGeneration=0&", userdata.OpDeleteSetting},
	} {
		provider.request = userdata.Request{}
		result := performJSONRequest(t, routes, http.MethodDelete, removal.path+"expectedAccount="+bob, nil, http.StatusConflict)
		if apiErrorCode(result) != "account_mismatch" || provider.request.Operation != "" {
			t.Fatalf("DELETE %s for another account: %#v, plugin saw %#v", removal.path, result, provider.request)
		}
		for _, malformed := range []string{"", "not-an-account", strings.ToUpper(alice)} {
			provider.request = userdata.Request{}
			performJSONRequest(t, routes, http.MethodDelete, removal.path+"expectedAccount="+malformed, nil, http.StatusBadRequest)
			if provider.request.Operation != "" {
				t.Fatalf("DELETE %s with expectedAccount %q reached the plugin: %#v", removal.path, malformed, provider.request)
			}
		}
		for _, query := range []string{"expectedAccount=" + alice, ""} {
			provider.request = userdata.Request{}
			performJSONRequest(t, routes, http.MethodDelete, removal.path+query, nil, http.StatusNoContent)
			if provider.request.Operation != removal.operation {
				t.Fatalf("DELETE %s%s was not forwarded: %#v", removal.path, query, provider.request)
			}
		}
	}
}
