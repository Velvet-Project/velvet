package httpapi_test

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	jobservice "github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// TestMetadataProviderRunRejectsConflictingOptions pins the run-option
// combinations the HTTP API refuses and the message it gives for each.
func TestMetadataProviderRunRejectsConflictingOptions(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	provider, err := database.CreateMetadataProvider(context.Background(), storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "run-options", Name: "Run options", Version: "1",
		Adapter: storage.MetadataProviderAdapterCustomJSON, Endpoint: "https://metadata.example/claims",
		AllowedFields: []string{"external_alias"}, Timeout: time.Second, MaxResultBytes: 65536, RequestBudget: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := jobservice.New(database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = jobs.Close() })
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "metadata-admin", Roles: []string{"admin"},
		}},
		Audit: database, Scenes: database, Metadata: database,
		Jobs: jobs, JobRecords: database, Entities: database,
	})
	routes := handler.Routes()
	const galleryMessage = "Gallery pulls cannot be combined with a search, an external ID, or background mode."
	const lookupMessage = "Provide either a search query or an external ID, not both."
	long := func(length int) string { return strings.Repeat("a", length) }
	cases := []struct {
		name    string
		body    map[string]any
		message string
	}{
		{name: "uppercase UUIDs", body: map[string]any{"entityId": strings.ToUpper(scene.ID), "pullGalleries": true}},
		{name: "plain", body: map[string]any{}},
		{name: "background", body: map[string]any{"background": true}},
		{name: "gallery pull", body: map[string]any{"pullGalleries": true}},
		{name: "blank search in background", body: map[string]any{"background": true, "searchQuery": "  "}},
		{name: "search at limit", body: map[string]any{"searchQuery": " " + long(500) + " "}},
		{name: "external id at limit", body: map[string]any{"externalId": long(512)}},
		{name: "gallery pull search", body: map[string]any{"pullGalleries": true, "searchQuery": "q"}, message: galleryMessage},
		{name: "gallery pull external id", body: map[string]any{"pullGalleries": true, "externalId": "e"}, message: galleryMessage},
		{name: "gallery pull background", body: map[string]any{"pullGalleries": true, "background": true}, message: galleryMessage},
		{name: "gallery pull search too long", body: map[string]any{"pullGalleries": true, "searchQuery": long(501)}, message: galleryMessage},
		{name: "search too long", body: map[string]any{"searchQuery": long(501)}, message: lookupMessage},
		{name: "external id too long", body: map[string]any{"externalId": long(513)}, message: lookupMessage},
		{name: "search and external id", body: map[string]any{"searchQuery": "q", "externalId": "e"}, message: lookupMessage},
		{name: "background search", body: map[string]any{"background": true, "searchQuery": "q"}, message: lookupMessage},
		{name: "background external id", body: map[string]any{"background": true, "externalId": "e"}, message: lookupMessage},
	}
	for index, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			body := map[string]any{"entityId": scene.ID, "idempotencyKey": "run-options-" + strconv.Itoa(index)}
			for key, value := range test.body {
				body[key] = value
			}
			want := http.StatusAccepted
			if test.message != "" {
				want = http.StatusBadRequest
			}
			libraryID, providerID := library.ID, provider.ID
			if test.name == "uppercase UUIDs" {
				libraryID, providerID = strings.ToUpper(libraryID), strings.ToUpper(providerID)
			}
			response := performJSONRequest(t, routes, http.MethodPost,
				"/api/v1/libraries/"+libraryID+"/metadata/providers/"+providerID+"/runs", body, want)
			if test.message == "" {
				return
			}
			apiError, _ := response["error"].(map[string]any)
			if apiError["code"] != "invalid_job_request" || apiError["message"] != test.message {
				t.Fatalf("error = %#v, want message %q", response, test.message)
			}
		})
	}
}

func TestTMDBManualRunsRequireFilmOrPerformer(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	ctx := context.Background()
	accepted := time.Now().UTC()
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "plugin-tmdb", Name: "TMDB", Version: "1", Adapter: storage.MetadataProviderAdapterPlugin,
		PluginID: storage.MetadataTMDBPluginID, ContentProfile: storage.MetadataContentProfileGeneral, TermsAcceptedAt: &accepted,
		Endpoint: "https://api.themoviedb.org/3", AllowedFields: []string{"external_alias", "name"},
	})
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := jobservice.New(database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = jobs.Close() })
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "metadata-admin", Roles: []string{"admin"}}},
		Audit:    database, Scenes: database, Metadata: database, Jobs: jobs, JobRecords: database, Entities: database,
	}).Routes()
	for _, kind := range []string{"scene", "film", "inherit"} {
		_, err := database.UpdateScene(ctx, scene.ID, storage.UpdateSceneParams{Title: scene.Title, Actor: "operator", ContentTypeOverride: &kind})
		if err != nil {
			t.Fatal(err)
		}
		want := http.StatusBadRequest
		if kind == "film" {
			want = http.StatusAccepted
		}
		performJSONRequest(t, routes, http.MethodPost, "/api/v1/libraries/"+library.ID+"/metadata/providers/"+provider.ID+"/runs",
			map[string]any{"entityId": scene.ID, "idempotencyKey": "tmdb-" + kind, "externalId": "123"}, want)
	}
	for _, kind := range []storage.CatalogEntityKind{storage.CatalogEntityPerformer, storage.CatalogEntityStudio} {
		entity, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID, Kind: kind, Name: "Profile"})
		if err != nil {
			t.Fatal(err)
		}
		want := http.StatusBadRequest
		if kind == storage.CatalogEntityPerformer {
			want = http.StatusAccepted
		}
		performJSONRequest(t, routes, http.MethodPost, "/api/v1/libraries/"+library.ID+"/metadata/providers/"+provider.ID+"/runs", map[string]any{"entityId": entity.ID, "idempotencyKey": "tmdb-" + string(kind), "searchQuery": "Profile"}, want)
	}
}
