package storage

import (
	"context"
	"strings"
	"testing"
	"time"
)

// studioLogoFixture is a stash-box provider, a studio and a performer it
// links, and the studio's provider logo imported and bound as its artwork.
type studioLogoFixture struct {
	database           *Database
	provider           MetadataProvider
	studio, performer  CatalogEntity
	studioImport       ProviderGalleryImport
	logo               CatalogImage
	logoAsset          GeneratedAsset
	performerGalleryID string
}

func newStudioLogoFixture(t *testing.T, ctx context.Context) studioLogoFixture {
	t.Helper()
	database, provider, studio, params := galleryApprovalFixture(t, ctx, CatalogEntityStudio,
		[]CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: "identity-1"}})
	params.GalleryExternalID = "identity-1:images"
	params.Title = "Studio — StashDB"
	params.Files[0].RelativePath = studio.ID + "/" + providerStorageSegment(params.GalleryExternalID) + "/logo.png"
	imported, err := database.ImportProviderGallery(ctx, params)
	if err != nil || imported.ID != "" || len(imported.Items) != 1 || imported.Items[0].Image.BlobID == "" ||
		len(imported.Items[0].Image.Relationships) != 1 || imported.Items[0].Image.Relationships[0].ID != studio.ID {
		t.Fatalf("studio logo import = %+v, %v; want its image and no gallery", imported, err)
	}
	logo := imported.Items[0].Image
	// The metadata service binds the logo as the studio's artwork from the
	// image the import returns.
	asset, _, _, err := database.RequestThumbnail(ctx, provider.LibraryID, logo.BlobID, "provider-studio-logo-test",
		ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: "provider-studio-logo-v1"})
	if err != nil {
		t.Fatalf("request studio logo artwork: %v", err)
	}
	if _, err := database.BindAutomaticArtwork(ctx, ArtworkRecipe{LibraryID: provider.LibraryID,
		TargetKind: ArtworkTargetStudio, TargetID: studio.ID, Role: string(ArtworkRoleLogo),
		Version: "provider-studio-logo-v1", PriorityKey: provider.Key + "/" + logo.ID}, asset.ID,
		"system:metadata-provider"); err != nil {
		t.Fatalf("bind studio logo artwork: %v", err)
	}
	performer, err := database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{LibraryID: provider.LibraryID,
		Kind: CatalogEntityPerformer, Name: "Performer",
		Aliases: []CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: "performer-1"}}})
	if err != nil {
		t.Fatalf("create performer: %v", err)
	}
	portraits := ProviderGalleryImport{ProviderID: provider.ID,
		EntityKind: string(CatalogEntityPerformer), EntityID: performer.ID, EntityExternalID: "performer-1",
		GalleryExternalID: "performer-1:images", Title: "Performer — StashDB", SourceRoot: params.SourceRoot,
		ObservedAt: time.Now().UTC(), Files: []ProviderGalleryFile{{ExternalID: "portrait-1",
			RelativePath: performer.ID + "/" + providerStorageSegment("performer-1:images") + "/portrait.jpg",
			SHA256:       strings.Repeat("b", 64), Size: 10, Rights: "licensed"}}}
	portrait, err := database.ImportProviderGallery(ctx, portraits)
	if err != nil || portrait.ID != "" || len(portrait.Items) != 1 {
		t.Fatalf("performer portrait import = %+v, %v, want its image and no gallery", portrait, err)
	}
	// A performer gallery the studio cleanup must leave alone: the portrait
	// gallery an earlier version recorded.
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	portraits.PerformerEntityID, portraits.PerformerExternalID = performer.ID, "performer-1"
	performerGalleryID, err := database.upsertProviderGalleryTx(ctx, tx, provider,
		[]resolvedProviderEntity{{Entity: performer}}, portraits,
		[]GalleryItemInput{{ImageID: portrait.Items[0].Image.ID}}, time.Now().UTC())
	if err != nil {
		t.Fatalf("record a performer gallery: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return studioLogoFixture{database: database, provider: provider, studio: studio, performer: performer,
		studioImport: params, logo: logo, logoAsset: asset, performerGalleryID: performerGalleryID}
}

// recordLegacyStudioGallery records the studio's logo as a provider gallery,
// as older imports did.
func (fixture studioLogoFixture) recordLegacyStudioGallery(t *testing.T, ctx context.Context) string {
	t.Helper()
	tx, err := fixture.database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	params := fixture.studioImport
	params.PerformerEntityID, params.PerformerExternalID = params.EntityID, params.EntityExternalID
	galleryID, err := fixture.database.upsertProviderGalleryTx(ctx, tx, fixture.provider,
		[]resolvedProviderEntity{{Entity: fixture.studio}}, params,
		[]GalleryItemInput{{ImageID: fixture.logo.ID}}, time.Now().UTC())
	if err != nil {
		t.Fatalf("record legacy studio gallery: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	fixture.requireStudioGalleries(t, ctx, 1)
	return galleryID
}

func (fixture studioLogoFixture) requireStudioGalleries(t *testing.T, ctx context.Context, want int64) {
	t.Helper()
	page, err := fixture.database.ListCatalogGalleries(ctx, fixture.provider.LibraryID, time.Time{}, "", 50,
		fixture.studio.ID)
	if err != nil || page.Total != want || int64(len(page.Items)) != want {
		t.Fatalf("studio galleries = %+v, %v; want %d", page, err, want)
	}
}

// requireLogoArtworkIntact checks what the studio's logo is made from: the
// image, its blob and provider location, and the artwork binding.
func (fixture studioLogoFixture) requireLogoArtworkIntact(t *testing.T, ctx context.Context) {
	t.Helper()
	image, err := fixture.database.GetCatalogImage(ctx, fixture.provider.LibraryID, fixture.logo.ID)
	if err != nil || image.BlobID != fixture.logo.BlobID {
		t.Fatalf("logo image = %+v, %v", image, err)
	}
	var available bool
	if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT EXISTS (SELECT 1
		FROM file_locations location JOIN media_blobs blob ON blob.id=location.blob_id
		WHERE location.blob_id=? AND location.library_id=? AND location.available=TRUE)`),
		fixture.logo.BlobID, fixture.provider.LibraryID).Scan(&available); err != nil || !available {
		t.Fatalf("logo blob location available = %t, %v", available, err)
	}
	graph, err := fixture.database.GetCatalogEntityGraph(ctx, fixture.studio.ID)
	if err != nil || graph.Entity.ArtworkAssetID != fixture.logoAsset.ID {
		t.Fatalf("studio artwork = %q, %v; want %q", graph.Entity.ArtworkAssetID, err, fixture.logoAsset.ID)
	}
	// Until the logo is made, the studio shows the image it is made from.
	if graph.Entity.ArtworkState != string(GeneratedAssetReady) && graph.Entity.SourceImageID != fixture.logo.ID {
		t.Fatalf("studio source image = %q, want the logo image %q", graph.Entity.SourceImageID, fixture.logo.ID)
	}
}

// A provider's studio logo is the studio's artwork, never a gallery:
// an import binds it and records no gallery.
func TestStudioLogoImportBindsArtworkAndRecordsNoGallery(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fixture := newStudioLogoFixture(t, ctx)
	fixture.requireStudioGalleries(t, ctx, 0)
	fixture.requireLogoArtworkIntact(t, ctx)
	// The logo is not library media either.
	page, err := fixture.database.ListCatalogImages(ctx, fixture.provider.LibraryID, time.Time{}, "", 50)
	if err != nil || page.Total != 0 {
		t.Fatalf("library images = %+v, %v; want none", page, err)
	}
	// A refresh imports it again without a gallery.
	again, err := fixture.database.ImportProviderGallery(ctx, fixture.studioImport)
	if err != nil || again.ID != "" || len(again.Items) != 1 || again.Items[0].Image.ID != fixture.logo.ID {
		t.Fatalf("studio logo refresh = %+v, %v", again, err)
	}
	fixture.requireStudioGalleries(t, ctx, 0)
}

// The cleanup removes the studio logo galleries earlier versions recorded,
// keeps the images and artwork the logo is made from and every performer
// gallery, and removes nothing when run again.
func TestStudioProviderGalleryCleanupKeepsLogoArtwork(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fixture := newStudioLogoFixture(t, ctx)
	legacyID := fixture.recordLegacyStudioGallery(t, ctx)

	for run, want := range []int{1, 0} {
		tx, err := fixture.database.sql.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		removed, err := fixture.database.removeStudioProviderGalleriesTx(ctx, tx, "")
		if err != nil || removed != want {
			_ = tx.Rollback()
			t.Fatalf("cleanup run %d removed %d, %v; want %d", run+1, removed, err, want)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	fixture.requireStudioGalleries(t, ctx, 0)
	if _, err := fixture.database.GetCatalogGallery(ctx, fixture.provider.LibraryID, legacyID); err == nil {
		t.Fatalf("legacy studio gallery %s is still there", legacyID)
	}
	for _, table := range []string{"catalog_relationship_evidence", "metadata_provider_relationship_ownership",
		"catalog_manual_relationship_authority", "catalog_artwork_bindings"} {
		var count int
		if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT COUNT(*) FROM `+table+
			` WHERE target_kind='gallery' AND target_id=?`), legacyID).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s rows of the removed gallery = %d, %v", table, count, err)
		}
	}
	fixture.requireLogoArtworkIntact(t, ctx)
	if _, err := fixture.database.GetCatalogGallery(ctx, fixture.provider.LibraryID, fixture.performerGalleryID); err != nil {
		t.Fatalf("performer gallery was removed: %v", err)
	}

	// The migration's repair is the same cleanup.
	fixture.recordLegacyStudioGallery(t, ctx)
	tx, err := fixture.database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := repairStudioProviderGalleries(ctx, fixture.database, tx); err != nil {
		_ = tx.Rollback()
		t.Fatalf("migration repair: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	fixture.requireStudioGalleries(t, ctx, 0)
	fixture.requireLogoArtworkIntact(t, ctx)

	// An import finds one left and removes it.
	fixture.recordLegacyStudioGallery(t, ctx)
	if _, err := fixture.database.ImportProviderGallery(ctx, fixture.studioImport); err != nil {
		t.Fatalf("studio logo refresh: %v", err)
	}
	fixture.requireStudioGalleries(t, ctx, 0)
	fixture.requireLogoArtworkIntact(t, ctx)
}
