package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/catalogread"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

func TestHomeRailsDeviceTokenForbidden(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	provider := &userDataForwarder{}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Authentication: httpapi.AuthenticationCapabilities{OIDCConfigured: true},
		HomeRails:      provider,
		Scenes:         database,
		Catalog:        catalogread.New(database),
		Libraries:      database,
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalDeviceToken, Subject: "device-1", Scopes: []string{"catalog:read"},
		}},
	})
	routes := handler.Routes()
	performJSONRequest(t, routes, http.MethodPut,
		withGeneration("/api/v1/libraries/"+library.ID+"/scenes/"+scene.ID+"/resume"),
		map[string]any{"positionMs": 1_000, "durationMs": 60_000}, http.StatusForbidden)
	performJSONRequest(t, routes, http.MethodGet, "/api/v1/continue", nil, http.StatusForbidden)
	performJSONRequest(t, routes, http.MethodDelete, "/api/v1/libraries/"+library.ID+"/continue/"+scene.ID, nil, http.StatusForbidden)
	performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/scenes/"+scene.ID+"/resume", nil, http.StatusForbidden)
	withoutOIDC := httpapi.NewTestHandler(t, httpapi.Dependencies{
		HomeRails: provider,
		Scenes:    database,
		Catalog:   catalogread.New(database),
		Libraries: database,
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalDeviceToken, Subject: "device-1", Scopes: []string{"catalog:read"},
		}},
	})
	performJSONRequest(t, withoutOIDC.Routes(), http.MethodPut,
		withGeneration("/api/v1/libraries/"+library.ID+"/scenes/"+scene.ID+"/resume"),
		map[string]any{"positionMs": 1000, "durationMs": 60000}, http.StatusNoContent)
	if provider.subject != extensions.ActorSubject(false, "", "device-1") || provider.request.Operation != userdata.OpPutResume {
		t.Fatalf("device rails not forwarded in their own namespace: %#v", provider)
	}
}

func TestHomeRailsResumeRejectsPositionPastDuration(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	routes := newHomeRailsHandler(t, database, "alice-sub")
	body := performJSONRequest(t, routes, http.MethodPut,
		withGeneration("/api/v1/libraries/"+library.ID+"/scenes/"+scene.ID+"/resume"),
		map[string]any{"positionMs": 70_000, "durationMs": 60_000}, http.StatusBadRequest)
	if apiErrorCode(body) != "invalid_request" {
		t.Fatalf("expected invalid_request, got %#v", body)
	}
}

func TestHomeRailsResumeRejectsSceneInWrongLibrary(t *testing.T) {
	database, _, scene := createHTTPCatalogFixture(t)
	libraryB, err := database.CreateLibrary(context.Background(), storage.CreateLibraryParams{Name: "Other library"})
	if err != nil {
		t.Fatal(err)
	}
	routes := newHomeRailsHandler(t, database, "alice-sub")
	body := performJSONRequest(t, routes, http.MethodPut,
		withGeneration("/api/v1/libraries/"+libraryB.ID+"/scenes/"+scene.ID+"/resume"),
		map[string]any{"positionMs": 1_000, "durationMs": 60_000}, http.StatusNotFound)
	if apiErrorCode(body) != "scene_not_found" {
		t.Fatalf("expected scene_not_found, got %#v", body)
	}
}

func TestHomeRailsNegotiateAPIVersion(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	routes := newHomeRailsHandler(t, database, "alice-sub")
	for _, target := range []string{"/api/v1/continue", "/api/v1/favorites",
		"/api/v1/libraries/" + library.ID + "/continue", "/api/v1/libraries/" + library.ID + "/favorites",
		"/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID + "/favorite",
		"/api/v1/libraries/" + library.ID + "/ratings",
		"/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID + "/rating",
		"/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID + "/resume"} {
		request := httptest.NewRequest(http.MethodGet, target, nil)
		if strings.HasSuffix(target, "/favorite") {
			request = httptest.NewRequest(http.MethodPut, target, nil)
		}
		request.Header.Set("Velvet-API-Version", "v2")
		response := httptest.NewRecorder()
		routes.ServeHTTP(response, request)
		if response.Code != http.StatusUpgradeRequired {
			t.Fatalf("%s must negotiate the API version, got %d", target, response.Code)
		}
	}
}

func TestHomeRailsClientPolicyAcceptsMacOSDeviceClass(t *testing.T) {
	database, err := storage.Open(context.Background(), storage.Config{
		DSN: storagetest.DSN(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	imagesAllowed := false
	if _, err := database.UpsertClientPolicyScope(context.Background(), "production", "device_class", "unknown",
		storage.ClientPolicyPatch{ImagesAllowed: &imagesAllowed}, 0); err != nil {
		t.Fatal(err)
	}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		ClientPolicies: database,
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "macos-user", Roles: []string{"user"},
		}},
	})
	policy := performJSONRequest(t, handler.Routes(), http.MethodGet,
		"/api/v1/client-policy?deviceClass=macos", nil, http.StatusOK)
	rules := policy["rules"].(map[string]any)
	if rules["imagesAllowed"] != true {
		t.Fatalf("macos must not map to unknown device class: %#v", policy)
	}
	for _, scope := range policy["appliedScopes"].([]any) {
		if scope == "device_class:unknown" {
			t.Fatalf("macos resolved as unknown: %#v", policy)
		}
	}
}

func newHomeRailsHandler(t *testing.T, database *storage.Database, subject string) http.Handler {
	t.Helper()
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		HomeRails: &userDataForwarder{},
		Scenes:    database,
		Catalog:   catalogread.New(database),
		Libraries: database,
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: subject, Roles: []string{"user"},
		}},
	})
	return handler.Routes()
}

func homeRailSceneIDs(page map[string]any) []string {
	items, _ := page["items"].([]any)
	ids := make([]string, 0, len(items))
	for _, item := range items {
		scene, _ := item.(map[string]any)["scene"].(map[string]any)
		id, _ := scene["id"].(string)
		ids = append(ids, id)
	}
	return ids
}

type userDataForwarder struct {
	mu            sync.Mutex
	subject, role string
	request       userdata.Request
	result        userdata.Result
	err           error
	availableErr  error
}

func (store *userDataForwarder) Available(context.Context) error { return store.availableErr }
func (store *userDataForwarder) Capabilities(context.Context) userdata.Capabilities {
	return userdata.Capabilities{Available: true}
}

// Invoke records the request and answers the configured result. Like the
// catalog over a home-rails.v6 provider, a successful answer always carries
// the account's clear generations: the configured ones, or forwarderGenerations.
func (store *userDataForwarder) Invoke(_ context.Context, subject, role string, request userdata.Request) (userdata.Result, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.subject, store.role, store.request = subject, role, request
	result := store.result
	if store.err == nil && result.ClearGenerations == nil {
		result.ClearGenerations = forwarderGenerations()
	}
	return result, store.err
}

// forwarderGenerations is the map the forwarder answers by default: history
// was cleared twice and scene favorites once.
func forwarderGenerations() userdata.ClearGenerations {
	generations := userdata.ClearGenerations{}
	for _, category := range userdata.CategoriesFor(userdata.ContractV6) {
		generations[category] = 0
	}
	generations[userdata.CategoryHistory] = 2
	generations[userdata.CategorySceneFavorites] = 1
	return generations
}

// forwarderHeader is the Velvet-Clear-Generations header for forwarderGenerations.
const forwarderHeader = "resume=0, scene_favorites=1, entity_favorites.performers=0, entity_favorites.studios=0, " +
	"entity_favorites.tags=0, playlists=0, history=2, settings=0, recommendation_feedback=0, release_following=0"

func zeroGeneration() *int64 { value := int64(0); return &value }

// withGeneration adds the required clearGeneration query parameter to a
// checked write's path.
func withGeneration(path string) string {
	if strings.Contains(path, "?") {
		return path + "&clearGeneration=0"
	}
	return path + "?clearGeneration=0"
}
func TestHomeRailsUnavailable(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Scenes:    database,
		Catalog:   catalogread.New(database),
		Libraries: database,
		Identity:  identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "alice", Roles: []string{"user"}}},
	})
	for _, operation := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/v1/continue", nil},
		{http.MethodGet, "/api/v1/favorites", nil},
		{http.MethodGet, "/api/v1/libraries/" + library.ID + "/continue", nil},
		{http.MethodGet, "/api/v1/libraries/" + library.ID + "/favorites", nil},
		{http.MethodGet, "/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID + "/resume", nil},
		{http.MethodPut, withGeneration("/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID + "/resume"), map[string]any{"positionMs": 1000, "durationMs": 60000}},
		{http.MethodDelete, withGeneration("/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID + "/resume"), nil},
		{http.MethodDelete, "/api/v1/libraries/" + library.ID + "/continue/" + scene.ID, nil},
		{http.MethodPut, withGeneration("/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID + "/favorite"), nil},
		{http.MethodDelete, withGeneration("/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID + "/favorite"), nil},
		{http.MethodGet, "/api/v1/libraries/" + library.ID + "/ratings", nil},
		{http.MethodGet, "/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID + "/rating", nil},
		{http.MethodPut, withGeneration("/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID + "/rating"), map[string]any{"rating": 4}},
		{http.MethodDelete, withGeneration("/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID + "/rating"), nil},
	} {
		body := performJSONRequest(t, handler.Routes(), operation.method, operation.path, operation.body, http.StatusServiceUnavailable)
		if apiErrorCode(body) != "user_data_unavailable" {
			t.Fatalf("wrong error: %#v", body)
		}
	}
}
func TestHomeRailsForwardAndHydrate(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	provider := &userDataForwarder{}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		HomeRails:      provider,
		Scenes:         database,
		Catalog:        catalogread.New(database),
		Libraries:      database,
		Authentication: httpapi.AuthenticationCapabilities{OIDCConfigured: true, OIDCIssuer: "https://default.example"},
		Identity:       identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Issuer: "https://issuer.example", Subject: "alice", Roles: []string{"admin"}}},
	})
	routes := handler.Routes()
	path := "/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID
	for _, operation := range []struct {
		method, suffix, name string
		body                 any
	}{
		{http.MethodPut, "/resume", userdata.OpPutResume, map[string]any{"positionMs": 1000, "durationMs": 60000}},
		{http.MethodDelete, "/resume", userdata.OpDeleteResume, nil},
		{http.MethodPut, "/favorite", userdata.OpPutFavorite, nil},
		{http.MethodDelete, "/favorite", userdata.OpDeleteFavorite, nil},
	} {
		performJSONRequest(t, routes, operation.method, withGeneration(path+operation.suffix), operation.body, http.StatusNoContent)
		if provider.request.ClearGeneration == nil || *provider.request.ClearGeneration != 0 || provider.request.Operation != operation.name || provider.request.LibraryID != library.ID || provider.request.SceneID != scene.ID ||
			provider.subject != extensions.ActorSubject(true, "https://issuer.example", "alice") || provider.role != "admin" {
			t.Fatalf("wrong forwarding: %#v", provider)
		}
	}
	at := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	provider.result = userdata.Result{Resume: []userdata.Resume{{LibraryID: library.ID, SceneID: scene.ID, PositionMS: 1000, DurationMS: 60000, UpdatedAt: at}}, HasMore: true}
	page := performJSONRequest(t, routes, http.MethodGet, "/api/v1/continue?limit=1", nil, http.StatusOK)
	item := page["items"].([]any)[0].(map[string]any)
	if item["positionMs"] != float64(1000) || item["scene"].(map[string]any)["id"] != scene.ID {
		t.Fatalf("wrong hydration: %#v", page)
	}
	performJSONRequest(t, routes, http.MethodGet, "/api/v1/continue?limit=1&cursor="+page["nextCursor"].(string), nil, http.StatusOK)
	if provider.request.After == nil || !provider.request.After.Time.Equal(at) || provider.request.After.SceneID != scene.ID {
		t.Fatalf("wrong cursor: %#v", provider.request)
	}
	provider.result = userdata.Result{Favorites: []userdata.Favorite{{LibraryID: library.ID, SceneID: scene.ID, CreatedAt: at}}}
	page = performJSONRequest(t, routes, http.MethodGet, "/api/v1/favorites", nil, http.StatusOK)
	if len(page["items"].([]any)) != 1 || provider.request.Operation != userdata.OpListFavorites {
		t.Fatalf("wrong favorites: %#v", page)
	}
	provider.result.Favorites[0].LibraryID = "inaccessible"
	page = performJSONRequest(t, routes, http.MethodGet, "/api/v1/favorites", nil, http.StatusOK)
	if len(page["items"].([]any)) != 0 {
		t.Fatalf("inaccessible row exposed: %#v", page)
	}
	provider.err = userdata.ErrUnavailable
	body := performJSONRequest(t, routes, http.MethodGet, "/api/v1/continue", nil, http.StatusServiceUnavailable)
	if apiErrorCode(body) != "user_data_unavailable" {
		t.Fatalf("wrong provider error: %#v", body)
	}
}

func TestGetSceneResume(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	provider := &userDataForwarder{}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		HomeRails: provider,
		Scenes:    database,
		Catalog:   catalogread.New(database),
		Libraries: database,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Issuer: "https://issuer.example", Subject: "alice", Roles: []string{"user"}}},
	})
	routes := handler.Routes()
	path := "/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID + "/resume"
	at := time.Date(2026, 10, 1, 12, 30, 0, 0, time.UTC)

	provider.result = userdata.Result{ResumeItem: &userdata.Resume{LibraryID: library.ID, SceneID: scene.ID,
		PositionMS: 12_000, DurationMS: 60_000, UpdatedAt: at}}
	body := performJSONRequest(t, routes, http.MethodGet, path, nil, http.StatusOK)
	if len(body) != 3 || body["positionMs"] != float64(12_000) || body["durationMs"] != float64(60_000) ||
		body["updatedAt"] != at.Format(time.RFC3339) {
		t.Fatalf("unexpected resume body: %#v", body)
	}
	if provider.request.Operation != userdata.OpGetResume || provider.request.LibraryID != library.ID ||
		provider.request.SceneID != scene.ID || provider.subject != extensions.ActorSubject(true, "https://issuer.example", "alice") ||
		provider.role != "user" {
		t.Fatalf("wrong forwarding: %#v", provider)
	}

	provider.result = userdata.Result{}
	body = performJSONRequest(t, routes, http.MethodGet, path, nil, http.StatusNotFound)
	if apiErrorCode(body) != "resume_not_found" {
		t.Fatalf("a scene without a resume point must be not found: %#v", body)
	}

	provider.err = userdata.ErrUpgradeRequired
	body = performJSONRequest(t, routes, http.MethodGet, path, nil, http.StatusServiceUnavailable)
	if apiErrorCode(body) != "user_data_upgrade_required" ||
		body["error"].(map[string]any)["message"] != "The user-data plugin must be upgraded." {
		t.Fatalf("an outdated provider must ask for an upgrade: %#v", body)
	}
	provider.err = userdata.ErrUnavailable
	body = performJSONRequest(t, routes, http.MethodGet, path, nil, http.StatusServiceUnavailable)
	if apiErrorCode(body) != "user_data_unavailable" {
		t.Fatalf("a failing provider must be unavailable: %#v", body)
	}
}

func TestGetSceneResumeValidatesLibraryAndScene(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	libraryB, err := database.CreateLibrary(context.Background(), storage.CreateLibraryParams{Name: "Other library"})
	if err != nil {
		t.Fatal(err)
	}
	routes := newHomeRailsHandler(t, database, "alice-sub")
	for _, testCase := range []struct{ path, code string }{
		{"/api/v1/libraries/" + libraryB.ID + "/scenes/" + scene.ID + "/resume", "scene_not_found"},
		{"/api/v1/libraries/" + library.ID + "/scenes/00000000-0000-4000-8000-000000000000/resume", "scene_not_found"},
		{"/api/v1/libraries/00000000-0000-4000-8000-000000000000/scenes/" + scene.ID + "/resume", "library_not_found"},
	} {
		body := performJSONRequest(t, routes, http.MethodGet, testCase.path, nil, http.StatusNotFound)
		if apiErrorCode(body) != testCase.code {
			t.Fatalf("%s: expected %s, got %#v", testCase.path, testCase.code, body)
		}
	}
}

func TestHideContinueChecksScopeBeforeForwarding(t *testing.T) {
	fixture, routes, recorder, _ := clearGenerationRoutes(t)
	alice := accountOf("oidc\x00https://issuer.example\x00alice")
	query := "?clearGeneration=42&expectedAccount=" + alice
	path := "/api/v1/libraries/"
	hidden := serveClearJSON(routes, http.MethodDelete, path+fixture.hidden.ID+"/continue/"+fixture.sceneOut.ID+query, nil)
	if hidden.Code != http.StatusNotFound || apiErrorCode(decodeAnswer(t, hidden)) != "library_not_found" || len(recorder.requests) != 0 {
		t.Fatalf("out of scope: %d %s, plugin saw %v", hidden.Code, hidden.Body, recorder.operations())
	}

	target := path + fixture.listed.ID + "/continue/" + fixture.sceneIn.ID + query
	result := serveClearJSON(routes, http.MethodDelete, target, nil)
	if result.Code != http.StatusNoContent || result.Body.Len() != 0 || len(recorder.requests) != 1 {
		t.Fatalf("hide: %d %s, plugin saw %v", result.Code, result.Body, recorder.operations())
	}
	sent := recorder.requests[0]
	if sent.Operation != userdata.OpHideContinue || sent.LibraryID != fixture.listed.ID || sent.SceneID != fixture.sceneIn.ID ||
		sent.ClearGeneration == nil || *sent.ClearGeneration != 42 || result.Header().Get(userdata.ClearGenerationsHeader) != forwarderHeader {
		t.Fatalf("hide forwarded %#v, headers %v", sent, result.Header())
	}

	deps := fixture.dependencies()
	deps.HomeRails = (declaredHomeRails{contracts: []string{userdata.ContractV10}}).catalog(nil)
	oldRoutes := httpapi.NewTestHandler(t, deps).Routes()
	old := serveClearJSON(oldRoutes, http.MethodDelete, target, nil)
	if old.Code != http.StatusServiceUnavailable || apiErrorCode(decodeAnswer(t, old)) != "user_data_upgrade_required" {
		t.Fatalf("v10 hide: %d %s", old.Code, old.Body)
	}
}
