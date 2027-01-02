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
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type canonicalSceneStoreStub struct {
	graph storage.CanonicalSceneGraph
	err   error
	timed map[string][]storage.TimedActionTrack
	// timedErr fails only the timed-action read, leaving the scene graph readable.
	timedErr error
}

func TestSceneFilesAreVisibleOnlyToAdmins(t *testing.T) {
	database, _, scene := createHTTPCatalogFixture(t)
	ctx := context.Background()
	locations, err := database.ListFileLocations(ctx, scene.LibraryID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("initial file locations: %#v %v", locations, err)
	}
	aliases := []storage.CreateExternalAliasParams{{Namespace: "stashdb", ExternalID: "shared-scene"}}
	if _, err := database.UpdateScene(ctx, scene.ID, storage.UpdateSceneParams{
		Title: scene.Title, Actor: "admin", Aliases: &aliases,
	}); err != nil {
		t.Fatalf("assign first identity: %v", err)
	}
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
		LibraryID: scene.LibraryID, SourceID: locations[0].SourceID, RelativePath: "scene-4k.mp4",
		SHA256: strings.Repeat("e", 64), Size: 84, ModifiedAt: now, ObservedAt: now,
	}}); err != nil {
		t.Fatalf("inventory second edition: %v", err)
	}
	locations, err = database.ListFileLocations(ctx, scene.LibraryID)
	if err != nil || len(locations) != 2 {
		t.Fatalf("scene file locations: %#v %v", locations, err)
	}
	secondBlob := ""
	for _, location := range locations {
		if location.RelativePath == "scene-4k.mp4" {
			secondBlob = location.BlobID
		}
	}
	if secondBlob == "" {
		t.Fatal("second file was not inventoried")
	}
	second, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: scene.LibraryID, Title: "Second encode",
		Editions: []storage.CreateEditionParams{{Name: "4K",
			Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear",
				StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "native",
				Renditions: []storage.CreateRenditionParams{{BlobID: secondBlob, Label: "4K"}},
			}},
		}},
	})
	if err != nil {
		t.Fatalf("create second edition scene: %v", err)
	}
	if _, err := database.UpdateScene(ctx, second.Scene.ID, storage.UpdateSceneParams{
		Title: second.Scene.Title, Actor: "admin", Aliases: &aliases,
	}); err != nil {
		t.Fatalf("combine provider identity: %v", err)
	}
	path := "/api/v1/scenes/" + scene.ID + "/files"
	identity := identityResolverStub{principal: httpapi.Principal{
		Kind: httpapi.PrincipalOIDCUser, Subject: "reader", Roles: []string{"user"},
	}}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Scenes:   database,
		Catalog:  catalogread.New(database),
		Audit:    database,
		Identity: &identity,
	})
	performJSONRequest(t, handler.Routes(), http.MethodGet, path, nil, http.StatusForbidden)
	identity = identityResolverStub{principal: httpapi.Principal{
		Kind: httpapi.PrincipalOIDCUser, Subject: "admin", Roles: []string{"admin"},
	}}
	result := performJSONRequest(t, handler.Routes(), http.MethodGet, path, nil, http.StatusOK)
	items, ok := result["items"].([]any)
	if !ok || len(items) != 2 {
		t.Fatalf("scene files = %#v", result)
	}
	paths := map[string]bool{}
	for _, item := range items {
		file := item.(map[string]any)
		if file["sourceName"] != "HTTP source" || file["renditionId"] == "" ||
			file["editionId"] == "" || file["available"] != true {
			t.Fatalf("scene file details = %#v", file)
		}
		paths[file["relativePath"].(string)] = true
	}
	if !paths["scene.mp4"] || !paths["scene-4k.mp4"] {
		t.Fatalf("combined scene files = %#v", paths)
	}
	redirected := performJSONRequest(t, handler.Routes(), http.MethodGet,
		"/api/v1/scenes/"+second.Scene.ID+"/files", nil, http.StatusOK)
	if len(redirected["items"].([]any)) != 2 {
		t.Fatalf("old scene ID did not resolve its files: %#v", redirected)
	}
	performJSONRequest(t, handler.Routes(), http.MethodGet,
		"/api/v1/scenes/missing/files", nil, http.StatusNotFound)
}

func TestAdminReviewInboxFiltersAreServerScopedAndRejectReaders(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	identity := identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "review-admin", Roles: []string{"admin"}}}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Scenes:   database,
		Identity: &identity,
	})
	path := "/api/v1/libraries/" + library.ID + "/scenes?limit=1&review="
	for filter, count := range map[string]int{"unmatched": 1, "ambiguous": 0, "missing_artwork": 1} {
		page := performJSONRequest(t, handler.Routes(), http.MethodGet, path+filter, nil, http.StatusOK)
		if len(page["items"].([]any)) != count || page["total"] != float64(count) {
			t.Fatalf("review %s = %#v", filter, page)
		}
	}
	performJSONRequest(t, handler.Routes(), http.MethodGet, path+"invalid", nil, http.StatusBadRequest)
	identity = identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "review-reader", Roles: []string{"user"}}}
	performJSONRequest(t, handler.Routes(), http.MethodGet, path+"unmatched", nil, http.StatusForbidden)
}

// SceneCoverWaits holds no cover in the stub.
func (stub canonicalSceneStoreStub) SceneCoverWaits(context.Context, string,
	[]string) (map[string]storage.SceneCoverWait, error) {
	return map[string]storage.SceneCoverWait{}, stub.err
}

func (stub canonicalSceneStoreStub) ListRenditionsTimedActions(_ context.Context, _ string,
	renditionIDs []string) (map[string][]storage.TimedActionTrack, error) {
	result := make(map[string][]storage.TimedActionTrack, len(renditionIDs))
	for _, id := range renditionIDs {
		result[id] = append([]storage.TimedActionTrack(nil), stub.timed[id]...)
	}
	if stub.timedErr != nil {
		return nil, stub.timedErr
	}
	return result, stub.err
}

func (stub canonicalSceneStoreStub) GetArtwork(_ context.Context, libraryID string, kind storage.ArtworkTargetKind,
	targetID, role string) (storage.CatalogArtwork, error) {
	return storage.CatalogArtwork{LibraryID: libraryID, TargetKind: kind, TargetID: targetID, Role: role,
		Status: "missing"}, stub.err
}

func (stub canonicalSceneStoreStub) ListRenditionsSeekAssets(context.Context, string,
	[]string) (map[string][]storage.GeneratedAsset, error) {
	return nil, stub.err
}

func (stub canonicalSceneStoreStub) ListSceneSummaries(context.Context, []string, []string) ([]storage.Scene, error) {
	return []storage.Scene{stub.graph.Scene}, stub.err
}

func (stub canonicalSceneStoreStub) CanonicalSceneIDs(_ context.Context, ids []string) (map[string]string, error) {
	result := make(map[string]string, len(ids))
	for _, id := range ids {
		result[id] = id
	}
	return result, stub.err
}

func (stub canonicalSceneStoreStub) ResolveStashSceneAliases(context.Context, []string, []string) (map[string]string, error) {
	return nil, stub.err
}

func (stub canonicalSceneStoreStub) ListSceneFileLocations(context.Context, string) ([]storage.SceneFileLocation, error) {
	return nil, stub.err
}

func (stub canonicalSceneStoreStub) CatalogEntityLibrary(context.Context, string) (string, error) {
	return "", storage.ErrCatalogEntityNotFound
}

func (stub canonicalSceneStoreStub) GetCatalogEntityGraph(context.Context, string) (storage.CatalogEntityGraph, error) {
	return storage.CatalogEntityGraph{}, storage.ErrCatalogEntityNotFound
}

func (stub canonicalSceneStoreStub) GetCatalogEntityGraphWithoutScenes(context.Context, string) (storage.CatalogEntityGraph, error) {
	return storage.CatalogEntityGraph{}, storage.ErrCatalogEntityNotFound
}

func (stub canonicalSceneStoreStub) ResolveMergedCatalogEntity(context.Context, string, string) (string, error) {
	return "", storage.ErrCatalogEntityNotFound
}

func (stub canonicalSceneStoreStub) GetCanonicalSceneGraph(context.Context, string) (storage.CanonicalSceneGraph, error) {
	return stub.graph, stub.err
}

func (stub canonicalSceneStoreStub) CatalogVisibility(context.Context, string) (storage.CatalogVisibility, error) {
	return storage.CatalogVisibility{}, stub.err
}

func TestGetCatalogVisibility(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	identity := identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "reader", Roles: []string{"user"}}}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{Scenes: database, Libraries: database, AccountScope: database, Identity: &identity})
	path := "/api/v1/libraries/" + library.ID + "/catalog-visibility"
	result := performJSONRequest(t, handler.Routes(), http.MethodGet, path, nil, http.StatusOK)
	want, err := database.CatalogVisibility(context.Background(), library.ID)
	if err != nil || len(result) != 2 || result["scenes"] != want.Scenes || result["films"] != want.Films {
		t.Fatalf("visibility: %#v %v", result, err)
	}
}

func (stub canonicalSceneStoreStub) ListScenesPage(context.Context, storage.ListScenesPageParams) (storage.ScenePage, error) {
	return storage.ScenePage{}, stub.err
}

func (stub canonicalSceneStoreStub) ResolveExternalAlias(context.Context, string, string) (string, error) {
	return "", stub.err
}

func (stub canonicalSceneStoreStub) ResolveExternalAliasInLibrary(context.Context, string, string, string) (string, error) {
	return "", stub.err
}

func (stub canonicalSceneStoreStub) UpdateScene(context.Context, string, storage.UpdateSceneParams) (storage.CanonicalSceneGraph, error) {
	return stub.graph, stub.err
}

func TestCanonicalSceneReadExposesRelationshipsAndAvailabilityWithoutPaths(t *testing.T) {
	now := time.Date(2026, time.August, 10, 12, 0, 0, 0, time.UTC)
	availability := storage.BlobAvailability{
		BlobID: "blob-1", SHA256: strings.Repeat("a", 64), SizeBytes: 42,
		AvailableLocations: []storage.AvailableLocation{{
			ID: "location-1", LibraryID: "library-1", SourceID: "source-1", SourceName: "Primary",
			SourceKind: storage.LibrarySourceKindFilesystem, SourceEnabled: true, Available: true,
		}},
	}
	rendition := storage.RenditionGraph{
		Rendition:    storage.Rendition{ID: "rendition-1", PresentationID: "presentation-1", BlobID: "blob-1", Label: "VR", CreatedAt: now},
		Availability: availability,
	}
	presentation := storage.PresentationGraph{
		Presentation: storage.Presentation{ID: "presentation-1", EditionID: "edition-1", Kind: "vr180", Projection: "equirectangular_180",
			StereoLayout: "side_by_side", EyeOrder: "left_first", FlatViewMode: "viewport", CreatedAt: now},
		ProjectionEvidence: &storage.ProjectionEvidence{PresentationID: "presentation-1", Value: "equirectangular_180",
			Origin: "ffprobe", Confidence: 0.95, ReviewStatus: "pending", ObservedAt: now, UpdatedAt: now},
		Renditions: []storage.RenditionGraph{rendition},
	}
	graph := storage.CanonicalSceneGraph{
		Library: storage.Library{ID: "library-1", Name: "Collection", CreatedAt: now, UpdatedAt: now},
		Scene:   storage.Scene{ID: "scene-1", LibraryID: "library-1", Title: "Canonical", CreatedAt: now, UpdatedAt: now},
		Editions: []storage.EditionGraph{{
			Edition:       storage.Edition{ID: "edition-1", SceneID: "scene-1", Name: "Original", CreatedAt: now},
			Presentations: []storage.PresentationGraph{presentation},
		}},
		Aliases: []storage.ExternalAlias{{Namespace: "stash:fixture", ExternalID: "42", SceneID: "scene-1", CreatedAt: now}},
	}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "fixture-user", Roles: []string{"user"},
		}},
		Catalog: catalogread.New(canonicalSceneStoreStub{graph: graph, timed: map[string][]storage.TimedActionTrack{
			"rendition-1": {{AssetID: "00000000-0000-4000-8000-000000000052", RenditionID: "rendition-1",
				Axis: "stroke", ParseStatus: "playable", ParserVersion: "funscript-v1", DetectedVersion: "1.0",
				ActionCount: 2, Enabled: true, Confidence: 1}},
		}}),
	})

	request := httptest.NewRequest(http.MethodGet, "/api/v1/scenes/scene-1", nil)
	response := httptest.NewRecorder()
	handler.Routes().ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", response.Code, response.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	encoded := response.Body.String()
	for _, forbidden := range []string{"relativePath", "locator", "/media/"} {
		if strings.Contains(encoded, forbidden) {
			t.Fatalf("public graph leaked storage detail %q: %s", forbidden, encoded)
		}
	}
	if body["id"] != "scene-1" || !strings.Contains(encoded, `"sourceId":"source-1"`) ||
		!strings.Contains(encoded, `"projection":"equirectangular_180"`) ||
		!strings.Contains(encoded, `"reviewStatus":"pending"`) ||
		!strings.Contains(encoded, `"timedActions":[{"assetId":"00000000-0000-4000-8000-000000000052","axis":"stroke"`) ||
		body["artworkState"] != "missing" {
		t.Fatalf("public graph omitted canonical relationships: %s", encoded)
	}

	graph.Editions[0].Presentations[0].Renditions[0].Availability.AvailableLocations = nil
	handler = httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "fixture-user", Roles: []string{"user"},
		}},
		Catalog: catalogread.New(canonicalSceneStoreStub{graph: graph}),
	})
	withoutLocations := httptest.NewRecorder()
	handler.Routes().ServeHTTP(withoutLocations, httptest.NewRequest(http.MethodGet, "/api/v1/scenes/scene-1", nil))
	if withoutLocations.Code != http.StatusOK || !strings.Contains(withoutLocations.Body.String(), `"availability":[]`) {
		t.Fatalf("cataloged rendition without remaining sources is not representable: %d %s",
			withoutLocations.Code, withoutLocations.Body.String())
	}
}

func TestCanonicalSceneReadMapsMissingSceneToSafeNotFound(t *testing.T) {
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "fixture-user", Roles: []string{"user"},
		}},
		Catalog: catalogread.New(canonicalSceneStoreStub{err: storage.ErrSceneNotFound}),
	})
	request := httptest.NewRequest(http.MethodGet, "/api/v1/scenes/missing", nil)
	response := httptest.NewRecorder()

	handler.Routes().ServeHTTP(response, request)

	if response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), "database") {
		t.Fatalf("unexpected missing-scene response: %d %s", response.Code, response.Body.String())
	}
}

func TestCanonicalSceneReadFailsInsteadOfReportingUnreadablePartsAsMissing(t *testing.T) {
	graph := storage.CanonicalSceneGraph{
		Library: storage.Library{ID: "library-1", Name: "Collection"},
		Scene:   storage.Scene{ID: "scene-1", LibraryID: "library-1", Title: "Canonical"},
		Editions: []storage.EditionGraph{{Edition: storage.Edition{ID: "edition-1"},
			Presentations: []storage.PresentationGraph{{Presentation: storage.Presentation{ID: "presentation-1"},
				Renditions: []storage.RenditionGraph{{Rendition: storage.Rendition{ID: "rendition-1"}}}}}}},
	}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "fixture-user", Roles: []string{"user"},
		}},
		Catalog: catalogread.New(canonicalSceneStoreStub{graph: graph,
			timedErr: errors.New("timed actions unavailable")}),
	})
	response := httptest.NewRecorder()

	handler.Routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/scenes/scene-1", nil))

	if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "timed actions unavailable") {
		t.Fatalf("unreadable timed actions were not reported as a failed read: %d %s", response.Code, response.Body.String())
	}
}

func TestCanonicalSceneBrowseAliasAndEditPublicSeams(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	ctx := context.Background()
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) == 0 {
		t.Fatalf("load scene blob: %#v %v", locations, err)
	}
	legacy, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "Legacy scene", Aliases: []storage.CreateExternalAliasParams{{
			Namespace: "stash", ExternalID: "42",
		}}, Editions: []storage.CreateEditionParams{{Name: "VR edition",
			Presentations: []storage.CreatePresentationParams{{Kind: "vr180", Projection: "equirectangular_180",
				StereoLayout: "side_by_side", EyeOrder: "left_first", FlatViewMode: "viewport",
				Renditions: []storage.CreateRenditionParams{{BlobID: locations[0].BlobID, Label: "VR 4K"}},
			}}}},
	})
	if err != nil {
		t.Fatalf("create aliased scene: %v", err)
	}
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Canonical performer",
	})
	if err != nil {
		t.Fatalf("create scene performer: %v", err)
	}
	if err := database.SetSceneCatalogEntities(ctx, legacy.Scene.ID, storage.CatalogEntityPerformer, []string{performer.ID}); err != nil {
		t.Fatalf("relate scene performer: %v", err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "local-scene", Name: "Scene fixture provider", Version: "1",
		AllowedFields: []string{"title"},
	})
	if err != nil {
		t.Fatalf("create scene metadata provider: %v", err)
	}
	if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, legacy.Scene.ID, []storage.ProviderMetadataClaim{{
		Field: "title", ValueJSON: json.RawMessage(`"Legacy scene"`), EvidenceJSON: json.RawMessage(`{"match":"fixture"}`),
		Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC(),
	}}); err != nil {
		t.Fatalf("organize scene with provider metadata: %v", err)
	}
	identity := identityResolverStub{principal: httpapi.Principal{
		Kind: httpapi.PrincipalOIDCUser, Subject: "scene-admin", Roles: []string{"admin"},
	}}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Scenes:   database,
		Audit:    database,
		Identity: &identity,
	})
	routes := handler.Routes()

	first := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/scenes?limit=1", nil, http.StatusOK)
	items, ok := first["items"].([]any)
	if !ok || len(items) != 1 || first["nextCursor"] == nil {
		t.Fatalf("scene browse was not bounded: %#v", first)
	}
	path := "/api/v1/libraries/" + library.ID + "/scenes?limit=1&countMode="
	bounded := performJSONRequest(t, routes, http.MethodGet, path+"page", nil, http.StatusOK)
	if bounded["total"] != float64(1) || bounded["nextCursor"] != first["nextCursor"] || first["total"] == bounded["total"] {
		t.Fatalf("page totals must preserve navigation: %#v", bounded)
	}
	for _, invalid := range []string{"", "bad", "exact&countMode=page"} {
		performJSONRequest(t, routes, http.MethodGet, path+invalid, nil, http.StatusBadRequest)
	}
	for _, filter := range []string{"contentType=film", "sourceId=" + locations[0].SourceID} {
		performJSONRequest(t, routes, http.MethodGet,
			"/api/v1/libraries/"+library.ID+"/scenes?limit=1&cursor="+first["nextCursor"].(string)+"&"+filter, nil, http.StatusBadRequest)
	}
	second := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/scenes?limit=1&cursor="+first["nextCursor"].(string), nil, http.StatusOK)
	if items, ok := second["items"].([]any); !ok || len(items) != 1 || second["nextCursor"] != nil {
		t.Fatalf("scene browse cursor did not continue deterministically: %#v", second)
	}
	filtered := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/scenes?limit=10&q=Legacy", nil, http.StatusOK)
	filteredItems, ok := filtered["items"].([]any)
	if !ok || len(filteredItems) != 1 || filteredItems[0].(map[string]any)["id"] != legacy.Scene.ID {
		t.Fatalf("scene title search did not span the canonical collection: %#v", filtered)
	}
	organized := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/scenes?limit=10&organization=organized", nil, http.StatusOK)
	organizedItems, ok := organized["items"].([]any)
	if !ok || len(organizedItems) != 1 || organizedItems[0].(map[string]any)["id"] != legacy.Scene.ID ||
		organizedItems[0].(map[string]any)["organized"] != true {
		t.Fatalf("organized scene filter did not select provider-backed scene: %#v", organized)
	}
	unorganized := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/scenes?limit=10&organization=unorganized", nil, http.StatusOK)
	unorganizedItems, ok := unorganized["items"].([]any)
	if !ok || len(unorganizedItems) != 1 || unorganizedItems[0].(map[string]any)["id"] == legacy.Scene.ID ||
		unorganizedItems[0].(map[string]any)["organized"] != false {
		t.Fatalf("unorganized scene filter did not select provider-free scene: %#v", unorganized)
	}
	for _, literal := range []string{"%25", "_"} {
		filtered = performJSONRequest(t, routes, http.MethodGet,
			"/api/v1/libraries/"+library.ID+"/scenes?limit=10&q="+literal, nil, http.StatusOK)
		if items, ok := filtered["items"].([]any); !ok || len(items) != 0 {
			t.Fatalf("scene title search treated %q as a wildcard: %#v", literal, filtered)
		}
	}
	filtered = performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/scenes?limit=10&sort=duration&direction=desc&performerId="+performer.ID,
		nil, http.StatusOK)
	filteredItems = filtered["items"].([]any)
	if len(filteredItems) != 1 {
		t.Fatalf("canonical relationship filter did not select one scene: %#v", filtered)
	}
	filteredScene := filteredItems[0].(map[string]any)
	performers, ok := filteredScene["performers"].([]any)
	if !ok || len(performers) != 1 || performers[0].(map[string]any)["id"] != performer.ID ||
		filteredScene["durationMs"] != float64(0) || filteredScene["isVr"] != true {
		t.Fatalf("canonical browse omitted relationship or media facts: %#v", filteredScene)
	}

	resolved := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/scenes/resolve?namespace=stash&externalId=42", nil, http.StatusOK)
	if resolved["sceneId"] != legacy.Scene.ID {
		t.Fatalf("legacy alias did not resolve to its Velvet ID: %#v", resolved)
	}
	updated := performJSONRequest(t, routes, http.MethodPatch, "/api/v1/scenes/"+legacy.Scene.ID,
		map[string]any{"title": "Canonical title"}, http.StatusOK)
	if updated["id"] != legacy.Scene.ID || updated["title"] != "Canonical title" {
		t.Fatalf("scene edit did not round-trip through the canonical graph: %#v", updated)
	}
	events, err := database.ListAuthorizationAuditEvents(ctx, 10)
	if err != nil || len(events) < 2 || events[0].Outcome != "succeeded" ||
		events[0].Action != "PATCH /api/v1/scenes/{sceneId}" {
		t.Fatalf("scene edit audit evidence is missing: %#v %v", events, err)
	}
	identity = identityResolverStub{principal: httpapi.Principal{
		Kind: httpapi.PrincipalOIDCUser, Subject: "scene-user", Roles: []string{"user"},
	}}
	performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/scenes?limit=10&organization=unorganized", nil, http.StatusForbidden)
}

func TestLocationContentTypes(t *testing.T) {
	ctx := context.Background()
	db, library, scene := createHTTPCatalogFixture(t)
	files, err := db.ListFileLocations(ctx, library.ID)
	if err != nil || len(files) != 1 {
		t.Fatalf("fixture files: %v %v", files, err)
	}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Scenes: db, Libraries: db, LibrarySources: db, Audit: db,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "operator", Roles: []string{"admin"}}},
	}).Routes()
	base := "/api/v1/libraries/" + library.ID
	source := base + "/sources/" + files[0].SourceID
	title := "/api/v1/scenes/" + scene.ID
	check := func(kind, extra string) {
		t.Helper()
		page := performJSONRequest(t, routes, http.MethodGet, base+"/scenes?contentType="+kind+extra, nil, http.StatusOK)
		items := page["items"].([]any)
		if page["total"] != float64(1) || len(items) != 1 || items[0].(map[string]any)["id"] != scene.ID || items[0].(map[string]any)["contentType"] != kind {
			t.Fatalf("want one %s title, got %#v", kind, page)
		}
	}
	if got := performJSONRequest(t, routes, http.MethodGet, source, nil, http.StatusOK); got["contentType"] != "mixed" {
		t.Fatal(got)
	}
	check("unclassified", "")
	performJSONRequest(t, routes, http.MethodPatch, source, map[string]any{"contentType": "film"}, http.StatusOK)
	if got := performJSONRequest(t, routes, http.MethodPatch, source, map[string]any{"name": "Movies HD"}, http.StatusOK); got["contentType"] != "film" {
		t.Fatal(got)
	}
	check("film", "")
	if err := db.RefreshContentCategoriesNow(ctx); err != nil {
		t.Fatal(err)
	}
	check("film", "&video=flat&sort=duration&sourceId="+files[0].SourceID)
	performJSONRequest(t, routes, http.MethodPatch, source, map[string]any{"contentType": "movie"}, http.StatusBadRequest)
	for _, q := range []string{"contentType=mixed", "sourceId=bad", "contentType=film&contentType=scene", "orientation=portrait&contentType=film", "orientation=portrait&video=vr", "orientation=landscape", "orientation=portrait&orientation=portrait", "orientation=portrait&ids=" + scene.ID} {
		performJSONRequest(t, routes, http.MethodGet, base+"/scenes?"+q, nil, http.StatusBadRequest)
	}
	second := performJSONRequest(t, routes, http.MethodPost, base+"/sources", map[string]any{"name": "Scenes", "kind": "filesystem", "locator": t.TempDir(), "enabled": true, "contentType": "scene"}, http.StatusCreated)
	id := second["id"].(string)
	if page := performJSONRequest(t, routes, http.MethodGet, base+"/scenes?sourceId="+id, nil, http.StatusOK); page["total"] != float64(0) {
		t.Fatal(page)
	}
	now := time.Now().UTC()
	if err := db.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: id, RelativePath: "copy.mp4", SHA256: strings.Repeat("f", 64), Size: 42, ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	check("conflict", "&sort=release_date&sourceId="+id+"&sourceId="+files[0].SourceID)
	edit := func(override, want string) {
		t.Helper()
		body := map[string]any{"title": scene.Title}
		if override != "" {
			body["contentTypeOverride"] = override
		}
		got := performJSONRequest(t, routes, http.MethodPatch, title, body, http.StatusOK)
		if got["contentType"] != want || (want == "film" && got["contentTypeOverride"] != "film") || (want == "conflict" && got["contentTypeOverride"] != nil) {
			t.Fatal(got)
		}
	}
	performJSONRequest(t, routes, http.MethodPatch, title, map[string]any{"title": scene.Title, "contentTypeOverride": "mixed"}, http.StatusBadRequest)
	edit("film", "film")
	edit("", "film")
	check("film", "")
	edit("inherit", "conflict")
	resolve := base + "/source-classifications/resolve"
	choice := map[string]any{"sceneId": scene.ID, "contentType": "scene"}
	performJSONRequest(t, vrRoutes(t, db, "user"), http.MethodPost, resolve, choice, http.StatusForbidden)
	performJSONRequest(t, routes, http.MethodPost, resolve, choice, http.StatusNoContent)
	check("scene", "")
	choice["contentType"] = "film"
	performJSONRequest(t, routes, http.MethodPost, resolve, choice, http.StatusConflict)
	check("scene", "")
	edit("inherit", "conflict")
	performJSONRequest(t, routes, http.MethodPatch, source, map[string]any{"enabled": false}, http.StatusOK)
	check("scene", "")
	performJSONRequest(t, routes, http.MethodPatch, base+"/sources/"+id, map[string]any{"contentType": "gallery"}, http.StatusOK)
	check("unclassified", "")
}

func TestSourceClassificationReview(t *testing.T) {
	db, lib, scene := createHTTPCatalogFixture(t)
	base := "/api/v1/libraries/" + lib.ID
	path := base + "/source-classifications"
	admin := vrRoutes(t, db, "admin")
	user := vrRoutes(t, db, "user")
	performJSONRequest(t, user, http.MethodGet, path, nil, http.StatusForbidden)
	performJSONRequest(t, user, http.MethodPost, path, map[string]any{}, http.StatusForbidden)
	review := func() []any {
		return performJSONRequest(t, admin, http.MethodGet, path, nil, http.StatusOK)["items"].([]any)
	}
	first := review()[0].(map[string]any)
	if first["titleCount"] != float64(1) {
		t.Fatal(first)
	}
	for _, dir := range []string{"/media/movies/hd", "/media/vr/scenes"} {
		performJSONRequest(t, admin, http.MethodPost, base+"/sources", map[string]any{"name": strings.TrimPrefix(dir, "/media/"), "kind": "filesystem", "locator": dir, "enabled": true}, http.StatusCreated)
	}
	var choices []map[string]any
	for _, row := range review() {
		item := row.(map[string]any)
		if item["sourceId"] == first["sourceId"] {
			continue
		}
		vr := item["locator"] == "/media/vr/scenes"
		if item["suggestVR"] != vr || (vr && item["contentType"] != "scene") || (!vr && item["contentType"] != "film") {
			t.Fatal(item)
		}
		choices = append(choices, map[string]any{"sourceId": item["sourceId"], "revision": item["revision"], "contentType": item["contentType"], "enableVR": vr})
	}
	if len(choices) != 2 {
		t.Fatal(choices)
	}
	if choices[0]["sourceId"].(string) > choices[1]["sourceId"].(string) {
		choices[0], choices[1] = choices[1], choices[0]
	}
	post := func(items []map[string]any, status int) {
		t.Helper()
		performJSONRequest(t, admin, http.MethodPost, path, map[string]any{"items": items}, status)
	}
	post([]map[string]any{choices[0], choices[0]}, http.StatusBadRequest)
	revision := choices[1]["revision"]
	choices[1]["revision"] = "stale"
	post(choices, http.StatusConflict)
	if len(review()) != 3 {
		t.Fatal("partial apply")
	}
	choices[1]["revision"] = revision
	post(choices, http.StatusOK)
	post(choices, http.StatusConflict)
	if len(review()) != 1 {
		t.Fatal("classified locations still proposed")
	}
	for _, choice := range choices {
		got := performJSONRequest(t, admin, http.MethodGet, base+"/sources/"+choice["sourceId"].(string), nil, http.StatusOK)
		if got["contentType"] != choice["contentType"] || got["vrLibrary"] != choice["enableVR"] {
			t.Fatal(got)
		}
	}
	film := "film"
	if _, err := db.UpdateScene(context.Background(), scene.ID, storage.UpdateSceneParams{Title: scene.Title, Actor: "admin", ContentTypeOverride: &film}); err != nil {
		t.Fatal(err)
	}
	if row := review()[0].(map[string]any); row["titleCount"] != float64(0) {
		t.Fatal(row)
	}
}

func TestHeadsetAvailableScenesFilter(t *testing.T) {
	db, library, scene := createHTTPCatalogFixture(t)
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{Scenes: db, LibrarySources: db, Identity: identityResolverStub{principal: alicePrincipal}}).Routes()
	check := func(only bool, want int) {
		t.Helper()
		for _, query := range []string{"?countMode=page", "?ids=" + scene.ID, "?countMode=page&sort=created_at"} {
			r := httptest.NewRequest(http.MethodGet, "/api/v1/libraries/"+library.ID+"/scenes"+query, nil)
			if only {
				if query == "?countMode=page&sort=created_at" {
					r.Header.Set("Velvet-Scene-Fields", "id")
				}
				r.Header.Set("Velvet-Available-Only", "true")
			}
			w := httptest.NewRecorder()
			routes.ServeHTTP(w, r)
			var page struct {
				Items []json.RawMessage `json:"items"`
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Items) != want {
				t.Fatalf("filter=%v %s wanted %d, got %d %s", only, query, want, w.Code, w.Body.String())
			}
			if want == 1 && r.Header.Get("Velvet-Scene-Fields") == "id" && string(page.Items[0]) != `{"id":"`+scene.ID+`"}` {
				t.Fatalf("link projection: %s", page.Items[0])
			}
		}
	}
	check(true, 1)
	sources, err := db.ListLibrarySourcesByLibrary(t.Context(), library.ID)
	if err != nil || len(sources) != 1 {
		t.Fatalf("sources %v %v", sources, err)
	}
	src := sources[0]
	if _, err = db.UpdateLibrarySource(t.Context(), src.ID, storage.CreateLibrarySourceParams{LibraryID: library.ID, Name: src.Name, Kind: src.Kind, Locator: src.Locator, Enabled: false}); err != nil {
		t.Fatal(err)
	}
	check(true, 0)
	check(false, 1)
}

func TestHeadsetLinksAndScanPageTogether(t *testing.T) {
	db, library, first := createHTTPCatalogFixture(t)
	files, err := db.ListFileLocations(t.Context(), library.ID)
	if err != nil || len(files) != 1 {
		t.Fatalf("initial inventory: %v %v", files, err)
	}
	second, err := db.CreateCanonicalSceneGraph(t.Context(), storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "Second scene", Editions: []storage.CreateEditionParams{{Name: "Second",
			Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "native", Renditions: []storage.CreateRenditionParams{{BlobID: files[0].BlobID, Label: "Second"}}}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{Scenes: db, Identity: identityResolverStub{principal: alicePrincipal}}).Routes()
	base := "/api/v1/libraries/" + library.ID + "/scenes?limit=1&countMode=page&sort=created_at&direction=desc"
	for _, links := range []bool{true, false} {
		cursor := ""
		for i, want := range []string{second.Scene.ID, first.ID} {
			req := httptest.NewRequest(http.MethodGet, base+cursor, nil)
			req.Header.Set("Velvet-Available-Only", "true")
			if links {
				req.Header.Set("Velvet-Scene-Fields", "id")
			}
			w := httptest.NewRecorder()
			routes.ServeHTTP(w, req)
			var page struct {
				Items      []struct{ ID string }
				NextCursor string
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Items) != 1 || page.Items[0].ID != want || (page.NextCursor != "") != (i == 0) {
				t.Fatalf("links %v page %d: %d %s", links, i, w.Code, w.Body.String())
			}
			cursor = "&cursor=" + page.NextCursor
			if i == 0 {
				w = httptest.NewRecorder()
				routes.ServeHTTP(w, httptest.NewRequest(http.MethodGet, base+cursor, nil))
				if w.Code != 400 {
					t.Fatalf("cursor escaped availability filter: %d", w.Code)
				}
			}
		}
	}
}
