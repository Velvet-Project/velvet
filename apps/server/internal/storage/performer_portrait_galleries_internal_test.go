package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"
)

// portraitFixture is a stash-box provider, a performer it matched, and the
// performer's provider portrait set imported and bound as its artwork.
type portraitFixture struct {
	database       *Database
	provider       MetadataProvider
	performer      CatalogEntity
	portraitImport ProviderGalleryImport
	portrait       CatalogImage
	portraitAsset  GeneratedAsset
}

// portraitSetImport is the provider's portrait set for a performer: one image
// per digest, in the provider's order.
func portraitSetImport(provider MetadataProvider, performer CatalogEntity, externalID, sourceRoot string,
	digests ...string) ProviderGalleryImport {
	set := externalID + ":images"
	files := make([]ProviderGalleryFile, len(digests))
	for index, digest := range digests {
		files[index] = ProviderGalleryFile{ExternalID: externalID + "-portrait-" + digest[:1],
			RelativePath: performer.ID + "/" + providerStorageSegment(set) + "/" + digest[:1] + ".jpg",
			SHA256:       digest, Size: 10, Rights: "licensed"}
	}
	return ProviderGalleryImport{ProviderID: provider.ID, EntityKind: string(CatalogEntityPerformer),
		EntityID: performer.ID, EntityExternalID: externalID, GalleryExternalID: set,
		Title: performer.Name + " — StashDB", SourceRoot: sourceRoot, ObservedAt: time.Now().UTC(), Files: files}
}

func newPortraitFixture(t *testing.T, ctx context.Context) portraitFixture {
	t.Helper()
	database, provider, performer, params := galleryApprovalFixture(t, ctx, CatalogEntityPerformer,
		[]CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: "identity-1"},
			{Namespace: "feed", ExternalID: "feed-1"}})
	params = portraitSetImport(provider, performer, "identity-1", params.SourceRoot, strings.Repeat("a", 64))
	imported, err := database.ImportProviderGallery(ctx, params)
	if err != nil || imported.ID != "" || len(imported.Items) != 1 || imported.Items[0].Image.BlobID == "" ||
		len(imported.Items[0].Image.Relationships) != 1 || imported.Items[0].Image.Relationships[0].ID != performer.ID {
		t.Fatalf("portrait import = %+v, %v; want its image and no gallery", imported, err)
	}
	portrait := imported.Items[0].Image
	// The metadata service binds the portrait as the performer's artwork
	// from the image the import returns.
	asset, _, _, err := database.RequestThumbnail(ctx, provider.LibraryID, portrait.BlobID, "provider-portrait-test",
		ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: "provider-portrait-v1"})
	if err != nil {
		t.Fatalf("request portrait artwork: %v", err)
	}
	if _, err := database.BindAutomaticArtwork(ctx, ArtworkRecipe{LibraryID: provider.LibraryID,
		TargetKind: ArtworkTargetPerformer, TargetID: performer.ID, Role: string(ArtworkRolePortrait),
		Version: "provider-portrait-v1", PriorityKey: provider.Key + "/" + portrait.ID}, asset.ID,
		"system:metadata-provider"); err != nil {
		t.Fatalf("bind portrait artwork: %v", err)
	}
	return portraitFixture{database: database, provider: provider, performer: performer, portraitImport: params,
		portrait: portrait, portraitAsset: asset}
}

// recordLegacyPortraitGallery records the performer's portrait set as a
// provider gallery, as older imports did, with the shared-image
// evidence those imports wrote.
func (fixture portraitFixture) recordLegacyPortraitGallery(t *testing.T, ctx context.Context) string {
	t.Helper()
	tx, err := fixture.database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	params := fixture.portraitImport
	params.PerformerEntityID, params.PerformerExternalID = params.EntityID, params.EntityExternalID
	galleryID, err := fixture.database.upsertProviderGalleryTx(ctx, tx, fixture.provider,
		[]resolvedProviderEntity{{Entity: fixture.performer}}, params,
		[]GalleryItemInput{{ImageID: fixture.portrait.ID}}, time.Now().UTC())
	if err != nil {
		t.Fatalf("record legacy portrait gallery: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return galleryID
}

func (fixture portraitFixture) requirePerformerGalleries(t *testing.T, ctx context.Context, want int64) {
	t.Helper()
	page, err := fixture.database.ListCatalogGalleries(ctx, fixture.provider.LibraryID, time.Time{}, "", 50,
		fixture.performer.ID)
	if err != nil || page.Total != want || int64(len(page.Items)) != want {
		t.Fatalf("performer galleries = %+v, %v; want %d", page, err, want)
	}
}

// requirePortraitIntact checks everything the performer's portrait is: the
// image, its blob and provider location, the artwork binding, the image shown
// until the artwork is ready, the image picker's candidate and the provider
// ID's thumbnail.
func (fixture portraitFixture) requirePortraitIntact(t *testing.T, ctx context.Context) {
	t.Helper()
	image, err := fixture.database.GetCatalogImage(ctx, fixture.provider.LibraryID, fixture.portrait.ID)
	if err != nil || image.BlobID != fixture.portrait.BlobID || len(image.Relationships) != 1 ||
		image.Relationships[0].ID != fixture.performer.ID {
		t.Fatalf("portrait image = %+v, %v", image, err)
	}
	var available bool
	if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT EXISTS (SELECT 1
		FROM file_locations location JOIN media_blobs blob ON blob.id=location.blob_id
		WHERE location.blob_id=? AND location.library_id=? AND location.available=TRUE)`),
		fixture.portrait.BlobID, fixture.provider.LibraryID).Scan(&available); err != nil || !available {
		t.Fatalf("portrait blob location available = %t, %v", available, err)
	}
	graph, err := fixture.database.GetCatalogEntityGraph(ctx, fixture.performer.ID)
	if err != nil || graph.Entity.ArtworkAssetID != fixture.portraitAsset.ID {
		t.Fatalf("performer artwork = %q, %v; want %q", graph.Entity.ArtworkAssetID, err, fixture.portraitAsset.ID)
	}
	if graph.Entity.ArtworkState != string(GeneratedAssetReady) && graph.Entity.SourceImageID != fixture.portrait.ID {
		t.Fatalf("performer source image = %q, want the portrait %q", graph.Entity.SourceImageID, fixture.portrait.ID)
	}
	fixture.requireCandidates(t, ctx, fixture.portrait.ID)
	details, err := fixture.database.CatalogEntityAliasDetails(ctx, fixture.performer.ID)
	if err != nil {
		t.Fatalf("provider alias details: %v", err)
	}
	for _, detail := range details.Items {
		if detail.Namespace == "stashdb" && detail.ExternalID == "identity-1" && detail.ImageID != fixture.portrait.ID {
			t.Fatalf("provider ID thumbnail = %q, want the portrait %q", detail.ImageID, fixture.portrait.ID)
		}
	}
}

// requireCandidates checks the performer's image picker lists exactly images
// from the stash-box provider, each credited to the provider record it came
// from. Other providers' candidates are not this fixture's portraits.
func (fixture portraitFixture) requireCandidates(t *testing.T, ctx context.Context, images ...string) {
	t.Helper()
	candidates, _, err := fixture.database.ListProviderPortraitCandidatePageForPerformer(ctx,
		fixture.provider.LibraryID, fixture.performer.ID, "", 50)
	if err != nil {
		t.Fatalf("portrait candidates: %v", err)
	}
	got := map[string]bool{}
	for _, candidate := range candidates {
		if candidate.ProviderID != fixture.provider.ID {
			continue
		}
		if candidate.Namespace != "stashdb" || candidate.ExternalID != "identity-1" {
			t.Fatalf("portrait candidate %+v is not credited to its provider record", candidate)
		}
		got[candidate.ImageID] = true
	}
	if len(got) != len(images) {
		t.Fatalf("portrait candidates = %+v, want %v", candidates, images)
	}
	for _, image := range images {
		if !got[image] {
			t.Fatalf("portrait candidates = %+v, want %v", candidates, images)
		}
	}
}

// A stash-box performer's provider portraits are the performer's artwork,
// never a gallery: an import records no gallery and the portrait
// is the performer's image and the picker's candidate. One database, about a
// second.
func TestPerformerPortraitImportBindsArtworkAndRecordsNoGallery(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fixture := newPortraitFixture(t, ctx)
	fixture.requirePerformerGalleries(t, ctx, 0)
	fixture.requirePortraitIntact(t, ctx)
	again, err := fixture.database.ImportProviderGallery(ctx, fixture.portraitImport)
	if err != nil || again.ID != "" || len(again.Items) != 1 || again.Items[0].Image.ID != fixture.portrait.ID {
		t.Fatalf("portrait refresh = %+v, %v", again, err)
	}
	fixture.requirePerformerGalleries(t, ctx, 0)
	fixture.requirePortraitIntact(t, ctx)
}

// The migration's cleanup removes the portrait gallery an earlier version
// recorded for a performer whose current portrait came from it, keeps the
// portrait (image, file, artwork, picker candidate and provider ID thumbnail),
// keeps a photo set and a scene cover gallery, and removes nothing when run
// again. A refresh that finds one left removes it too. One database, about
// two seconds.
func TestPerformerPortraitGalleryCleanupKeepsThePortrait(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fixture := newPortraitFixture(t, ctx)
	legacyID := fixture.recordLegacyPortraitGallery(t, ctx)
	fixture.requirePerformerGalleries(t, ctx, 1)

	// A photo set of the same performer from a gallery feed stays a gallery.
	feed, err := fixture.database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{
		LibraryID: fixture.provider.LibraryID, Key: "feed", Name: "Gallery feed", Version: "1",
		Adapter: MetadataProviderAdapterPerformerGallery, Endpoint: "https://feed.invalid/performer",
		AllowedFields: []string{"performer_image_set"}, ImageHosts: []string{"images.invalid"},
		ContentProfile: MetadataContentProfileAdult})
	if err != nil {
		t.Fatal(err)
	}
	if feed, err = fixture.database.UpdateMetadataProviderPolicy(ctx, feed.ID, UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, AutoGalleryPull: true, ContentProfile: MetadataContentProfileAdult}, "operator"); err != nil {
		t.Fatal(err)
	}
	photoSet := portraitSetImport(feed, fixture.performer, "feed-1", fixture.portraitImport.SourceRoot,
		strings.Repeat("c", 64))
	photoSet.ProviderID = feed.ID
	photoGallery, err := fixture.database.ImportProviderGallery(ctx, photoSet)
	if err != nil || photoGallery.ID == "" {
		t.Fatalf("photo set import = %+v, %v; want a gallery", photoGallery, err)
	}
	// A scene cover gallery is owned by no performer and stays.
	scene := createCoverFixtureScene(t, ctx, fixture.database, fixture.provider.LibraryID)
	sceneCover, err := fixture.database.ImportProviderGallery(ctx, ProviderGalleryImport{ProviderID: fixture.provider.ID,
		EntityKind: "scene", EntityID: scene, EntityExternalID: "scene-1", GalleryExternalID: "scene-1:images",
		Title: "Scene — StashDB", SourceRoot: fixture.portraitImport.SourceRoot, ObservedAt: time.Now().UTC(),
		Files: []ProviderGalleryFile{{ExternalID: "cover-1",
			RelativePath: scene + "/" + providerStorageSegment("scene-1:images") + "/cover.jpg",
			SHA256:       strings.Repeat("d", 64), Size: 10, Rights: "licensed"}}})
	if err != nil || sceneCover.ID == "" {
		t.Fatalf("scene cover import = %+v, %v; want its gallery", sceneCover, err)
	}
	fixture.requirePerformerGalleries(t, ctx, 2)

	for run, want := range []int{1, 0} {
		restartCatalogDataRepair(t, ctx, fixture.database, performerPortraitGalleryRepair)
		removed, err := fixture.database.RunPerformerPortraitGalleryCleanup(ctx)
		if err != nil || removed != want {
			t.Fatalf("cleanup run %d removed %d, %v; want %d", run+1, removed, err, want)
		}
		if complete, err := fixture.database.CatalogDataRepairComplete(ctx, performerPortraitGalleryRepair); err != nil ||
			!complete {
			t.Fatalf("cleanup run %d complete = %t, %v", run+1, complete, err)
		}
	}
	if _, err := fixture.database.GetCatalogGallery(ctx, fixture.provider.LibraryID, legacyID); err == nil {
		t.Fatalf("legacy portrait gallery %s is still there", legacyID)
	}
	for _, table := range []string{"catalog_relationship_evidence", "metadata_provider_relationship_ownership",
		"catalog_manual_relationship_authority", "catalog_artwork_bindings"} {
		var count int
		if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT COUNT(*) FROM `+table+
			` WHERE target_kind='gallery' AND target_id=?`), legacyID).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s rows of the removed gallery = %d, %v", table, count, err)
		}
	}
	fixture.requirePortraitIntact(t, ctx)
	fixture.requirePerformerGalleries(t, ctx, 1)
	for _, kept := range []string{photoGallery.ID, sceneCover.ID} {
		if _, err := fixture.database.GetCatalogGallery(ctx, fixture.provider.LibraryID, kept); err != nil {
			t.Fatalf("gallery %s was removed: %v", kept, err)
		}
	}

	// The migration only records the cleanup as pending; it runs after
	// startup.
	fixture.recordLegacyPortraitGallery(t, ctx)
	fixture.requirePerformerGalleries(t, ctx, 2)
	restartCatalogDataRepair(t, ctx, fixture.database, performerPortraitGalleryRepair)
	if removed, err := fixture.database.RunPerformerPortraitGalleryCleanup(ctx); err != nil || removed != 1 {
		t.Fatalf("background cleanup removed %d, %v; want 1", removed, err)
	}
	fixture.requirePerformerGalleries(t, ctx, 1)
	fixture.requirePortraitIntact(t, ctx)

	// A refresh finds one left and removes it.
	fixture.recordLegacyPortraitGallery(t, ctx)
	fixture.requirePerformerGalleries(t, ctx, 2)
	if _, err := fixture.database.ImportProviderGallery(ctx, fixture.portraitImport); err != nil {
		t.Fatalf("portrait refresh: %v", err)
	}
	fixture.requirePerformerGalleries(t, ctx, 1)
	fixture.requirePortraitIntact(t, ctx)
}

// Without galleries, a portrait set's images are what its images' evidence
// records. An image two performers' sets share (the same bytes) stays both
// performers' after either refreshes, and leaves only the set that dropped it.
// One database, about a second.
func TestPerformerPortraitSetsShareAndDropImagesWithoutGalleries(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fixture := newPortraitFixture(t, ctx)
	other, err := fixture.database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{
		LibraryID: fixture.provider.LibraryID, Kind: CatalogEntityPerformer, Name: "Other performer",
		Aliases: []CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: "identity-2"}}})
	if err != nil {
		t.Fatal(err)
	}
	shared, own := strings.Repeat("a", 64), strings.Repeat("e", 64)
	otherSet := portraitSetImport(fixture.provider, other, "identity-2", fixture.portraitImport.SourceRoot, shared, own)
	imported, err := fixture.database.ImportProviderGallery(ctx, otherSet)
	if err != nil || len(imported.Items) != 2 || imported.Items[0].Image.ID != fixture.portrait.ID {
		t.Fatalf("other performer's set = %+v, %v; want the shared image first", imported, err)
	}
	sharedBy := func(imageID string) map[string]bool {
		t.Helper()
		var performers []string
		rows, err := fixture.database.sql.QueryContext(ctx, fixture.database.bind(`SELECT entity_id
			FROM metadata_provider_relationship_ownership WHERE provider_id=? AND target_kind='image'
			AND target_id=? AND active=? ORDER BY entity_id`), fixture.provider.ID, imageID, true)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			performers = append(performers, id)
		}
		got := map[string]bool{}
		for _, id := range performers {
			got[id] = true
		}
		return got
	}
	if got := sharedBy(fixture.portrait.ID); !got[fixture.performer.ID] || !got[other.ID] || len(got) != 2 {
		t.Fatalf("shared image owned for %v; want both performers", got)
	}
	// The first performer refreshes: the image stays the other's too.
	if _, err := fixture.database.ImportProviderGallery(ctx, fixture.portraitImport); err != nil {
		t.Fatal(err)
	}
	if got := sharedBy(fixture.portrait.ID); !got[fixture.performer.ID] || !got[other.ID] || len(got) != 2 {
		t.Fatalf("after a refresh the shared image is owned for %v; want both performers", got)
	}
	// A link a review ended stays ended when another set refreshes.
	if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`UPDATE
		metadata_provider_relationship_ownership SET active=? WHERE provider_id=? AND target_kind='image'
		AND target_id=? AND entity_id=?`), false, fixture.provider.ID, fixture.portrait.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.ImportProviderGallery(ctx, fixture.portraitImport); err != nil {
		t.Fatal(err)
	}
	if got := sharedBy(fixture.portrait.ID); !got[fixture.performer.ID] || got[other.ID] || len(got) != 1 {
		t.Fatalf("a refresh owned an ended link again: %v", got)
	}
	// The other performer's own refresh owns it again, as before.
	otherSet = portraitSetImport(fixture.provider, other, "identity-2", fixture.portraitImport.SourceRoot, shared, own)
	if _, err := fixture.database.ImportProviderGallery(ctx, otherSet); err != nil {
		t.Fatal(err)
	}
	if got := sharedBy(fixture.portrait.ID); !got[fixture.performer.ID] || !got[other.ID] || len(got) != 2 {
		t.Fatalf("the other performer's refresh did not own its image: %v", got)
	}
	// The other performer's set drops the shared image: it stays only the
	// first performer's, whose portrait it is.
	otherSet = portraitSetImport(fixture.provider, other, "identity-2", fixture.portraitImport.SourceRoot, own)
	if _, err := fixture.database.ImportProviderGallery(ctx, otherSet); err != nil {
		t.Fatal(err)
	}
	if got := sharedBy(fixture.portrait.ID); !got[fixture.performer.ID] || len(got) != 1 {
		t.Fatalf("after the other set dropped it the image is owned for %v; want only the first performer", got)
	}
	fixture.requirePortraitIntact(t, ctx)
	fixture.requirePerformerGalleries(t, ctx, 0)
}

// createCoverFixtureScene creates a scene in the library, with one video.
func createCoverFixtureScene(t *testing.T, ctx context.Context, database *Database, libraryID string) string {
	t.Helper()
	source, err := database.CreateLibrarySource(ctx, CreateLibrarySourceParams{LibraryID: libraryID,
		Name: "Media", Kind: LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("portrait fixture scene"))
	if err := database.CommitObservedFiles(ctx, []ObservedFile{{LibraryID: libraryID, SourceID: source.ID,
		RelativePath: "scene.mp4", SHA256: hex.EncodeToString(digest[:]), Size: 11, ModifiedAt: time.Now().UTC(),
		ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, libraryID)
	if err != nil {
		t.Fatal(err)
	}
	blobID := ""
	for _, location := range locations {
		if location.SourceID == source.ID {
			blobID = location.BlobID
		}
	}
	graph, err := database.CreateCanonicalSceneGraph(ctx, CreateCanonicalSceneGraphParams{LibraryID: libraryID,
		Title: "Portrait fixture scene", Editions: []CreateEditionParams{{Name: "Default",
			Presentations: []CreatePresentationParams{{Kind: "flat", Projection: "rectilinear", StereoLayout: "mono",
				EyeOrder: "not_applicable", FlatViewMode: "viewport", Renditions: []CreateRenditionParams{{
					BlobID: blobID, Label: "Main", Container: "mp4", VideoCodec: "h264", Width: 1920,
					Height: 1080, DurationMS: 60_000}}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	return graph.Scene.ID
}

// restartCatalogDataRepair marks repair id pending from the start again, as a
// fresh upgrade records it.
func restartCatalogDataRepair(t *testing.T, ctx context.Context, database *Database, id string) {
	t.Helper()
	if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE catalog_data_repairs
		SET cursor_value='', completed_at='' WHERE id=?`), id); err != nil {
		t.Fatal(err)
	}
}

// The cleanup keeps every portrait gallery an administrator curated: a manual
// order, a manual cover, a cover a person chose, manual relationship
// authority, or an image that is not the provider's own download, here another
// provider's photo. Only an uncurated one goes. One database, about a second.
func TestPerformerPortraitCleanupKeepsCuratedGalleries(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fixture := newPortraitFixture(t, ctx)
	feed, err := fixture.database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{
		LibraryID: fixture.provider.LibraryID, Key: "feed", Name: "Gallery feed", Version: "1",
		Adapter: MetadataProviderAdapterPerformerGallery, Endpoint: "https://feed.invalid/performer",
		AllowedFields: []string{"performer_image_set"}, ImageHosts: []string{"images.invalid"},
		ContentProfile: MetadataContentProfileAdult})
	if err != nil {
		t.Fatal(err)
	}
	if feed, err = fixture.database.UpdateMetadataProviderPolicy(ctx, feed.ID, UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, AutoGalleryPull: true, ContentProfile: MetadataContentProfileAdult}, "operator"); err != nil {
		t.Fatal(err)
	}
	photoSet := portraitSetImport(feed, fixture.performer, "feed-1", fixture.portraitImport.SourceRoot,
		strings.Repeat("c", 64))
	photo, err := fixture.database.ImportProviderGallery(ctx, photoSet)
	if err != nil || len(photo.Items) != 1 {
		t.Fatalf("photo set import = %+v, %v", photo, err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(query), args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		name   string
		curate func(galleryID string)
	}{
		{"manual order", func(id string) { exec(`UPDATE catalog_galleries SET manual_order=TRUE WHERE id=?`, id) }},
		{"manual cover", func(id string) { exec(`UPDATE catalog_galleries SET manual_cover=TRUE WHERE id=?`, id) }},
		{"a cover a person chose", func(id string) {
			exec(`INSERT INTO catalog_artwork_bindings (library_id,target_kind,target_id,role,asset_id,recipe_version,
				selected_by,created_at,updated_at) VALUES (?,?,?,?,?,?,?,?,?)`, fixture.provider.LibraryID,
				ArtworkTargetGallery, id, "cover", fixture.portraitAsset.ID, manualArtworkRecipeVersion, "admin",
				formatTime(time.Now().UTC()), formatTime(time.Now().UTC()))
		}},
		{"manual relationship authority", func(id string) {
			exec(`INSERT INTO catalog_manual_relationship_authority (target_kind,target_id,entity_id,updated_at)
				VALUES (?,?,?,?)`, "gallery", id, fixture.performer.ID, formatTime(time.Now().UTC()))
		}},
		{"another provider's image", func(id string) {
			exec(`INSERT INTO gallery_items (gallery_id,image_id,position) VALUES (?,?,?)`, id,
				photo.Items[0].Image.ID, 1)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			galleryID := fixture.recordLegacyPortraitGallery(t, ctx)
			test.curate(galleryID)
			restartCatalogDataRepair(t, ctx, fixture.database, performerPortraitGalleryRepair)
			if removed, err := fixture.database.RunPerformerPortraitGalleryCleanup(ctx); err != nil || removed != 0 {
				t.Fatalf("cleanup removed %d, %v; want the curated gallery kept", removed, err)
			}
			if _, err := fixture.database.GetCatalogGallery(ctx, fixture.provider.LibraryID, galleryID); err != nil {
				t.Fatalf("curated gallery was removed: %v", err)
			}
			exec(`DELETE FROM catalog_artwork_bindings WHERE target_kind='gallery' AND target_id=?`, galleryID)
			exec(`DELETE FROM catalog_manual_relationship_authority WHERE target_kind='gallery' AND target_id=?`, galleryID)
			exec(`DELETE FROM catalog_galleries WHERE id=?`, galleryID)
		})
	}
	// An uncurated one still goes.
	fixture.recordLegacyPortraitGallery(t, ctx)
	restartCatalogDataRepair(t, ctx, fixture.database, performerPortraitGalleryRepair)
	if removed, err := fixture.database.RunPerformerPortraitGalleryCleanup(ctx); err != nil || removed != 1 {
		t.Fatalf("cleanup removed %d, %v; want the uncurated gallery", removed, err)
	}
	fixture.requirePortraitIntact(t, ctx)
}

// A batch locks its galleries and checks each again before removing it: one an
// administrator reordered after the batch chose it, before the batch's
// transaction, is kept, and the repair still completes. The seam runs at that
// point; nothing waits on time. One database, about a second.
func TestPerformerPortraitCleanupChecksAGalleryAgainUnderItsLock(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fixture := newPortraitFixture(t, ctx)
	galleryID := fixture.recordLegacyPortraitGallery(t, ctx)
	performerPortraitCleanupBeforeBatch = func() {
		if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`UPDATE catalog_galleries
			SET manual_order=TRUE WHERE id=?`), galleryID); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { performerPortraitCleanupBeforeBatch = nil })
	restartCatalogDataRepair(t, ctx, fixture.database, performerPortraitGalleryRepair)
	if removed, err := fixture.database.RunPerformerPortraitGalleryCleanup(ctx); err != nil || removed != 0 {
		t.Fatalf("cleanup removed %d, %v; want the gallery curated meanwhile kept", removed, err)
	}
	if _, err := fixture.database.GetCatalogGallery(ctx, fixture.provider.LibraryID, galleryID); err != nil {
		t.Fatalf("gallery curated meanwhile was removed: %v", err)
	}
	if complete, err := fixture.database.CatalogDataRepairComplete(ctx, performerPortraitGalleryRepair); err != nil ||
		!complete {
		t.Fatalf("repair complete = %t, %v", complete, err)
	}
}

// A legacy portrait gallery's positions are the
// only record of the provider's order for portraits an earlier version
// imported. The cleanup records them on the portrait candidates before it
// removes the gallery, so the ranking that follows picks the gallery's first
// portrait, not the one with the lowest image ID. One database, about a
// second.
func TestPerformerPortraitCleanupRecordsTheGallerysOrderFirst(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fixture := newPortraitFixture(t, ctx)
	set := portraitSetImport(fixture.provider, fixture.performer, "identity-1", fixture.portraitImport.SourceRoot,
		strings.Repeat("a", 64), strings.Repeat("f", 64))
	imported, err := fixture.database.ImportProviderGallery(ctx, set)
	if err != nil || len(imported.Items) != 2 {
		t.Fatalf("two-portrait import = %+v, %v", imported, err)
	}
	first, second := imported.Items[0].Image, imported.Items[1].Image
	target := ArtworkRecipe{LibraryID: fixture.provider.LibraryID, TargetKind: ArtworkTargetPerformer,
		TargetID: fixture.performer.ID, Role: string(ArtworkRolePortrait), Version: "provider-portrait-v1"}
	assets := map[string]string{}
	for _, image := range []CatalogImage{first, second} {
		asset, _, _, err := fixture.database.RequestThumbnail(ctx, target.LibraryID, image.BlobID,
			"portrait-order-"+image.ID, ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: target.Version})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.database.ClaimGeneratedAsset(ctx, asset.ID, asset.JobID); err != nil {
			t.Fatal(err)
		}
		if err := fixture.database.StartGeneratedAssetAttempt(ctx, asset.ID, asset.JobID, "software",
			"software:default:thumbnail:unprobed"); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.database.CompleteGeneratedAsset(ctx, asset.ID, asset.JobID, asset.ID+".jpg",
			strings.Repeat("a", 64), 10); err != nil {
			t.Fatal(err)
		}
		recipe := target
		recipe.PriorityKey = fixture.provider.Key + "/" + image.ID
		if _, err := fixture.database.BindAutomaticArtwork(ctx, recipe, asset.ID, "system:metadata-provider"); err != nil {
			t.Fatal(err)
		}
		assets[image.ID] = asset.ID
	}
	// As an earlier version left them: no known order on the candidates, and
	// a portrait gallery that lists the second portrait first.
	if _, err := fixture.database.sql.ExecContext(ctx, `UPDATE catalog_artwork_candidates SET source_position=NULL`); err != nil {
		t.Fatal(err)
	}
	tx, err := fixture.database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	params := set
	params.PerformerEntityID, params.PerformerExternalID = params.EntityID, params.EntityExternalID
	if _, err := fixture.database.upsertProviderGalleryTx(ctx, tx, fixture.provider,
		[]resolvedProviderEntity{{Entity: fixture.performer}}, params,
		[]GalleryItemInput{{ImageID: second.ID, Position: 0}, {ImageID: first.ID, Position: 1}},
		time.Now().UTC()); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	restartCatalogDataRepair(t, ctx, fixture.database, performerPortraitGalleryRepair)
	if removed, err := fixture.database.RunPerformerPortraitGalleryCleanup(ctx); err != nil || removed != 1 {
		t.Fatalf("cleanup removed %d, %v; want the legacy gallery", removed, err)
	}
	for image, want := range map[string]int64{second.ID: 0, first.ID: 1} {
		var position *int64
		if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT source_position
			FROM catalog_artwork_candidates WHERE target_id=? AND priority_key=?`), fixture.performer.ID,
			fixture.provider.Key+"/"+image).Scan(&position); err != nil || position == nil || *position != want {
			t.Fatalf("portrait %s position = %v, %v; want %d from the removed gallery", image, position, err, want)
		}
	}
	restartCatalogDataRepair(t, ctx, fixture.database, mainImageRankingRepair)
	if _, err := fixture.database.RunMainImageRanking(ctx); err != nil {
		t.Fatal(err)
	}
	artwork, err := fixture.database.GetArtwork(ctx, target.LibraryID, target.TargetKind, target.TargetID, target.Role)
	if err != nil || artwork.AssetID != assets[second.ID] {
		t.Fatalf("portrait = %s, %v; want the gallery's first, %s", artwork.AssetID, err, assets[second.ID])
	}
}

// A metadata refresh that
// records the provider's current order (9) while the cleanup is about to
// record a legacy gallery's position (0) for the same portrait keeps its
// order. The refresh holds the performer's artwork lock with its write
// uncommitted; the test parks until the cleanup waits on it
// (pg_blocking_pids), then commits the refresh. It catches the cleanup
// overwriting a freshly committed order with the gallery's. One database,
// about a second.
func TestPerformerPortraitCleanupKeepsAnOrderARefreshRecordsMeanwhile(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fixture := newPortraitFixture(t, ctx)
	fixture.recordLegacyPortraitGallery(t, ctx)
	priority := fixture.provider.Key + "/" + fixture.portrait.ID
	if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`UPDATE catalog_artwork_candidates
		SET source_position=NULL WHERE target_id=? AND priority_key=?`), fixture.performer.ID, priority); err != nil {
		t.Fatal(err)
	}
	restartCatalogDataRepair(t, ctx, fixture.database, performerPortraitGalleryRepair)
	refresh, err := fixture.database.sql.BeginTx(ctx, fixture.database.artworkTransactionOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = refresh.Rollback() }()
	var pid int
	if err := refresh.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	target := ArtworkRecipe{LibraryID: fixture.provider.LibraryID, TargetKind: ArtworkTargetPerformer,
		TargetID: fixture.performer.ID, Role: string(ArtworkRolePortrait)}
	if err := fixture.database.lockArtworkTargetTx(ctx, refresh, target); err != nil {
		t.Fatal(err)
	}
	if _, err := refresh.ExecContext(ctx, fixture.database.bind(`UPDATE catalog_artwork_candidates
		SET source_position=9 WHERE target_id=? AND priority_key=?`), fixture.performer.ID, priority); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := fixture.database.RunPerformerPortraitGalleryCleanup(ctx)
		done <- err
	}()
	if !waitUntilBlockedBy(t, ctx, fixture.database, pid) {
		t.Fatal("the cleanup did not wait for the refresh holding the performer")
	}
	if err := refresh.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var position *int64
	if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT source_position
		FROM catalog_artwork_candidates WHERE target_id=? AND priority_key=?`), fixture.performer.ID,
		priority).Scan(&position); err != nil || position == nil || *position != 9 {
		t.Fatalf("portrait position = %v, %v; want the refresh's 9", position, err)
	}
	fixture.requirePerformerGalleries(t, ctx, 0)
}

// The main image ranking waits for the portrait gallery
// cleanup, so the cleanup's backlog is visible: pending with the galleries it
// would still remove, and done once it finished, which is when the ranking
// runs. It catches a cleanup that never finishes holding the ranking back
// unseen. One database, about a second.
func TestPortraitGalleryCleanupBacklogShowsWhatTheRankingWaitsFor(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fixture := newPortraitFixture(t, ctx)
	fixture.recordLegacyPortraitGallery(t, ctx)
	restartCatalogDataRepair(t, ctx, fixture.database, performerPortraitGalleryRepair)
	restartCatalogDataRepair(t, ctx, fixture.database, mainImageRankingRepair)
	if waiting, remaining, err := fixture.database.PortraitGalleryCleanupBacklog(ctx); err != nil || !waiting ||
		remaining != 1 {
		t.Fatalf("backlog = %t %d, %v; want pending with one gallery", waiting, remaining, err)
	}
	if _, err := fixture.database.RunMainImageRanking(ctx); err != nil {
		t.Fatal(err)
	}
	if complete, err := fixture.database.CatalogDataRepairComplete(ctx, mainImageRankingRepair); err != nil || complete {
		t.Fatalf("ranking complete = %t, %v; want it waiting for the cleanup", complete, err)
	}
	if _, err := fixture.database.RunPerformerPortraitGalleryCleanup(ctx); err != nil {
		t.Fatal(err)
	}
	if waiting, remaining, err := fixture.database.PortraitGalleryCleanupBacklog(ctx); err != nil || waiting ||
		remaining != 0 {
		t.Fatalf("backlog after the cleanup = %t %d, %v; want done", waiting, remaining, err)
	}
}
