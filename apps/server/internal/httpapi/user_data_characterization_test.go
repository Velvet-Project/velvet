package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/catalogread"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// These tests characterize the public user-data answers that the operation
// catalog refactor must keep: system-info capability flags, error codes, and
// the JSON shape (including null and omitted fields) of forwarded answers.

// installedHost is an in-memory userdata host over a fixed installation list.
// Its Activated mirrors the extension host: the user-data plugin is enabled.
type installedHost struct {
	installed []extensions.Installation
	provider  *userdata.Provider
}

func (host installedHost) Activated(context.Context) bool {
	for _, item := range host.installed {
		if item.Manifest.ID == extensions.UserDataPluginID && item.State == extensions.StateEnabled {
			return true
		}
	}
	return false
}

func (host installedHost) Provider(context.Context) (userdata.Provider, error) {
	if host.provider == nil {
		return userdata.Provider{}, userdata.ErrUnavailable
	}
	return *host.provider, nil
}

func (installedHost) Invoke(context.Context, userdata.Provider, userdata.Call) (userdata.Reply, error) {
	return userdata.Reply{}, errors.New("system info must not invoke the provider")
}

func (installedHost) Persist(context.Context, userdata.Provider) error { return nil }

// declaredHomeRails is the catalog over an enabled provider declaring
// contracts (nil leaves home-rails undeclared), or over no usable provider
// when err is set.
type declaredHomeRails struct {
	contracts []string
	err       error
}

func (store declaredHomeRails) catalog(installed []extensions.Installation) httpapi.HomeRailsStore {
	host := installedHost{installed: installed}
	if store.err == nil {
		host.provider = &userdata.Provider{ID: extensions.UserDataPluginID, Timeout: 10 * time.Second}
		if store.contracts != nil {
			host.provider.Resources = map[string][]string{userdata.Resource: store.contracts}
		}
	}
	return userdata.New(host)
}

// listedExtensions serves only List; system info needs nothing else.
type listedExtensions struct {
	httpapi.ExtensionStore
	items []extensions.Installation
}

func (store listedExtensions) List(context.Context) ([]extensions.Installation, error) {
	return store.items, nil
}

func userDataSystemInfo(t *testing.T, deps httpapi.Dependencies) map[string]any {
	t.Helper()
	response := httptest.NewRecorder()
	httpapi.NewTestHandler(t, deps).Routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/system/info", nil))
	var body struct {
		UserData map[string]any `json:"userData"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &body) != nil {
		t.Fatalf("system info: %d %s", response.Code, response.Body.String())
	}
	return body.UserData
}

// These handlers have no catalog database, so watchedFilterAvailable is false throughout; watched_test.go covers it.
func TestUserDataCapabilitiesAreCharacterized(t *testing.T) {
	enabledPlugin := []extensions.Installation{{Manifest: extensions.Manifest{ID: extensions.UserDataPluginID}, State: extensions.StateEnabled}}
	disabledPlugin := []extensions.Installation{{Manifest: extensions.Manifest{ID: extensions.UserDataPluginID}, State: extensions.StateDisabled}}
	otherPlugin := []extensions.Installation{{Manifest: extensions.Manifest{ID: "app.velvetproject.other"}, State: extensions.StateEnabled}}
	all := []string{"home-rails.v1", "home-rails.v2", "home-rails.v3", "home-rails.v4", "home-rails.v5", "home-rails.v6",
		"home-rails.v7", "home-rails.v8", "home-rails.v9", "home-rails.v10", "home-rails.v11", "home-rails.v12", "home-rails.v13"}
	for _, item := range []struct {
		name      string
		installed []extensions.Installation
		store     *declaredHomeRails
		want      string
	}{
		{"no host", nil, nil, "available=false enabled=false sync=false measured=false feedback=false saved=false clips=false choices=false ratings=false continueHide=false searchPage=false"},
		{"browser storage only", enabledPlugin, &declaredHomeRails{err: userdata.ErrUnavailable}, "available=false enabled=true sync=false measured=false feedback=false saved=false clips=false choices=false ratings=false continueHide=false searchPage=false"},
		{"disabled plugin", disabledPlugin, &declaredHomeRails{err: userdata.ErrUnavailable}, "available=false enabled=false sync=false measured=false feedback=false saved=false clips=false choices=false ratings=false continueHide=false searchPage=false"},
		{"another plugin", otherPlugin, &declaredHomeRails{err: userdata.ErrUnavailable}, "available=false enabled=false sync=false measured=false feedback=false saved=false clips=false choices=false ratings=false continueHide=false searchPage=false"},
		{"undeclared contracts", enabledPlugin, &declaredHomeRails{}, "available=true enabled=true sync=false measured=false feedback=false saved=false clips=false choices=false ratings=false continueHide=false searchPage=false"},
		{"v1 to v3", enabledPlugin, &declaredHomeRails{contracts: all[:3]}, "available=true enabled=true sync=false measured=false feedback=false saved=false clips=false choices=false ratings=false continueHide=false searchPage=false"},
		// Every user operation needs home-rails.v6, so no feature is offered without it.
		{"v4 only", enabledPlugin, &declaredHomeRails{contracts: all[3:4]}, "available=true enabled=true sync=false measured=false feedback=false saved=false clips=false choices=false ratings=false continueHide=false searchPage=false"},
		{"v1 to v5", enabledPlugin, &declaredHomeRails{contracts: all[:5]}, "available=true enabled=true sync=false measured=false feedback=false saved=false clips=false choices=false ratings=false continueHide=false searchPage=false"},
		{"v6 only", enabledPlugin, &declaredHomeRails{contracts: all[5:6]}, "available=true enabled=true sync=true measured=true feedback=true saved=false clips=false choices=false ratings=false continueHide=false searchPage=false"},
		{"v1 to v6", enabledPlugin, &declaredHomeRails{contracts: all[:6]}, "available=true enabled=true sync=true measured=true feedback=true saved=false clips=false choices=false ratings=false continueHide=false searchPage=false"},
		// Saved searches need home-rails.v7, and clips home-rails.v8.
		{"v1 to v7", enabledPlugin, &declaredHomeRails{contracts: all[:7]}, "available=true enabled=true sync=true measured=true feedback=true saved=true clips=false choices=false ratings=false continueHide=false searchPage=false"},
		{"v1 to v8", enabledPlugin, &declaredHomeRails{contracts: all[:8]}, "available=true enabled=true sync=true measured=true feedback=true saved=true clips=true choices=false ratings=false continueHide=false searchPage=false"},
		// Ratings need home-rails.v10.
		{"v1 to v9", enabledPlugin, &declaredHomeRails{contracts: all[:9]}, "available=true enabled=true sync=true measured=true feedback=true saved=true clips=true choices=true ratings=false continueHide=false searchPage=false"},
		{"v1 to v10", enabledPlugin, &declaredHomeRails{contracts: all[:10]}, "available=true enabled=true sync=true measured=true feedback=true saved=true clips=true choices=true ratings=true continueHide=false searchPage=false"},
		{"v11 only", enabledPlugin, &declaredHomeRails{contracts: all[10:11]}, "available=true enabled=true sync=true measured=true feedback=true saved=true clips=true choices=true ratings=true continueHide=true searchPage=false"},
		{"v1 to v11", enabledPlugin, &declaredHomeRails{contracts: all[:11]}, "available=true enabled=true sync=true measured=true feedback=true saved=true clips=true choices=true ratings=true continueHide=true searchPage=false"},
		// The search page needs home-rails.v12.
		{"every contract", enabledPlugin, &declaredHomeRails{contracts: all}, "available=true enabled=true sync=true measured=true feedback=true saved=true clips=true choices=true ratings=true continueHide=true searchPage=true"},
	} {
		t.Run(item.name, func(t *testing.T) {
			deps := httpapi.Dependencies{}
			if item.installed != nil {
				deps.Extensions = listedExtensions{items: item.installed}
			}
			if item.store != nil {
				deps.HomeRails = item.store.catalog(item.installed)
			}
			flags := userDataSystemInfo(t, deps)
			got := strings.Join([]string{
				"available=" + jsonBool(flags["available"]), "enabled=" + jsonBool(flags["enabled"]),
				"sync=" + jsonBool(flags["syncAvailable"]), "measured=" + jsonBool(flags["measuredHistoryAvailable"]),
				"feedback=" + jsonBool(flags["recommendationFeedbackAvailable"]),
				"saved=" + jsonBool(flags["savedSearchesAvailable"]), "clips=" + jsonBool(flags["clipsAvailable"]),
				"choices=" + jsonBool(flags["timedActionChoicesAvailable"]),
				"ratings=" + jsonBool(flags["ratingsAvailable"]), "continueHide=" + jsonBool(flags["continueHide"]),
				"searchPage=" + jsonBool(flags["searchSavedSearchesAvailable"]),
			}, " ")
			if got != item.want || flags["watchedFilterAvailable"] != false || len(flags) != 12 {
				t.Fatalf("got %s (%#v), want %s", got, flags, item.want)
			}
		})
	}
}

// HTTP takes every flag from the catalog; the extension list it can see plays
// no part, so an activation the user-data host does not report is not enabled.
func TestUserDataCapabilitiesIgnoreTheExtensionList(t *testing.T) {
	enabledPlugin := []extensions.Installation{{Manifest: extensions.Manifest{ID: extensions.UserDataPluginID,
		ResourceContracts: map[string][]string{extensions.UserDataResource: {"home-rails.v5"}}}, State: extensions.StateEnabled}}
	flags := userDataSystemInfo(t, httpapi.Dependencies{Extensions: listedExtensions{items: enabledPlugin},
		HomeRails: (&declaredHomeRails{contracts: []string{"home-rails.v1"}}).catalog(nil)})
	if flags["enabled"] != false || flags["available"] != true || flags["syncAvailable"] != false {
		t.Fatalf("capabilities must come from the catalog: %#v", flags)
	}
}

// forwarderJSON is forwarderGenerations as Core writes it in a body: every
// category, in canonical order.
const forwarderJSON = `{"resume":0,"scene_favorites":1,"entity_favorites.performers":0,"entity_favorites.studios":0,` +
	`"entity_favorites.tags":0,"playlists":0,"history":2,"settings":0,"recommendation_feedback":0,"release_following":0}`

func jsonBool(value any) string {
	if flag, ok := value.(bool); ok && flag {
		return "true"
	}
	if flag, ok := value.(bool); ok && !flag {
		return "false"
	}
	return "missing"
}

func TestUserDataErrorCodesAreCharacterized(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	routes := []struct{ method, path string }{
		{http.MethodGet, "/api/v1/continue"},
		{http.MethodGet, "/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID + "/resume"},
		{http.MethodDelete, withGeneration("/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID + "/favorite")},
		{http.MethodGet, "/api/v1/favorites/performers"},
		{http.MethodGet, "/api/v1/playlists/list-1"},
		{http.MethodGet, "/api/v1/account/recommendation-feedback"},
	}
	for _, item := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"unavailable", userdata.ErrUnavailable, http.StatusServiceUnavailable, "user_data_unavailable"},
		{"upgrade required", userdata.ErrUpgradeRequired, http.StatusServiceUnavailable, "user_data_upgrade_required"},
		{"rejected", errors.Join(userdata.ErrUnavailable, userdata.ErrRejected), http.StatusServiceUnavailable, "user_data_unavailable"},
		{"invalid", userdata.ErrInvalid, http.StatusBadRequest, "invalid_request"},
		{"unclassified", errors.New("boom"), http.StatusServiceUnavailable, "user_data_unavailable"},
	} {
		handler := accountCollectionsHandler(t, database, &userDataForwarder{err: item.err}, alicePrincipal, true)
		for _, route := range routes {
			body := performJSONRequest(t, handler, route.method, route.path, nil, item.status)
			if apiErrorCode(body) != item.code {
				t.Fatalf("%s %s %s: %#v", item.name, route.method, route.path, body)
			}
		}
	}
	gated := accountCollectionsHandler(t, database, (&declaredHomeRails{err: userdata.ErrUnavailable}).catalog(nil), alicePrincipal, true)
	for _, route := range routes {
		if body := performJSONRequest(t, gated, route.method, route.path, nil, http.StatusServiceUnavailable); apiErrorCode(body) != "user_data_unavailable" {
			t.Fatalf("gated %s %s: %#v", route.method, route.path, body)
		}
	}
}

// TestUserDataAnswerShapesAreCharacterized pins the JSON Core writes for
// forwarded answers whose optional fields are null or omitted.
func TestUserDataAnswerShapesAreCharacterized(t *testing.T) {
	database, _, _ := createHTTPCatalogFixture(t)
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	active := 4.5
	firstScene := "scene-a"
	for _, item := range []struct {
		method, path string
		body         any
		result       userdata.Result
		want         string
	}{
		{http.MethodGet, "/api/v1/playlists/list-1", nil,
			userdata.Result{Playlist: &userdata.Playlist{ID: "list-1", Name: "List", CreatedAt: at, UpdatedAt: at}},
			`{"id":"list-1","name":"List","description":null,"createdAt":"2026-11-06T12:00:00Z","updatedAt":"2026-11-06T12:00:00Z","items":null}`},
		{http.MethodGet, "/api/v1/playlists", nil,
			userdata.Result{Playlists: []userdata.PlaylistSummary{{ID: "list-1", Name: "List", CreatedAt: at, UpdatedAt: at},
				{ID: "list-2", Name: "Two", ItemCount: 1, FirstSceneID: &firstScene, CreatedAt: at, UpdatedAt: at}}},
			`{"items":[{"id":"list-1","name":"List","description":null,"itemCount":0,"firstSceneId":null,"createdAt":"2026-11-06T12:00:00Z","updatedAt":"2026-11-06T12:00:00Z"},{"id":"list-2","name":"Two","description":null,"itemCount":1,"firstSceneId":"scene-a","createdAt":"2026-11-06T12:00:00Z","updatedAt":"2026-11-06T12:00:00Z"}]}`},
		{http.MethodGet, "/api/v1/playlists", nil, userdata.Result{}, `{"items":[]}`},
		{http.MethodGet, "/api/v1/history", nil,
			userdata.Result{History: []userdata.HistoryEntry{{SceneID: "scene-a", ViewedAt: at, PlayCount: 1},
				{ActiveWatchSeconds: &active, SceneID: "scene-b", ViewedAt: at, Title: "T", Studio: &userdata.EntityRef{ID: "studio-1"},
					Tags: []userdata.EntityRef{}, WatchedSeconds: 1.5, DurationSeconds: 30, PlayCount: 2}}},
			`{"items":[{"sceneId":"scene-a","viewedAt":"2026-11-06T12:00:00Z","watchedSeconds":0,"playCount":1},{"activeWatchSeconds":4.5,"sceneId":"scene-b","viewedAt":"2026-11-06T12:00:00Z","title":"T","studio":{"id":"studio-1","name":""},"watchedSeconds":1.5,"durationSeconds":30,"playCount":2}]}`},
		{http.MethodGet, "/api/v1/favorites/studios", nil,
			userdata.Result{EntityFavorites: []userdata.EntityFavorite{{ID: "studio-1", Name: "S", CreatedAt: at}}},
			`{"items":[{"id":"studio-1","name":"S","createdAt":"2026-11-06T12:00:00Z"}]}`},
		{http.MethodGet, "/api/v1/user-settings/visual", nil,
			userdata.Result{Setting: &userdata.Setting{Value: json.RawMessage(`{"a":1}`), UpdatedAt: at}},
			`{"value":{"a":1},"updatedAt":"2026-11-06T12:00:00Z"}`},
		{http.MethodGet, "/api/v1/account/recommendation-feedback", nil, userdata.Result{}, `{"items":[]}`},
		{http.MethodPost, "/api/v1/account-sync/read", map[string]any{"target": map[string]any{"kind": "setting", "id": "visual"}},
			userdata.Result{Sync: &userdata.SyncResult{Status: "read", Revision: "v1:r", Value: json.RawMessage(`null`)}},
			`{"status":"read","revision":"v1:r","value":null,"clearGenerations":` + forwarderJSON + `}`},
		{http.MethodPost, "/api/v1/account-sync/read", map[string]any{"target": map[string]any{"kind": "setting", "id": "visual"}},
			userdata.Result{Sync: &userdata.SyncResult{Status: "applied", Revision: "v1:r"}},
			`{"status":"applied","revision":"v1:r","clearGenerations":` + forwarderJSON + `}`},
		{http.MethodGet, "/api/v1/user-data", nil, userdata.Result{}, `{"clearGenerations":` + forwarderJSON + `}`},
	} {
		// The characterized answers name synthetic scenes and entities.
		scope := syntheticScope{library: "library-a"}
		routes := httpapi.NewTestHandler(t, httpapi.Dependencies{Scenes: database, Catalog: catalogread.New(database),
			Libraries: scope, AccountScope: scope, Identity: identityResolverStub{principal: alicePrincipal},
			HomeRails:      &userDataForwarder{result: item.result},
			Authentication: httpapi.AuthenticationCapabilities{OIDCConfigured: true, OIDCIssuer: "https://default.example"}}).Routes()
		var body *strings.Reader
		if item.body != nil {
			encoded, _ := json.Marshal(item.body)
			body = strings.NewReader(string(encoded))
		} else {
			body = strings.NewReader("")
		}
		request := httptest.NewRequest(item.method, item.path, body)
		if item.body != nil {
			request.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		routes.ServeHTTP(response, request)
		if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != item.want {
			t.Fatalf("%s %s: %d\n got %s\nwant %s", item.method, item.path, response.Code, response.Body.String(), item.want)
		}
		if got := response.Header().Get(userdata.ClearGenerationsHeader); got != forwarderHeader {
			t.Fatalf("%s %s: every user-data answer carries the generations: %q", item.method, item.path, got)
		}
	}
}
