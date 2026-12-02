package httpapi_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/releases"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// accountWrites are the user-data writes that gained the optional
// expectedAccount query parameter, each with an out-of-scope target (scope)
// and an in-scope one (listed).
func accountWrites(fixture accountScopeFixture) []struct {
	name, method, scope, listed string
	scopeBody, listedBody       map[string]any
} {
	hidden := "/api/v1/libraries/" + fixture.hidden.ID + "/scenes/" + fixture.sceneOut.ID
	listed := "/api/v1/libraries/" + fixture.listed.ID + "/scenes/" + fixture.sceneIn.ID
	follow := func(library, performer string) map[string]any {
		return map[string]any{"operation": "follow", "follow": map[string]any{"libraryId": library, "performerId": performer, "sourceActorId": "AbCd"}}
	}
	feedback := func(scene, library string) map[string]any {
		return map[string]any{"action": "dismiss", "kind": "scene", "id": scene, "libraryId": library}
	}
	playlist := func(scene string) map[string]any {
		return map[string]any{"name": "P", "items": []map[string]any{{"id": "item-1", "sceneId": scene}}}
	}
	return []struct {
		name, method, scope, listed string
		scopeBody, listedBody       map[string]any
	}{
		{"putSceneResume", http.MethodPut, hidden + "/resume", listed + "/resume",
			map[string]any{"positionMs": 1, "durationMs": 2}, map[string]any{"positionMs": 1, "durationMs": 2}},
		{"putSceneFavorite", http.MethodPut, hidden + "/favorite", listed + "/favorite", nil, nil},
		{"putSceneRating", http.MethodPut, hidden + "/rating", listed + "/rating",
			map[string]any{"rating": 4}, map[string]any{"rating": 4}},
		{"putEntityFavorite", http.MethodPut, "/api/v1/favorites/performers/" + fixture.performerOut.ID,
			"/api/v1/favorites/performers/" + fixture.performerIn.ID, map[string]any{"name": "P"}, map[string]any{"name": "P"}},
		{"putPlaylist", http.MethodPut, "/api/v1/playlists/p1", "/api/v1/playlists/p1", playlist(fixture.sceneOut.ID), playlist(fixture.sceneIn.ID)},
		{"deletePlaylist", http.MethodDelete, "/api/v1/playlists/p1", "/api/v1/playlists/p1", nil, nil},
		{"recordViewingHistory", http.MethodPut, "/api/v1/history/" + fixture.sceneOut.ID, "/api/v1/history/" + fixture.sceneIn.ID,
			map[string]any{"plays": 1, "watchedSeconds": 1}, map[string]any{"plays": 1, "watchedSeconds": 1}},
		{"putRecommendationFeedback", http.MethodPut, "/api/v1/account/recommendation-feedback", "/api/v1/account/recommendation-feedback",
			feedback(fixture.sceneOut.ID, fixture.hidden.ID), feedback(fixture.sceneIn.ID, fixture.listed.ID)},
		{"putRecommendationFeedback reset", http.MethodPut, "/api/v1/account/recommendation-feedback", "/api/v1/account/recommendation-feedback",
			map[string]any{"action": "reset"}, map[string]any{"action": "reset"}},
		{"updateReleaseFollowing", http.MethodPut, "/api/v1/account/release-following", "/api/v1/account/release-following",
			follow(fixture.hidden.ID, fixture.performerOut.ID), follow(fixture.listed.ID, fixture.performerIn.ID)},
		{"updateReleaseFollowing erase", http.MethodPut, "/api/v1/account/release-following", "/api/v1/account/release-following",
			map[string]any{"operation": "erase"}, map[string]any{"operation": "erase"}},
	}
}

// Every user-data write takes the optional expectedAccount: a write made for
// another account answers 409 account_mismatch and a malformed one 400, after
// the clearGeneration checks and before Account Scope and the plugin; the
// signed-in account's own, or none, is forwarded.
func TestUserDataWritesForAnotherAccountNeverReachThePlugin(t *testing.T) {
	fixture, routes, recorder, backend := clearGenerationRoutes(t)
	alice := accountOf("oidc\x00https://issuer.example\x00alice")
	bob := accountOf("oidc\x00https://issuer.example\x00bob")
	// A rating write answers the stored rating.
	recorder.results[userdata.OpPutRating] = userdata.Result{RatingItem: &userdata.SceneRating{
		LibraryID: fixture.listed.ID, SceneID: fixture.sceneIn.ID, Value: 4, UpdatedAt: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}}
	for _, write := range accountWrites(fixture) {
		clear := strings.HasSuffix(write.name, "reset") || strings.HasSuffix(write.name, "erase")
		generation := "clearGeneration=0&"
		if clear {
			generation = ""
		}
		recorder.requests, backend.command = nil, releases.Command{}
		if !clear {
			// The generation is checked first.
			response := serveClearJSON(routes, write.method, write.scope+"?expectedAccount="+bob, write.scopeBody)
			if response.Code != http.StatusPreconditionRequired {
				t.Fatalf("%s without a generation: %d %s", write.name, response.Code, response.Body.String())
			}
		}
		response := serveClearJSON(routes, write.method, write.scope+"?"+generation+"expectedAccount="+bob, write.scopeBody)
		if response.Code != http.StatusConflict || apiErrorCode(decodeAnswer(t, response)) != "account_mismatch" {
			t.Fatalf("%s for another account: %d %s", write.name, response.Code, response.Body.String())
		}
		for _, malformed := range []string{"", "not-an-account", strings.ToUpper(alice)} {
			response := serveClearJSON(routes, write.method, write.scope+"?"+generation+"expectedAccount="+malformed, write.scopeBody)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("%s with expectedAccount %q: %d %s", write.name, malformed, response.Code, response.Body.String())
			}
		}
		if len(recorder.requests) != 0 || backend.command.Operation != "" {
			t.Fatalf("%s: a refused write reached the plugin: %v %#v", write.name, recorder.operations(), backend.command)
		}
		for _, query := range []string{"expectedAccount=" + alice, ""} {
			response := serveClearJSON(routes, write.method, write.listed+"?"+generation+query, write.listedBody)
			if response.Code >= 300 || len(recorder.requests)+map[bool]int{true: 1}[backend.command.Operation != ""] == 0 {
				t.Fatalf("%s?%s was not forwarded: %d %s", write.name, query, response.Code, response.Body.String())
			}
			recorder.requests, backend.command = nil, releases.Command{}
		}
	}
	// The account sync apply takes it in the body, as before.
	body := syncApply(map[string]any{"kind": "history", "id": fixture.sceneIn.ID}, nil)
	body["expectedAccount"] = bob
	if response := serveClearJSON(routes, http.MethodPost, "/api/v1/account-sync/apply", body); response.Code != http.StatusConflict {
		t.Fatalf("sync apply for another account: %d", response.Code)
	}
}

// Every user-data answer names the account it was made for in Velvet-Account:
// successes including 204s, reads, the status read, 409 user_data_erased, 409
// account_mismatch, and the 428 and 400 of the generation checks.
func TestUserDataAnswersNameTheAccount(t *testing.T) {
	fixture, routes, recorder, _ := clearGenerationRoutes(t)
	alice := accountOf("oidc\x00https://issuer.example\x00alice")
	bob := accountOf("oidc\x00https://issuer.example\x00bob")
	history := "/api/v1/history/" + fixture.sceneIn.ID
	entry := map[string]any{"plays": 1, "watchedSeconds": 1}
	check := func(label string, response *httptest.ResponseRecorder, status int) {
		t.Helper()
		if response.Code != status || response.Header().Get(httpapi.AccountHeader) != alice {
			t.Fatalf("%s: %d %q %s", label, response.Code, response.Header().Get(httpapi.AccountHeader), response.Body.String())
		}
	}
	check("write 204", serveClearJSON(routes, http.MethodPut, history+"?clearGeneration=2", entry), http.StatusNoContent)
	check("read", serveClearJSON(routes, http.MethodGet, "/api/v1/history", nil), http.StatusOK)
	check("status read", serveClearJSON(routes, http.MethodGet, "/api/v1/user-data", nil), http.StatusOK)
	check("erase 204", serveClearJSON(routes, http.MethodDelete, "/api/v1/user-data", nil), http.StatusNoContent)
	check("release following", serveClearJSON(routes, http.MethodGet, "/api/v1/account/release-following", nil), http.StatusOK)
	check("428", serveClearJSON(routes, http.MethodPut, history, entry), http.StatusPreconditionRequired)
	check("400", serveClearJSON(routes, http.MethodPut, history+"?clearGeneration=x", entry), http.StatusBadRequest)
	check("409 account_mismatch", serveClearJSON(routes, http.MethodPut, history+"?clearGeneration=2&expectedAccount="+bob, entry), http.StatusConflict)
	recorder.err = &userdata.ErrCleared{Category: userdata.CategoryHistory, ClearGenerations: forwarderGenerations()}
	check("409 user_data_erased", serveClearJSON(routes, http.MethodPut, history+"?clearGeneration=1", entry), http.StatusConflict)
	recorder.err = nil

	// A principal without an OIDC account (a device token where OIDC is not
	// configured) gets none.
	device := httpapi.Principal{Kind: httpapi.PrincipalDeviceToken, Subject: "living-room", Scopes: []string{"catalog:read"}}
	dependencies := fixture.dependencies()
	dependencies.HomeRails = &userDataForwarder{}
	dependencies.Identity = identityResolverStub{principal: device}
	deviceRoutes := httpapi.NewTestHandler(t, dependencies).Routes()
	response := serveClearJSON(deviceRoutes, http.MethodGet, "/api/v1/user-data", nil)
	if response.Code != http.StatusOK || response.Header().Get(httpapi.AccountHeader) != "" {
		t.Fatalf("a device token: %d %q", response.Code, response.Header().Get(httpapi.AccountHeader))
	}
}
