package storage_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// legacyBabepediaFixture creates a performer and an enabled gallery
// provider of adapter, and returns an import of gallery p1:images holding
// one file per external ID.
func legacyBabepediaFixture(t *testing.T, adapter string) (*storage.Database, string, storage.ProviderGalleryImport) {
	t.Helper()
	database, library, _ := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Rilla Rook",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: "p1"}},
	})
	if err != nil {
		t.Fatalf("create performer: %v", err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "1", Adapter: adapter,
		Endpoint: "https://stashdb.org/graphql", ImageHosts: []string{"images.example"},
		AllowedFields: []string{"external_alias", "performer_image_set"},
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, AutoGalleryPull: true, ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator"); err != nil {
		t.Fatalf("enable provider: %v", err)
	}
	return database, library.ID, storage.ProviderGalleryImport{ProviderID: provider.ID, PerformerEntityID: performer.ID,
		PerformerExternalID: "p1", GalleryExternalID: "p1:images", Title: "Rilla Rook",
		SourceRoot: "/data/images/performers/gallery/stashdb", ObservedAt: time.Now().UTC()}
}

func legacyGalleryFile(params storage.ProviderGalleryImport, externalID, digit string) storage.ProviderGalleryFile {
	digest := strings.Repeat(digit, 64)
	return storage.ProviderGalleryFile{ExternalID: externalID,
		RelativePath: params.PerformerEntityID + "/" + providerStorageSegmentForTest(params.GalleryExternalID) + "/" + digest + ".jpg",
		SHA256:       digest, Size: 10, Rights: "licensed", Attribution: "Provider"}
}

func galleryImageKeys(gallery storage.CatalogGallery) []string {
	keys := []string{}
	for _, item := range gallery.Items {
		keys = append(keys, item.Image.IdentityKey)
	}
	return keys
}

func locationAvailable(t *testing.T, database *storage.Database, libraryID, relativePath string) bool {
	t.Helper()
	locations, err := database.ListFileLocations(context.Background(), libraryID)
	if err != nil {
		t.Fatalf("list file locations: %v", err)
	}
	for _, location := range locations {
		if location.RelativePath == relativePath {
			return location.Available
		}
	}
	t.Fatalf("no file location for %s", relativePath)
	return false
}

// A stash-box performer's portrait set keeps the legacy Babepedia images an
// earlier version put in it. The set is no gallery now; its
// images are what each import returns.
func TestLegacyBabepediaImagesStayInStashBoxGalleries(t *testing.T) {
	t.Parallel()
	database, libraryID, params := legacyBabepediaFixture(t, storage.MetadataProviderAdapterStashBox)
	ctx := context.Background()
	stashdb, babepedia := legacyGalleryFile(params, "stashdb-1", "a"), legacyGalleryFile(params, "babepedia:abc", "b")
	params.Files = []storage.ProviderGalleryFile{stashdb, babepedia}
	if gallery, err := database.ImportProviderGallery(ctx, params); err != nil || len(gallery.Items) != 2 {
		t.Fatalf("first import: %#v, %v", gallery, err)
	}

	params.Files = []storage.ProviderGalleryFile{stashdb}
	gallery, err := database.ImportProviderGallery(ctx, params)
	if err != nil {
		t.Fatalf("second import: %v", err)
	}
	if keys := strings.Join(galleryImageKeys(gallery), ","); keys != "stashdb-1,babepedia:abc" {
		t.Fatalf("the legacy Babepedia image left the gallery: %s", keys)
	}
	if !locationAvailable(t, database, libraryID, babepedia.RelativePath) {
		t.Fatal("the legacy Babepedia file location was staled")
	}

	// Normal pruning still works: a stash-box image the provider dropped goes.
	params.Files = []storage.ProviderGalleryFile{legacyGalleryFile(params, "stashdb-2", "c")}
	gallery, err = database.ImportProviderGallery(ctx, params)
	if err != nil {
		t.Fatalf("third import: %v", err)
	}
	if keys := strings.Join(galleryImageKeys(gallery), ","); keys != "stashdb-2,babepedia:abc" {
		t.Fatalf("pruning after the Babepedia retention = %s", keys)
	}
	if locationAvailable(t, database, libraryID, stashdb.RelativePath) {
		t.Fatal("the dropped stash-box image's file location is still available")
	}
	if !locationAvailable(t, database, libraryID, babepedia.RelativePath) {
		t.Fatal("the legacy Babepedia file location was staled by the third import")
	}
}

func TestLegacyBabepediaRetentionIsOnlyForStashBoxGalleries(t *testing.T) {
	t.Parallel()
	database, libraryID, params := legacyBabepediaFixture(t, storage.MetadataProviderAdapterPerformerGallery)
	ctx := context.Background()
	stashdb, babepedia := legacyGalleryFile(params, "stashdb-1", "a"), legacyGalleryFile(params, "babepedia:abc", "b")
	params.Files = []storage.ProviderGalleryFile{stashdb, babepedia}
	if _, err := database.ImportProviderGallery(ctx, params); err != nil {
		t.Fatalf("first import: %v", err)
	}
	params.Files = []storage.ProviderGalleryFile{stashdb}
	gallery, err := database.ImportProviderGallery(ctx, params)
	if err != nil {
		t.Fatalf("second import: %v", err)
	}
	if keys := strings.Join(galleryImageKeys(gallery), ","); keys != "stashdb-1" {
		t.Fatalf("a non-stash-box gallery kept a dropped image: %s", keys)
	}
	if locationAvailable(t, database, libraryID, babepedia.RelativePath) {
		t.Fatal("a non-stash-box gallery kept a dropped file location")
	}
}
