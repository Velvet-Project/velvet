package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/releases"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// Clear generations: every client write names the
// clear generation of the category it touches; Core requires it, forwards it,
// and reports the account's generations on every user-data answer.

// clearGenerationRoutes serves the account-scope fixture with a recording
// user-data provider and a recording release-following backend.
func clearGenerationRoutes(t *testing.T) (accountScopeFixture, http.Handler, *userDataRecorder, *releaseBackend) {
	t.Helper()
	fixture := newAccountScopeFixture(t)
	recorder := &userDataRecorder{results: map[string]userdata.Result{}}
	backend := &releaseBackend{}
	dependencies := fixture.dependencies()
	dependencies.HomeRails = recorder
	dependencies.Releases = releases.New(backend, backend, "")
	return fixture, httpapi.NewTestHandler(t, dependencies).Routes(), recorder, backend
}

func serveClearJSON(handler http.Handler, method, target string, body any) *httptest.ResponseRecorder {
	var encoded []byte
	if body != nil {
		encoded, _ = json.Marshal(body)
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func decodeAnswer(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	body := map[string]any{}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("answer %d %q: %v", response.Code, response.Body.String(), err)
	}
	return body
}

func accountOf(subject string) string {
	sum := sha256.Sum256([]byte(subject))
	return hex.EncodeToString(sum[:])
}

type checkedWrite struct {
	name, method, path string
	body               map[string]any
}

// checkedWrites are the operations that require clearGeneration, each aimed
// at an item outside the caller's Account Scope and, where the operation takes
// one, made for another account: without the generation check first, each
// would answer 404 or 409.
func checkedWrites(fixture accountScopeFixture, bob string) []checkedWrite {
	hiddenScene := "/api/v1/libraries/" + fixture.hidden.ID + "/scenes/" + fixture.sceneOut.ID
	removal := "?expectedAccount=" + bob
	return []checkedWrite{
		{"putSceneResume", http.MethodPut, hiddenScene + "/resume", map[string]any{"positionMs": 1, "durationMs": 2}},
		{"deleteSceneResume", http.MethodDelete, hiddenScene + "/resume" + removal, nil},
		{"hideContinueItem", http.MethodDelete, "/api/v1/libraries/" + fixture.hidden.ID + "/continue/" + fixture.sceneOut.ID + removal, nil},
		{"putSceneFavorite", http.MethodPut, hiddenScene + "/favorite", nil},
		{"deleteSceneFavorite", http.MethodDelete, hiddenScene + "/favorite" + removal, nil},
		{"putEntityFavorite", http.MethodPut, "/api/v1/favorites/performers/" + fixture.performerOut.ID, map[string]any{"name": "P"}},
		{"deleteEntityFavorite", http.MethodDelete, "/api/v1/favorites/performers/" + fixture.performerOut.ID + removal, nil},
		{"putUserSettings", http.MethodPut, "/api/v1/user-settings/visual", map[string]any{"value": map[string]any{}, "expectedAccount": bob}},
		{"deleteUserSettings", http.MethodDelete, "/api/v1/user-settings/visual" + removal, nil},
		{"putPlaylist", http.MethodPut, "/api/v1/playlists/p1", map[string]any{"name": "P",
			"items": []map[string]any{{"id": "item-1", "sceneId": fixture.sceneOut.ID}}}},
		{"deletePlaylist", http.MethodDelete, "/api/v1/playlists/p1" + removal, nil},
		{"recordViewingHistory", http.MethodPut, "/api/v1/history/" + fixture.sceneOut.ID, map[string]any{"plays": 1, "watchedSeconds": 1}},
		{"removeViewingHistoryEntry", http.MethodDelete, "/api/v1/history/" + fixture.sceneOut.ID + removal, nil},
		{"putRecommendationFeedback", http.MethodPut, "/api/v1/account/recommendation-feedback",
			map[string]any{"action": "dismiss", "kind": "scene", "id": fixture.sceneOut.ID, "libraryId": fixture.hidden.ID}},
		{"follow", http.MethodPut, "/api/v1/account/release-following", map[string]any{"operation": "follow",
			"follow": map[string]any{"libraryId": fixture.hidden.ID, "performerId": fixture.performerOut.ID, "sourceActorId": "AbCd"}}},
		{"unfollow", http.MethodPut, "/api/v1/account/release-following", map[string]any{"operation": "unfollow", "followId": "performer-1"}},
		{"state", http.MethodPut, "/api/v1/account/release-following", map[string]any{"operation": "state", "externalId": "Video1", "state": "wanted"}},
	}
}

func appendQuery(path, query string) string {
	if strings.Contains(path, "?") {
		return path + "&" + query
	}
	return path + "?" + query
}

// A missing clearGeneration answers 428 clear_generation_required and a
// malformed one 400, both before expectedAccount (409), Account Scope (404)
// and the plugin.
func TestCheckedWritesRequireAWellFormedClearGenerationFirst(t *testing.T) {
	fixture, routes, recorder, backend := clearGenerationRoutes(t)
	bob := accountOf("oidc\x00https://issuer.example\x00bob")
	writes := checkedWrites(fixture, bob)
	if len(writes) != 17 {
		t.Fatalf("the plan lists 17 checked writes, got %d", len(writes))
	}
	for _, write := range writes {
		recorder.requests, backend.command = nil, releases.Command{}
		response := serveClearJSON(routes, write.method, write.path, write.body)
		if response.Code != http.StatusPreconditionRequired || apiErrorCode(decodeAnswer(t, response)) != "clear_generation_required" {
			t.Fatalf("%s without a generation: %d %s", write.name, response.Code, response.Body.String())
		}
		for _, malformed := range []string{"clearGeneration=", "clearGeneration=-1", "clearGeneration=%2B1", "clearGeneration=1.5",
			"clearGeneration=1e3", "clearGeneration=abc", "clearGeneration=0x1", "clearGeneration=%201",
			"clearGeneration=1000000000000000", "clearGeneration=1&clearGeneration=1"} {
			response := serveClearJSON(routes, write.method, appendQuery(write.path, malformed), write.body)
			if response.Code != http.StatusBadRequest || apiErrorCode(decodeAnswer(t, response)) != "invalid_request" {
				t.Fatalf("%s with %s: %d %s", write.name, malformed, response.Code, response.Body.String())
			}
		}
		if len(recorder.requests) != 0 || backend.command.Operation != "" {
			t.Fatalf("%s: a write without a valid generation reached the plugin: %v %#v", write.name, recorder.operations(), backend.command)
		}
		// With a well-formed generation the next check answers instead (an
		// unfollow or state change has no account or scope check to fail).
		response = serveClearJSON(routes, write.method, appendQuery(write.path, "clearGeneration=999999999999999"), write.body)
		next := http.StatusNotFound
		if write.name == "unfollow" || write.name == "state" {
			next = http.StatusNoContent
		} else if strings.Contains(write.path, "expectedAccount") || write.body["expectedAccount"] != nil {
			next = http.StatusConflict
		}
		if response.Code != next {
			t.Fatalf("%s with a generation must reach the account or scope check: %d %s", write.name, response.Code, response.Body.String())
		}
	}
}

// Each checked write forwards the generation it was given; clears forward
// none and need none.
func TestCheckedWritesForwardTheirGenerationAndClearsTakeNone(t *testing.T) {
	fixture, routes, recorder, backend := clearGenerationRoutes(t)
	scene := "/api/v1/libraries/" + fixture.listed.ID + "/scenes/" + fixture.sceneIn.ID
	for _, write := range []checkedWrite{
		{userdata.OpPutResume, http.MethodPut, scene + "/resume", map[string]any{"positionMs": 1, "durationMs": 2}},
		{userdata.OpDeleteFavorite, http.MethodDelete, scene + "/favorite", nil},
		{userdata.OpPutHistory, http.MethodPut, "/api/v1/history/" + fixture.sceneIn.ID, map[string]any{"plays": 1, "watchedSeconds": 1}},
		{userdata.OpDeleteSetting, http.MethodDelete, "/api/v1/user-settings/preferences", nil},
		{userdata.OpPutRecommendationFeedback, http.MethodPut, "/api/v1/account/recommendation-feedback",
			map[string]any{"action": "dismiss", "kind": "scene", "id": fixture.sceneIn.ID, "libraryId": fixture.listed.ID}},
	} {
		recorder.requests = nil
		response := serveClearJSON(routes, write.method, write.path+"?clearGeneration=0042", write.body)
		if response.Code >= 300 || len(recorder.requests) != 1 {
			t.Fatalf("%s: %d %s %v", write.name, response.Code, response.Body.String(), recorder.operations())
		}
		sent := recorder.requests[0]
		if sent.Operation != write.name || sent.ClearGeneration == nil || *sent.ClearGeneration != 42 {
			t.Fatalf("%s forwarded %#v", write.name, sent)
		}
		if got := response.Header().Get(userdata.ClearGenerationsHeader); got != forwarderHeader {
			t.Fatalf("%s: header %q", write.name, got)
		}
	}

	for _, clear := range []struct{ name, method, path string }{
		{userdata.OpClearHistory, http.MethodDelete, "/api/v1/history"},
		{userdata.OpClearEntityFavorites, http.MethodDelete, "/api/v1/favorites/tags"},
		{userdata.OpEraseAll, http.MethodDelete, "/api/v1/user-data"},
	} {
		recorder.requests = nil
		response := serveClearJSON(routes, clear.method, clear.path, nil)
		if response.Code != http.StatusNoContent || len(recorder.requests) != 1 || recorder.requests[0].Operation != clear.name ||
			recorder.requests[0].ClearGeneration != nil {
			t.Fatalf("%s: %d %v", clear.name, response.Code, recorder.operations())
		}
		if got := response.Header().Get(userdata.ClearGenerationsHeader); got != forwarderHeader {
			t.Fatalf("%s: a clear's 204 carries the new generations: %q", clear.name, got)
		}
	}

	// A feedback reset and a release-following erase are clears: no
	// generation is needed and none is forwarded.
	recorder.requests = nil
	response := serveClearJSON(routes, http.MethodPut, "/api/v1/account/recommendation-feedback", map[string]any{"action": "reset"})
	if response.Code != http.StatusOK || recorder.requests[0].ClearGeneration != nil {
		t.Fatalf("reset: %d %#v", response.Code, recorder.requests)
	}
	if response := serveClearJSON(routes, http.MethodPut, "/api/v1/account/recommendation-feedback?clearGeneration=x",
		map[string]any{"action": "reset"}); response.Code != http.StatusBadRequest {
		t.Fatalf("a malformed generation is refused even where none is needed: %d", response.Code)
	}
	recorder.requests = nil
	response = serveClearJSON(routes, http.MethodPut, "/api/v1/account/release-following", map[string]any{"operation": "erase"})
	if response.Code != http.StatusNoContent || backend.command.Operation != "erase" || backend.command.ClearGeneration != nil {
		t.Fatalf("erase: %d %#v", response.Code, backend.command)
	}
	// Every release-following.v2 answer carries the generations; the header
	// comes from the answer itself, with no other plugin call.
	if got := response.Header().Get(userdata.ClearGenerationsHeader); got != forwarderHeader || len(recorder.requests) != 0 {
		t.Fatalf("erase header %q after %v", got, recorder.operations())
	}
	recorder.requests = nil
	response = serveClearJSON(routes, http.MethodPut, "/api/v1/account/release-following?clearGeneration=7",
		map[string]any{"operation": "unfollow", "followId": "performer-1"})
	if response.Code != http.StatusNoContent || backend.command.ClearGeneration == nil || *backend.command.ClearGeneration != 7 {
		t.Fatalf("unfollow: %d %#v", response.Code, backend.command)
	}
}

// DELETE /api/v1/user-data clears only the listed categories when categories
// is given; a malformed list is refused before the plugin.
func TestEraseClearsTheListedCategories(t *testing.T) {
	_, routes, recorder, _ := clearGenerationRoutes(t)
	alice := accountOf("oidc\x00https://issuer.example\x00alice")
	response := serveClearJSON(routes, http.MethodDelete, "/api/v1/user-data?categories=history,entity_favorites.tags&expectedAccount="+alice, nil)
	if response.Code != http.StatusNoContent || len(recorder.requests) != 1 {
		t.Fatalf("partial clear: %d %v", response.Code, recorder.operations())
	}
	sent := recorder.requests[0]
	if sent.Operation != userdata.OpClearCategories || strings.Join(sent.Categories, ",") != "history,entity_favorites.tags" ||
		response.Header().Get(userdata.ClearGenerationsHeader) != forwarderHeader {
		t.Fatalf("partial clear forwarded %#v", sent)
	}
	recorder.requests = nil
	for _, query := range []string{"categories=", "categories=history,history", "categories=history,,playlists",
		"categories=playback", "categories=History", "categories=history&categories=playlists", "categories=history,%20playlists"} {
		response := serveClearJSON(routes, http.MethodDelete, "/api/v1/user-data?"+query, nil)
		if response.Code != http.StatusBadRequest || apiErrorCode(decodeAnswer(t, response)) != "invalid_request" {
			t.Fatalf("%s: %d %s", query, response.Code, response.Body.String())
		}
	}
	bob := accountOf("oidc\x00https://issuer.example\x00bob")
	if response := serveClearJSON(routes, http.MethodDelete, "/api/v1/user-data?categories=history&expectedAccount="+bob, nil); response.Code != http.StatusConflict {
		t.Fatalf("a partial clear for another account: %d", response.Code)
	}
	if len(recorder.requests) != 0 {
		t.Fatalf("a refused clear reached the plugin: %v", recorder.operations())
	}
}

// A write the plugin refuses for an earlier generation answers 409
// user_data_erased naming the category and the account's generations, in the
// body and the header.
func TestARefusedWriteAnswersUserDataErased(t *testing.T) {
	fixture, routes, recorder, backend := clearGenerationRoutes(t)
	generations := forwarderGenerations()
	generations[userdata.CategoryHistory] = 5
	recorder.err = &userdata.ErrCleared{Category: userdata.CategoryHistory, ClearGenerations: generations}
	want := `{"resume":0,"scene_favorites":1,"entity_favorites.performers":0,"entity_favorites.studios":0,` +
		`"entity_favorites.tags":0,"playlists":0,"history":5,"settings":0,"recommendation_feedback":0,"release_following":0}`
	header := strings.Replace(forwarderHeader, "history=2", "history=5", 1)
	expect := func(label string, response *httptest.ResponseRecorder, category string) {
		t.Helper()
		if response.Code != http.StatusConflict || response.Header().Get(userdata.ClearGenerationsHeader) != header {
			t.Fatalf("%s: %d %q %s", label, response.Code, response.Header().Get(userdata.ClearGenerationsHeader), response.Body.String())
		}
		var body struct {
			Error struct {
				Code    string `json:"code"`
				Details struct {
					Category         string          `json:"category"`
					ClearGenerations json.RawMessage `json:"clearGenerations"`
				} `json:"details"`
			} `json:"error"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.Error.Code != "user_data_erased" ||
			body.Error.Details.Category != category || string(body.Error.Details.ClearGenerations) != want {
			t.Fatalf("%s: %s", label, response.Body.String())
		}
	}
	expect("history", serveClearJSON(routes, http.MethodPut, "/api/v1/history/"+fixture.sceneIn.ID+"?clearGeneration=2",
		map[string]any{"plays": 1, "watchedSeconds": 1}), userdata.CategoryHistory)
	recorder.results[userdata.OpSyncApply] = userdata.Result{Sync: &userdata.SyncResult{Status: "applied", Revision: syncRevision}}
	expect("sync apply", serveClearJSON(routes, http.MethodPost, "/api/v1/account-sync/apply",
		syncApply(map[string]any{"kind": "history", "id": fixture.sceneIn.ID}, nil)), userdata.CategoryHistory)
	recorder.err = nil
	backend.invokeErr = &userdata.ErrCleared{Category: userdata.CategoryReleaseFollowing, ClearGenerations: generations}
	response := serveClearJSON(routes, http.MethodPut, "/api/v1/account/release-following?clearGeneration=0",
		map[string]any{"operation": "unfollow", "followId": "performer-1"})
	expect("release following", response, userdata.CategoryReleaseFollowing)
}

// The plugin answering ok:false (for example over a missing or corrupt counter
// file) is unavailability, not a refusal: 503 user_data_unavailable with no
// generations in the body or the header, so a client adopts nothing.
func TestAPluginFailureIsNeverAClearRefusal(t *testing.T) {
	fixture, routes, recorder, _ := clearGenerationRoutes(t)
	recorder.err = errors.Join(userdata.ErrUnavailable, userdata.ErrRejected)
	for _, response := range []*httptest.ResponseRecorder{
		serveClearJSON(routes, http.MethodPut, "/api/v1/history/"+fixture.sceneIn.ID+"?clearGeneration=1",
			map[string]any{"plays": 1, "watchedSeconds": 1}),
		serveClearJSON(routes, http.MethodGet, "/api/v1/user-data", nil),
		serveClearJSON(routes, http.MethodDelete, "/api/v1/user-data", nil),
	} {
		body := decodeAnswer(t, response)
		if response.Code != http.StatusServiceUnavailable || apiErrorCode(body) != "user_data_unavailable" ||
			response.Header().Get(userdata.ClearGenerationsHeader) != "" || strings.Contains(response.Body.String(), "clearGenerations") {
			t.Fatalf("%d %q %s", response.Code, response.Header().Get(userdata.ClearGenerationsHeader), response.Body.String())
		}
	}
}

// GET /api/v1/user-data answers the account's clear generations, which a
// client reads at sign-in before its first write.
func TestUserDataStatusAnswersTheClearGenerations(t *testing.T) {
	_, routes, recorder, _ := clearGenerationRoutes(t)
	response := serveClearJSON(routes, http.MethodGet, "/api/v1/user-data", nil)
	if response.Code != http.StatusOK || recorder.requests[0].Operation != userdata.OpGetClearGenerations ||
		response.Header().Get(userdata.ClearGenerationsHeader) != forwarderHeader ||
		response.Header().Get("Cache-Control") != "private, no-store" ||
		strings.TrimSpace(response.Body.String()) != `{"clearGenerations":`+forwarderJSON+`}` {
		t.Fatalf("status: %d %v %s", response.Code, response.Header(), response.Body.String())
	}
	recorder.err = userdata.ErrUpgradeRequired
	response = serveClearJSON(routes, http.MethodGet, "/api/v1/user-data", nil)
	if response.Code != http.StatusServiceUnavailable || apiErrorCode(decodeAnswer(t, response)) != "user_data_upgrade_required" ||
		response.Header().Get(userdata.ClearGenerationsHeader) != "" {
		t.Fatalf("without home-rails.v6: %d %s", response.Code, response.Body.String())
	}
}

// AccountSyncMutation.clearGeneration is required and is the generation of
// the target's category; AccountSyncRead takes none. Every answer carries the
// account's generations.
func TestAccountSyncMutationsCarryTheirGeneration(t *testing.T) {
	fixture, routes, recorder, _ := clearGenerationRoutes(t)
	recorder.results[userdata.OpSyncApply] = userdata.Result{Sync: &userdata.SyncResult{Status: "applied", Revision: syncRevision}}
	recorder.results[userdata.OpSyncGet] = userdata.Result{Sync: &userdata.SyncResult{Status: "read", Revision: syncRevision,
		Value: json.RawMessage(`null`)}}
	target := map[string]any{"kind": "history", "id": fixture.sceneIn.ID}
	bob := accountOf("oidc\x00https://issuer.example\x00bob")

	missing := syncApply(target, nil)
	delete(missing, "clearGeneration")
	missing["expectedAccount"] = bob
	response := serveClearJSON(routes, http.MethodPost, "/api/v1/account-sync/apply", missing)
	if response.Code != http.StatusPreconditionRequired || apiErrorCode(decodeAnswer(t, response)) != "clear_generation_required" {
		t.Fatalf("an apply without a generation: %d %s", response.Code, response.Body.String())
	}
	for _, malformed := range []any{"1", -1, 1.5, nil, true, 1e15, map[string]any{}} {
		body := syncApply(target, nil)
		body["clearGeneration"] = malformed
		if response := serveClearJSON(routes, http.MethodPost, "/api/v1/account-sync/apply", body); response.Code != http.StatusBadRequest {
			t.Fatalf("an apply with generation %#v: %d", malformed, response.Code)
		}
	}
	read := syncRead(target)
	read["clearGeneration"] = 0
	if response := serveClearJSON(routes, http.MethodPost, "/api/v1/account-sync/read", read); response.Code != http.StatusBadRequest {
		t.Fatalf("a read with a generation: %d", response.Code)
	}
	if len(recorder.requests) != 0 {
		t.Fatalf("refused sync requests reached the plugin: %v", recorder.operations())
	}

	body := syncApply(target, nil)
	body["clearGeneration"] = 999999999999999
	response = serveClearJSON(routes, http.MethodPost, "/api/v1/account-sync/apply", body)
	if response.Code != http.StatusOK || *recorder.requests[0].ClearGeneration != 999999999999999 {
		t.Fatalf("apply: %d %s", response.Code, response.Body.String())
	}
	if strings.TrimSpace(response.Body.String()) != `{"status":"applied","revision":"`+syncRevision+`","clearGenerations":`+forwarderJSON+`}` ||
		response.Header().Get(userdata.ClearGenerationsHeader) != forwarderHeader {
		t.Fatalf("apply answer: %s", response.Body.String())
	}
	response = serveClearJSON(routes, http.MethodPost, "/api/v1/account-sync/read", syncRead(target))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"clearGenerations":`+forwarderJSON) ||
		recorder.requests[1].ClearGeneration != nil {
		t.Fatalf("read answer: %d %s", response.Code, response.Body.String())
	}
}

// The generic extension resource endpoint never reaches any resource of the
// user-data plugin (home-rails, release-following, state): under any contract,
// by any method, for any caller, the import included. Only Core's typed
// operations, which carry the clear generation, reach them.
func TestTheGenericResourceEndpointRefusesTheUserDataResources(t *testing.T) {
	registry, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manifest := extensions.Manifest{ID: extensions.UserDataPluginID, Name: "User data", Version: "1.0.0",
		ContractRange: extensions.ContractVersion, Executable: "user-data.wasm",
		Permissions: []extensions.Permission{extensions.PermissionUserData},
		Resources:   []string{extensions.UserDataResource, userdata.ReleaseResource, "state"},
		ResourceContracts: map[string][]string{extensions.UserDataResource: {userdata.ContractV1, userdata.ContractV2,
			userdata.ContractV3, userdata.ContractV4, userdata.ContractV5, userdata.ContractV6}},
		Limits: extensions.Limits{TimeoutSeconds: 5, MaxConcurrentTasks: 1, MaxEventRetries: 3,
			MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20}}
	digest := sha256.Sum256([]byte("user-data"))
	ctx := context.Background()
	if _, err := registry.Install(ctx, extensions.BundledOrigin(), manifest, []byte("wasm"), hex.EncodeToString(digest[:])); err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.Activate(ctx, manifest.ID, hex.EncodeToString(digest[:]), manifest.Permissions); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.CompleteActivation(ctx, manifest.ID); err != nil {
		t.Fatal(err)
	}
	for _, principal := range []httpapi.Principal{alicePrincipal,
		{Kind: httpapi.PrincipalOIDCUser, Issuer: "https://issuer.example", Subject: "admin", Roles: []string{"admin"}}} {
		routes := httpapi.NewTestHandler(t, httpapi.Dependencies{Extensions: registry, Audit: acceptingAuditStore{},
			Identity: identityResolverStub{principal: principal}}).Routes()
		for _, contract := range []string{"home-rails.v1", "home-rails.v2", "home-rails.v3", "home-rails.v4", "home-rails.v5",
			"home-rails.v6", "release-following.v1", "release-following.v2"} {
			for _, payload := range []map[string]any{
				{"contract": contract, "operation": "import", "favorites": []map[string]any{{"libraryId": "library-a", "sceneId": "scene-a",
					"createdAt": "2026-10-01T00:00:00Z"}}},
				{"contract": contract, "operation": "put_history", "at": "2026-11-06T12:00:00Z", "sceneId": "scene-a",
					"history": map[string]any{"plays": 1, "watchedSeconds": 1}},
				{"contract": contract, "operation": "list_history"},
				{"contract": contract, "operation": "follow"},
			} {
				for _, resource := range []string{extensions.UserDataResource, userdata.ReleaseResource} {
					path := "/api/v1/extensions/" + extensions.UserDataPluginID + "/resources/" + resource
					for _, response := range []*httptest.ResponseRecorder{
						serveClearJSON(routes, http.MethodGet, path, nil),
						serveClearJSON(routes, http.MethodPut, path, map[string]any{"payload": payload}),
					} {
						if response.Code != http.StatusBadRequest || apiErrorCode(decodeAnswer(t, response)) != "invalid_extension" {
							t.Fatalf("%s %v: %d %s", resource, payload, response.Code, response.Body.String())
						}
					}
				}
			}
		}
		// The legacy state resource is refused too: its erase could land in
		// the middle of the handoff.
		state := "/api/v1/extensions/" + extensions.UserDataPluginID + "/resources/state"
		for _, response := range []*httptest.ResponseRecorder{
			serveClearJSON(routes, http.MethodGet, state, nil),
			serveClearJSON(routes, http.MethodPut, state, map[string]any{"payload": map[string]any{"operation": "erase", "expectedRevision": 1}}),
			serveClearJSON(routes, http.MethodPut, state, map[string]any{"payload": map[string]any{"operation": "migration_import"}}),
		} {
			if response.Code != http.StatusBadRequest || apiErrorCode(decodeAnswer(t, response)) != "invalid_extension" {
				t.Fatalf("state: %d %s", response.Code, response.Body.String())
			}
		}
	}
}

// Reads carry the header too.
func TestUserDataReadsCarryTheClearGenerationsHeader(t *testing.T) {
	_, routes, _, _ := clearGenerationRoutes(t)
	for _, path := range []string{"/api/v1/history", "/api/v1/playlists", "/api/v1/favorites/tags", "/api/v1/account/recommendation-feedback",
		"/api/v1/continue", "/api/v1/favorites"} {
		response := serveClearJSON(routes, http.MethodGet, path, nil)
		if response.Code != http.StatusOK || response.Header().Get(userdata.ClearGenerationsHeader) != forwarderHeader {
			t.Fatalf("%s: %d %q", path, response.Code, response.Header().Get(userdata.ClearGenerationsHeader))
		}
	}
}
