package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/catalogread"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

func newFinishedRuleHandler(t *testing.T, database *storage.Database, provider *userDataForwarder) http.Handler {
	t.Helper()
	return httpapi.NewTestHandler(t, httpapi.Dependencies{
		HomeRails:    provider,
		Scenes:       database,
		Catalog:      catalogread.New(database),
		Libraries:    database,
		AccountScope: database,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Issuer: "https://issuer.example", Subject: "alice", Roles: []string{"user"}}},
	}).Routes()
}

// Continue reads drop items with a known duration and under five seconds
// remaining. The rest of the page is still returned.
func TestContinueReadDropsFinishedItems(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	other := createHTTPCatalogScene(t, database, library, "other")
	provider := &userDataForwarder{}
	routes := newFinishedRuleHandler(t, database, provider)
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)

	for _, testCase := range []struct {
		name                   string
		positionMS, durationMS int64
		kept                   bool
	}{
		{"4999 ms remaining", 55_001, 60_000, false},
		{"5000 ms remaining", 55_000, 60_000, true},
		{"unknown duration", 0, 0, true},
		{"position at the duration", 60_000, 60_000, false},
		{"position past the duration", 61_000, 60_000, false},
	} {
		provider.result = userdata.Result{Resume: []userdata.Resume{
			{LibraryID: library.ID, SceneID: scene.ID, PositionMS: testCase.positionMS, DurationMS: testCase.durationMS, UpdatedAt: at},
			{LibraryID: library.ID, SceneID: other.ID, PositionMS: 1_000, DurationMS: 60_000, UpdatedAt: at.Add(-time.Minute)},
		}}
		for _, path := range []string{"/api/v1/continue", "/api/v1/libraries/" + library.ID + "/continue"} {
			page := performJSONRequest(t, routes, http.MethodGet, path, nil, http.StatusOK)
			want := []string{other.ID}
			if testCase.kept {
				want = []string{scene.ID, other.ID}
			}
			if got := homeRailSceneIDs(page); strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("%s %s: got %v, want %v", testCase.name, path, got, want)
			}
		}
	}
}

// A fully filtered page still advancing the cursor is covered by the shared
// Home Rails pagination characterization in account_scope_test.go.

// The rule filters only what Core answers. The request sent to the provider is
// byte-for-byte what it would be without the rule: no over-fetch, no new field.
func TestContinueReadRequestBytesUnchanged(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	provider := &userDataForwarder{}
	routes := newFinishedRuleHandler(t, database, provider)
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	provider.result = userdata.Result{HasMore: true, Resume: []userdata.Resume{
		{LibraryID: library.ID, SceneID: scene.ID, PositionMS: 59_000, DurationMS: 60_000, UpdatedAt: at}}}
	page := performJSONRequest(t, routes, http.MethodGet, "/api/v1/libraries/"+library.ID+"/continue?limit=1", nil, http.StatusOK)
	performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/continue?limit=1&cursor="+page["nextCursor"].(string), nil, http.StatusOK)

	want := userdata.Request{Operation: userdata.OpListContinue, Limit: 1, LibraryIDs: []string{library.ID},
		After: &userdata.Cursor{Time: at, SceneID: scene.ID}}
	wantBytes, _ := json.Marshal(want)
	gotBytes, _ := json.Marshal(provider.request)
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Fatalf("provider request changed:\n got %s\nwant %s", gotBytes, wantBytes)
	}

	path := "/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID + "/resume"
	provider.result = userdata.Result{ResumeItem: &userdata.Resume{LibraryID: library.ID, SceneID: scene.ID,
		PositionMS: 59_000, DurationMS: 60_000, UpdatedAt: at}}
	performJSONRequest(t, routes, http.MethodGet, path, nil, http.StatusNotFound)
	wantBytes, _ = json.Marshal(userdata.Request{Operation: userdata.OpGetResume, LibraryID: library.ID, SceneID: scene.ID})
	gotBytes, _ = json.Marshal(provider.request)
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Fatalf("provider resume request changed:\n got %s\nwant %s", gotBytes, wantBytes)
	}
}

// A single-resume read whose only item is finished is absent, exactly as if no
// resume point existed.
func TestSceneResumeReadTreatsFinishedAsAbsent(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	provider := &userDataForwarder{}
	warm := &sourceWarmSpy{}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{
		HomeRails: provider, Scenes: database, Catalog: catalogread.New(database), Libraries: database, AccountScope: database,
		PlaybackPlanner: warm, Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Issuer: "https://issuer.example", Subject: "alice", Roles: []string{"user"}}},
	}).Routes()
	path := "/api/v1/libraries/" + library.ID + "/scenes/" + scene.ID + "/resume"
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)

	for _, testCase := range []struct {
		name                   string
		positionMS, durationMS int64
		status                 int
	}{
		{"4999 ms remaining", 55_001, 60_000, http.StatusNotFound},
		{"position at the duration", 60_000, 60_000, http.StatusNotFound},
		{"position past the duration", 61_000, 60_000, http.StatusNotFound},
		{"5000 ms remaining", 55_000, 60_000, http.StatusOK},
		{"unknown duration", 0, 0, http.StatusOK},
	} {
		provider.result = userdata.Result{ResumeItem: &userdata.Resume{LibraryID: library.ID, SceneID: scene.ID,
			PositionMS: testCase.positionMS, DurationMS: testCase.durationMS, UpdatedAt: at}}
		warm.opens = 0
		body := performJSONRequest(t, routes, http.MethodGet, path, nil, testCase.status)
		if testCase.status == http.StatusOK && testCase.positionMS > 0 {
			if warm.opens != 1 || warm.position != testCase.positionMS {
				t.Fatal("resume did not warm the saved position")
			}
		} else if warm.opens != 0 {
			t.Fatal("unexpected warmup")
		}
		if testCase.status == http.StatusNotFound && apiErrorCode(body) != "resume_not_found" {
			t.Fatalf("%s: a finished resume point must read as absent: %#v", testCase.name, body)
		}
		if testCase.status == http.StatusOK && body["positionMs"] != float64(testCase.positionMS) {
			t.Fatalf("%s: an unfinished resume point must be returned unchanged: %#v", testCase.name, body)
		}
	}
}

// Finishing a scene never removes it from Favorites, even when the provider's
// Continue answer for the same scene is finished.
func TestFinishedRuleNeverRemovesFavorite(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	provider := &userDataForwarder{}
	routes := newFinishedRuleHandler(t, database, provider)
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)

	provider.result = userdata.Result{Resume: []userdata.Resume{
		{LibraryID: library.ID, SceneID: scene.ID, PositionMS: 60_000, DurationMS: 60_000, UpdatedAt: at}}}
	if page := performJSONRequest(t, routes, http.MethodGet, "/api/v1/continue", nil, http.StatusOK); len(homeRailSceneIDs(page)) != 0 {
		t.Fatalf("the finished scene must leave Continue: %#v", page)
	}
	provider.result = userdata.Result{Favorites: []userdata.Favorite{
		{LibraryID: library.ID, SceneID: scene.ID, CreatedAt: at}}}
	for _, path := range []string{"/api/v1/favorites", "/api/v1/libraries/" + library.ID + "/favorites"} {
		page := performJSONRequest(t, routes, http.MethodGet, path, nil, http.StatusOK)
		if ids := homeRailSceneIDs(page); len(ids) != 1 || ids[0] != scene.ID {
			t.Fatalf("%s: the finished scene must stay a favorite: %#v", path, page)
		}
	}
	if provider.request.Operation != userdata.OpListFavorites {
		t.Fatalf("favorites must not consult resume data: %#v", provider.request)
	}
}

// Sync reads stay raw: a finished resume value passes through unchanged.
func TestAccountSyncReadKeepsFinishedResumeRaw(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	revision := "v1:" + strings.Repeat("a", 32) + ":" + strings.Repeat("b", 64)
	raw := json.RawMessage(`{"positionMs":59000,"durationMs":60000}`)
	provider := &userDataForwarder{result: userdata.Result{Sync: &userdata.SyncResult{
		Status: "read", Revision: revision, Value: raw}}}
	routes := newFinishedRuleHandler(t, database, provider)
	body := performJSONRequest(t, routes, http.MethodPost, "/api/v1/account-sync/read",
		map[string]any{"target": map[string]any{"kind": "resume", "id": scene.ID, "libraryId": library.ID}}, http.StatusOK)
	value, _ := body["value"].(map[string]any)
	if body["status"] != "read" || body["revision"] != revision || len(value) != 2 ||
		value["positionMs"] != float64(59_000) || value["durationMs"] != float64(60_000) {
		t.Fatalf("sync must return the finished resume value unchanged: %#v", body)
	}
}

func TestMergedFilmSurvivesPersonalReads(t *testing.T) {
	db, lib, first := createHTTPCatalogFixture(t)
	second := createHTTPCatalogScene(t, db, lib, "Another encode")
	aliases := []storage.CreateExternalAliasParams{{Namespace: "stashdb", ExternalID: "version-test"}}
	for _, id := range []string{first.ID, second.ID} {
		if _, err := db.UpdateScene(context.Background(), id, storage.UpdateSceneParams{Title: "Two copies", Actor: "operator", Aliases: &aliases}); err != nil {
			t.Fatal(err)
		}
	}
	provider := &userDataForwarder{}
	routes := newFinishedRuleHandler(t, db, provider)
	now := time.Now().UTC()
	provider.result = userdata.Result{Favorites: []userdata.Favorite{{LibraryID: lib.ID, SceneID: second.ID, CreatedAt: now}, {LibraryID: lib.ID, SceneID: first.ID, CreatedAt: now.Add(-time.Minute)}}}
	ids := homeRailSceneIDs(performJSONRequest(t, routes, http.MethodGet, "/api/v1/favorites", nil, http.StatusOK))
	if len(ids) != 1 || ids[0] != first.ID {
		t.Fatalf("favorites: %v", ids)
	}
	saved := userdata.Resume{LibraryID: lib.ID, SceneID: second.ID, PositionMS: 12000, DurationMS: 60000, UpdatedAt: now}
	provider.result = userdata.Result{Resume: []userdata.Resume{saved}}
	ids = homeRailSceneIDs(performJSONRequest(t, routes, http.MethodGet, "/api/v1/continue", nil, http.StatusOK))
	if len(ids) != 1 || ids[0] != first.ID {
		t.Fatalf("continue: %v", ids)
	}
	finished := saved
	finished.SceneID = first.ID
	finished.PositionMS = 59999
	finished.UpdatedAt = now.Add(time.Minute)
	provider.result = userdata.Result{Resume: []userdata.Resume{finished, saved}}
	if got := homeRailSceneIDs(performJSONRequest(t, routes, http.MethodGet, "/api/v1/continue", nil, http.StatusOK)); len(got) != 0 {
		t.Fatalf("finished film resurfaced: %v", got)
	}
	provider.result = userdata.Result{ResumeItem: &saved}
	body := performJSONRequest(t, routes, http.MethodGet, "/api/v1/libraries/"+lib.ID+"/scenes/"+first.ID+"/resume", nil, http.StatusOK)
	if provider.request.SceneID != second.ID || body["positionMs"] != float64(12000) {
		t.Fatal("original resume key was not read")
	}
}
