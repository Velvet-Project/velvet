package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/catalogread"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/recommendations"
	"github.com/Velvet-Project/velvet-server/internal/releases"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// Account Scope: every person-scoped read answers only items in the
// libraries the caller can currently list. Core filters the plugin's answer by
// scene or entity lookup; the plugin request never changes.

// listedLibraries is what one caller can list: every stored library except
// hidden. Scenes and entities in the hidden library still exist.
type listedLibraries struct {
	*storage.Database
	hidden string
}

func (libraries listedLibraries) ListLibraries(ctx context.Context) ([]storage.Library, error) {
	all, err := libraries.Database.ListLibraries(ctx)
	listed := make([]storage.Library, 0, len(all))
	for _, library := range all {
		if library.ID != libraries.hidden {
			listed = append(listed, library)
		}
	}
	return listed, err
}

type accountScopeFixture struct {
	t                      *testing.T
	database               *storage.Database
	listed, hidden         storage.Library
	sceneIn, sceneOut      storage.Scene
	sceneOther             storage.Scene
	performerIn            storage.CatalogEntity
	performerOut, studioIn storage.CatalogEntity
	tagOut                 storage.CatalogEntity
	provider               *userDataForwarder
}

func newAccountScopeFixture(t *testing.T) accountScopeFixture {
	t.Helper()
	database, listed, sceneIn := createHTTPCatalogFixture(t)
	hidden, err := database.CreateLibrary(context.Background(), storage.CreateLibraryParams{Name: "Not listable"})
	if err != nil {
		t.Fatal(err)
	}
	fixture := accountScopeFixture{t: t, database: database, listed: listed, hidden: hidden, sceneIn: sceneIn,
		sceneOut: createHTTPCatalogScene(t, database, hidden, "hidden"), provider: &userDataForwarder{},
		sceneOther: createHTTPCatalogScene(t, database, listed, "other")}
	fixture.performerIn = fixture.entity(listed, storage.CatalogEntityPerformer, "Listed performer")
	fixture.performerOut = fixture.entity(hidden, storage.CatalogEntityPerformer, "Hidden performer")
	fixture.studioIn = fixture.entity(listed, storage.CatalogEntityStudio, "Listed studio")
	fixture.tagOut = fixture.entity(hidden, storage.CatalogEntityTag, "Hidden tag")
	return fixture
}

func (fixture accountScopeFixture) entity(library storage.Library, kind storage.CatalogEntityKind, name string) storage.CatalogEntity {
	fixture.t.Helper()
	entity, err := fixture.database.CreateCatalogEntity(context.Background(), storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: kind, Name: name})
	if err != nil {
		fixture.t.Fatal(err)
	}
	return entity
}

func (fixture accountScopeFixture) dependencies() httpapi.Dependencies {
	return httpapi.Dependencies{HomeRails: fixture.provider, Scenes: fixture.database, Entities: fixture.database,
		Catalog: catalogread.New(fixture.database), Libraries: listedLibraries{fixture.database, fixture.hidden.ID},
		AccountScope: fixture.database, Identity: identityResolverStub{principal: alicePrincipal}}
}

func (fixture accountScopeFixture) routes() http.Handler {
	return httpapi.NewTestHandler(fixture.t, fixture.dependencies()).Routes()
}

// expectProviderRequest asserts the plugin received exactly want, byte for byte.
func expectProviderRequest(t *testing.T, label string, got, want any) {
	t.Helper()
	gotBytes, _ := json.Marshal(got)
	wantBytes, _ := json.Marshal(want)
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Fatalf("%s: provider request changed:\n got %s\nwant %s", label, gotBytes, wantBytes)
	}
}

func listedIDs(t *testing.T, page map[string]any, field string) []string {
	t.Helper()
	ids := []string{}
	for _, raw := range page["items"].([]any) {
		ids = append(ids, raw.(map[string]any)[field].(string))
	}
	return ids
}

func TestAccountScopeFiltersViewingHistory(t *testing.T) {
	fixture := newAccountScopeFixture(t)
	routes := fixture.routes()
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	fixture.provider.result = userdata.Result{History: []userdata.HistoryEntry{
		{SceneID: fixture.sceneOut.ID, ViewedAt: at, PlayCount: 1},
		{SceneID: fixture.sceneIn.ID, ViewedAt: at.Add(-time.Minute), PlayCount: 1},
		{SceneID: "00000000-0000-4000-8000-000000000000", ViewedAt: at.Add(-time.Hour), PlayCount: 1}}}

	page := performJSONRequest(t, routes, http.MethodGet, "/api/v1/history", nil, http.StatusOK)
	if got := listedIDs(t, page, "sceneId"); !reflect.DeepEqual(got, []string{fixture.sceneIn.ID}) {
		t.Fatalf("history must answer only in-scope scenes: %v", got)
	}
	expectProviderRequest(t, "history", fixture.provider.request, userdata.Request{Operation: userdata.OpListHistory})
}

func TestHistoryCanKeepDeletedEntriesWithoutRevealingCatalogMetadata(t *testing.T) {
	fixture := newAccountScopeFixture(t)
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	deleted := "00000000-0000-4000-8000-000000000000"
	fixture.provider.result = userdata.Result{History: []userdata.HistoryEntry{
		{SceneID: fixture.sceneOut.ID, Title: "Hidden title", ViewedAt: at, PlayCount: 1},
		{SceneID: deleted, Title: "Old title", ThumbnailURL: "/old-cover", ViewedAt: at.Add(-time.Minute),
			PlayCount: 2, WatchedSeconds: 25, DurationSeconds: 50},
		{SceneID: fixture.sceneIn.ID, Title: "Visible title", ViewedAt: at.Add(-time.Hour), PlayCount: 1},
	}}
	page := performJSONRequest(t, fixture.routes(), http.MethodGet, "/api/v1/history?includeUnavailable=true", nil, http.StatusOK)
	if got := listedIDs(t, page, "sceneId"); !reflect.DeepEqual(got, []string{deleted, fixture.sceneIn.ID}) {
		t.Fatalf("history must keep deleted entries and omit entries in unlisted libraries: %v", got)
	}
	unavailable := page["items"].([]any)[0].(map[string]any)
	want := map[string]any{
		"sceneId": deleted, "unavailable": true, "viewedAt": at.Add(-time.Minute).Format(time.RFC3339),
		"playCount": float64(2), "watchedSeconds": float64(25),
	}
	if !reflect.DeepEqual(unavailable, want) {
		t.Fatalf("unavailable history retained catalog metadata or lost its viewing activity: %v", unavailable)
	}
	expectProviderRequest(t, "history", fixture.provider.request, userdata.Request{Operation: userdata.OpListHistory})
}

func TestAccountScopeFiltersEntityFavorites(t *testing.T) {
	fixture := newAccountScopeFixture(t)
	routes := fixture.routes()
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	fixture.provider.result = userdata.Result{EntityFavorites: []userdata.EntityFavorite{
		{ID: fixture.performerOut.ID, Name: "Hidden", CreatedAt: at},
		{ID: fixture.performerIn.ID, Name: "Listed", CreatedAt: at.Add(-time.Minute)}}}

	page := performJSONRequest(t, routes, http.MethodGet, "/api/v1/favorites/performers", nil, http.StatusOK)
	if got := listedIDs(t, page, "id"); !reflect.DeepEqual(got, []string{fixture.performerIn.ID}) {
		t.Fatalf("entity favorites must answer only in-scope entities: %v", got)
	}
	expectProviderRequest(t, "entity favorites", fixture.provider.request,
		userdata.Request{Operation: userdata.OpListEntityFavorites, Kind: "performers"})
}

func TestAccountScopeFiltersRecommendationFeedback(t *testing.T) {
	fixture := newAccountScopeFixture(t)
	routes := fixture.routes()
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	fixture.provider.result = userdata.Result{Feedback: []userdata.Feedback{
		{Action: "dismiss", Kind: "scene", ID: fixture.sceneIn.ID, LibraryID: fixture.listed.ID, UpdatedAt: at},
		{Action: "dismiss", Kind: "scene", ID: fixture.sceneOut.ID, LibraryID: fixture.hidden.ID, UpdatedAt: at},
		{Action: "dismiss", Kind: "scene", ID: fixture.sceneOut.ID, LibraryID: fixture.listed.ID, UpdatedAt: at},
		{Action: "less", Kind: "studio", ID: fixture.studioIn.ID, LibraryID: fixture.listed.ID, UpdatedAt: at},
		{Action: "less", Kind: "tag", ID: fixture.tagOut.ID, LibraryID: fixture.hidden.ID, UpdatedAt: at}}}
	want := []string{fixture.sceneIn.ID, fixture.studioIn.ID}

	page := performJSONRequest(t, routes, http.MethodGet, "/api/v1/account/recommendation-feedback", nil, http.StatusOK)
	if got := listedIDs(t, page, "id"); !reflect.DeepEqual(got, want) {
		t.Fatalf("feedback must answer only in-scope items: %v", got)
	}
	expectProviderRequest(t, "get feedback", fixture.provider.request,
		userdata.Request{Operation: userdata.OpGetRecommendationFeedback})

	command := map[string]any{"action": "more", "kind": "scene", "id": fixture.sceneIn.ID, "libraryId": fixture.listed.ID}
	page = performJSONRequest(t, routes, http.MethodPut, withGeneration("/api/v1/account/recommendation-feedback"), command, http.StatusOK)
	if got := listedIDs(t, page, "id"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the feedback list a change answers with must be in scope too: %v", got)
	}
	if fixture.provider.request.Feedback == nil || fixture.provider.request.Feedback.Action != "more" || fixture.provider.request.Feedback.ID != fixture.sceneIn.ID {
		t.Fatalf("the change must be forwarded unchanged: %#v", fixture.provider.request)
	}
}

// A playlist entry outside the caller's Account Scope is returned in its
// place as an Unavailable Entry: its id and added time, flagged unavailable,
// with no scene id, title, artwork or library.
func TestAccountScopeReturnsUnavailablePlaylistEntries(t *testing.T) {
	fixture := newAccountScopeFixture(t)
	routes := fixture.routes()
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	fixture.provider.result = userdata.Result{Playlist: &userdata.Playlist{ID: "p1", Name: "Mixed", CreatedAt: at, UpdatedAt: at,
		Items: []userdata.PlaylistItem{{ID: "i1", SceneID: fixture.sceneOut.ID, AddedAt: at},
			{ID: "i2", SceneID: fixture.sceneIn.ID, AddedAt: at}, {ID: "i3", SceneID: missingID, AddedAt: at}}}}
	playlist := performJSONRequest(t, routes, http.MethodGet, "/api/v1/playlists/p1", nil, http.StatusOK)
	added := at.Format(time.RFC3339)
	want := []any{
		map[string]any{"id": "i1", "addedAt": added, "unavailable": true},
		map[string]any{"id": "i2", "sceneId": fixture.sceneIn.ID, "addedAt": added},
		map[string]any{"id": "i3", "addedAt": added, "unavailable": true},
	}
	if !reflect.DeepEqual(playlist["items"], want) {
		t.Fatalf("playlist entries:\n got %#v\nwant %#v", playlist["items"], want)
	}
	if strings.Contains(fmt.Sprint(playlist), fixture.sceneOut.ID) || strings.Contains(fmt.Sprint(playlist), fixture.hidden.ID) {
		t.Fatalf("an Unavailable Entry must not reveal its scene or library: %#v", playlist)
	}

	first := fixture.sceneOut.ID
	fixture.provider.result = userdata.Result{Playlists: []userdata.PlaylistSummary{
		{ID: "p1", Name: "Mixed", ItemCount: 3, FirstSceneID: &first, CreatedAt: at, UpdatedAt: at}}}
	summaries := performJSONRequest(t, routes, http.MethodGet, "/api/v1/playlists", nil, http.StatusOK)
	summary := summaries["items"].([]any)[0].(map[string]any)
	if summary["itemCount"] != float64(3) || summary["firstSceneId"] != nil {
		t.Fatalf("a summary counts Unavailable Entries and hides an out-of-scope first scene: %#v", summary)
	}
}

// Settings documents are not filtered by Account Scope.
func TestAccountScopeLeavesSettings(t *testing.T) {
	fixture := newAccountScopeFixture(t)
	routes := fixture.routes()
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	fixture.provider.result = userdata.Result{Setting: &userdata.Setting{Value: json.RawMessage(`{"scene":"` + fixture.sceneOut.ID + `"}`), UpdatedAt: at}}
	setting := performJSONRequest(t, routes, http.MethodGet, "/api/v1/user-settings/visual", nil, http.StatusOK)
	if setting["value"].(map[string]any)["scene"] != fixture.sceneOut.ID {
		t.Fatalf("settings documents are excluded from Account Scope: %#v", setting)
	}
}

// scopedReleaseBackend answers get with a fixed snapshot.
type scopedReleaseBackend struct {
	releaseBackend
	snapshot releases.Snapshot
}

func (b *scopedReleaseBackend) InvokeReleaseFollowing(ctx context.Context, subject, role string, c releases.Command) (releases.Snapshot, error) {
	_, err := b.releaseBackend.InvokeReleaseFollowing(ctx, subject, role, c)
	return b.snapshot, err
}

func TestAccountScopeFiltersReleaseFollows(t *testing.T) {
	fixture := newAccountScopeFixture(t)
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	follow := func(id string, library storage.Library, performer storage.CatalogEntity) releases.Follow {
		return releases.Follow{ID: id, LibraryID: library.ID, PerformerID: performer.ID, Name: performer.Name,
			SourceActorID: "Actor" + id, CreatedAt: at, NextCheckAt: at, Status: "active"}
	}
	backend := &scopedReleaseBackend{snapshot: releases.Snapshot{
		Follows: []releases.Follow{follow("in", fixture.listed, fixture.performerIn), follow("out", fixture.hidden, fixture.performerOut),
			follow("forged", fixture.listed, fixture.performerOut)},
		Items: []releases.Item{
			{Entry: releases.Entry{ExternalID: "Video1", Code: "ABC-001", Title: "Listed", Date: "2026-10-06"},
				FollowIDs: []string{"in"}, State: "new", DiscoveredAt: at},
			{Entry: releases.Entry{ExternalID: "Video2", Code: "ABC-002", Title: "Hidden", Date: "2026-10-06"},
				FollowIDs: []string{"out", "forged"}, State: "new", DiscoveredAt: at},
			{Entry: releases.Entry{ExternalID: "Video3", Code: "ABC-003", Title: "Both", Date: "2026-10-06"},
				FollowIDs: []string{"out", "in"}, State: "new", DiscoveredAt: at}}}}
	dependencies := fixture.dependencies()
	dependencies.Releases = releases.New(backend, backend, "")
	routes := httpapi.NewTestHandler(t, dependencies).Routes()

	answer := performJSONRequest(t, routes, http.MethodGet, "/api/v1/account/release-following", nil, http.StatusOK)
	if got := listedIDs(t, answer, "externalId"); !reflect.DeepEqual(got, []string{"Video1", "Video3"}) {
		t.Fatalf("release items must answer only in-scope follows: %v", got)
	}
	follows := answer["follows"].([]any)
	if len(follows) != 1 || follows[0].(map[string]any)["id"] != "in" {
		t.Fatalf("follows must be in scope: %#v", follows)
	}
	if ids := answer["items"].([]any)[1].(map[string]any)["followIds"].([]any); len(ids) != 1 || ids[0] != "in" {
		t.Fatalf("an item keeps only its in-scope follow ids: %#v", ids)
	}
	expectProviderRequest(t, "release following", backend.command, releases.Command{Operation: "get"})
}

// The one Home Rails pagination characterization, shared by finished
// Continue items and Account Scope: whichever rule removes items or empties a
// page, the cursor follows the provider's raw page.
func TestHomeRailPaginationAdvancesPastFilteredItems(t *testing.T) {
	fixture := newAccountScopeFixture(t)
	routes := fixture.routes()
	newest := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	oldest := newest.Add(-time.Hour)
	finished := userdata.Resume{LibraryID: fixture.listed.ID, SceneID: fixture.sceneIn.ID, PositionMS: 59_000, DurationMS: 60_000, UpdatedAt: newest}
	unfinished := finished
	unfinished.PositionMS = 1_000
	finishedOther := userdata.Resume{LibraryID: fixture.listed.ID, SceneID: fixture.sceneOther.ID, PositionMS: 60_000, DurationMS: 60_000, UpdatedAt: oldest}
	outOfScope := userdata.Resume{LibraryID: fixture.hidden.ID, SceneID: fixture.sceneOut.ID, PositionMS: 1_000, DurationMS: 60_000, UpdatedAt: oldest}
	// The account-wide request names every listable library (including the
	// default one), exactly as before Account Scope existed.
	listed, err := listedLibraries{fixture.database, fixture.hidden.ID}.ListLibraries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	listedLibraryIDs := []string{}
	for _, library := range listed {
		listedLibraryIDs = append(listedLibraryIDs, library.ID)
	}

	for _, testCase := range []struct {
		name      string
		path      string
		result    userdata.Result
		want      []string
		lastTime  time.Time
		lastScene string
	}{
		{"continue: every item finished", "/api/v1/continue", userdata.Result{HasMore: true,
			Resume: []userdata.Resume{finished, finishedOther}}, nil, oldest, fixture.sceneOther.ID},
		{"continue: finished then out of scope", "/api/v1/continue", userdata.Result{HasMore: true,
			Resume: []userdata.Resume{finished, outOfScope}}, nil, oldest, fixture.sceneOut.ID},
		{"continue: kept then out of scope", "/api/v1/continue", userdata.Result{HasMore: true,
			Resume: []userdata.Resume{unfinished, outOfScope}}, []string{fixture.sceneIn.ID}, oldest, fixture.sceneOut.ID},
		{"continue: out of scope only", "/api/v1/continue", userdata.Result{HasMore: true,
			Resume: []userdata.Resume{outOfScope}}, nil, oldest, fixture.sceneOut.ID},
		{"favorites: out of scope only", "/api/v1/favorites", userdata.Result{HasMore: true,
			Favorites: []userdata.Favorite{{LibraryID: fixture.hidden.ID, SceneID: fixture.sceneOut.ID, CreatedAt: oldest}}},
			nil, oldest, fixture.sceneOut.ID},
		{"favorites: kept then out of scope", "/api/v1/favorites", userdata.Result{HasMore: true,
			Favorites: []userdata.Favorite{{LibraryID: fixture.listed.ID, SceneID: fixture.sceneIn.ID, CreatedAt: newest},
				{LibraryID: fixture.hidden.ID, SceneID: fixture.sceneOut.ID, CreatedAt: oldest}}},
			[]string{fixture.sceneIn.ID}, oldest, fixture.sceneOut.ID},
	} {
		fixture.provider.result = testCase.result
		page := performJSONRequest(t, routes, http.MethodGet, testCase.path+"?limit=2", nil, http.StatusOK)
		if got := homeRailSceneIDs(page); strings.Join(got, ",") != strings.Join(testCase.want, ",") {
			t.Fatalf("%s: items %v, want %v", testCase.name, got, testCase.want)
		}
		expectProviderRequest(t, testCase.name, fixture.provider.request, userdata.Request{
			Operation: fixture.provider.request.Operation, Limit: 2, LibraryIDs: listedLibraryIDs})
		cursor, ok := page["nextCursor"].(string)
		if !ok || cursor == "" {
			t.Fatalf("%s: a filtered page with more rows must still advance: %#v", testCase.name, page)
		}
		fixture.provider.result = userdata.Result{}
		performJSONRequest(t, routes, http.MethodGet, testCase.path+"?limit=2&cursor="+cursor, nil, http.StatusOK)
		if after := fixture.provider.request.After; after == nil || !after.Time.Equal(testCase.lastTime) || after.SceneID != testCase.lastScene {
			t.Fatalf("%s: the cursor must continue after the last raw item: %#v", testCase.name, fixture.provider.request)
		}
	}
}

// A library the caller cannot list reads as missing on every per-library rail.
func TestHomeRailReadsRejectUnlistedLibrary(t *testing.T) {
	fixture := newAccountScopeFixture(t)
	routes := fixture.routes()
	for _, path := range []string{
		"/api/v1/libraries/" + fixture.hidden.ID + "/catalog-visibility",
		"/api/v1/libraries/" + fixture.hidden.ID + "/continue",
		"/api/v1/libraries/" + fixture.hidden.ID + "/favorites",
		"/api/v1/libraries/" + fixture.hidden.ID + "/scenes/" + fixture.sceneOut.ID + "/resume",
	} {
		fixture.provider.request = userdata.Request{}
		body := performJSONRequest(t, routes, http.MethodGet, path, nil, http.StatusNotFound)
		if apiErrorCode(body) != "library_not_found" {
			t.Fatalf("%s: %#v", path, body)
		}
		if fixture.provider.request.Operation != "" {
			t.Fatalf("%s: an unlisted library must not reach the plugin: %#v", path, fixture.provider.request)
		}
	}
}

// Recommendation seeds come only from in-scope favorites: hidden favorites
// neither seed nor use up the per-kind seed slots.
func TestAccountRecommendationsIgnoreOutOfScopeFavorites(t *testing.T) {
	fixture := newAccountScopeFixture(t)
	ctx := context.Background()
	if err := fixture.database.SetSceneCatalogEntities(ctx, fixture.sceneIn.ID, storage.CatalogEntityPerformer,
		[]string{fixture.performerIn.ID}); err != nil {
		t.Fatal(err)
	}
	favorites := []userdata.EntityFavorite{}
	for index := range 8 {
		hidden := fixture.entity(fixture.hidden, storage.CatalogEntityPerformer, "Hidden favorite "+string(rune('A'+index)))
		favorites = append(favorites, userdata.EntityFavorite{ID: hidden.ID, Name: hidden.Name})
	}
	favorites = append(favorites, userdata.EntityFavorite{ID: fixture.performerIn.ID, Name: fixture.performerIn.Name})
	fixture.provider.result = userdata.Result{EntityFavorites: favorites}
	dependencies := fixture.dependencies()
	dependencies.Recommendations = recommendations.New(fixture.database)
	routes := httpapi.NewTestHandler(t, dependencies).Routes()

	page := performJSONRequest(t, routes, http.MethodGet, "/api/v1/libraries/"+fixture.listed.ID+"/account-recommendations", nil, http.StatusOK)
	items := page["items"].([]any)
	if len(items) == 0 {
		t.Fatalf("no recommendations: %#v", page)
	}
	seeded := false
	for _, reason := range items[0].(map[string]any)["reasons"].([]any) {
		seeded = seeded || reason.(map[string]any)["code"] == "favorite_entities"
	}
	if !seeded {
		t.Fatalf("the in-scope favorite must seed recommendations: %#v", items[0])
	}
	body := performJSONRequest(t, routes, http.MethodGet, "/api/v1/libraries/"+fixture.hidden.ID+"/account-recommendations", nil, http.StatusNotFound)
	if apiErrorCode(body) != "not_found" {
		t.Fatalf("an unlisted library has no account recommendations: %#v", body)
	}
}

// syntheticScope lists exactly one library and places every scene and entity
// id in it, so answer-shape characterizations that use synthetic ids stay
// characterizations of shape rather than of Account Scope.
type syntheticScope struct {
	httpapi.LibraryStore
	library string
}

func (scope syntheticScope) ListLibraries(context.Context) ([]storage.Library, error) {
	return []storage.Library{{ID: scope.library}}, nil
}

func (scope syntheticScope) SceneLibraries(_ context.Context, ids []string) (map[string]string, error) {
	return scope.place(ids), nil
}

func (scope syntheticScope) CatalogEntityLibraries(_ context.Context, ids []string) (map[string]string, error) {
	return scope.place(ids), nil
}

func (scope syntheticScope) CanonicalSceneIDs(_ context.Context, ids []string) (map[string]string, error) {
	canonical := make(map[string]string, len(ids))
	for _, id := range ids {
		canonical[id] = id
	}
	return canonical, nil
}

func (scope syntheticScope) place(ids []string) map[string]string {
	placed := make(map[string]string, len(ids))
	for _, id := range ids {
		placed[id] = scope.library
	}
	return placed
}
