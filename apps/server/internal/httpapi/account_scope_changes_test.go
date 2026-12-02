package httpapi_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/releases"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// Account Scope changes: a change naming a scene or catalog entity
// the caller cannot list answers exactly as it would for an id that names
// nothing, and never reaches the plugin. In-scope changes reach the plugin
// byte for byte as before.

// missingID is well formed and names nothing.
const missingID = "00000000-0000-4000-8000-000000000000"

// userDataRecorder records every operation forwarded in one request and
// answers each from results.
type userDataRecorder struct {
	userDataForwarder
	requests []userdata.Request
	results  map[string]userdata.Result
}

func (store *userDataRecorder) Invoke(ctx context.Context, subject, role string, request userdata.Request) (userdata.Result, error) {
	store.requests = append(store.requests, request)
	store.userDataForwarder.result = store.results[request.Operation]
	return store.userDataForwarder.Invoke(ctx, subject, role, request)
}

func (store *userDataRecorder) operations() []string {
	operations := []string{}
	for _, request := range store.requests {
		operations = append(operations, request.Operation)
	}
	return operations
}

func (fixture accountScopeFixture) recordedRoutes(t *testing.T) (http.Handler, *userDataRecorder) {
	recorder := &userDataRecorder{results: map[string]userdata.Result{}}
	dependencies := fixture.dependencies()
	dependencies.HomeRails = recorder
	return httpapi.NewTestHandler(t, dependencies).Routes(), recorder
}

// expectIndistinguishable asserts the out-of-scope and missing answers share
// status, code and message (the request id differs per request).
func expectIndistinguishable(t *testing.T, label string, outOfScope, missing map[string]any, code string) {
	t.Helper()
	out, _ := outOfScope["error"].(map[string]any)
	gone, _ := missing["error"].(map[string]any)
	if out["code"] != code || out["code"] != gone["code"] || out["message"] != gone["message"] {
		t.Fatalf("%s: out-of-scope answer %#v must match the missing-id answer %#v (code %s)", label, outOfScope, missing, code)
	}
}

func TestAccountScopeRefusesOutOfScopeChanges(t *testing.T) {
	fixture := newAccountScopeFixture(t)
	routes, recorder := fixture.recordedRoutes(t)
	at := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	playlist := func(sceneID string) map[string]any {
		return map[string]any{"name": "Mixed", "items": []map[string]any{{"id": "new-item", "sceneId": sceneID}}}
	}
	feedback := func(kind, id, library string) map[string]any {
		action := "less"
		if kind == "scene" {
			action = "dismiss"
		}
		return map[string]any{"action": action, "kind": kind, "id": id, "libraryId": library}
	}
	recorder.results[userdata.OpPutPlaylist] = userdata.Result{Playlist: &userdata.Playlist{ID: "p1", Name: "Mixed", CreatedAt: at, UpdatedAt: at,
		Items: []userdata.PlaylistItem{{ID: "new-item", SceneID: fixture.sceneIn.ID, AddedAt: at}}}}
	recorder.results[userdata.OpPutRating] = userdata.Result{RatingItem: &userdata.SceneRating{
		LibraryID: fixture.listed.ID, SceneID: fixture.sceneIn.ID, Value: 4, UpdatedAt: at}}

	for _, testCase := range []struct {
		name, method           string
		inPath, outPath, gone  string
		inBody, outBody, goneB any
		inStatus               int
		code                   string
	}{
		{name: "record history", method: http.MethodPut,
			inPath: "/api/v1/history/" + fixture.sceneIn.ID, outPath: "/api/v1/history/" + fixture.sceneOut.ID, gone: "/api/v1/history/" + missingID,
			inBody: map[string]any{"plays": 1, "watchedSeconds": 12}, inStatus: http.StatusNoContent, code: "scene_not_found"},
		{name: "favorite performer", method: http.MethodPut,
			inPath: "/api/v1/favorites/performers/" + fixture.performerIn.ID, outPath: "/api/v1/favorites/performers/" + fixture.performerOut.ID,
			gone: "/api/v1/favorites/performers/" + missingID, inBody: map[string]any{"name": "Performer"}, inStatus: http.StatusNoContent,
			code: "catalog_entity_not_found"},
		{name: "scene feedback", method: http.MethodPut, inPath: "/api/v1/account/recommendation-feedback",
			inBody: feedback("scene", fixture.sceneIn.ID, fixture.listed.ID), outBody: feedback("scene", fixture.sceneOut.ID, fixture.hidden.ID),
			goneB: feedback("scene", missingID, fixture.listed.ID), inStatus: http.StatusOK, code: "scene_not_found"},
		{name: "scene feedback naming a listed library", method: http.MethodPut, inPath: "/api/v1/account/recommendation-feedback",
			inBody: feedback("scene", fixture.sceneIn.ID, fixture.listed.ID), outBody: feedback("scene", fixture.sceneOut.ID, fixture.listed.ID),
			goneB: feedback("scene", missingID, fixture.hidden.ID), inStatus: http.StatusOK, code: "scene_not_found"},
		{name: "entity feedback", method: http.MethodPut, inPath: "/api/v1/account/recommendation-feedback",
			inBody: feedback("studio", fixture.studioIn.ID, fixture.listed.ID), outBody: feedback("tag", fixture.tagOut.ID, fixture.hidden.ID),
			goneB: feedback("tag", missingID, fixture.listed.ID), inStatus: http.StatusOK, code: "catalog_entity_not_found"},
		{name: "add to playlist", method: http.MethodPut, inPath: "/api/v1/playlists/p1",
			inBody: playlist(fixture.sceneIn.ID), outBody: playlist(fixture.sceneOut.ID), goneB: playlist(missingID),
			inStatus: http.StatusOK, code: "scene_not_found"},
		{name: "resume in an unlisted library", method: http.MethodPut,
			inPath:  "/api/v1/libraries/" + fixture.listed.ID + "/scenes/" + fixture.sceneIn.ID + "/resume",
			outPath: "/api/v1/libraries/" + fixture.hidden.ID + "/scenes/" + fixture.sceneOut.ID + "/resume",
			gone:    "/api/v1/libraries/" + missingID + "/scenes/" + fixture.sceneOut.ID + "/resume",
			inBody:  map[string]any{"positionMs": 1000, "durationMs": 60000}, inStatus: http.StatusNoContent, code: "library_not_found"},
		{name: "favorite in an unlisted library", method: http.MethodPut,
			inPath:   "/api/v1/libraries/" + fixture.listed.ID + "/scenes/" + fixture.sceneIn.ID + "/favorite",
			outPath:  "/api/v1/libraries/" + fixture.hidden.ID + "/scenes/" + fixture.sceneOut.ID + "/favorite",
			gone:     "/api/v1/libraries/" + missingID + "/scenes/" + fixture.sceneOut.ID + "/favorite",
			inStatus: http.StatusNoContent, code: "library_not_found"},
		{name: "remove resume in an unlisted library", method: http.MethodDelete,
			inPath:   "/api/v1/libraries/" + fixture.listed.ID + "/scenes/" + fixture.sceneIn.ID + "/resume",
			outPath:  "/api/v1/libraries/" + fixture.hidden.ID + "/scenes/" + fixture.sceneOut.ID + "/resume",
			gone:     "/api/v1/libraries/" + missingID + "/scenes/" + fixture.sceneOut.ID + "/resume",
			inStatus: http.StatusNoContent, code: "library_not_found"},
		{name: "rate in an unlisted library", method: http.MethodPut,
			inPath:  "/api/v1/libraries/" + fixture.listed.ID + "/scenes/" + fixture.sceneIn.ID + "/rating",
			outPath: "/api/v1/libraries/" + fixture.hidden.ID + "/scenes/" + fixture.sceneOut.ID + "/rating",
			gone:    "/api/v1/libraries/" + missingID + "/scenes/" + fixture.sceneOut.ID + "/rating",
			inBody:  map[string]any{"rating": 4}, inStatus: http.StatusOK, code: "library_not_found"},
		{name: "remove rating in an unlisted library", method: http.MethodDelete,
			inPath:   "/api/v1/libraries/" + fixture.listed.ID + "/scenes/" + fixture.sceneIn.ID + "/rating",
			outPath:  "/api/v1/libraries/" + fixture.hidden.ID + "/scenes/" + fixture.sceneOut.ID + "/rating",
			gone:     "/api/v1/libraries/" + missingID + "/scenes/" + fixture.sceneOut.ID + "/rating",
			inStatus: http.StatusNoContent, code: "library_not_found"},
		{name: "remove favorite in an unlisted library", method: http.MethodDelete,
			inPath:   "/api/v1/libraries/" + fixture.listed.ID + "/scenes/" + fixture.sceneIn.ID + "/favorite",
			outPath:  "/api/v1/libraries/" + fixture.hidden.ID + "/scenes/" + fixture.sceneOut.ID + "/favorite",
			gone:     "/api/v1/libraries/" + missingID + "/scenes/" + fixture.sceneOut.ID + "/favorite",
			inStatus: http.StatusNoContent, code: "library_not_found"},
	} {
		outPath, gonePath, outBody, goneBody := testCase.outPath, testCase.gone, testCase.outBody, testCase.goneB
		if outPath == "" {
			outPath, gonePath = testCase.inPath, testCase.inPath
		}
		if outBody == nil {
			outBody, goneBody = testCase.inBody, testCase.inBody
		}

		recorder.requests = nil
		outOfScope := performJSONRequest(t, routes, testCase.method, withGeneration(outPath), outBody, http.StatusNotFound)
		missing := performJSONRequest(t, routes, testCase.method, withGeneration(gonePath), goneBody, http.StatusNotFound)
		expectIndistinguishable(t, testCase.name, outOfScope, missing, testCase.code)
		// A playlist edit naming an out-of-scope scene reads the stored
		// playlist (by playlist id only) to look for echoed entries; nothing
		// carrying the refused id is ever sent.
		for _, sent := range recorder.requests {
			if sent.Operation != userdata.OpGetPlaylist {
				t.Fatalf("%s: a refused change must not reach the plugin: %v", testCase.name, recorder.operations())
			}
		}
		recorder.requests = nil

		performJSONRequest(t, routes, testCase.method, withGeneration(testCase.inPath), testCase.inBody, testCase.inStatus)
		if len(recorder.requests) != 1 {
			t.Fatalf("%s: an in-scope change sends exactly one operation: %v", testCase.name, recorder.operations())
		}
	}
}

// An in-scope change reaches the plugin exactly as it did before Account
// Scope checked changes.
func TestAccountScopeForwardsInScopeChangesUnchanged(t *testing.T) {
	fixture := newAccountScopeFixture(t)
	routes, recorder := fixture.recordedRoutes(t)

	performJSONRequest(t, routes, http.MethodPut, withGeneration("/api/v1/favorites/performers/"+fixture.performerIn.ID),
		map[string]any{"name": "Performer", "imageUrl": "https://example.test/p.jpg"}, http.StatusNoContent)
	got := recorder.requests[0]
	expectProviderRequest(t, "entity favorite", got, userdata.Request{Operation: userdata.OpPutEntityFavorite, At: got.At, ClearGeneration: zeroGeneration(),
		Kind: "performers", EntityID: fixture.performerIn.ID, Name: "Performer", ImageURL: "https://example.test/p.jpg"})

	recorder.requests = nil
	performJSONRequest(t, routes, http.MethodPut, withGeneration("/api/v1/history/"+fixture.sceneIn.ID),
		map[string]any{"plays": 2, "watchedSeconds": 30}, http.StatusNoContent)
	got = recorder.requests[0]
	expectProviderRequest(t, "history", got, userdata.Request{Operation: userdata.OpPutHistory, At: got.At, ClearGeneration: zeroGeneration(),
		SceneID: fixture.sceneIn.ID, History: &userdata.HistoryInput{Plays: 2, WatchedSeconds: 30}})

	recorder.requests = nil
	performJSONRequest(t, routes, http.MethodPut, withGeneration("/api/v1/playlists/p1"), map[string]any{"name": "Mine",
		"items": []map[string]any{{"id": "a", "sceneId": fixture.sceneIn.ID}, {"id": "b", "sceneId": fixture.sceneOther.ID}}}, http.StatusOK)
	got = recorder.requests[0]
	expectProviderRequest(t, "playlist", recorder.requests, []userdata.Request{{Operation: userdata.OpPutPlaylist, At: got.At, ClearGeneration: zeroGeneration(),
		PlaylistID: "p1", Playlist: &userdata.PlaylistInput{Name: "Mine", Items: []userdata.PlaylistItemInput{
			{ID: "a", SceneID: fixture.sceneIn.ID}, {ID: "b", SceneID: fixture.sceneOther.ID}}}}})
}

// A rating naming a scene that lives in another library reads as a missing
// scene and never reaches the plugin.
func TestAccountScopeRefusesRatingASceneFromAnotherLibrary(t *testing.T) {
	fixture := newAccountScopeFixture(t)
	routes, recorder := fixture.recordedRoutes(t)
	path := "/api/v1/libraries/" + fixture.listed.ID + "/scenes/" + fixture.sceneOut.ID + "/rating"
	body := performJSONRequest(t, routes, http.MethodPut, withGeneration(path), map[string]any{"rating": 4}, http.StatusNotFound)
	if apiErrorCode(body) != "scene_not_found" || len(recorder.requests) != 0 {
		t.Fatalf("a scene from another library: %#v, plugin saw %v", body, recorder.operations())
	}
}

// An Unavailable Entry the client echoes back (an entry already stored in the
// playlist, unchanged) is accepted and forwarded in order; only a newly named
// out-of-scope scene is refused.
func TestAccountScopeAcceptsEchoedPlaylistEntries(t *testing.T) {
	fixture := newAccountScopeFixture(t)
	routes, recorder := fixture.recordedRoutes(t)
	at := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	stored := &userdata.Playlist{ID: "p1", Name: "Mixed", CreatedAt: at, UpdatedAt: at, Items: []userdata.PlaylistItem{
		{ID: "hidden-item", SceneID: fixture.sceneOut.ID, AddedAt: at}, {ID: "listed-item", SceneID: fixture.sceneIn.ID, AddedAt: at}}}
	recorder.results[userdata.OpGetPlaylist] = userdata.Result{Playlist: stored}
	recorder.results[userdata.OpPutPlaylist] = userdata.Result{Playlist: stored}

	items := []map[string]any{{"id": "listed-item", "sceneId": fixture.sceneIn.ID}, {"id": "hidden-item", "sceneId": fixture.sceneOut.ID}}
	performJSONRequest(t, routes, http.MethodPut, withGeneration("/api/v1/playlists/p1"), map[string]any{"name": "Reordered", "items": items}, http.StatusOK)
	if ops := recorder.operations(); len(ops) != 2 || ops[0] != userdata.OpGetPlaylist || ops[1] != userdata.OpPutPlaylist {
		t.Fatalf("an edit with an echoed entry reads the playlist, then saves it: %v", ops)
	}
	put := recorder.requests[1]
	expectProviderRequest(t, "echoed playlist", put, userdata.Request{Operation: userdata.OpPutPlaylist, At: put.At, PlaylistID: "p1", ClearGeneration: zeroGeneration(),
		Playlist: &userdata.PlaylistInput{Name: "Reordered", Items: []userdata.PlaylistItemInput{
			{ID: "listed-item", SceneID: fixture.sceneIn.ID}, {ID: "hidden-item", SceneID: fixture.sceneOut.ID}}}})

	recorder.requests = nil
	items = append(items, map[string]any{"id": "smuggled", "sceneId": fixture.sceneOut.ID})
	body := performJSONRequest(t, routes, http.MethodPut, withGeneration("/api/v1/playlists/p1"), map[string]any{"name": "Reordered", "items": items}, http.StatusNotFound)
	if apiErrorCode(body) != "scene_not_found" {
		t.Fatalf("a newly named out-of-scope scene must read as missing: %#v", body)
	}
	if ops := recorder.operations(); len(ops) != 1 || ops[0] != userdata.OpGetPlaylist {
		t.Fatalf("a refused playlist edit must not be saved: %v", ops)
	}
}

func TestAccountScopeRefusesOutOfScopeReleaseFollows(t *testing.T) {
	fixture := newAccountScopeFixture(t)
	backend := &releaseBackend{}
	dependencies := fixture.dependencies()
	dependencies.Releases = releases.New(backend, backend, "")
	routes := httpapi.NewTestHandler(t, dependencies).Routes()
	follow := func(library, performer string) map[string]any {
		return map[string]any{"operation": "follow", "follow": map[string]any{"libraryId": library, "performerId": performer, "sourceActorId": "AbCd"}}
	}

	for _, testCase := range []struct {
		name       string
		outOfScope map[string]any
	}{
		{"performer in an unlisted library", follow(fixture.hidden.ID, fixture.performerOut.ID)},
		{"unlisted performer named under a listed library", follow(fixture.listed.ID, fixture.performerOut.ID)},
	} {
		backend.command = releases.Command{}
		outOfScope := performJSONRequest(t, routes, http.MethodPut, withGeneration("/api/v1/account/release-following"), testCase.outOfScope, http.StatusNotFound)
		missing := performJSONRequest(t, routes, http.MethodPut, withGeneration("/api/v1/account/release-following"), follow(fixture.listed.ID, missingID), http.StatusNotFound)
		expectIndistinguishable(t, testCase.name, outOfScope, missing, "catalog_entity_not_found")
		if backend.command.Operation != "" {
			t.Fatalf("%s: a refused follow must not reach the plugin: %#v", testCase.name, backend.command)
		}
	}

	performJSONRequest(t, routes, http.MethodPut, withGeneration("/api/v1/account/release-following"), follow(fixture.listed.ID, fixture.performerIn.ID), http.StatusNoContent)
	expectProviderRequest(t, "follow", backend.command, releases.Command{Operation: "follow", At: backend.command.At, ClearGeneration: zeroGeneration(),
		Follow: &releases.Follow{ID: fixture.performerIn.ID, LibraryID: fixture.listed.ID, PerformerID: fixture.performerIn.ID,
			Name: fixture.performerIn.Name, SourceActorID: "AbCd"}})

	body := performJSONRequest(t, routes, http.MethodPut, withGeneration("/api/v1/account/release-following"), follow(fixture.listed.ID, fixture.studioIn.ID), http.StatusBadRequest)
	if apiErrorCode(body) != "invalid_performer" {
		t.Fatalf("an in-scope entity that is not a performer is still invalid: %#v", body)
	}
}

// failingScopeLookups fails every bulk lookup.
type failingScopeLookups struct{}

func (failingScopeLookups) SceneLibraries(context.Context, []string) (map[string]string, error) {
	return nil, errors.New("database down")
}

func (failingScopeLookups) CatalogEntityLibraries(context.Context, []string) (map[string]string, error) {
	return nil, errors.New("database down")
}

func (failingScopeLookups) CanonicalSceneIDs(context.Context, []string) (map[string]string, error) {
	return nil, errors.New("database down")
}

// A failed scope lookup fails the change closed with 500, before the plugin
// is invoked.
func TestAccountScopeChangeLookupFailureFailsClosed(t *testing.T) {
	fixture := newAccountScopeFixture(t)
	recorder := &userDataRecorder{results: map[string]userdata.Result{}}
	backend := &releaseBackend{}
	dependencies := fixture.dependencies()
	dependencies.HomeRails, dependencies.AccountScope = recorder, failingScopeLookups{}
	dependencies.Releases = releases.New(backend, backend, "")
	routes := httpapi.NewTestHandler(t, dependencies).Routes()

	for _, change := range []struct {
		path string
		body any
	}{
		{"/api/v1/history/" + fixture.sceneIn.ID, map[string]any{"plays": 1, "watchedSeconds": 1}},
		{"/api/v1/favorites/tags/" + fixture.tagOut.ID, map[string]any{"name": "Tag"}},
		{"/api/v1/account/release-following", map[string]any{"operation": "follow", "follow": map[string]any{
			"libraryId": fixture.listed.ID, "performerId": fixture.performerIn.ID, "sourceActorId": "AbCd"}}},
	} {
		body := performJSONRequest(t, routes, http.MethodPut, withGeneration(change.path), change.body, http.StatusInternalServerError)
		if apiErrorCode(body) != "internal_error" {
			t.Fatalf("%s: %#v", change.path, body)
		}
	}
	if len(recorder.requests) != 0 || backend.command.Operation != "" {
		t.Fatalf("a failed scope lookup must not reach the plugin: %v %#v", recorder.operations(), backend.command)
	}
}

// Clients send an Unavailable Entry back by its id alone. Core
// restores its stored scene before forwarding, so the plugin receives every
// entry, in order, exactly as it always has; the answer marks the entry
// unavailable again. An id-only entry the playlist does not hold is a
// malformed edit and never reaches the plugin as a save.
func TestAccountScopeRestoresIDOnlyPlaylistEntries(t *testing.T) {
	fixture := newAccountScopeFixture(t)
	routes, recorder := fixture.recordedRoutes(t)
	at := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	stored := &userdata.Playlist{ID: "p1", Name: "Mixed", CreatedAt: at, UpdatedAt: at, Items: []userdata.PlaylistItem{
		{ID: "hidden-item", SceneID: fixture.sceneOut.ID, AddedAt: at}, {ID: "listed-item", SceneID: fixture.sceneIn.ID, AddedAt: at}}}
	saved := &userdata.Playlist{ID: "p1", Name: "Reordered", CreatedAt: at, UpdatedAt: at, Items: []userdata.PlaylistItem{
		{ID: "listed-item", SceneID: fixture.sceneIn.ID, AddedAt: at}, {ID: "hidden-item", SceneID: fixture.sceneOut.ID, AddedAt: at}}}
	recorder.results[userdata.OpGetPlaylist] = userdata.Result{Playlist: stored}
	recorder.results[userdata.OpPutPlaylist] = userdata.Result{Playlist: saved}

	items := []map[string]any{{"id": "listed-item", "sceneId": fixture.sceneIn.ID}, {"id": "hidden-item"}}
	body := performJSONRequest(t, routes, http.MethodPut, withGeneration("/api/v1/playlists/p1"), map[string]any{"name": "Reordered", "items": items}, http.StatusOK)
	if ops := recorder.operations(); len(ops) != 2 || ops[0] != userdata.OpGetPlaylist || ops[1] != userdata.OpPutPlaylist {
		t.Fatalf("an edit echoing an entry by id reads the playlist once, then saves it: %v", ops)
	}
	put := recorder.requests[1]
	expectProviderRequest(t, "restored playlist", put, userdata.Request{Operation: userdata.OpPutPlaylist, At: put.At, PlaylistID: "p1", ClearGeneration: zeroGeneration(),
		Playlist: &userdata.PlaylistInput{Name: "Reordered", Items: []userdata.PlaylistItemInput{
			{ID: "listed-item", SceneID: fixture.sceneIn.ID}, {ID: "hidden-item", SceneID: fixture.sceneOut.ID}}}})
	answered := body["items"].([]any)
	if len(answered) != 2 || answered[1].(map[string]any)["unavailable"] != true || answered[1].(map[string]any)["sceneId"] != nil ||
		answered[0].(map[string]any)["sceneId"] != fixture.sceneIn.ID {
		t.Fatalf("the saved playlist answers its Unavailable Entry as unavailable, in order: %#v", answered)
	}

	recorder.requests = nil
	items = append(items, map[string]any{"id": "never-stored"})
	body = performJSONRequest(t, routes, http.MethodPut, withGeneration("/api/v1/playlists/p1"), map[string]any{"name": "Reordered", "items": items}, http.StatusBadRequest)
	if apiErrorCode(body) != "invalid_request" {
		t.Fatalf("an id-only entry the playlist does not hold is malformed: %#v", body)
	}
	if ops := recorder.operations(); len(ops) != 1 || ops[0] != userdata.OpGetPlaylist {
		t.Fatalf("a malformed playlist edit must not be saved: %v", ops)
	}
}
