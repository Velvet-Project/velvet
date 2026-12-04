package storage

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestArtworkCandidateUpgradeExcludesSourceDependentRecipes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := Config{DSN: testDSN(t)}
	database, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Artwork upgrade"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, CreateLibrarySourceParams{LibraryID: library.ID, Name: "Fixture", Kind: LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CommitObservedFiles(ctx, []ObservedFile{{LibraryID: library.ID, SourceID: source.ID, RelativePath: "image.jpg", SHA256: strings.Repeat("f", 64), Size: 10, ModifiedAt: time.Now(), ObservedAt: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil {
		t.Fatal(err)
	}
	image, err := database.CreateCatalogImage(ctx, CreateCatalogImageParams{LibraryID: library.ID, BlobID: locations[0].BlobID, IdentityNamespace: "fixture", IdentityKey: "image", Title: "Image"})
	if err != nil {
		t.Fatal(err)
	}
	studio, err := database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{LibraryID: library.ID, Kind: CatalogEntityStudio, Name: "Studio"})
	if err != nil {
		t.Fatal(err)
	}
	for _, recipe := range []ArtworkRecipe{
		{LibraryID: library.ID, TargetKind: ArtworkTargetImage, TargetID: image.ID, Role: "thumbnail", Version: "image-thumbnail-v1"},
		{LibraryID: library.ID, TargetKind: ArtworkTargetStudio, TargetID: studio.ID, Role: "logo", Version: "provider-studio-logo-v1"},
	} {
		asset, _, _, err := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID, recipe.Version, ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: recipe.Version})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.BindArtwork(ctx, recipe, asset.ID, "automatic"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.sql.ExecContext(ctx, `DROP TABLE catalog_artwork_candidates`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(ctx, `ALTER TABLE scan_jobs DROP COLUMN source_id`); err != nil {
		t.Fatal(err)
	}
	dropGalleryImportPolicyColumns(t, database)
	removeCatalogEventAncestryForUpgrade(t, database)
	if _, err := database.sql.ExecContext(ctx, database.bind(`DELETE FROM schema_migrations WHERE version>=?`), migrationArtworkCandidates); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	generated, err := database.GetArtwork(ctx, library.ID, ArtworkTargetImage, image.ID, "thumbnail")
	if err != nil || len(generated.Candidates) != 0 {
		t.Fatalf("source-dependent recipe retained as provider choice: %#v %v", generated, err)
	}
	provider, err := database.GetArtwork(ctx, library.ID, ArtworkTargetStudio, studio.ID, "logo")
	if err != nil || len(provider.Candidates) != 1 {
		t.Fatalf("provider choice lost on upgrade: %#v %v", provider, err)
	}
	if err := database.ResetArtwork(ctx, library.ID, ArtworkTargetImage, image.ID, "thumbnail"); err != nil {
		t.Fatal(err)
	}
	generated, err = database.GetArtwork(ctx, library.ID, ArtworkTargetImage, image.ID, "thumbnail")
	if err != nil || generated.Status != "missing" {
		t.Fatalf("reset resurrected invalidated generated recipe: %#v %v", generated, err)
	}
}
