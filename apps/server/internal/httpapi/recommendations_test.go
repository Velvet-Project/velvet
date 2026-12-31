package httpapi_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/recommendations"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

func TestRecommendationsRetrieveRelatedIdentitiesAndBindPagination(t *testing.T) {
	db, library, seed := createHTTPCatalogFixture(t)
	ctx := context.Background()
	tag, err := db.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "Distinctive tag"})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.SetSceneCatalogEntities(ctx, seed.ID, storage.CatalogEntityTag, []string{tag.ID}); err != nil {
		t.Fatal(err)
	}
	files, _ := db.ListFileLocations(ctx, library.ID)
	releaseDate := "2024-03-01"
	for range 3 {
		graph, err := db.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
			LibraryID: library.ID, Title: "Same title",
			Editions: []storage.CreateEditionParams{{
				Name: "Original",
				Presentations: []storage.CreatePresentationParams{{
					Kind: "vr360", Projection: "equirectangular_360", StereoLayout: "mono",
					EyeOrder: "not_applicable", FlatViewMode: "native",
					Renditions: []storage.CreateRenditionParams{
						{BlobID: files[0].BlobID, Label: "HD", Width: 1920, Height: 1080},
						{BlobID: files[0].BlobID, Label: "UHD", Width: 3840, Height: 2160},
					},
				}},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.UpdateScene(ctx, graph.Scene.ID, storage.UpdateSceneParams{
			Title: "Same title", Actor: "admin", SceneMetadataPatch: storage.SceneMetadataPatch{ReleaseDate: &releaseDate},
		}); err != nil {
			t.Fatal(err)
		}
		if err = db.SetSceneCatalogEntities(ctx, graph.Scene.ID, storage.CatalogEntityTag, []string{tag.ID}); err != nil {
			t.Fatal(err)
		}
	}
	identity := identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "reader", Roles: []string{"user"}}}
	snapshot, err := db.RecommendationCandidates(ctx, storage.RecommendationQuery{LibraryID: library.ID, SceneID: seed.ID, Seed: "stable"})
	if err != nil || snapshot.TagFrequency[tag.ID] != 4 {
		t.Fatalf("related tag frequency must count each scene once: %#v %v", snapshot.TagFrequency, err)
	}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identity, Audit: db, Recommendations: recommendations.New(db)})
	path := "/api/v1/libraries/" + library.ID + "/scenes/" + seed.ID + "/recommendations?limit=2&seed=stable"
	first := performJSONRequest(t, handler.Routes(), http.MethodGet, path, nil, http.StatusOK)
	items := first["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("related page: %#v", first)
	}
	for _, raw := range items {
		item := raw.(map[string]any)
		scene := item["scene"].(map[string]any)
		if scene["id"] == seed.ID || len(item["reasons"].([]any)) == 0 {
			t.Fatalf("unexplained or seed result: %#v", item)
		}
		projections, _ := scene["projections"].([]any)
		if scene["releaseDate"] != releaseDate || scene["width"] != float64(3840) ||
			scene["height"] != float64(2160) || scene["isVr"] != true ||
			!slices.Equal(projections, []any{"equirectangular_360"}) {
			t.Fatalf("recommendation card metadata: %#v", scene)
		}
	}
	cursor := first["nextCursor"].(string)
	next := performJSONRequest(t, handler.Routes(), http.MethodGet, path+"&cursor="+url.QueryEscape(cursor), nil, http.StatusOK)
	if len(next["items"].([]any)) != 1 {
		t.Fatalf("same-title identities lost or paging unstable: %#v", next)
	}
	performJSONRequest(t, handler.Routes(), http.MethodGet, path+"&video=vr&cursor="+url.QueryEscape(cursor), nil, http.StatusBadRequest)
	performJSONRequest(t, handler.Routes(), http.MethodGet, "/api/v1/libraries/"+library.ID+"/recommendations?video=vr", nil, http.StatusOK)
	if _, err = db.UpdateScene(ctx, seed.ID, storage.UpdateSceneParams{Title: "Changed context", Actor: "admin"}); err != nil {
		t.Fatal(err)
	}
	performJSONRequest(t, handler.Routes(), http.MethodGet, path+"&cursor="+url.QueryEscape(cursor), nil, http.StatusConflict)
	performJSONRequest(t, handler.Routes(), http.MethodGet, "/api/v1/libraries/missing/scenes/"+seed.ID+"/recommendations", nil, http.StatusNotFound)
	performJSONRequest(t, handler.Routes(), http.MethodGet, "/api/v1/admin/recommendations/diagnostics", nil, http.StatusForbidden)
}

// Hold each provider read until all three have started. A serial handler
// would time out before it could request the next kind.
type concurrentFavorites struct {
	*userDataForwarder
	started atomic.Int32
	ready   chan struct{}
}

func (p *concurrentFavorites) Invoke(ctx context.Context, subject, role string, req userdata.Request) (userdata.Result, error) {
	if p.started.Add(1) == 3 {
		close(p.ready)
	}
	select {
	case <-p.ready:
		return p.userDataForwarder.Invoke(ctx, subject, role, req)
	case <-time.After(2 * time.Second):
		return userdata.Result{}, context.DeadlineExceeded
	}
}

func TestAccountRecommendationRetrievalUsesOnlyTheOptedInProvider(t *testing.T) {
	db, library, scene := createHTTPCatalogFixture(t)
	performer, err := db.CreateCatalogEntity(context.Background(), storage.CreateCatalogEntityParams{LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Favorite performer"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetSceneCatalogEntities(context.Background(), scene.ID, storage.CatalogEntityPerformer, []string{performer.ID}); err != nil {
		t.Fatal(err)
	}
	provider := &userDataForwarder{result: userdata.Result{EntityFavorites: []userdata.EntityFavorite{{ID: performer.ID, Name: performer.Name}}}}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identityResolverStub{principal: alicePrincipal}, HomeRails: &concurrentFavorites{userDataForwarder: provider, ready: make(chan struct{})}, Libraries: db, AccountScope: db, Recommendations: recommendations.New(db)})
	path := "/api/v1/libraries/" + library.ID + "/account-recommendations"
	result := performJSONRequest(t, handler.Routes(), http.MethodGet, path, nil, http.StatusOK)
	item := result["items"].([]any)[0].(map[string]any)
	reasons := item["reasons"].([]any)
	if reasons[0].(map[string]any)["code"] != "favorite_entities" || provider.subject != extensions.ActorSubject(true, alicePrincipal.Issuer, alicePrincipal.Subject) {
		t.Fatalf("missing actor-scoped favorite evidence: %#v %#v", item, provider)
	}
	generic := performJSONRequest(t, handler.Routes(), http.MethodGet, "/api/v1/libraries/"+library.ID+"/recommendations", nil, http.StatusOK)
	for _, raw := range generic["items"].([]any) {
		for _, source := range raw.(map[string]any)["sources"].([]any) {
			if source == "favorites" {
				t.Fatal("personal source leaked into catalog endpoint")
			}
		}
	}
	unavailable := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identityResolverStub{principal: alicePrincipal}, Recommendations: recommendations.New(db)})
	performJSONRequest(t, unavailable.Routes(), http.MethodGet, path, nil, http.StatusServiceUnavailable)
}

func TestHomeRecommendationCardsAndCacheInvalidation(t *testing.T) {
	db, library, scene := createHTTPCatalogFixture(t)
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identityResolverStub{principal: alicePrincipal}, HomeRails: &userDataForwarder{}, Libraries: listedLibraries{Database: db, hidden: storage.DefaultLibraryID}, AccountScope: db, Recommendations: recommendations.New(db)})
	routes := handler.Routes()
	read := func(id, query string) map[string]any {
		return performJSONRequest(t, routes, http.MethodGet, "/api/v1/libraries/"+id+"/account-recommendations"+query, nil, http.StatusOK)
	}
	full := read(library.ID, "")
	cards := read("default", "?view=card")
	if cards["libraryId"] != library.ID || cards["revision"] != full["revision"] {
		t.Fatal("default library changed ranking")
	}
	item := cards["items"].([]any)[0].(map[string]any)
	if len(item["reasons"].([]any)) != 0 || item["scene"].(map[string]any)["description"] != "" || len(full["items"].([]any)[0].(map[string]any)["reasons"].([]any)) == 0 {
		t.Fatal("card projection or full response changed")
	}
	performer, err := db.CreateCatalogEntity(t.Context(), storage.CreateCatalogEntityParams{LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "New credit"})
	if err != nil {
		t.Fatal(err)
	}
	read(library.ID, "")
	if err := db.SetSceneCatalogEntities(t.Context(), scene.ID, storage.CatalogEntityPerformer, []string{performer.ID}); err != nil {
		t.Fatal(err)
	}
	changed := read("default", "?view=card")
	if changed["revision"] == cards["revision"] {
		t.Fatal("credit edit did not invalidate recent candidates")
	}
}

func TestRecommendationsExcludeDisabledDeliverySources(t *testing.T) {
	db, library, _ := createHTTPCatalogFixture(t)
	sources, err := db.ListLibrarySourcesByLibrary(context.Background(), library.ID)
	if err != nil || len(sources) != 1 {
		t.Fatalf("sources: %v %v", sources, err)
	}
	source := sources[0]
	if _, err := db.UpdateLibrarySource(context.Background(), source.ID, storage.CreateLibrarySourceParams{LibraryID: library.ID, Name: source.Name, Kind: source.Kind, Locator: source.Locator, Enabled: false}); err != nil {
		t.Fatal(err)
	}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identityResolverStub{principal: alicePrincipal}, Recommendations: recommendations.New(db)})
	result := performJSONRequest(t, handler.Routes(), http.MethodGet, "/api/v1/libraries/"+library.ID+"/recommendations", nil, http.StatusOK)
	if len(result["items"].([]any)) != 0 {
		t.Fatal("recommended a scene whose only delivery source is disabled")
	}
}

func TestEntityRecommendationsServePerformersOfTheLibraryOnly(t *testing.T) {
	db, library, seed := createHTTPCatalogFixture(t)
	ctx := context.Background()
	entity := func(libraryID string, kind storage.CatalogEntityKind, name string) storage.CatalogEntity {
		t.Helper()
		created, err := db.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: libraryID, Kind: kind, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return created
	}
	focus := entity(library.ID, storage.CatalogEntityPerformer, "Focus")
	costar := entity(library.ID, storage.CatalogEntityPerformer, "Co-star")
	tag := entity(library.ID, storage.CatalogEntityTag, "Tag")
	if err := db.SetSceneCatalogEntities(ctx, seed.ID, storage.CatalogEntityPerformer, []string{focus.ID, costar.ID}); err != nil {
		t.Fatal(err)
	}
	files, _ := db.ListFileLocations(ctx, library.ID)
	related := []string{}
	for _, performers := range [][]string{{costar.ID}, {costar.ID}, {focus.ID, costar.ID}} {
		graph, err := db.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{LibraryID: library.ID, Title: "Candidate", Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "native", Renditions: []storage.CreateRenditionParams{{BlobID: files[0].BlobID, Label: "Original"}}}}}}})
		if err != nil {
			t.Fatal(err)
		}
		if err = db.SetSceneCatalogEntities(ctx, graph.Scene.ID, storage.CatalogEntityPerformer, performers); err != nil {
			t.Fatal(err)
		}
		if len(performers) == 1 {
			related = append(related, graph.Scene.ID)
		}
	}
	otherLibrary, err := db.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Other library"})
	if err != nil {
		t.Fatal(err)
	}
	foreign := entity(otherLibrary.ID, storage.CatalogEntityPerformer, "Foreign")
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identityResolverStub{principal: alicePrincipal}, Recommendations: recommendations.New(db)})
	base := "/api/v1/libraries/" + library.ID + "/entities/"
	path := base + focus.ID + "/recommendations?limit=1&seed=stable"

	response := httptest.NewRecorder()
	handler.Routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("performer recommendations: %d %q %s", response.Code, response.Header().Get("Cache-Control"), response.Body.String())
	}
	first := performJSONRequest(t, handler.Routes(), http.MethodGet, path, nil, http.StatusOK)
	cursor, _ := first["nextCursor"].(string)
	if cursor == "" {
		t.Fatalf("first page must continue: %#v", first)
	}
	next := performJSONRequest(t, handler.Routes(), http.MethodGet, path+"&cursor="+url.QueryEscape(cursor), nil, http.StatusOK)
	if next["nextCursor"] != nil {
		t.Fatalf("second page must end: %#v", next)
	}
	seen := []string{}
	for _, page := range []map[string]any{first, next} {
		for _, raw := range page["items"].([]any) {
			item := raw.(map[string]any)
			seen = append(seen, item["scene"].(map[string]any)["id"].(string))
			reason := item["reasons"].([]any)[0].(map[string]any)
			if reason["code"] != "shared_performers" || reason["entities"].([]any)[0].(map[string]any)["id"] != costar.ID {
				t.Fatalf("unexplained candidate: %#v", item)
			}
			if sources := item["sources"].([]any); len(sources) != 1 || sources[0] != "related" {
				t.Fatalf("performer candidates must come from related only: %#v", item)
			}
		}
	}
	slices.Sort(seen)
	slices.Sort(related)
	if !slices.Equal(seen, related) {
		t.Fatalf("pages = %v, want the co-star scenes without the performer's own %v", seen, related)
	}
	performJSONRequest(t, handler.Routes(), http.MethodGet, path+"&video=vr&cursor="+url.QueryEscape(cursor), nil, http.StatusBadRequest)
	if _, err := db.UpdateScene(ctx, related[0], storage.UpdateSceneParams{Title: "Renamed", Actor: "admin"}); err != nil {
		t.Fatal(err)
	}
	changed := performJSONRequest(t, handler.Routes(), http.MethodGet, path+"&cursor="+url.QueryEscape(cursor), nil, http.StatusConflict)
	if changed["error"].(map[string]any)["code"] != "recommendations_changed" {
		t.Fatalf("changed catalog: %#v", changed)
	}
	for name, target := range map[string]string{
		"tag":                 base + tag.ID + "/recommendations",
		"foreign performer":   base + foreign.ID + "/recommendations",
		"performer elsewhere": "/api/v1/libraries/" + otherLibrary.ID + "/entities/" + focus.ID + "/recommendations",
		"missing entity":      base + "missing/recommendations",
	} {
		result := performJSONRequest(t, handler.Routes(), http.MethodGet, target, nil, http.StatusNotFound)
		if result["error"].(map[string]any)["code"] != "catalog_entity_not_found" {
			t.Fatalf("%s: %#v", name, result)
		}
	}
	missing := performJSONRequest(t, handler.Routes(), http.MethodGet, "/api/v1/libraries/missing/entities/"+focus.ID+"/recommendations", nil, http.StatusNotFound)
	if missing["error"].(map[string]any)["code"] != "not_found" {
		t.Fatalf("missing library: %#v", missing)
	}
	empty := performJSONRequest(t, handler.Routes(), http.MethodGet, base+entity(library.ID, storage.CatalogEntityPerformer, "No scenes").ID+"/recommendations", nil, http.StatusOK)
	if items := empty["items"].([]any); len(items) != 0 || empty["nextCursor"] != nil {
		t.Fatalf("a performer without scenes gets an empty page, not padding: %#v", empty)
	}
}

type lateRecommendations struct{}

func (lateRecommendations) RecommendationCandidates(ctx context.Context, _ storage.RecommendationQuery) (storage.RecommendationSnapshot, error) {
	<-ctx.Done()
	return storage.RecommendationSnapshot{}, fmt.Errorf("read related scenes: %w", ctx.Err())
}

func (lateRecommendations) ListSceneSummaries(context.Context, []string, []string) ([]storage.Scene, error) {
	return nil, context.DeadlineExceeded
}

type failedHomeCandidates struct {
	lateRecommendations
	err error
}

func (s failedHomeCandidates) RecommendationCandidates(context.Context, storage.RecommendationQuery) (storage.RecommendationSnapshot, error) {
	return storage.RecommendationSnapshot{}, fmt.Errorf("read candidates: %w", s.err)
}

func TestHomeRecommendationRetryOnlyOnTimeout(t *testing.T) {
	db, library, _ := createHTTPCatalogFixture(t)
	for _, tc := range []struct {
		err  error
		want int
	}{
		{context.DeadlineExceeded, http.StatusServiceUnavailable},
		{fmt.Errorf("unexpected storage failure"), http.StatusInternalServerError},
	} {
		routes := httpapi.NewTestHandler(t, httpapi.Dependencies{
			Identity: identityResolverStub{principal: alicePrincipal}, HomeRails: &userDataForwarder{},
			Libraries: db, AccountScope: db, Recommendations: recommendations.New(failedHomeCandidates{err: tc.err}),
		}).Routes()
		for _, path := range []string{"recommendations", "account-recommendations"} {
			request := httptest.NewRequest(http.MethodGet, "/api/v1/libraries/"+library.ID+"/"+path+"?view=card", nil)
			request.Header.Set("Velvet-API-Version", "v1")
			response := httptest.NewRecorder()
			routes.ServeHTTP(response, request)
			if response.Code != tc.want || (response.Header().Get("Retry-After") != "") != (tc.want == http.StatusServiceUnavailable) {
				t.Fatalf("%s: %v: %d %v %s", path, tc.err, response.Code, response.Header(), response.Body)
			}
		}
	}
}

// Clients offer "Try again" for a 503; an empty list would look like a scene without related scenes.
func TestLateRecommendationsAnswerServiceUnavailable(t *testing.T) {
	identity := identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "reader", Roles: []string{"user"}}}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identity, Recommendations: recommendations.New(lateRecommendations{})}).Routes()
	for _, path := range []string{"/scenes/seed/recommendations", "/entities/performer/recommendations", "/recommendations"} {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/libraries/library"+path, nil)
		request.Header.Set("Velvet-API-Version", "v1")
		response := httptest.NewRecorder()
		routes.ServeHTTP(response, request)
		if response.Code != http.StatusServiceUnavailable || response.Header().Get("Cache-Control") != "private, no-store" ||
			response.Header().Get("Retry-After") != "2" {
			t.Fatalf("%s: %d %v %s", path, response.Code, response.Header(), response.Body)
		}
		if !strings.Contains(response.Body.String(), `"recommendations_unavailable"`) {
			t.Fatalf("%s: %s", path, response.Body)
		}
	}
}
