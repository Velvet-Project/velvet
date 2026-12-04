package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/catalogread"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	metadataservice "github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Provider ID details over HTTP: the entity graph an
// administrator reads says what each external alias is in a separate field;
// externalAliases is the same for every caller, and the details are never
// computed for other readers.
func TestEntityGraphProviderAliasDetailsAreAdministratorOnly(t *testing.T) {
	ctx := context.Background()
	database, library, _ := createHTTPCatalogFixture(t)
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://stashdb.org/graphql", AllowedFields: []string{"external_alias", "name", "disambiguation"},
	})
	if err != nil {
		t.Fatal(err)
	}
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID,
		Kind: storage.CatalogEntityPerformer, Name: "Clara Chapel",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: "0c8b-merged"}}})
	if err != nil {
		t.Fatal(err)
	}
	earlier := time.Date(2026, 10, 1, 8, 0, 0, 0, time.UTC)
	later := time.Date(2026, 11, 12, 9, 30, 0, 0, time.UTC)
	apply := func(evidence string, observed time.Time, fields ...[2]string) {
		t.Helper()
		claims := []storage.ProviderMetadataClaim{}
		for _, field := range fields {
			claims = append(claims, storage.ProviderMetadataClaim{Field: field[0], ValueJSON: json.RawMessage(field[1]),
				EvidenceJSON: json.RawMessage(evidence), Confidence: 1, Authority: 50, ObservedAt: observed})
		}
		if _, err := database.AccumulateMetadataClaims(ctx, provider.ID, performer.ID, claims); err != nil {
			t.Fatal(err)
		}
	}
	apply(`{"externalId":"0c8b-merged","deleted":true,"mergedIntoId":"30eb-live"}`, earlier,
		[2]string{"name", `"Clara Corvine"`}, [2]string{"disambiguation", `"X-Arc"`})
	apply(`{"plugin":{"id":"app.velvetproject.metadata.stashbox"},"sourceEvidence":{"externalId":"30eb-live"}}`, later,
		[2]string{"name", `"Clara Chapel"`},
		[2]string{"external_alias", `{"namespace":"stashdb","externalId":"30eb-live"}`},
		[2]string{"external_alias", `{"namespace":"stashdb","externalId":"249b-older"}`})

	read := func(principal httpapi.Principal) map[string]any {
		t.Helper()
		routes := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identityResolverStub{principal: principal},
			Audit: database, Entities: database, Catalog: catalogread.New(database)}).Routes()
		return performJSONRequest(t, routes, http.MethodGet,
			"/api/v1/libraries/"+library.ID+"/entities/"+performer.ID, nil, http.StatusOK)
	}
	// The same aliases for everyone; an ID StashDB merged into the current record carries retiredInto,
	// additively: the redirected one, and the one the current record lists.
	plain := `[{"namespace":"stashdb","externalId":"0c8b-merged","retiredInto":"30eb-live"},` +
		`{"namespace":"stashdb","externalId":"249b-older","retiredInto":"30eb-live"},{"namespace":"stashdb","externalId":"30eb-live"}]`
	details := `[` +
		`{"namespace":"stashdb","externalId":"30eb-live","status":"current","name":"Clara Chapel",` +
		`"lastSeenAt":"2026-11-12T09:30:00Z","url":"https://stashdb.org/performers/30eb-live"},` +
		`{"namespace":"stashdb","externalId":"0c8b-merged","status":"merged","mergedIntoExternalId":"30eb-live",` +
		`"name":"Clara Corvine","disambiguation":"X-Arc","lastSeenAt":"2026-10-01T08:00:00Z",` +
		`"url":"https://stashdb.org/performers/0c8b-merged"},` +
		`{"namespace":"stashdb","externalId":"249b-older","status":"unknown","mergedIntoExternalId":"30eb-live",` +
		`"url":"https://stashdb.org/performers/249b-older"}]`
	// Administrators, by role or by a server:admin device credential, get the
	// details beside the unchanged aliases.
	for _, principal := range []httpapi.Principal{
		{Kind: httpapi.PrincipalOIDCUser, Subject: "admin", Roles: []string{"admin"}},
		{Kind: httpapi.PrincipalDeviceToken, Subject: "admin-device", Scopes: []string{"server:admin"}},
	} {
		graph := read(principal)
		requireCanonicalJSON(t, principal.Subject+" aliases", graph["externalAliases"], plain)
		requireCanonicalJSON(t, principal.Subject+" alias details", graph["externalAliasDetails"], details)
		requireCanonicalJSON(t, principal.Subject+" alias details incomplete", graph["externalAliasDetailsIncomplete"],
			`false`)
	}
	for _, principal := range []httpapi.Principal{
		{Kind: httpapi.PrincipalOIDCUser, Subject: "viewer", Roles: []string{"user"}},
		{Kind: httpapi.PrincipalDeviceToken, Subject: "device", Scopes: []string{"catalog:read", "catalog:write"}},
	} {
		graph := read(principal)
		requireCanonicalJSON(t, principal.Subject+" aliases", graph["externalAliases"], plain)
		for _, field := range []string{"externalAliasDetails", "externalAliasDetailsIncomplete"} {
			if _, leaked := graph[field]; leaked {
				t.Fatalf("%s received %s: %#v", principal.Subject, field, graph[field])
			}
		}
	}
}

// The scene edit panel reads its provider ID details from the
// administrator-only match evidence; the shared scene payload is unchanged.
func TestProviderAliasDetailsInSceneMatchEvidence(t *testing.T) {
	ctx := context.Background()
	database, library, scene := createHTTPCatalogFixture(t)
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://stashdb.org/graphql", AllowedFields: []string{"external_alias", "title"},
	})
	if err != nil {
		t.Fatal(err)
	}
	observed := time.Date(2026, 11, 12, 9, 30, 0, 0, time.UTC)
	if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, scene.ID, []storage.ProviderMetadataClaim{
		{Field: "title", ValueJSON: json.RawMessage(`"Live Title"`), EvidenceJSON: json.RawMessage(`{"externalId":"s-live"}`),
			Confidence: 1, Authority: 50, ObservedAt: observed},
		{Field: "external_alias", ValueJSON: json.RawMessage(`{"namespace":"stashdb","externalId":"s-live"}`),
			EvidenceJSON: json.RawMessage(`{"externalId":"s-live"}`), Confidence: 1, Authority: 50, ObservedAt: observed},
	}); err != nil {
		t.Fatal(err)
	}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "admin", Roles: []string{"admin"}}},
		Audit: database, Scenes: database, Metadata: database, Entities: database,
		MatchEvidence: metadataservice.NewMatchEvidence(database), Catalog: catalogread.New(database),
	}).Routes()
	evidence := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/metadata/scenes/"+scene.ID+"/match-evidence", nil, http.StatusOK)
	requireCanonicalJSON(t, "scene alias details", evidence["externalAliasDetails"], `[`+
		`{"namespace":"stashdb","externalId":"s-live","status":"current","name":"Live Title",`+
		`"lastSeenAt":"2026-11-12T09:30:00Z","url":"https://stashdb.org/scenes/s-live"}]`)
	requireCanonicalJSON(t, "scene alias details incomplete", evidence["externalAliasDetailsIncomplete"], `false`)
	sceneGraph := performJSONRequest(t, routes, http.MethodGet, "/api/v1/scenes/"+scene.ID, nil, http.StatusOK)
	requireCanonicalJSON(t, "shared scene aliases", sceneGraph["externalAliases"],
		`[{"namespace":"stashdb","externalId":"s-live"}]`)
}

// A provider ID's detail carries imageUrl, the library image endpoint of an
// image already imported from that record; IDs without one have
// none.
func TestProviderAliasDetailsCarryTheImportedImageURL(t *testing.T) {
	ctx := context.Background()
	database, library, _ := createHTTPCatalogFixture(t)
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://stashdb.org/graphql", AllowedFields: []string{"external_alias", "performer_image_set"},
		ImageHosts: []string{"images.invalid"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, AutoGalleryPull: true, ContentProfile: storage.MetadataContentProfileAdult}, "operator"); err != nil {
		t.Fatal(err)
	}
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID,
		Kind: storage.CatalogEntityPerformer, Name: "Tinna",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: "e1f0a971-live"},
			{Namespace: "stashdb", ExternalID: "5e1d0a71-older"}}})
	if err != nil {
		t.Fatal(err)
	}
	candidates, err := database.UpsertMetadataMatchCandidates(ctx, provider.ID, performer.ID, "performer",
		[]storage.MetadataMatchCandidateInput{{ExternalID: "e1f0a971-live", DisplayName: "Tinna", EvidenceJSON: []byte(`{}`)}},
		time.Now().UTC())
	if err != nil || len(candidates) != 1 {
		t.Fatalf("seed candidate: %+v %v", candidates, err)
	}
	if _, err := database.ReviewMetadataMatchCandidate(ctx, provider.ID, candidates[0].ID, storage.MetadataMatchMatched, "approver"); err != nil {
		t.Fatal(err)
	}
	gallery, err := database.ImportProviderGallery(ctx, storage.ProviderGalleryImport{ProviderID: provider.ID,
		EntityID: performer.ID, EntityKind: "performer", EntityExternalID: "e1f0a971-live", GalleryExternalID: "g-1",
		Title: "Portraits", SourceRoot: t.TempDir(), ObservedAt: time.Now().UTC(),
		Files: []storage.ProviderGalleryFile{{ExternalID: "i-1", RelativePath: "portrait.jpg",
			SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Size: 10, Rights: "licensed"}}})
	if err != nil || len(gallery.Items) != 1 {
		t.Fatalf("import gallery: %+v %v", gallery, err)
	}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identityResolverStub{principal: httpapi.Principal{
		Kind: httpapi.PrincipalOIDCUser, Subject: "admin", Roles: []string{"admin"}}},
		Audit: database, Entities: database, Catalog: catalogread.New(database)}).Routes()
	graph := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/entities/"+performer.ID, nil, http.StatusOK)
	images := map[string]any{}
	for _, item := range graph["externalAliasDetails"].([]any) {
		detail := item.(map[string]any)
		images[detail["externalId"].(string)] = detail["imageUrl"]
	}
	want := "/api/v1/libraries/" + library.ID + "/images/" + gallery.Items[0].Image.ID + "/original"
	if images["e1f0a971-live"] != want || images["5e1d0a71-older"] != nil {
		t.Fatalf("alias images = %#v, want e1f0a971-live → %s and none for the older ID", images, want)
	}
}
