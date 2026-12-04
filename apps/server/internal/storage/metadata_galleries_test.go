package storage_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestImportsProviderGalleriesForGalleryFeedsStashBoxAndWebsitePlugins(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]struct {
		provider storage.MetadataProvider
		imports  bool
	}{
		"performer_gallery": {storage.MetadataProvider{Adapter: storage.MetadataProviderAdapterPerformerGallery}, true},
		"stash-box plugin": {storage.MetadataProvider{Adapter: storage.MetadataProviderAdapterPlugin,
			PluginID: storage.MetadataStashBoxPluginID}, true},
		"babepedia plugin": {storage.MetadataProvider{Adapter: storage.MetadataProviderAdapterPlugin,
			PluginID: storage.MetadataBabepediaPluginID}, true},
		"boobpedia plugin": {storage.MetadataProvider{Adapter: storage.MetadataProviderAdapterPlugin,
			PluginID: storage.MetadataBoobpediaPluginID}, true},
		"timestamp.trade plugin": {storage.MetadataProvider{Adapter: storage.MetadataProviderAdapterPlugin,
			PluginID: storage.MetadataTimestampTradePluginID}, false},
	} {
		if got := want.provider.ImportsProviderGalleries(); got != want.imports {
			t.Errorf("%s ImportsProviderGalleries = %v, want %v", name, got, want.imports)
		}
	}
}

func TestProviderGalleryExistsAfterAWebsiteProviderImportsIt(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Rilla Rook",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "babepedia", ExternalID: "Riley_Reid"}},
	})
	if err != nil {
		t.Fatalf("create performer: %v", err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "babepedia", Name: "Babepedia", Version: "1",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataBabepediaPluginID,
		ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://www.babepedia.com",
		AllowedFields: []string{"external_alias", "performer_image_set"}, ImageHosts: []string{"www.babepedia.com"},
		RequestBudget: 4, AutoGalleryPull: true, RefreshPolicy: storage.MetadataRefreshPolicyOnInterest,
	})
	if err != nil {
		t.Fatalf("create babepedia provider: %v", err)
	}
	provider, err = database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, AutoGalleryPull: true, RefreshIntervalHours: 168,
		ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator")
	if err != nil {
		t.Fatalf("enable babepedia provider: %v", err)
	}
	if found, err := database.ProviderGalleryExists(ctx, provider.ID, "babepedia-gallery:1"); err != nil || found {
		t.Fatalf("gallery found before import: %v, %v", found, err)
	}
	digest := strings.Repeat("e", 64)
	if _, err := database.ImportProviderGallery(ctx, storage.ProviderGalleryImport{ProviderID: provider.ID,
		PerformerEntityID: performer.ID, PerformerExternalID: "Riley_Reid", GalleryExternalID: "babepedia-gallery:1",
		Title: "Rilla Rook gallery", SourceRoot: "/data/images/performers/gallery/babepedia", ObservedAt: time.Now().UTC(),
		Files: []storage.ProviderGalleryFile{{ExternalID: "babepedia:1",
			RelativePath: performer.ID + "/" + providerStorageSegmentForTest("babepedia-gallery:1") + "/" + digest + ".jpg",
			SHA256:       digest, Size: 10, Rights: "provider terms apply", Attribution: "Babepedia"}},
	}); err != nil {
		t.Fatalf("a website provider could not import its gallery: %v", err)
	}
	if found, err := database.ProviderGalleryExists(ctx, provider.ID, "babepedia-gallery:1"); err != nil || !found {
		t.Fatalf("imported gallery not found: %v, %v", found, err)
	}
	if found, err := database.ProviderGalleryExists(ctx, provider.ID, "babepedia-gallery:2"); err != nil || found {
		t.Fatalf("another gallery reported as imported: %v, %v", found, err)
	}
}
