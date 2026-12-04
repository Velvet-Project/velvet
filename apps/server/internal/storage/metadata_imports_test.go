package storage_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestProviderGalleryImportAuditsEachGalleryPerRunAndReplaysAtomically(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storagetest.Config(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Gallery run"})
	if err != nil {
		t.Fatal(err)
	}
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Matched performer",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: "p-1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "Gallery provider", Version: "1",
		Adapter: storage.MetadataProviderAdapterPerformerGallery, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://metadata.invalid/gallery", AllowedFields: []string{"performer_image_set"},
		ImageHosts: []string{"images.example"}, RequestBudget: 25,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, AutoGalleryPull: true, ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator"); err != nil {
		t.Fatal(err)
	}
	first := providerGalleryImportFor(provider.ID, performer.ID, "p-1", "g-1", "i-1", strings.Repeat("a", 64))
	first.RunID = "gallery-run-1"
	firstGallery, err := database.ImportProviderGallery(ctx, first)
	if err != nil || len(firstGallery.Items) != 1 {
		t.Fatalf("import first gallery: %#v, %v", firstGallery, err)
	}
	second := providerGalleryImportFor(provider.ID, performer.ID, "p-1", "g-2", "i-2", strings.Repeat("b", 64))
	second.RunID = first.RunID
	secondGallery, err := database.ImportProviderGallery(ctx, second)
	if err != nil || len(secondGallery.Items) != 1 || secondGallery.ID == firstGallery.ID {
		t.Fatalf("import second gallery in same run: %#v, %v", secondGallery, err)
	}
	first.Files[0].Width, first.Files[0].Height = 1280, 720
	replayed, err := database.ImportProviderGallery(ctx, first)
	if err != nil || replayed.ID != firstGallery.ID || len(replayed.Items) != 1 {
		t.Fatalf("replay first gallery in same run: %#v, %v", replayed, err)
	}
	if replayed.Items[0].Image.ID != firstGallery.Items[0].Image.ID ||
		replayed.Items[0].Image.Width != 1280 || replayed.Items[0].Image.Height != 720 {
		t.Fatalf("replay did not commit image updates without duplication: %#v", replayed.Items[0].Image)
	}
	events, err := database.ListMetadataProviderEvents(ctx, provider.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	galleryEvents := map[string]string{}
	for _, event := range events {
		if event.Action != "gallery_imported" {
			continue
		}
		var detail struct {
			GalleryID string `json:"galleryId"`
		}
		if err := json.Unmarshal(event.DetailJSON, &detail); err != nil {
			t.Fatal(err)
		}
		if _, duplicate := galleryEvents[detail.GalleryID]; duplicate {
			t.Fatalf("replay duplicated gallery audit event: %#v", events)
		}
		galleryEvents[detail.GalleryID] = event.ID
	}
	if len(galleryEvents) != 2 || galleryEvents[firstGallery.ID] == "" || galleryEvents[secondGallery.ID] == "" ||
		galleryEvents[firstGallery.ID] == galleryEvents[secondGallery.ID] {
		t.Fatalf("same-run imports must retain distinct gallery audit events: %#v", events)
	}
}

func TestProviderGalleryImportCreatesNativePerformerRelationshipsAndIncrementallyStalesRemovedFiles(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Matched performer",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: "p-1"}},
	})
	if err != nil {
		t.Fatalf("create matched performer: %v", err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterPerformerGallery, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://metadata.invalid/gallery", SecretReference: "VELVET_METADATA_STASHDB",
		AllowedFields: []string{"performer_image_set"}, ImageHosts: []string{"images.example"}, RequestBudget: 25,
	})
	if err != nil {
		t.Fatalf("create gallery provider: %v", err)
	}
	provider, err = database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, AutoGalleryPull: true, ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator")
	if err != nil {
		t.Fatalf("enable gallery provider: %v", err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) == 0 {
		t.Fatalf("list provider scene fixture locations: %#v, %v", locations, err)
	}
	providerScene, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "Provider scene",
		Aliases: []storage.CreateExternalAliasParams{{Namespace: provider.Key, ExternalID: "scene-1"}},
		Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{
			Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable",
			FlatViewMode: "native", Renditions: []storage.CreateRenditionParams{{BlobID: locations[0].BlobID,
				Label: "Original", DurationMS: 60_000}},
		}}}},
	})
	if err != nil {
		t.Fatalf("create provider scene identity: %v", err)
	}
	first := storage.ProviderGalleryImport{ProviderID: provider.ID, PerformerEntityID: performer.ID,
		PerformerExternalID: "p-1", GalleryExternalID: "g-1", SceneExternalID: "scene-1", Title: "Provider gallery",
		SourceRoot: "/data/images/performers/gallery/stashdb", ObservedAt: time.Now().UTC(),
		Files: []storage.ProviderGalleryFile{
			{ExternalID: "i-1", RelativePath: performer.ID + "/" + providerStorageSegmentForTest("g-1") + "/" + strings.Repeat("a", 64) + ".jpg", SHA256: strings.Repeat("a", 64), Size: 10, Rights: "licensed", Attribution: "Provider"},
			{ExternalID: "i-2", RelativePath: performer.ID + "/" + providerStorageSegmentForTest("g-1") + "/" + strings.Repeat("b", 64) + ".jpg", SHA256: strings.Repeat("b", 64), Size: 20, Rights: "licensed", Attribution: "Provider"},
		}}
	gallery, err := database.ImportProviderGallery(ctx, first)
	if err != nil || len(gallery.Items) != 2 || len(gallery.Relationships) != 1 || gallery.Relationships[0].ID != performer.ID ||
		len(gallery.Scenes) != 1 || gallery.Scenes[0].ID != providerScene.Scene.ID {
		t.Fatalf("provider gallery was not imported natively: %#v, %v", gallery, err)
	}
	if len(gallery.Items[0].Image.Relationships) != 1 || gallery.Items[0].Image.Relationships[0].ID != performer.ID {
		t.Fatalf("provider image lost performer relationship: %#v", gallery.Items[0].Image)
	}
	first.Files[0].Width, first.Files[0].Height = 1280, 720
	updated, err := database.ImportProviderGallery(ctx, first)
	if err != nil || updated.Items[0].Image.Width != 1280 || updated.Items[0].Image.Height != 720 || updated.Items[0].Image.ID != gallery.Items[0].Image.ID {
		t.Fatalf("refresh must repair missing image dimensions without duplicating the image: %#v, %v", updated, err)
	}
	sources, err := database.ListLibrarySourcesByLibrary(ctx, library.ID)
	if err != nil || len(sources) != 2 || !sources[1].SystemManaged {
		t.Fatalf("provider image source was not marked system-managed: %#v, %v", sources, err)
	}
	coPerformer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Co-performer",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: "p-2"}},
	})
	if err != nil {
		t.Fatalf("create co-performer: %v", err)
	}
	first.RelatedPerformerExternalIDs = []string{"p-2"}
	multi, err := database.ImportProviderGallery(ctx, first)
	if err != nil || len(multi.Relationships) != 2 || len(multi.Items[0].Image.Relationships) != 2 {
		t.Fatalf("multi-performer gallery relationships were not retained: %#v, %v", multi, err)
	}
	foundCoPerformer := false
	for _, relationship := range multi.Items[0].Image.Relationships {
		foundCoPerformer = foundCoPerformer || relationship.ID == coPerformer.ID
	}
	if !foundCoPerformer {
		t.Fatalf("co-performer was not related to imported image: %#v", multi.Items[0].Image.Relationships)
	}
	portraitCandidates, err := database.ListProviderPortraitCandidates(ctx, library.ID, 20)
	if err != nil || len(portraitCandidates) != 4 {
		t.Fatalf("list provider portrait candidates: %#v, %v", portraitCandidates, err)
	}
	performerPortraits, nextCursor, err := database.ListProviderPortraitCandidatePageForPerformer(
		ctx, library.ID, performer.ID, "", 20)
	if err != nil || nextCursor != "" || len(performerPortraits) != 2 {
		t.Fatalf("filter provider portraits by performer: %#v, %q, %v", performerPortraits, nextCursor, err)
	}
	seedCandidate := portraitCandidates[0]
	verified, err := database.ValidateProviderPortraitEvidence(ctx, seedCandidate.LibraryID, seedCandidate.ImageID,
		seedCandidate.PerformerID, seedCandidate.EvidenceDigest)
	if err != nil || !verified {
		t.Fatalf("verify provider portrait candidate: %v, %v", verified, err)
	}
	verified, err = database.ValidateProviderPortraitEvidence(ctx, seedCandidate.LibraryID, seedCandidate.ImageID,
		seedCandidate.PerformerID, strings.Repeat("0", 64))
	if err != nil || verified {
		t.Fatalf("tampered provider portrait evidence verified: %v, %v", verified, err)
	}
	operatorTag, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "Operator relationship",
	})
	if err != nil {
		t.Fatalf("create operator relationship: %v", err)
	}
	relationships := []string{performer.ID, operatorTag.ID}
	if _, err := database.UpdateCatalogGallery(ctx, library.ID, gallery.ID,
		storage.UpdateCatalogGalleryParams{RelationshipIDs: &relationships}); err != nil {
		t.Fatalf("add operator relationship: %v", err)
	}
	selectedAsset, _, _, err := database.RequestThumbnail(ctx, library.ID, gallery.Items[1].Image.BlobID, "retained-manual-portrait",
		storage.ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: "provider-portrait-v1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, selectedAsset.ID, selectedAsset.JobID); err != nil {
		t.Fatal(err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, selectedAsset.ID, selectedAsset.JobID, "software", "software:default:thumbnail:unprobed"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.CompleteGeneratedAsset(ctx, selectedAsset.ID, selectedAsset.JobID, "retained.jpg", strings.Repeat("d", 64), 10); err != nil {
		t.Fatal(err)
	}
	if _, err := database.SelectArtwork(ctx, library.ID, storage.ArtworkTargetPerformer, performer.ID, "portrait", selectedAsset.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	first.Files = first.Files[:1]
	first.RelatedPerformerExternalIDs = nil
	refreshed, err := database.ImportProviderGallery(ctx, first)
	if err != nil || refreshed.ID != gallery.ID || len(refreshed.Items) != 1 || len(refreshed.Relationships) != 2 ||
		len(refreshed.Items[0].Image.Relationships) != 1 {
		t.Fatalf("incremental provider refresh duplicated or retained removed items: %#v, %v", refreshed, err)
	}
	completeEmptyReconciliationScan(t, database, library.ID, sources[0].ID)
	selectedArtwork, err := database.GetArtwork(ctx, library.ID, storage.ArtworkTargetPerformer, performer.ID, "portrait")
	if err != nil || selectedArtwork.AssetID != selectedAsset.ID || selectedArtwork.Status != "ready" {
		t.Fatalf("provider removal and rescan invalidated retained manual artwork: %#v %v", selectedArtwork, err)
	}
	secondLibrary, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Second metadata library"})
	if err != nil {
		t.Fatalf("create second library: %v", err)
	}
	secondPerformer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: secondLibrary.ID, Kind: storage.CatalogEntityPerformer, Name: "Second performer",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: "p-2"}},
	})
	if err != nil {
		t.Fatalf("create second performer: %v", err)
	}
	secondProvider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: secondLibrary.ID, Key: "stashdb", Name: "StashDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterPerformerGallery, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://metadata.invalid/gallery", SecretReference: "VELVET_METADATA_STASHDB",
		AllowedFields: []string{"performer_image_set"}, ImageHosts: []string{"images.example"}, RequestBudget: 25,
	})
	if err != nil {
		t.Fatalf("create second provider: %v", err)
	}
	secondProvider, err = database.UpdateMetadataProviderPolicy(ctx, secondProvider.ID,
		storage.UpdateMetadataProviderPolicyParams{OutboundEnabled: true, AutoGalleryPull: true,
			ContentProfile: storage.MetadataContentProfileAdult}, "operator")
	if err != nil {
		t.Fatalf("enable second provider: %v", err)
	}
	second := first
	second.ProviderID, second.PerformerEntityID = secondProvider.ID, secondPerformer.ID
	second.PerformerExternalID, second.GalleryExternalID = "p-2", "g-2"
	second.Files = []storage.ProviderGalleryFile{{ExternalID: "i-3",
		RelativePath: "p-2/g-2/" + strings.Repeat("c", 64) + ".jpg", SHA256: strings.Repeat("c", 64),
		Size: 30, Rights: "licensed", Attribution: "Provider"}}
	if _, err := database.ImportProviderGallery(ctx, second); err != nil {
		t.Fatalf("shared physical provider root leaked source ownership across libraries: %v", err)
	}
}

func providerStorageSegmentForTest(value string) string {
	digest := sha256.Sum256([]byte(value))
	return fmt.Sprintf("%x", digest[:16])
}

func TestProviderGalleryImportSupportsStudioArtworkRelationships(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	studio, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityStudio, Name: "Matched studio",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: "studio-1"}},
	})
	if err != nil {
		t.Fatalf("create matched studio: %v", err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://metadata.invalid/graphql", SecretReference: "VELVET_METADATA_STASHDB",
		AllowedFields: []string{"external_alias", "performer_image_set", "studio_image_set"},
		ImageHosts:    []string{"images.example"}, RequestBudget: 25,
	})
	if err != nil {
		t.Fatalf("create studio provider: %v", err)
	}
	provider, err = database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, AutoGalleryPull: true, ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator")
	if err != nil {
		t.Fatalf("enable studio provider: %v", err)
	}
	digest := strings.Repeat("d", 64)
	gallery, err := database.ImportProviderGallery(ctx, storage.ProviderGalleryImport{
		ProviderID: provider.ID, EntityKind: string(storage.CatalogEntityStudio), EntityID: studio.ID,
		EntityExternalID: "studio-1", GalleryExternalID: "studio-1:images", Title: "Studio artwork",
		SourceRoot: "/data/images/studios/stashdb", ObservedAt: time.Now().UTC(),
		Files: []storage.ProviderGalleryFile{{ExternalID: "logo-1",
			RelativePath: studio.ID + "/" + providerStorageSegmentForTest("studio-1:images") + "/" + digest + ".svg",
			SHA256:       digest, Size: 10, Rights: "licensed", Attribution: "Provider"}},
	})
	// A studio's logo is its artwork, never a gallery: the image
	// is imported and related to the studio, and no gallery is recorded.
	if err != nil || gallery.ID != "" || len(gallery.Items) != 1 ||
		len(gallery.Items[0].Image.Relationships) != 1 || gallery.Items[0].Image.Relationships[0].ID != studio.ID {
		t.Fatalf("provider studio artwork was not imported natively: %#v, %v", gallery, err)
	}
	galleries, err := database.ListCatalogGalleries(ctx, library.ID, time.Time{}, "", 50, studio.ID)
	if err != nil || galleries.Total != 0 {
		t.Fatalf("studio logo was recorded as a gallery: %#v, %v", galleries, err)
	}
}

func TestProviderGalleryImportSupportsSceneArtworkWithoutPerformerRelationships(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Scene artwork")
	source := createReconciliationSource(t, database, library.ID, "Media", t.TempDir())
	observeReconciliationFile(t, database, library.ID, source.ID, "Matched Scene.mp4", strings.Repeat("e", 64), 100)
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim scene inspection: %v", err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
		Container: "mp4", VideoCodec: "h264", Width: 1920, Height: 1080, DurationMS: 60_000}); err != nil {
		t.Fatalf("complete scene inspection: %v", err)
	}
	scenes, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(scenes) != 1 {
		t.Fatalf("list scene fixture = %#v, %v", scenes, err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://metadata.invalid/graphql", SecretReference: "VELVET_METADATA_STASHDB",
		AllowedFields: []string{"external_alias", "scene_image_set"}, ImageHosts: []string{"images.example"}, RequestBudget: 25,
	})
	if err != nil {
		t.Fatalf("create scene provider: %v", err)
	}
	provider, err = database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, AutoGalleryPull: true, ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator")
	if err != nil {
		t.Fatalf("enable scene provider: %v", err)
	}
	digest := strings.Repeat("f", 64)
	gallery, err := database.ImportProviderGallery(ctx, storage.ProviderGalleryImport{
		ProviderID: provider.ID, EntityKind: "scene", EntityID: scenes[0].ID, EntityExternalID: "scene-1",
		GalleryExternalID: "scene-1:images", Title: "Scene artwork", SourceRoot: "/data/images/scenes/stashdb",
		ObservedAt: time.Now().UTC(), Files: []storage.ProviderGalleryFile{{ExternalID: "cover-1",
			RelativePath: scenes[0].ID + "/" + providerStorageSegmentForTest("scene-1:images") + "/" + digest + ".jpg",
			SHA256:       digest, Size: 10, Rights: "licensed", Attribution: "Provider"}},
	})
	if err != nil || len(gallery.Items) != 1 || len(gallery.Relationships) != 0 || len(gallery.Items[0].Image.Relationships) != 0 {
		t.Fatalf("provider scene artwork was not imported natively: %#v, %v", gallery, err)
	}
}

func TestProviderGalleryImportDedupesSharedBytesAcrossPerformers(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterPerformerGallery, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://metadata.invalid/gallery", SecretReference: "VELVET_METADATA_STASHDB",
		AllowedFields: []string{"performer_image_set"}, ImageHosts: []string{"images.example"}, RequestBudget: 25,
	})
	if err != nil {
		t.Fatalf("create gallery provider: %v", err)
	}
	provider, err = database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, AutoGalleryPull: true, ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator")
	if err != nil {
		t.Fatalf("enable gallery provider: %v", err)
	}
	firstPerformer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "First performer",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: "p-1"}},
	})
	if err != nil {
		t.Fatalf("create first performer: %v", err)
	}
	secondPerformer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Second performer",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: "p-2"}},
	})
	if err != nil {
		t.Fatalf("create second performer: %v", err)
	}
	// The catalog's scene file already holds the "a" digest. Sharing it would put a video
	// location on the image blob, and the image check may read that location instead.
	shared := strings.Repeat("c", 64)
	firstGallery, err := database.ImportProviderGallery(ctx, providerGalleryImportFor(provider.ID, firstPerformer.ID, "p-1", "g-1",
		"i-1", shared))
	if err != nil || len(firstGallery.Items) != 1 {
		t.Fatalf("import first performer gallery: %#v, %v", firstGallery, err)
	}
	secondGallery, err := database.ImportProviderGallery(ctx, providerGalleryImportFor(provider.ID, secondPerformer.ID, "p-2", "g-2",
		"i-9", shared))
	if err != nil || len(secondGallery.Items) != 1 || secondGallery.Items[0].Image.ID != firstGallery.Items[0].Image.ID {
		t.Fatalf("shared bytes created a second image: %#v, %v", secondGallery, err)
	}
	if !galleryImageRelatedTo(secondGallery, firstPerformer.ID) || !galleryImageRelatedTo(secondGallery, secondPerformer.ID) {
		t.Fatalf("shared image was not tagged with both performers: %#v", secondGallery.Items[0].Image.Relationships)
	}
	refreshed, err := database.ImportProviderGallery(ctx, providerGalleryImportFor(provider.ID, firstPerformer.ID, "p-1", "g-1",
		"i-2", strings.Repeat("b", 64)))
	if err != nil || len(refreshed.Items) != 1 || refreshed.Items[0].Image.ID == firstGallery.Items[0].Image.ID {
		t.Fatalf("replacing one performer gallery should leave the shared image in place: %#v, %v", refreshed, err)
	}
	stillShared, err := database.ImportProviderGallery(ctx, providerGalleryImportFor(provider.ID, secondPerformer.ID, "p-2", "g-2",
		"i-9", shared))
	if err != nil || !galleryImageRelatedTo(stillShared, secondPerformer.ID) || galleryImageRelatedTo(stillShared, firstPerformer.ID) {
		t.Fatalf("removing the image from one gallery dropped the other performer: %#v, %v", stillShared.Items[0].Image.Relationships, err)
	}
}

func providerGalleryImportFor(providerID, performerID, performerExternalID, galleryExternalID, imageExternalID, digest string) storage.ProviderGalleryImport {
	return storage.ProviderGalleryImport{ProviderID: providerID, PerformerEntityID: performerID,
		PerformerExternalID: performerExternalID, GalleryExternalID: galleryExternalID, Title: "Provider gallery",
		SourceRoot: "/data/images/performers/gallery/stashdb", ObservedAt: time.Now().UTC(),
		Files: []storage.ProviderGalleryFile{{ExternalID: imageExternalID,
			RelativePath: performerID + "/" + providerStorageSegmentForTest(galleryExternalID) + "/" + digest + ".jpg",
			SHA256:       digest, Size: 10, Rights: "licensed", Attribution: "Provider"}}}
}

func galleryImageRelatedTo(gallery storage.CatalogGallery, performerID string) bool {
	if len(gallery.Items) == 0 {
		return false
	}
	for _, relationship := range gallery.Items[0].Image.Relationships {
		if relationship.ID == performerID {
			return true
		}
	}
	return false
}
