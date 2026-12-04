package storage_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestDefaultLibraryCannotBeDeleted(t *testing.T) {
	t.Parallel()
	database, err := storage.Open(context.Background(), storage.Config{
		DSN: storagetest.DSN(t),
	})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	_, err = database.DeleteLibrary(context.Background(), storage.DefaultLibraryID, storage.DeleteLibraryOptions{Cascade: true})
	if !errors.Is(err, storage.ErrDefaultLibraryProtected) {
		t.Fatalf("expected protected default library, got %v", err)
	}
}

func TestDeleteLibraryRemovesItsSourcesAndKeepsTheDefault(t *testing.T) {
	t.Parallel()
	database, err := storage.Open(context.Background(), storage.Config{
		DSN: storagetest.DSN(t),
	})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	extra, err := database.CreateLibrary(context.Background(), storage.CreateLibraryParams{Name: "Release Candidate"})
	if err != nil {
		t.Fatalf("create extra library: %v", err)
	}
	source, err := database.CreateLibrarySource(context.Background(), storage.CreateLibrarySourceParams{
		LibraryID: extra.ID, Name: "Metadata images extra", Kind: storage.LibrarySourceKindFilesystem,
		Locator: t.TempDir(), Enabled: true, SystemManaged: true,
	})
	if err != nil {
		t.Fatalf("create managed source: %v", err)
	}

	_, err = database.DeleteLibrary(context.Background(), extra.ID, storage.DeleteLibraryOptions{})
	var notEmpty *storage.LibraryNotEmptyError
	if !errors.Is(err, storage.ErrLibraryNotEmpty) || !errors.As(err, &notEmpty) ||
		notEmpty.Contents.SourceCount != 1 || notEmpty.Contents.SceneCount != 0 {
		t.Fatalf("unconfirmed non-empty delete must report its contents, got %#v", err)
	}
	if _, err := database.GetLibrarySource(context.Background(), source.ID); err != nil {
		t.Fatalf("unconfirmed delete removed a source: %v", err)
	}
	removed, err := database.DeleteLibrary(context.Background(), extra.ID, storage.DeleteLibraryOptions{Cascade: true})
	if err != nil || removed.SourceCount != 1 {
		t.Fatalf("delete extra library: %#v %v", removed, err)
	}
	if _, err := database.GetLibrary(context.Background(), extra.ID); !errors.Is(err, storage.ErrLibraryNotFound) {
		t.Fatalf("deleted library still exists: %v", err)
	}
	if _, err := database.GetLibrarySource(context.Background(), source.ID); !errors.Is(err, storage.ErrLibrarySourceNotFound) {
		t.Fatalf("deleted library left its source behind: %v", err)
	}
	if _, err := database.GetLibrary(context.Background(), storage.DefaultLibraryID); err != nil {
		t.Fatalf("default library was removed: %v", err)
	}
}

func TestDeleteEmptyLibraryNeedsNoCascade(t *testing.T) {
	t.Parallel()
	database, err := storage.Open(context.Background(), storage.Config{
		DSN: storagetest.DSN(t),
	})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	empty, err := database.CreateLibrary(context.Background(), storage.CreateLibraryParams{Name: "Empty"})
	if err != nil {
		t.Fatalf("create empty library: %v", err)
	}
	removed, err := database.DeleteLibrary(context.Background(), empty.ID, storage.DeleteLibraryOptions{})
	if err != nil || !removed.Empty() {
		t.Fatalf("delete empty library: %#v %v", removed, err)
	}
	if _, err := database.DeleteLibrary(context.Background(), empty.ID, storage.DeleteLibraryOptions{}); !errors.Is(err, storage.ErrLibraryNotFound) {
		t.Fatalf("deleted library should be missing, got %v", err)
	}
}

func TestLibraryContainsMultipleSourcesWithoutLeakingOtherLibraries(t *testing.T) {
	t.Parallel()
	database, err := storage.Open(context.Background(), storage.Config{
		DSN: storagetest.DSN(t),
	})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	library, err := database.CreateLibrary(context.Background(), storage.CreateLibraryParams{Name: "Main Collection"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	other, err := database.CreateLibrary(context.Background(), storage.CreateLibraryParams{Name: "Other Collection"})
	if err != nil {
		t.Fatalf("create other library: %v", err)
	}

	for _, input := range []storage.CreateLibrarySourceParams{
		{LibraryID: library.ID, Name: "Primary", Kind: storage.LibrarySourceKindFilesystem, Locator: "/media/primary", Enabled: true},
		{LibraryID: library.ID, Name: "Archive", Kind: storage.LibrarySourceKindNetwork, Locator: "smb://nas/archive", Enabled: true},
		{LibraryID: other.ID, Name: "Other", Kind: storage.LibrarySourceKindFilesystem, Locator: "/media/other", Enabled: true},
	} {
		if _, err := database.CreateLibrarySource(context.Background(), input); err != nil {
			t.Fatalf("create source %q: %v", input.Name, err)
		}
	}

	sources, err := database.ListLibrarySourcesByLibrary(context.Background(), library.ID)
	if err != nil {
		t.Fatalf("list library sources: %v", err)
	}
	if len(sources) != 2 {
		t.Fatalf("expected two sources in main library, got %#v", sources)
	}
	for _, source := range sources {
		if source.LibraryID != library.ID {
			t.Fatalf("source escaped selected library: %#v", source)
		}
	}
}

func TestNewDatabaseIncludesDefaultLibraryForCompatibility(t *testing.T) {
	t.Parallel()
	database, err := storage.Open(context.Background(), storage.Config{
		DSN: storagetest.DSN(t),
	})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	library, err := database.GetLibrary(context.Background(), storage.DefaultLibraryID)
	if err != nil {
		t.Fatalf("get default library: %v", err)
	}
	if library.Name != "Main Library" {
		t.Fatalf("unexpected default library: %#v", library)
	}
}

func TestVersionTwoDatabaseMigratesExistingSourcesIntoDefaultLibrary(t *testing.T) {
	t.Parallel()
	dsn := storagetest.EmptyDSN(t)
	legacy, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open legacy database: %v", err)
	}
	statements := []string{
		`CREATE TABLE schema_migrations (version BIGINT PRIMARY KEY, name VARCHAR(255) NOT NULL, applied_at VARCHAR(35) NOT NULL)`,
		`INSERT INTO schema_migrations VALUES (20260809090000, 'server settings foundation', '2026-01-01T00:00:00Z')`,
		`INSERT INTO schema_migrations VALUES (20260809091000, 'library sources', '2026-01-01T00:00:01Z')`,
		`CREATE TABLE library_sources (
			id VARCHAR(36) PRIMARY KEY, name VARCHAR(120) NOT NULL, name_key VARCHAR(191) NOT NULL UNIQUE,
			kind VARCHAR(32) NOT NULL, locator TEXT NOT NULL, locator_hash VARCHAR(64) NOT NULL,
			enabled BOOLEAN NOT NULL, created_at VARCHAR(35) NOT NULL, updated_at VARCHAR(35) NOT NULL,
			UNIQUE (kind, locator_hash))`,
		`INSERT INTO library_sources VALUES (
			'11111111-1111-4111-8111-111111111111', 'Existing Source', 'existing source', 'filesystem',
			'/media/existing', 'hash', true, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
	}
	for _, statement := range statements {
		if _, err := legacy.Exec(statement); err != nil {
			t.Fatalf("prepare legacy database: %v", err)
		}
	}
	if err := legacy.Close(); err != nil {
		t.Fatalf("close legacy database: %v", err)
	}

	database, err := storage.Open(context.Background(), storage.Config{DSN: dsn})
	if err != nil {
		t.Fatalf("migrate version two database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	sources, err := database.ListLibrarySourcesByLibrary(context.Background(), storage.DefaultLibraryID)
	if err != nil {
		t.Fatalf("list migrated sources: %v", err)
	}
	if len(sources) != 1 || sources[0].Name != "Existing Source" || sources[0].LibraryID != storage.DefaultLibraryID {
		t.Fatalf("existing source was not preserved in default library: %#v", sources)
	}
}

func TestCascadeLibraryDeletionRemovesGalleriesImagesAndProviderArtwork(t *testing.T) {
	t.Parallel()
	database := storagetest.Open(t)
	ctx := context.Background()
	fixture := newSceneClaimFixture(t, database)
	keeper := newSceneClaimFixture(t, database)
	scene, keptScene := fixture.scene("Remove"), keeper.scene("Keep")

	type galleryFixture struct {
		gallery   storage.CatalogGallery
		performer storage.CatalogEntity
		asset     storage.GeneratedAsset
	}
	createGallery := func(libraryID, number string) galleryFixture {
		t.Helper()
		performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
			LibraryID: libraryID, Kind: storage.CatalogEntityPerformer, Name: "Performer",
			Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "gallery-feed", ExternalID: "performer"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
			LibraryID: libraryID, Key: "gallery-feed", Name: "Gallery feed", Version: "1",
			Adapter: storage.MetadataProviderAdapterPerformerGallery, ContentProfile: storage.MetadataContentProfileAdult,
			Endpoint: "https://metadata.invalid/gallery", AllowedFields: []string{"performer_image_set"},
			ImageHosts: []string{"images.invalid"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
			OutboundEnabled: true, AutoGalleryPull: true, ContentProfile: storage.MetadataContentProfileAdult,
		}, "operator"); err != nil {
			t.Fatal(err)
		}
		params := storage.ProviderGalleryImport{
			ProviderID: provider.ID, PerformerEntityID: performer.ID, PerformerExternalID: "performer",
			GalleryExternalID: "photo-set", Title: "Photo set", SourceRoot: t.TempDir(), ObservedAt: time.Now().UTC(),
		}
		for _, suffix := range []string{"1", "2"} {
			digest := strings.Repeat(number, 63) + suffix
			params.Files = append(params.Files, storage.ProviderGalleryFile{
				ExternalID: suffix, SHA256: digest, Size: 10, Rights: "licensed", Attribution: "Provider",
				RelativePath: performer.ID + "/" + providerStorageSegmentForTest("photo-set") + "/" + digest + ".jpg",
			})
		}
		gallery, err := database.ImportProviderGallery(ctx, params)
		if err != nil || len(gallery.Items) != 2 {
			t.Fatalf("import gallery: %+v, %v", gallery, err)
		}
		image := gallery.Items[0].Image
		asset, _, _, err := database.RequestThumbnail(ctx, libraryID, image.BlobID, "provider-portrait",
			storage.ThumbnailParameters{TimestampMS: 0, Width: 360, Height: 480})
		if err != nil {
			t.Fatal(err)
		}
		recipe := storage.ArtworkRecipe{LibraryID: libraryID, TargetKind: storage.ArtworkTargetPerformer,
			TargetID: performer.ID, Role: string(storage.ArtworkRolePortrait), BlobID: image.BlobID, Version: "provider-portrait-v1"}
		if _, err := database.BindArtwork(ctx, recipe, asset.ID, "system:metadata-provider"); err != nil {
			t.Fatal(err)
		}
		return galleryFixture{gallery, performer, asset}
	}
	removed := createGallery(fixture.library.ID, "a")
	kept := createGallery(keeper.library.ID, "b")

	result, err := database.DeleteLibrary(ctx, fixture.library.ID, storage.DeleteLibraryOptions{Cascade: true})
	if err != nil || result.SceneCount != 1 || result.SourceCount != 2 {
		t.Fatalf("delete populated library: %+v, %v", result, err)
	}
	if _, err := database.GetCanonicalSceneGraph(ctx, scene.ID); !errors.Is(err, storage.ErrSceneNotFound) {
		t.Fatalf("deleted scene is still present: %v", err)
	}
	if _, err := database.GetCatalogEntityGraph(ctx, removed.performer.ID); !errors.Is(err, storage.ErrCatalogEntityNotFound) {
		t.Fatalf("deleted performer is still present: %v", err)
	}
	if _, err := database.GetCatalogGallery(ctx, fixture.library.ID, removed.gallery.ID); !errors.Is(err, storage.ErrGalleryNotFound) {
		t.Fatalf("deleted gallery is still present: %v", err)
	}
	for _, item := range removed.gallery.Items {
		if _, err := database.GetCatalogImage(ctx, fixture.library.ID, item.Image.ID); !errors.Is(err, storage.ErrImageNotFound) {
			t.Fatalf("deleted gallery image is still present: %v", err)
		}
	}
	if err := database.SceneInLibrary(ctx, keeper.library.ID, keptScene.ID); err != nil {
		t.Fatal(err)
	}
	if gallery, err := database.GetCatalogGallery(ctx, keeper.library.ID, kept.gallery.ID); err != nil || len(gallery.Items) != 2 {
		t.Fatalf("other library lost gallery items: %+v, %v", gallery, err)
	}
	if graph, err := database.GetCatalogEntityGraph(ctx, kept.performer.ID); err != nil || graph.Entity.ArtworkAssetID != kept.asset.ID {
		t.Fatalf("other library lost performer artwork: %+v, %v", graph.Entity, err)
	}
}
