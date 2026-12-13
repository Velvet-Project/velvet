package storage

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Existing upgrade tests build their legacy fixture by removing later schema
// entries. Remove the corresponding columns too, as the old release had none.
func dropGalleryImportPolicyColumns(t *testing.T, database *Database) {
	t.Helper()
	for _, stmt := range []string{
		"DROP TRIGGER gallery_name_insert ON catalog_galleries",
		"DROP TRIGGER gallery_name_update ON catalog_galleries",
		"DROP TABLE discovery_gallery_names",
	} {
		if _, err := database.sql.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	for _, column := range []string{"manual_order", "manual_cover", "provider_content_role"} {
		if _, err := database.sql.Exec(`ALTER TABLE catalog_galleries DROP COLUMN ` + column); err != nil {
			t.Fatal(err)
		}
	}
	for _, column := range []string{"snapshot_json", "reversed_at"} {
		if _, err := database.sql.Exec(`ALTER TABLE catalog_entity_merge_events DROP COLUMN ` + column); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGalleryPolicyUpgradePreservesExistingChoicesAndClassifiesProviderSets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := Config{DSN: testDSN(t)}
	database, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if database != nil {
			_ = database.Close()
		}
	})
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Legacy galleries"})
	if err != nil {
		t.Fatal(err)
	}
	performer, err := database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: CatalogEntityPerformer, Name: "Performer",
		Aliases: []CreateCatalogEntityAliasParams{{Namespace: "portraits", ExternalID: "p1"},
			{Namespace: "photos", ExternalID: "p1"}}})
	if err != nil {
		t.Fatal(err)
	}
	// A stash-box performer's portraits, the artwork set this upgrade
	// classified, which an earlier version recorded as a gallery and which is
	// never one now, and a photo set.
	providers := []struct{ key, adapter, pluginID string }{
		{"portraits", MetadataProviderAdapterStashBox, ""},
		{"photos", MetadataProviderAdapterPerformerGallery, ""},
	}
	const portraits = 0
	imports := []ProviderGalleryImport{}
	galleryIDs, coverIDs := []string{}, []string{}
	for i, spec := range providers {
		provider, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: library.ID,
			Key: spec.key, Name: spec.key, Version: "1", Adapter: spec.adapter, PluginID: spec.pluginID,
			ContentProfile: MetadataContentProfileAdult,
			Endpoint:       "https://metadata.invalid/graphql", AllowedFields: []string{"external_alias", "performer_image_set"},
			SecretReference: "VELVET_METADATA_FIXTURE", ImageHosts: []string{"images.example"}, RequestBudget: 25})
		if err != nil {
			t.Fatal(err)
		}
		provider, err = database.UpdateMetadataProviderPolicy(ctx, provider.ID, UpdateMetadataProviderPolicyParams{
			OutboundEnabled: true, AutoGalleryPull: true, ContentProfile: MetadataContentProfileAdult}, "operator")
		if err != nil {
			t.Fatal(err)
		}
		params := ProviderGalleryImport{ProviderID: provider.ID, PerformerEntityID: performer.ID, PerformerExternalID: "p1",
			GalleryExternalID: spec.key, Title: spec.key, SourceRoot: t.TempDir(), ObservedAt: time.Now().UTC(),
			Files: []ProviderGalleryFile{
				{ExternalID: "1", RelativePath: "1.jpg", SHA256: strings.Repeat(string(rune('a'+2*i)), 64), Size: 20, Rights: "licensed"},
				{ExternalID: "2", RelativePath: "2.jpg", SHA256: strings.Repeat(string(rune('b'+2*i)), 64), Size: 20, Rights: "licensed"},
			}}
		gallery, err := database.ImportProviderGallery(ctx, params)
		if err != nil {
			t.Fatal(err)
		}
		if i == portraits {
			// The portraits as the earlier version recorded them: a gallery.
			if gallery.ID != "" || len(gallery.Items) != 2 {
				t.Fatalf("portrait import = %+v; want its images and no gallery", gallery)
			}
			tx, err := database.sql.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			legacyID, err := database.upsertProviderGalleryTx(ctx, tx, provider,
				[]resolvedProviderEntity{{Entity: performer}}, params, []GalleryItemInput{
					{ImageID: gallery.Items[0].Image.ID, Position: 0}, {ImageID: gallery.Items[1].Image.ID, Position: 1}},
				time.Now().UTC())
			if err != nil {
				_ = tx.Rollback()
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			gallery.ID = legacyID
		}
		cover := gallery.Items[1].Image.ID
		items := []GalleryItemInput{{ImageID: cover, Position: 0}, {ImageID: gallery.Items[0].Image.ID, Position: 1}}
		if _, err := database.UpdateCatalogGallery(ctx, library.ID, gallery.ID, UpdateCatalogGalleryParams{Items: &items, CoverImageID: &cover}); err != nil {
			t.Fatal(err)
		}
		imports = append(imports, params)
		galleryIDs, coverIDs = append(galleryIDs, gallery.ID), append(coverIDs, cover)
		if spec.adapter == MetadataProviderAdapterStashBox {
			// The release before this policy stored the built-in adapter.
			if _, err := database.sql.Exec(database.bind(`UPDATE metadata_providers SET adapter_kind=?, plugin_id='' WHERE id=?`),
				spec.adapter, provider.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	dropGalleryImportPolicyColumns(t, database)
	if _, err := database.sql.Exec(`ALTER TABLE scan_jobs DROP COLUMN source_id`); err != nil {
		t.Fatal(err)
	}
	removeCatalogEventAncestryForUpgrade(t, database)
	if _, err := database.sql.Exec(database.bind(`DELETE FROM schema_migrations WHERE version>=?`), migrationGalleryImportPolicy); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	// Observe migration results before a provider refresh can reclassify anything.
	page, err := database.ListCatalogGalleries(ctx, library.ID, time.Time{}, "", 20, "")
	if err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != galleryIDs[1] {
		t.Fatalf("legacy artwork classification: total=%d items=%d err=%v", page.Total, len(page.Items), err)
	}
	images, err := database.ListCatalogImages(ctx, library.ID, time.Time{}, "", 20)
	if err != nil || images.Total != 2 {
		t.Fatalf("legacy photo set hidden: total=%d err=%v", images.Total, err)
	}
	// The portraits' gallery was curated (its order and cover set by hand above), so the
	// cleanup that runs after the upgrade keeps it, and a refresh
	// records no new gallery.
	if removed, err := database.RunPerformerPortraitGalleryCleanup(ctx); err != nil || removed != 0 {
		t.Fatalf("portrait cleanup removed %d, %v; want the curated gallery kept", removed, err)
	}
	if _, err := database.GetCatalogGallery(ctx, library.ID, galleryIDs[portraits]); err != nil {
		t.Fatalf("the curated portraits gallery %s was removed: %v", galleryIDs[portraits], err)
	}
	for i, params := range imports {
		gallery, err := database.ImportProviderGallery(ctx, params)
		if err != nil {
			t.Fatal(err)
		}
		if i == portraits {
			if gallery.ID != "" || len(gallery.Items) != 2 {
				t.Fatalf("portrait refresh after the upgrade = %+v; want its images and no gallery", gallery)
			}
			continue
		}
		if gallery.ID != galleryIDs[i] || gallery.Items[0].Image.IdentityKey != "2" || gallery.CoverImageID != coverIDs[i] {
			t.Fatalf("upgrade lost saved gallery choices: gallery=%s cover=%s first=%s", gallery.ID, gallery.CoverImageID, gallery.Items[0].Image.IdentityKey)
		}
	}
}

func TestUpgradeMakesBabepediaAlbumsBrowsableWithoutExposingProfileArtwork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := Config{DSN: testDSN(t)}
	database, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if database != nil {
			_ = database.Close()
		}
	}()
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Albums"})
	if err != nil {
		t.Fatal(err)
	}
	performer, err := database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{LibraryID: library.ID, Kind: CatalogEntityPerformer, Name: "Performer",
		Aliases: []CreateCatalogEntityAliasParams{{Namespace: "babepedia", ExternalID: "Performer"}}})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "babepedia", Name: "Babepedia", Version: "1", Adapter: MetadataProviderAdapterPlugin,
		PluginID: MetadataBabepediaPluginID, ContentProfile: MetadataContentProfileAdult, Endpoint: "https://www.babepedia.com",
		AllowedFields: []string{"external_alias", "performer_image_set"}, ImageHosts: []string{"www.babepedia.com"}, RequestBudget: 25,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = database.UpdateMetadataProviderPolicy(ctx, provider.ID, UpdateMetadataProviderPolicyParams{OutboundEnabled: true, AutoGalleryPull: true, ContentProfile: MetadataContentProfileAdult}, "operator")
	if err != nil {
		t.Fatal(err)
	}
	var albumID, logoImageID, logoBlobID string
	sourceRoot := t.TempDir()
	for i, key := range []string{"babepedia-gallery:123", "Performer:images"} {
		gallery, err := database.ImportProviderGallery(ctx, ProviderGalleryImport{ProviderID: provider.ID, PerformerEntityID: performer.ID, PerformerExternalID: "Performer", GalleryExternalID: key,
			Title: key, SourceRoot: sourceRoot, ObservedAt: time.Now().UTC(), Files: []ProviderGalleryFile{{ExternalID: key, RelativePath: []string{"album.jpg", "profile.jpg"}[i], SHA256: strings.Repeat([]string{"a", "b"}[i], 64), Size: 10, Rights: "licensed", Attribution: "Fixture"}}})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			albumID = gallery.ID
		} else {
			logoImageID = gallery.Items[0].Image.ID
			logoBlobID = gallery.Items[0].Image.BlobID
		}
		// Persist the old release's classification even when constructing this fixture with new code.
		if _, err := database.sql.Exec(database.bind(`UPDATE catalog_galleries SET provider_content_role='artwork',manual_cover=TRUE,manual_order=TRUE WHERE id=?`), gallery.ID); err != nil {
			t.Fatal(err)
		}
	}

	source, err := database.CreateLibrarySource(ctx, CreateLibrarySourceParams{LibraryID: library.ID, Name: "Scanned logos", Kind: LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []ObservedFile{{LibraryID: library.ID, SourceID: source.ID, RelativePath: "Studio_name/logo.jpg", BlobID: logoBlobID, Size: 10, ObservedAt: now, ModifiedAt: now}}); err != nil {
		t.Fatal(err)
	}
	folder, err := database.CreateCatalogGallery(ctx, CreateCatalogGalleryParams{LibraryID: library.ID, IdentityNamespace: "scanner-folder", IdentityKey: "logo-folder", Name: "Studio artwork", Kind: GalleryFolder, OriginDigest: strings.Repeat("c", 64), Items: []GalleryItemInput{{ImageID: logoImageID, Position: 0}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.Exec(database.bind(`INSERT INTO scanner_folder_galleries (gallery_id,source_id,directory_path) VALUES (?,?,?)`), folder.ID, source.ID, "Studio_name"); err != nil {
		t.Fatal(err)
	}
	removeCatalogEventAncestryForUpgrade(t, database)
	if _, err := database.sql.Exec(`DELETE FROM schema_migrations WHERE version>20261021002000`); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	page, err := database.ListCatalogGalleries(ctx, library.ID, time.Time{}, "", 10, "")
	if err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != albumID {
		t.Fatalf("upgraded album visibility: %#v, %v", page, err)
	}
	var manualCover, manualOrder bool
	if err := database.sql.QueryRow(database.bind(`SELECT manual_cover,manual_order FROM catalog_galleries WHERE id=?`), albumID).Scan(&manualCover, &manualOrder); err != nil || !manualCover || !manualOrder {
		t.Fatalf("saved choices changed: %v", err)
	}
}
