package storage_test

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// TestBrowseAdministratorFilters checks the fingerprint and provider-match
// browse filters through the public storage seam.
func TestBrowseAdministratorFilters(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storagetest.Config(t))
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Browse filters"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Media", Kind: storage.LibrarySourceKindFilesystem,
		Locator: t.TempDir(), Enabled: true,
	})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	now := time.Now().UTC()
	createScene := func(name string, digit string) (storage.Scene, string) {
		t.Helper()
		if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
			LibraryID: library.ID, SourceID: source.ID, RelativePath: name + ".mp4",
			SHA256: strings.Repeat(digit, 64), Size: 100, ModifiedAt: now, ObservedAt: now,
		}}); err != nil {
			t.Fatalf("observe %s: %v", name, err)
		}
		locations, err := database.ListFileLocations(ctx, library.ID)
		if err != nil {
			t.Fatalf("list locations: %v", err)
		}
		var blobID string
		for _, location := range locations {
			if location.RelativePath == name+".mp4" {
				blobID = location.BlobID
			}
		}
		graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
			LibraryID: library.ID, Title: name,
			Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{
				Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable",
				FlatViewMode: "native", Renditions: []storage.CreateRenditionParams{{BlobID: blobID, Label: "1080p", DurationMS: 60_000}},
			}}}},
		})
		if err != nil {
			t.Fatalf("create scene %s: %v", name, err)
		}
		return graph.Scene, blobID
	}
	current, currentBlob := createScene("Current pHash", "a")
	byteHashes, byteHashBlob := createScene("Byte hashes only", "b")
	outdated, outdatedBlob := createScene("Outdated pHash", "c")
	bare, _ := createScene("No fingerprints", "d")
	for blobID, values := range map[string][]storage.MediaFingerprintInput{
		currentBlob: {{Algorithm: storage.FingerprintStashVideoPHash, AlgorithmVersion: storage.FingerprintPHashVersion,
			Value: "0123456789abcdef", DurationMS: 60_000}},
		byteHashBlob: {{Algorithm: storage.FingerprintOSHash, AlgorithmVersion: storage.FingerprintOSHashVersion,
			Value: "0000000000020000"}},
		outdatedBlob: {{Algorithm: storage.FingerprintStashVideoPHash, AlgorithmVersion: "stash-v0.31.1",
			Value: "0123456789abcdef", DurationMS: 60_000}},
	} {
		if err := database.UpsertMediaFingerprints(ctx, blobID, values); err != nil {
			t.Fatalf("record fingerprints: %v", err)
		}
	}
	missing, err := database.ListScenesPage(ctx, storage.ListScenesPageParams{
		LibraryID: library.ID, Limit: 50, FingerprintMissing: true,
	})
	if err != nil {
		t.Fatalf("list scenes missing fingerprints: %v", err)
	}
	if got, want := sceneIDs(missing.Items), sortedIDs(byteHashes.ID, outdated.ID, bare.ID); got != want || missing.Total != 3 {
		t.Fatalf("missing fingerprint scenes = %s (total %d), want %s; %s is fingerprinted",
			got, missing.Total, want, current.ID)
	}
	combined, err := database.ListScenesPage(ctx, storage.ListScenesPageParams{
		LibraryID: library.ID, Limit: 50, FingerprintMissing: true, Query: "pHash",
	})
	if err != nil || len(combined.Items) != 1 || combined.Items[0].ID != outdated.ID || combined.Total != 1 {
		t.Fatalf("fingerprint filter did not combine with the title query: %#v, %v", combined, err)
	}

	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb-fixture", Name: "Fixture provider", Version: "1",
		AllowedFields: []string{"name"},
	})
	if err != nil {
		t.Fatalf("create metadata provider: %v", err)
	}
	createPerformer := func(name string, claims ...storage.CreateMetadataClaimParams) storage.CatalogEntity {
		t.Helper()
		entity, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
			LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: name, Claims: claims,
		})
		if err != nil {
			t.Fatalf("create performer %s: %v", name, err)
		}
		return entity
	}
	matched := createPerformer("Provider matched")
	if _, err := database.AccumulateMetadataClaims(ctx, provider.ID, matched.ID, []storage.ProviderMetadataClaim{{
		Field: "name", ValueJSON: json.RawMessage(`"Provider matched"`), EvidenceJSON: json.RawMessage(`{"externalId":"1"}`),
		Confidence: 1, Authority: 50, ObservedAt: now,
	}}); err != nil {
		t.Fatalf("record provider claim: %v", err)
	}
	// Imported and manual claims are not a metadata-provider match.
	imported := createPerformer("Imported only", storage.CreateMetadataClaimParams{
		Field: "name", ValueJSON: json.RawMessage(`"Imported only"`), Provider: "stash-json-export",
		ProviderVersion: "1", EvidenceJSON: json.RawMessage(`{}`), Confidence: 1, Authority: 10,
	})
	plain := createPerformer("No claims")
	if _, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityStudio, Name: "Unmatched studio",
	}); err != nil {
		t.Fatalf("create studio: %v", err)
	}
	unorganized := false
	first, err := database.ListCatalogEntitiesPage(ctx, storage.ListCatalogEntitiesPageParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Limit: 1, Organized: &unorganized,
	})
	if err != nil || len(first.Items) != 1 || !first.HasMore || first.Total != 2 {
		t.Fatalf("first unmatched performer page = %#v, %v", first, err)
	}
	last := first.Items[0]
	second, err := database.ListCatalogEntitiesPage(ctx, storage.ListCatalogEntitiesPageParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Limit: 1, Organized: &unorganized,
		AfterCreatedAt: last.CreatedAt, AfterID: last.ID,
	})
	if err != nil || len(second.Items) != 1 || second.HasMore {
		t.Fatalf("second unmatched performer page = %#v, %v", second, err)
	}
	if got, want := entityIDs(append(first.Items, second.Items...)), sortedIDs(imported.ID, plain.ID); got != want {
		t.Fatalf("unmatched performers = %s, want %s", got, want)
	}
	organized := true
	matchedPage, err := database.ListCatalogEntitiesPage(ctx, storage.ListCatalogEntitiesPageParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Limit: 50, Organized: &organized,
	})
	if err != nil || len(matchedPage.Items) != 1 || matchedPage.Items[0].ID != matched.ID || matchedPage.Total != 1 {
		t.Fatalf("matched performers = %#v, %v", matchedPage, err)
	}
	// A provider key configured only in another library does not match here.
	other, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Other library"})
	if err != nil {
		t.Fatalf("create other library: %v", err)
	}
	if _, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: other.ID, Key: "other-provider", Name: "Other provider", Version: "1", AllowedFields: []string{"name"},
	}); err != nil {
		t.Fatalf("create other provider: %v", err)
	}
	createPerformer("Foreign provider claim", storage.CreateMetadataClaimParams{
		Field: "name", ValueJSON: json.RawMessage(`"Foreign provider claim"`), Provider: "other-provider",
		ProviderVersion: "1", EvidenceJSON: json.RawMessage(`{}`), Confidence: 1, Authority: 10,
	})
	scoped, err := database.ListCatalogEntitiesPage(ctx, storage.ListCatalogEntitiesPageParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Limit: 50, Organized: &unorganized,
	})
	if err != nil || scoped.Total != 3 {
		t.Fatalf("a provider from another library counted as a match: %#v, %v", scoped, err)
	}
}

func sortedIDs(ids ...string) string {
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

func sceneIDs(scenes []storage.Scene) string {
	ids := make([]string, len(scenes))
	for index, scene := range scenes {
		ids[index] = scene.ID
	}
	return sortedIDs(ids...)
}

func entityIDs(entities []storage.CatalogEntity) string {
	ids := make([]string, len(entities))
	for index, entity := range entities {
		ids[index] = entity.ID
	}
	return sortedIDs(ids...)
}
