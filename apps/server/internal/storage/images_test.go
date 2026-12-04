package storage_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestImageGalleryCatalogPreservesKindsOrderingChaptersCoversAndRelationships(t *testing.T) {
	t.Parallel()
	database, library, source := createImageCatalogFixture(t)
	ctx := context.Background()
	tag, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "Archive",
	})
	if err != nil {
		t.Fatalf("create relationship: %v", err)
	}
	images := make([]storage.CatalogImage, 3)
	for index := range images {
		blobID := addImageBlob(t, database, library.ID, source.ID, index)
		images[index], err = database.CreateCatalogImage(ctx, storage.CreateCatalogImageParams{
			LibraryID: library.ID, BlobID: blobID, IdentityNamespace: "sha256",
			IdentityKey: fmt.Sprintf("image-%d", index), Title: fmt.Sprintf("Page %d", index+1),
			RelationshipIDs: []string{tag.ID}, Evidence: []storage.RelationshipEvidence{{
				Namespace: "provider", ExternalID: "unresolved-tag", EvidenceJSON: json.RawMessage(`{"label":"Legacy"}`),
			}},
		})
		if err != nil {
			t.Fatalf("create image %d: %v", index, err)
		}
	}
	for _, kind := range []storage.GalleryKind{storage.GalleryFolder, storage.GalleryZIP, storage.GalleryManual} {
		gallery, err := database.CreateCatalogGallery(ctx, storage.CreateCatalogGalleryParams{
			LibraryID: library.ID, IdentityNamespace: "fixture", IdentityKey: string(kind), Name: strings.ToUpper(string(kind)),
			Kind: kind, OriginDigest: strings.Repeat("a", 64), CoverImageID: images[1].ID,
			Chapters: []storage.GalleryChapter{{Index: 1, Title: "Second"}, {Index: 0, Title: "First"}},
			Items: []storage.GalleryItemInput{
				{ImageID: images[2].ID, Position: 2, ChapterIndex: int64Pointer(1)},
				{ImageID: images[0].ID, Position: 0, ChapterIndex: int64Pointer(0)},
				{ImageID: images[1].ID, Position: 1, ChapterIndex: int64Pointer(0)},
			},
			RelationshipIDs: []string{tag.ID}, Evidence: []storage.RelationshipEvidence{{
				Namespace: "provider", ExternalID: "unresolved-studio", EvidenceJSON: json.RawMessage(`{"name":"Unknown"}`),
			}},
		})
		if err != nil {
			t.Fatalf("create %s gallery: %v", kind, err)
		}
		if gallery.Kind != kind || gallery.CoverImageID != images[1].ID || len(gallery.Items) != 3 ||
			gallery.Items[0].Image.ID != images[0].ID || gallery.Items[2].Image.ID != images[2].ID ||
			len(gallery.Chapters) != 2 || gallery.Chapters[0].Index != 0 || len(gallery.Relationships) != 1 ||
			len(gallery.Evidence) != 1 {
			t.Fatalf("%s gallery graph lost catalog semantics: %#v", kind, gallery)
		}
	}
	legacyGallery, err := database.CreateCatalogGallery(ctx, storage.CreateCatalogGalleryParams{
		LibraryID: library.ID, IdentityNamespace: "fixture", IdentityKey: "without-cover",
		Name: "Without cover", Kind: storage.GalleryManual, OriginDigest: strings.Repeat("b", 64),
		Items:           []storage.GalleryItemInput{{ImageID: images[0].ID, Position: 0}},
		RelationshipIDs: []string{tag.ID},
	})
	if err != nil || legacyGallery.CoverImageID != "" {
		t.Fatalf("create gallery without a cover: %#v, %v", legacyGallery, err)
	}
	page, err := database.ListCatalogGalleries(ctx, library.ID, time.Time{}, "", 10, tag.ID)
	if err != nil || page.Total != 4 || len(page.Items) != 4 {
		t.Fatalf("entity gallery filter lost attached galleries: %#v, %v", page, err)
	}
	for _, gallery := range page.Items {
		if gallery.ID == legacyGallery.ID && (gallery.CoverImageID != images[0].ID ||
			len(gallery.Items) != 1 || gallery.Items[0].Image.ID != images[0].ID) {
			t.Fatalf("gallery without a selected cover has no preview: %#v", gallery)
		}
	}
	other, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "Other",
	})
	if err != nil {
		t.Fatal(err)
	}
	page, err = database.ListCatalogGalleries(ctx, library.ID, time.Time{}, "", 10, other.ID)
	if err != nil || page.Total != 0 || len(page.Items) != 0 {
		t.Fatalf("unrelated entity received galleries: %#v, %v", page, err)
	}
}

func TestStudioMergeKeepsSourceImagesGalleriesAndArtwork(t *testing.T) {
	t.Parallel()
	database, library, source := createImageCatalogFixture(t)
	ctx := context.Background()
	destination, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityStudio, Name: "Virtual Real Film",
	})
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityStudio, Name: "VirtualRealFilm",
	})
	if err != nil {
		t.Fatal(err)
	}
	blobID := addImageBlob(t, database, library.ID, source.ID, 0)
	image, err := database.CreateCatalogImage(ctx, storage.CreateCatalogImageParams{
		LibraryID: library.ID, BlobID: blobID, IdentityNamespace: "fixture", IdentityKey: "merged-studio-image",
		Title:           "Studio image",
		RelationshipIDs: []string{duplicate.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	gallery, err := database.CreateCatalogGallery(ctx, storage.CreateCatalogGalleryParams{
		LibraryID: library.ID, IdentityNamespace: "fixture", IdentityKey: "merged-studio-gallery",
		Name: "Gallery", Kind: storage.GalleryManual, OriginDigest: strings.Repeat("c", 64),
		CoverImageID: image.ID, Items: []storage.GalleryItemInput{{ImageID: image.ID, Position: 0}},
		RelationshipIDs: []string{duplicate.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	asset, _, _, err := database.RequestThumbnail(ctx, library.ID, blobID, "merged-studio-logo",
		storage.ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: "provider-studio-logo-v1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.BindArtwork(ctx, storage.ArtworkRecipe{LibraryID: library.ID,
		TargetKind: storage.ArtworkTargetStudio, TargetID: duplicate.ID,
		Role: string(storage.ArtworkRoleLogo), Version: "provider-studio-logo-v1"}, asset.ID, "metadata-provider"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.MergeCatalogEntities(ctx, destination.ID, duplicate.ID, "matching_website_and_name"); err != nil {
		t.Fatal(err)
	}
	image, err = database.GetCatalogImage(ctx, library.ID, image.ID)
	if err != nil || len(image.Relationships) != 1 || image.Relationships[0].ID != destination.ID {
		t.Fatalf("merged image relationship = %#v, %v", image.Relationships, err)
	}
	gallery, err = database.GetCatalogGallery(ctx, library.ID, gallery.ID)
	if err != nil || len(gallery.Relationships) != 1 || gallery.Relationships[0].ID != destination.ID {
		t.Fatalf("merged gallery relationship = %#v, %v", gallery.Relationships, err)
	}
	artwork, err := database.GetArtwork(ctx, library.ID, storage.ArtworkTargetStudio, destination.ID,
		string(storage.ArtworkRoleLogo))
	if err != nil || artwork.AssetID != asset.ID {
		t.Fatalf("merged studio artwork = %#v, %v", artwork, err)
	}
}

func TestAutomaticProviderArtworkPreservesManualSelection(t *testing.T) {
	t.Parallel()
	database, library, source := createImageCatalogFixture(t)
	ctx := context.Background()
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Performer",
	})
	if err != nil {
		t.Fatalf("create performer: %v", err)
	}
	blobID := addImageBlob(t, database, library.ID, source.ID, 0)
	manualAsset, _, _, err := database.RequestThumbnail(ctx, library.ID, blobID, "manual-portrait",
		storage.ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: "manual-selection-v1"})
	if err != nil {
		t.Fatalf("request manual portrait: %v", err)
	}
	automaticAsset, _, _, err := database.RequestThumbnail(ctx, library.ID, blobID, "provider-portrait",
		storage.ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: "provider-portrait-v1"})
	if err != nil {
		t.Fatalf("request provider portrait: %v", err)
	}
	manualRecipe := storage.ArtworkRecipe{LibraryID: library.ID, TargetKind: storage.ArtworkTargetPerformer,
		TargetID: performer.ID, Role: string(storage.ArtworkRolePortrait), Version: "manual-selection-v1"}
	if _, err := database.BindArtwork(ctx, manualRecipe, manualAsset.ID, "administrator"); err != nil {
		t.Fatalf("bind manual portrait: %v", err)
	}
	automaticRecipe := manualRecipe
	automaticRecipe.Version = "provider-portrait-v1"
	if _, err := database.BindAutomaticArtwork(ctx, automaticRecipe, automaticAsset.ID, "metadata-provider"); err != nil {
		t.Fatalf("attempt automatic portrait binding: %v", err)
	}
	artwork, err := database.GetArtwork(ctx, library.ID, storage.ArtworkTargetPerformer, performer.ID,
		string(storage.ArtworkRolePortrait))
	if err != nil {
		t.Fatalf("get performer artwork: %v", err)
	}
	if artwork.AssetID != manualAsset.ID || artwork.RecipeVersion != "manual-selection-v1" {
		t.Fatalf("automatic portrait replaced manual selection: %#v", artwork)
	}
}

func TestCatalogEntityGraphPreservesPerformerArtwork(t *testing.T) {
	t.Parallel()
	database, library, source := createImageCatalogFixture(t)
	ctx := context.Background()
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Performer",
	})
	if err != nil {
		t.Fatalf("create performer: %v", err)
	}
	blobID := addImageBlob(t, database, library.ID, source.ID, 0)
	asset, job, _, err := database.RequestThumbnail(ctx, library.ID, blobID, "performer-portrait",
		storage.ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: "provider-portrait-v1"})
	if err != nil {
		t.Fatalf("request performer portrait: %v", err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
		t.Fatalf("claim performer portrait: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, asset.ID, job.ID, "software", "software:portrait"); err != nil {
		t.Fatalf("start performer portrait: %v", err)
	}
	if _, err := database.CompleteGeneratedAsset(ctx, asset.ID, job.ID, asset.ID+".jpg",
		strings.Repeat("a", 64), 10); err != nil {
		t.Fatalf("complete performer portrait: %v", err)
	}
	recipe := storage.ArtworkRecipe{LibraryID: library.ID, TargetKind: storage.ArtworkTargetPerformer,
		TargetID: performer.ID, Role: string(storage.ArtworkRolePortrait), Version: "provider-portrait-v1"}
	if _, err := database.BindArtwork(ctx, recipe, asset.ID, "metadata-provider"); err != nil {
		t.Fatalf("bind performer portrait: %v", err)
	}

	graph, err := database.GetCatalogEntityGraph(ctx, performer.ID)
	if err != nil {
		t.Fatalf("get performer graph: %v", err)
	}
	if graph.Entity.ArtworkState != string(storage.GeneratedAssetReady) || graph.Entity.ArtworkAssetID != asset.ID {
		t.Fatalf("performer graph lost ready artwork: %#v", graph.Entity)
	}
}

func TestSceneCatalogEntitiesIncludeReadyPerformerArtwork(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Performer",
	})
	if err != nil {
		t.Fatalf("create performer: %v", err)
	}
	if err := database.SetSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityPerformer, []string{performer.ID}); err != nil {
		t.Fatalf("attach performer: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Pictures", Kind: storage.LibrarySourceKindFilesystem,
		Locator: t.TempDir(), Enabled: true,
	})
	if err != nil {
		t.Fatalf("create image source: %v", err)
	}
	blobID := addImageBlob(t, database, library.ID, source.ID, 0)
	asset, job, _, err := database.RequestThumbnail(ctx, library.ID, blobID, "performer-portrait",
		storage.ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: "provider-portrait-v1"})
	if err != nil {
		t.Fatalf("request performer portrait: %v", err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
		t.Fatalf("claim performer portrait: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, asset.ID, job.ID, "software", "software:portrait"); err != nil {
		t.Fatalf("start performer portrait: %v", err)
	}
	if _, err := database.CompleteGeneratedAsset(ctx, asset.ID, job.ID, asset.ID+".jpg",
		strings.Repeat("b", 64), 10); err != nil {
		t.Fatalf("complete performer portrait: %v", err)
	}
	recipe := storage.ArtworkRecipe{LibraryID: library.ID, TargetKind: storage.ArtworkTargetPerformer,
		TargetID: performer.ID, Role: string(storage.ArtworkRolePortrait), Version: "provider-portrait-v1"}
	if _, err := database.BindArtwork(ctx, recipe, asset.ID, "metadata-provider"); err != nil {
		t.Fatalf("bind performer portrait: %v", err)
	}

	related, err := database.ListSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityPerformer)
	if err != nil || len(related) != 1 || related[0].ArtworkState != string(storage.GeneratedAssetReady) ||
		related[0].ArtworkAssetID != asset.ID {
		t.Fatalf("scene performer relationship lost ready artwork: %#v, %v", related, err)
	}
}

func TestImageDeletionIsExplicitAndNeverDeletesPhysicalMedia(t *testing.T) {
	t.Parallel()
	database, library, source := createImageCatalogFixture(t)
	ctx := context.Background()
	blobID := addImageBlob(t, database, library.ID, source.ID, 0)
	image, err := database.CreateCatalogImage(ctx, storage.CreateCatalogImageParams{
		LibraryID: library.ID, BlobID: blobID, IdentityNamespace: "sha256", IdentityKey: "delete-image", Title: "Delete",
	})
	if err != nil {
		t.Fatalf("create image: %v", err)
	}
	gallery, err := database.CreateCatalogGallery(ctx, storage.CreateCatalogGalleryParams{
		LibraryID: library.ID, IdentityNamespace: "manual", IdentityKey: "delete-gallery", Name: "Delete gallery",
		Kind: storage.GalleryManual, OriginDigest: strings.Repeat("b", 64), CoverImageID: image.ID,
		Items: []storage.GalleryItemInput{{ImageID: image.ID, Position: 0}},
	})
	if err != nil {
		t.Fatalf("create gallery: %v", err)
	}
	asset, _, _, err := database.RequestThumbnail(ctx, library.ID, blobID, "delete-gallery-artwork",
		storage.ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: "gallery-cover-v1"})
	if err != nil {
		t.Fatalf("request gallery artwork asset: %v", err)
	}
	recipe, err := database.ResolveArtworkRecipe(ctx, library.ID, storage.ArtworkTargetGallery, gallery.ID, "cover")
	if err != nil {
		t.Fatalf("resolve gallery artwork: %v", err)
	}
	if _, err := database.BindArtwork(ctx, recipe, asset.ID, "test"); err != nil {
		t.Fatalf("bind gallery artwork: %v", err)
	}
	if err := database.DeleteCatalogImage(ctx, library.ID, image.ID, false); !errors.Is(err, storage.ErrImageInUse) {
		t.Fatalf("referenced image deletion did not require force: %v", err)
	}
	if err := database.DeleteCatalogImage(ctx, library.ID, image.ID, true); err != nil {
		t.Fatalf("force-delete catalog image: %v", err)
	}
	remaining, err := database.GetCatalogGallery(ctx, library.ID, gallery.ID)
	if err != nil || len(remaining.Items) != 0 || remaining.CoverImageID != "" {
		t.Fatalf("force deletion did not reconcile gallery references: %#v, %v", remaining, err)
	}
	artwork, err := database.GetArtwork(ctx, library.ID, storage.ArtworkTargetGallery, gallery.ID, "cover")
	if err != nil || artwork.Status != "missing" {
		t.Fatalf("force deletion retained obsolete gallery artwork: %#v, %v", artwork, err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 || !locations[0].Available || locations[0].BlobID != blobID {
		t.Fatalf("catalog deletion changed physical inventory: %#v, %v", locations, err)
	}
	coverOnly, err := database.CreateCatalogImage(ctx, storage.CreateCatalogImageParams{
		LibraryID: library.ID, BlobID: blobID, IdentityNamespace: "sha256", IdentityKey: "cover-only",
		Title: "Cover only",
	})
	if err != nil {
		t.Fatalf("create cover-only image: %v", err)
	}
	coverOnlyGallery, err := database.CreateCatalogGallery(ctx, storage.CreateCatalogGalleryParams{
		LibraryID: library.ID, IdentityNamespace: "manual", IdentityKey: "cover-only-gallery",
		Name: "Cover only gallery", Kind: storage.GalleryManual, OriginDigest: strings.Repeat("c", 64),
		CoverImageID: coverOnly.ID,
	})
	if err != nil {
		t.Fatalf("create cover-only gallery: %v", err)
	}
	coverRecipe, err := database.ResolveArtworkRecipe(ctx, library.ID, storage.ArtworkTargetGallery,
		coverOnlyGallery.ID, "cover")
	if err != nil {
		t.Fatalf("resolve cover-only gallery artwork: %v", err)
	}
	if _, err := database.BindArtwork(ctx, coverRecipe, asset.ID, "test"); err != nil {
		t.Fatalf("bind cover-only gallery artwork: %v", err)
	}
	if err := database.DeleteCatalogImage(ctx, library.ID, coverOnly.ID, false); err != nil {
		t.Fatalf("delete explicit cover outside gallery items: %v", err)
	}
	coverArtwork, err := database.GetArtwork(ctx, library.ID, storage.ArtworkTargetGallery,
		coverOnlyGallery.ID, "cover")
	if err != nil || coverArtwork.Status != "missing" {
		t.Fatalf("explicit cover deletion retained obsolete gallery artwork: %#v, %v", coverArtwork, err)
	}
}

func TestImageGalleryExportImportPreservesIdentityAndUnresolvedEvidence(t *testing.T) {
	t.Parallel()
	database, library, source := createImageCatalogFixture(t)
	ctx := context.Background()
	blobID := addImageBlob(t, database, library.ID, source.ID, 0)
	image, err := database.CreateCatalogImage(ctx, storage.CreateCatalogImageParams{
		LibraryID: library.ID, BlobID: blobID, IdentityNamespace: "archive", IdentityKey: "page-one", Title: "Page one",
		Evidence: []storage.RelationshipEvidence{{Namespace: "external", ExternalID: "tag-404", EvidenceJSON: json.RawMessage(`{"label":"Unknown"}`)}},
	})
	if err != nil {
		t.Fatalf("create portable image: %v", err)
	}
	_, err = database.CreateCatalogGallery(ctx, storage.CreateCatalogGalleryParams{
		LibraryID: library.ID, IdentityNamespace: "archive", IdentityKey: "gallery-one", Name: "Portable",
		Kind: storage.GalleryZIP, OriginDigest: strings.Repeat("c", 64), CoverImageID: image.ID,
		Chapters: []storage.GalleryChapter{{Index: 0, Title: "Only"}},
		Items:    []storage.GalleryItemInput{{ImageID: image.ID, Position: 0, ChapterIndex: int64Pointer(0)}},
		Evidence: []storage.RelationshipEvidence{{Namespace: "external", ExternalID: "studio-404", EvidenceJSON: json.RawMessage(`{"label":"Missing"}`)}},
	})
	if err != nil {
		t.Fatalf("create portable gallery: %v", err)
	}
	snapshot, err := database.ExportImageGalleryCatalog(ctx, library.ID)
	if err != nil || snapshot.Version != 1 || len(snapshot.Images) != 2 || len(snapshot.Galleries) != 1 {
		t.Fatalf("export catalog: %#v, %v", snapshot, err)
	}
	secondLibrary, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Imported"})
	if err != nil {
		t.Fatalf("create import library: %v", err)
	}
	secondSource, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: secondLibrary.ID, Name: "Imported pictures", Kind: storage.LibrarySourceKindFilesystem,
		Locator: t.TempDir(), Enabled: true,
	})
	if err != nil {
		t.Fatalf("create import source: %v", err)
	}
	duplicateSnapshot := snapshot
	duplicateSnapshot.Galleries = append(append([]storage.PortableGallery(nil), snapshot.Galleries...), snapshot.Galleries[0])
	if err := database.ImportImageGalleryCatalog(ctx, secondLibrary.ID, duplicateSnapshot); !errors.Is(err, storage.ErrCatalogImportInvalid) {
		t.Fatalf("duplicate portable gallery identity was accepted: %v", err)
	}
	addImageBlob(t, database, secondLibrary.ID, secondSource.ID, 0)
	if err := database.ImportImageGalleryCatalog(ctx, secondLibrary.ID, snapshot); err != nil {
		t.Fatalf("import catalog: %v", err)
	}
	importedImages, err := database.ListCatalogImages(ctx, secondLibrary.ID, time.Time{}, "", 10)
	var importedImage *storage.CatalogImage
	for index := range importedImages.Items {
		if importedImages.Items[index].IdentityKey == "page-one" {
			importedImage = &importedImages.Items[index]
		}
	}
	if err != nil || importedImage == nil || !importedImage.OriginalAvailable || len(importedImage.Evidence) != 1 ||
		importedImage.Evidence[0].ResolvedEntityID != "" {
		t.Fatalf("imported image lost identity/evidence: %#v, %v", importedImages, err)
	}
	importedGalleries, err := database.ListCatalogGalleries(ctx, secondLibrary.ID, time.Time{}, "", 10, "")
	if err != nil || len(importedGalleries.Items) != 1 || importedGalleries.Items[0].ChapterCount != 1 {
		t.Fatalf("list imported gallery: %#v, %v", importedGalleries, err)
	}
	importedGallery, err := database.GetCatalogGallery(ctx, secondLibrary.ID, importedGalleries.Items[0].ID)
	if err != nil || importedGallery.Kind != storage.GalleryZIP || len(importedGallery.Items) != 1 || len(importedGallery.Evidence) != 1 {
		t.Fatalf("imported gallery lost graph/evidence: %#v, %v", importedGalleries, err)
	}
	asset, _, _, err := database.RequestThumbnail(ctx, secondLibrary.ID, importedImage.BlobID, "import-artwork",
		storage.ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: "image-thumbnail-v1"})
	if err != nil {
		t.Fatalf("request imported artwork: %v", err)
	}
	for _, target := range []struct {
		kind     storage.ArtworkTargetKind
		id, role string
	}{{storage.ArtworkTargetImage, importedImage.ID, "thumbnail"}, {storage.ArtworkTargetGallery, importedGallery.ID, "cover"}} {
		recipe, resolveErr := database.ResolveArtworkRecipe(ctx, secondLibrary.ID, target.kind, target.id, target.role)
		if resolveErr != nil {
			t.Fatalf("resolve imported artwork: %v", resolveErr)
		}
		if _, bindErr := database.BindArtwork(ctx, recipe, asset.ID, "test"); bindErr != nil {
			t.Fatalf("bind imported artwork: %v", bindErr)
		}
	}
	if err := database.ImportImageGalleryCatalog(ctx, secondLibrary.ID, snapshot); err != nil {
		t.Fatalf("repeat import: %v", err)
	}
	for _, target := range []struct {
		kind     storage.ArtworkTargetKind
		id, role string
	}{{storage.ArtworkTargetImage, importedImage.ID, "thumbnail"}, {storage.ArtworkTargetGallery, importedGallery.ID, "cover"}} {
		artwork, getErr := database.GetArtwork(ctx, secondLibrary.ID, target.kind, target.id, target.role)
		if getErr != nil || artwork.Status != "missing" {
			t.Fatalf("reimport retained obsolete %s artwork: %#v, %v", target.kind, artwork, getErr)
		}
	}
}

func TestCompletedImageInspectionBuildsIndependentImageAndFolderGallery(t *testing.T) {
	t.Parallel()
	database, library, source := createImageCatalogFixture(t)
	ctx := context.Background()
	firstBlob := addImageBlob(t, database, library.ID, source.ID, 0)
	secondBlob := addImageBlob(t, database, library.ID, source.ID, 1)
	for _, blobID := range []string{firstBlob, secondBlob} {
		work, err := database.ClaimPendingInspection(ctx)
		if err != nil || work.BlobID != blobID && work.BlobID != firstBlob && work.BlobID != secondBlob {
			t.Fatalf("claim image inspection: %#v, %v", work, err)
		}
		if err := database.CompleteInspection(ctx, storage.InspectionResult{
			BlobID: work.BlobID, Container: "image2", VideoCodec: "mjpeg", Width: 1920, Height: 1080,
		}); err != nil {
			t.Fatalf("complete image inspection: %v", err)
		}
	}
	images, err := database.ListCatalogImages(ctx, library.ID, time.Time{}, "", 10)
	if err != nil || len(images.Items) != 2 || images.Items[0].Width != 1920 {
		t.Fatalf("inspected images were not cataloged: %#v, %v", images, err)
	}
	job, _, err := database.StartScanJob(ctx, library.ID)
	if err != nil {
		t.Fatalf("start folder reconciliation scan: %v", err)
	}
	if err := database.MarkScanJobRunning(ctx, job.ID); err != nil {
		t.Fatalf("run folder reconciliation scan: %v", err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil {
		t.Fatalf("list folder reconciliation locations: %v", err)
	}
	for _, location := range locations {
		if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{ScanID: job.ID, LocationID: location.ID,
			LibraryID: library.ID, SourceID: source.ID, RelativePath: location.RelativePath, BlobID: location.BlobID,
			Size: location.Size, ModifiedAt: location.ModifiedAt, ObservedAt: time.Now().UTC()}}); err != nil {
			t.Fatalf("observe folder reconciliation location: %v", err)
		}
	}
	if _, err := database.CompleteScanJob(ctx, job.ID, library.ID, []string{source.ID}, storage.ScanCounters{}); err != nil {
		t.Fatalf("complete folder reconciliation scan: %v", err)
	}
	galleries, err := database.ListCatalogGalleries(ctx, library.ID, time.Time{}, "", 10, "")
	if err != nil || len(galleries.Items) != 1 {
		t.Fatalf("folder gallery summary was not reconciled: %#v, %v", galleries, err)
	}
	gallery, err := database.GetCatalogGallery(ctx, library.ID, galleries.Items[0].ID)
	if err != nil || gallery.Kind != storage.GalleryFolder || len(gallery.Items) != 2 ||
		gallery.Items[0].Position != 0 || gallery.CoverImageID != gallery.Items[0].Image.ID {
		t.Fatalf("folder gallery was not reconciled deterministically: %#v, %v", galleries, err)
	}
	emptyScan, _, err := database.StartScanJob(ctx, library.ID)
	if err != nil {
		t.Fatalf("start empty folder scan: %v", err)
	}
	if err := database.MarkScanJobRunning(ctx, emptyScan.ID); err != nil {
		t.Fatalf("run empty folder scan: %v", err)
	}
	if _, err := database.CompleteScanJob(ctx, emptyScan.ID, library.ID, []string{source.ID}, storage.ScanCounters{}); err != nil {
		t.Fatalf("complete empty folder scan: %v", err)
	}
	galleries, err = database.ListCatalogGalleries(ctx, library.ID, time.Time{}, "", 10, "")
	if err != nil || len(galleries.Items) != 0 {
		t.Fatalf("empty scanner folder gallery remained cataloged: %#v, %v", galleries, err)
	}
}

func TestImagesLibraryExcludesManagedArtworkWithoutHidingUserMediaOrDirectAccess(t *testing.T) {
	t.Parallel()
	database, library, source := createImageCatalogFixture(t)
	ctx := context.Background()
	managed, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Internal artwork", Kind: storage.LibrarySourceKindFilesystem,
		Locator: t.TempDir(), Enabled: true, SystemManaged: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var artwork storage.CatalogImage
	for index := range 3 {
		sourceID := source.ID
		if index == 0 {
			sourceID = managed.ID
		}
		blobID := addImageBlob(t, database, library.ID, sourceID, index)
		// Cover both scanner identities and separately imported catalog identities.
		image, err := database.CreateCatalogImage(ctx, storage.CreateCatalogImageParams{
			LibraryID: library.ID, BlobID: blobID, IdentityNamespace: "fixture",
			IdentityKey: fmt.Sprintf("visibility-%d", index), Title: "Photo",
		})
		if err != nil {
			t.Fatal(err)
		}
		if index == 0 {
			artwork = image
		}
	}
	page, err := database.ListCatalogImages(ctx, library.ID, time.Time{}, "", 2)
	if err != nil || page.Total != 4 || len(page.Items) != 2 || !page.HasMore || page.Items[0].BlobID == artwork.BlobID || page.Items[1].BlobID == artwork.BlobID {
		t.Fatalf("first user image page includes managed artwork: %#v, %v", page, err)
	}
	next, err := database.ListCatalogImages(ctx, library.ID, page.Items[1].CreatedAt, page.Items[1].ID, 2)
	if err != nil || next.Total != 4 || len(next.Items) != 2 || next.HasMore || next.Items[0].BlobID == artwork.BlobID || next.Items[1].BlobID == artwork.BlobID {
		t.Fatalf("next user image page includes managed artwork: %#v, %v", next, err)
	}
	if _, err := database.GetCatalogImage(ctx, library.ID, artwork.ID); err != nil {
		t.Fatalf("direct artwork access must remain available: %v", err)
	}
	// A matching user-owned file makes this genuine library media too.
	addImageBlob(t, database, library.ID, source.ID, 0)
	page, err = database.ListCatalogImages(ctx, library.ID, time.Time{}, "", 10)
	if err != nil || page.Total != 6 || len(page.Items) != 6 {
		t.Fatalf("user-owned copy was hidden: %#v, %v", page, err)
	}
}

func createImageCatalogFixture(t *testing.T) (*storage.Database, storage.Library, storage.LibrarySource) {
	t.Helper()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Images"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Pictures", Kind: storage.LibrarySourceKindFilesystem,
		Locator: t.TempDir(), Enabled: true,
	})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	return database, library, source
}

func addImageBlob(t *testing.T, database *storage.Database, libraryID, sourceID string, index int) string {
	t.Helper()
	digest := sha256.Sum256([]byte(fmt.Sprintf("image-%d", index)))
	if err := database.CommitObservedFiles(context.Background(), []storage.ObservedFile{{
		LibraryID: libraryID, SourceID: sourceID, RelativePath: fmt.Sprintf("gallery/page-%02d.jpg", index),
		SHA256: hex.EncodeToString(digest[:]), Size: int64(index + 10), ModifiedAt: time.Now().UTC(), ObservedAt: time.Now().UTC(),
	}}); err != nil {
		t.Fatalf("add image blob: %v", err)
	}
	locations, err := database.ListFileLocations(context.Background(), libraryID)
	if err != nil {
		t.Fatalf("list image blob: %v", err)
	}
	for _, location := range locations {
		if location.RelativePath == fmt.Sprintf("gallery/page-%02d.jpg", index) {
			return location.BlobID
		}
	}
	t.Fatal("image blob was not inventoried")
	return ""
}

func TestImageBlobAlsoStoredUnderAVideoPathBecomesAnImage(t *testing.T) {
	t.Parallel()
	// The same bytes under a video path and an image path, observed and sorted video first,
	// then image first. Either way the image location makes the blob an image.
	for _, paths := range [][]string{
		{"clips/shared.mp4", "gallery/shared.jpg"},
		{"gallery/shared.jpg", "zz/shared.mp4"},
	} {
		t.Run(paths[0], func(t *testing.T) {
			database, library, source := createImageCatalogFixture(t)
			ctx := context.Background()
			now := time.Now().UTC()
			for _, path := range paths {
				if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
					LibraryID: library.ID, SourceID: source.ID, RelativePath: path,
					SHA256: strings.Repeat("d", 64), Size: 10, ModifiedAt: now, ObservedAt: now,
				}}); err != nil {
					t.Fatalf("observe %s: %v", path, err)
				}
			}
			locations, err := database.ListFileLocations(ctx, library.ID)
			if err != nil || len(locations) != 2 || locations[0].BlobID != locations[1].BlobID {
				t.Fatalf("both paths must share one blob: %#v, %v", locations, err)
			}
			image, err := database.CreateCatalogImage(ctx, storage.CreateCatalogImageParams{
				LibraryID: library.ID, BlobID: locations[0].BlobID, IdentityNamespace: "manual",
				IdentityKey: "shared", Title: "Shared",
			})
			if err != nil || image.BlobID != locations[0].BlobID {
				t.Fatalf("a blob with an image location was refused: %#v, %v", image, err)
			}
		})
	}
}

func TestImageBlobOnlyStoredUnderAVideoPathIsRefused(t *testing.T) {
	t.Parallel()
	database, library, source := createImageCatalogFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
		LibraryID: library.ID, SourceID: source.ID, RelativePath: "clips/only.mp4",
		SHA256: strings.Repeat("e", 64), Size: 10, ModifiedAt: now, ObservedAt: now,
	}}); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("list locations: %#v, %v", locations, err)
	}
	_, err = database.CreateCatalogImage(ctx, storage.CreateCatalogImageParams{
		LibraryID: library.ID, BlobID: locations[0].BlobID, IdentityNamespace: "manual",
		IdentityKey: "video", Title: "Video",
	})
	if !errors.Is(err, storage.ErrImageInvalid) {
		t.Fatalf("a blob with only a video location became an image: %v", err)
	}
}
