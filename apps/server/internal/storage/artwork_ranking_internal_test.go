package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"
)

// rankingFixture is a library with the providers a performer's portrait can
// come from, and helpers that make ready provider artwork candidates.
type rankingFixture struct {
	database *Database
	library  Library
	source   LibrarySource
	images   int
	// lastImage is the image the last candidate was made from.
	lastImage string
}

func newRankingFixture(t *testing.T, ctx context.Context) *rankingFixture {
	t.Helper()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Main images"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Images", Kind: LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	fixture := &rankingFixture{database: database, library: library, source: source}
	for _, provider := range []CreateMetadataProviderParams{
		{Key: "babepedia", Name: "Babepedia", Adapter: MetadataProviderAdapterPlugin, PluginID: MetadataBabepediaPluginID,
			Endpoint: "https://www.babepedia.com"},
		{Key: "boobpedia", Name: "Boobpedia", Adapter: MetadataProviderAdapterPlugin, PluginID: MetadataBoobpediaPluginID,
			Endpoint: "https://www.boobpedia.com"},
		{Key: "stashdb", Name: "StashDB", Adapter: MetadataProviderAdapterStashBox, Endpoint: "https://stashdb.org/graphql"},
		{Key: "theporndb", Name: "ThePornDB", Adapter: MetadataProviderAdapterStashBox,
			Endpoint: "https://theporndb.net/graphql"},
		{Key: "fansdb", Name: "FansDB", Adapter: MetadataProviderAdapterStashBox, Endpoint: "https://fansdb.cc/graphql"},
	} {
		provider.LibraryID, provider.Version, provider.ContentProfile = library.ID, "1", MetadataContentProfileAdult
		provider.AllowedFields, provider.ImageHosts = []string{"external_alias"}, []string{"images.invalid"}
		if _, err := database.CreateMetadataProvider(ctx, provider); err != nil {
			t.Fatalf("create provider %s: %v", provider.Key, err)
		}
	}
	return fixture
}

// candidate makes a ready provider artwork asset from a new image of
// width x height (with tone, a transparent PNG's, or "" for an opaque one)
// and binds it for target as provider's image at position (nil: unknown).
func (fixture *rankingFixture) candidate(t *testing.T, ctx context.Context, target ArtworkRecipe, provider string,
	position *int64, width, height int64, tone string) string {
	t.Helper()
	fixture.images++
	digest := sha256.Sum256([]byte(fmt.Sprintf("ranking image %d", fixture.images)))
	relativePath := fmt.Sprintf("image-%d.png", fixture.images)
	if err := fixture.database.CommitObservedFiles(ctx, []ObservedFile{{LibraryID: fixture.library.ID,
		SourceID: fixture.source.ID, RelativePath: relativePath, SHA256: hex.EncodeToString(digest[:]), Size: 10,
		ModifiedAt: time.Now().UTC(), ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
	var blobID string
	if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT blob_id FROM file_locations
		WHERE source_id=? AND relative_path=?`), fixture.source.ID, relativePath).Scan(&blobID); err != nil {
		t.Fatal(err)
	}
	tx, err := fixture.database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	image, err := fixture.database.createCatalogImageTx(ctx, tx, CreateCatalogImageParams{LibraryID: fixture.library.ID,
		BlobID: blobID, IdentityNamespace: provider + ":image", IdentityKey: relativePath, Title: relativePath})
	if err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, fixture.database.bind(`UPDATE catalog_images SET width=?,height=? WHERE id=?`),
		width, height, image.ID); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	asset, _, _, err := fixture.database.RequestThumbnail(ctx, fixture.library.ID, blobID, "ranking-"+image.ID,
		ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: target.Version})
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
	if _, err := fixture.database.CompleteGeneratedAssetWithImageTone(ctx, asset.ID, asset.JobID, asset.ID+".png",
		strings.Repeat("a", 64), 10, tone); err != nil {
		t.Fatal(err)
	}
	fixture.lastImage = image.ID
	recipe := target
	recipe.PriorityKey, recipe.SourcePosition = provider+"/"+image.ID, position
	if _, err := fixture.database.BindAutomaticArtwork(ctx, recipe, asset.ID, "system:metadata-provider"); err != nil {
		t.Fatal(err)
	}
	return asset.ID
}

func (fixture *rankingFixture) performer(t *testing.T, ctx context.Context, name string) ArtworkRecipe {
	t.Helper()
	entity, err := fixture.database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{LibraryID: fixture.library.ID,
		Kind: CatalogEntityPerformer, Name: name})
	if err != nil {
		t.Fatal(err)
	}
	return ArtworkRecipe{LibraryID: fixture.library.ID, TargetKind: ArtworkTargetPerformer, TargetID: entity.ID,
		Role: string(ArtworkRolePortrait), Version: "provider-portrait-v1"}
}

func (fixture *rankingFixture) bound(t *testing.T, ctx context.Context, target ArtworkRecipe) string {
	t.Helper()
	artwork, err := fixture.database.GetArtwork(ctx, target.LibraryID, target.TargetKind, target.TargetID, target.Role)
	if err != nil {
		t.Fatal(err)
	}
	return artwork.AssetID
}

func at(position int64) *int64 { return &position }

// A performer with Babepedia, StashDB and ThePornDB portraits shows StashDB's
// primary portrait, its first, whatever the provider keys and image IDs sort
// as. Before, Babepedia won by its key and StashDB's pick was its
// lowest image ID. One database, about a second.
func TestMainImageRankingPrefersStashDBsPrimaryPortrait(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fixture := newRankingFixture(t, ctx)
	cleo := fixture.performer(t, ctx, "Cleo")
	fixture.candidate(t, ctx, cleo, "babepedia", at(0), 2000, 3000, "")
	fixture.candidate(t, ctx, cleo, "theporndb", at(0), 2000, 3000, "")
	fixture.candidate(t, ctx, cleo, "stashdb", at(1), 2000, 3000, "")
	primary := fixture.candidate(t, ctx, cleo, "stashdb", at(0), 400, 600, "")
	fixture.candidate(t, ctx, cleo, "stashdb", nil, 4000, 6000, "")
	if got := fixture.bound(t, ctx, cleo); got != primary {
		t.Fatalf("Cleo's portrait = %s, want StashDB's primary %s", got, primary)
	}

	// The provider order: ThePornDB, other stash-box endpoints, Babepedia,
	// Boobpedia, then providers not listed.
	for _, test := range []struct{ name, best, other string }{
		{"ThePornDB over FansDB", "theporndb", "fansdb"},
		{"other stash-box over Babepedia", "fansdb", "babepedia"},
		{"Babepedia over Boobpedia", "babepedia", "boobpedia"},
		{"Boobpedia over an unlisted provider", "boobpedia", "unlisted"},
	} {
		target := fixture.performer(t, ctx, test.name)
		fixture.candidate(t, ctx, target, test.other, at(0), 4000, 6000, "")
		want := fixture.candidate(t, ctx, target, test.best, at(0), 400, 600, "")
		if got := fixture.bound(t, ctx, target); got != want {
			t.Fatalf("%s: portrait = %s, want %s's %s", test.name, got, test.best, want)
		}
	}
}

// Within one provider its own order decides, an unknown place comes after
// every known one, and among equals the larger image wins. One database,
// about a second.
func TestMainImageRankingFollowsTheProvidersOwnOrder(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fixture := newRankingFixture(t, ctx)
	ordered := fixture.performer(t, ctx, "Ordered")
	fixture.candidate(t, ctx, ordered, "stashdb", at(2), 4000, 6000, "")
	second := fixture.candidate(t, ctx, ordered, "stashdb", at(1), 400, 600, "")
	fixture.candidate(t, ctx, ordered, "stashdb", nil, 8000, 9000, "")
	if got := fixture.bound(t, ctx, ordered); got != second {
		t.Fatalf("portrait = %s, want the provider's earliest known image %s", got, second)
	}
	unplaced := fixture.performer(t, ctx, "Unplaced")
	fixture.candidate(t, ctx, unplaced, "stashdb", nil, 400, 600, "")
	larger := fixture.candidate(t, ctx, unplaced, "stashdb", nil, 1200, 1800, "")
	if got := fixture.bound(t, ctx, unplaced); got != larger {
		t.Fatalf("portrait = %s, want the larger image %s", got, larger)
	}
}

// At equal provider rank a transparent studio logo wins over an opaque one,
// even one the provider lists first; a better-ranked provider's opaque logo
// still wins. One database, about a second.
func TestMainImageRankingPrefersATransparentLogoAtEqualRank(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fixture := newRankingFixture(t, ctx)
	logo := func(name string) ArtworkRecipe {
		entity, err := fixture.database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{LibraryID: fixture.library.ID,
			Kind: CatalogEntityStudio, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return ArtworkRecipe{LibraryID: fixture.library.ID, TargetKind: ArtworkTargetStudio, TargetID: entity.ID,
			Role: string(ArtworkRoleLogo), Version: ProviderStudioLogoRecipeVersion}
	}
	studio := logo("Same provider")
	fixture.candidate(t, ctx, studio, "stashdb", at(0), 800, 200, "")
	transparent := fixture.candidate(t, ctx, studio, "stashdb", at(1), 400, 100, ImageToneLight)
	if got := fixture.bound(t, ctx, studio); got != transparent {
		t.Fatalf("logo = %s, want the transparent one %s", got, transparent)
	}
	ranked := logo("Better provider")
	fixture.candidate(t, ctx, ranked, "babepedia", at(0), 400, 100, ImageToneDark)
	opaque := fixture.candidate(t, ctx, ranked, "stashdb", at(0), 800, 200, "")
	if got := fixture.bound(t, ctx, ranked); got != opaque {
		t.Fatalf("logo = %s, want StashDB's %s over a lower-ranked transparent one", got, opaque)
	}
}

// A manual pick is never replaced: not by a better automatic candidate, nor by
// the re-ranking migration. One database, about a second.
func TestMainImageRankingNeverReplacesAManualPick(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fixture := newRankingFixture(t, ctx)
	target := fixture.performer(t, ctx, "Chosen")
	chosen := fixture.candidate(t, ctx, target, "babepedia", at(0), 400, 600, "")
	if _, err := fixture.database.SelectArtwork(ctx, fixture.library.ID, target.TargetKind, target.TargetID,
		target.Role, chosen, "admin"); err != nil {
		t.Fatal(err)
	}
	best := fixture.candidate(t, ctx, target, "stashdb", at(0), 4000, 6000, "")
	if got := fixture.bound(t, ctx, target); got != chosen {
		t.Fatalf("an automatic candidate replaced the manual pick: %s", got)
	}
	runMainImageRanking(t, ctx, fixture.database)
	if got := fixture.bound(t, ctx, target); got != chosen {
		t.Fatalf("the re-ranking replaced the manual pick: %s", got)
	}
	if err := fixture.database.ResetArtwork(ctx, fixture.library.ID, target.TargetKind, target.TargetID,
		target.Role); err != nil {
		t.Fatal(err)
	}
	if got := fixture.bound(t, ctx, target); got != best {
		t.Fatalf("after a reset the portrait = %s, want StashDB's %s", got, best)
	}
}

// The migration re-ranks automatic picks an earlier version made by key,
// records the provider's order a provider gallery still knows, announces once
// per batch, and changes nothing when run again. One database, about two
// seconds.
func TestMainImageRankingMigrationReRanksAutomaticPicksOnce(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fixture := newRankingFixture(t, ctx)
	cleo := fixture.performer(t, ctx, "Cleo")
	babepedia := fixture.candidate(t, ctx, cleo, "babepedia", nil, 400, 600, "")
	stashdb := fixture.candidate(t, ctx, cleo, "stashdb", nil, 400, 600, "")
	other := fixture.performer(t, ctx, "Already right")
	right := fixture.candidate(t, ctx, other, "stashdb", nil, 400, 600, "")
	// As an earlier version left them: Babepedia bound by its key.
	if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`UPDATE catalog_artwork_bindings
		SET asset_id=? WHERE target_id=?`), babepedia, cleo.TargetID); err != nil {
		t.Fatal(err)
	}
	sequence := func() int64 {
		var value int64
		if err := fixture.database.sql.QueryRowContext(ctx, `SELECT value FROM catalog_event_sequence WHERE id=1`).
			Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	for run, want := range []int{1, 0} {
		before := sequence()
		changed := runMainImageRanking(t, ctx, fixture.database)
		if changed != want {
			t.Fatalf("run %d re-ranked %d; want %d", run+1, changed, want)
		}
		if announced := sequence() - before; announced != int64(want) {
			t.Fatalf("run %d announced %d catalog changes, want %d (one per batch that changed)", run+1, announced, want)
		}
	}
	if got := fixture.bound(t, ctx, cleo); got != stashdb {
		t.Fatalf("Cleo's portrait after the migration = %s, want StashDB's %s", got, stashdb)
	}
	if got := fixture.bound(t, ctx, other); got != right {
		t.Fatalf("a right pick moved: %s", got)
	}
}

// The migration records the provider's order a provider gallery still holds
// for the target: a gallery that lists the second image first makes it the
// pick. One database, about a second.
func TestMainImageRankingMigrationTakesTheOrderAGalleryHolds(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fixture := newRankingFixture(t, ctx)
	target := fixture.performer(t, ctx, "Gallery order")
	fixture.candidate(t, ctx, target, "stashdb", nil, 400, 600, "")
	firstImage := fixture.lastImage
	listedFirst := fixture.candidate(t, ctx, target, "stashdb", nil, 400, 600, "")
	secondImage := fixture.lastImage
	providers, err := fixture.database.ListMetadataProviders(ctx, fixture.library.ID)
	if err != nil {
		t.Fatal(err)
	}
	var stashdb MetadataProvider
	for _, provider := range providers {
		if provider.Key == "stashdb" {
			stashdb = provider
		}
	}
	performer, err := fixture.database.GetCatalogEntityGraph(ctx, target.TargetID)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := fixture.database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.upsertProviderGalleryTx(ctx, tx, stashdb,
		[]resolvedProviderEntity{{Entity: performer.Entity}}, ProviderGalleryImport{PerformerExternalID: "p1",
			GalleryExternalID: "p1:images", Title: "Gallery order — StashDB"},
		[]GalleryItemInput{{ImageID: secondImage, Position: 0}, {ImageID: firstImage, Position: 1}},
		time.Now().UTC()); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	runMainImageRanking(t, ctx, fixture.database)
	var position *int64
	if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT source_position
		FROM catalog_artwork_candidates WHERE priority_key=?`), "stashdb/"+secondImage).Scan(&position); err != nil ||
		position == nil || *position != 0 {
		t.Fatalf("recorded position = %v, %v; want 0", position, err)
	}
	if got := fixture.bound(t, ctx, target); got != listedFirst {
		t.Fatalf("portrait = %s, want the gallery's first image %s", got, listedFirst)
	}
}

// runMainImageRanking runs the main image ranking repair from the start, as a
// fresh upgrade records it, after the portrait gallery cleanup it waits for,
// and reports how many bindings it changed.
func runMainImageRanking(t *testing.T, ctx context.Context, database *Database) int {
	t.Helper()
	if _, err := database.RunPerformerPortraitGalleryCleanup(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE catalog_data_repairs
		SET cursor_value='', completed_at='' WHERE id=?`), mainImageRankingRepair); err != nil {
		t.Fatal(err)
	}
	changed, err := database.RunMainImageRanking(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if complete, err := database.CatalogDataRepairComplete(ctx, mainImageRankingRepair); err != nil || !complete {
		t.Fatalf("main image ranking complete = %t, %v", complete, err)
	}
	return changed
}

// The ranking waits for the portrait gallery cleanup, which records the order
// those galleries hold before removing them: while the cleanup is pending it
// changes nothing. In memory against one database, under a second.
func TestMainImageRankingWaitsForThePortraitGalleryCleanup(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fixture := newRankingFixture(t, ctx)
	cleo := fixture.performer(t, ctx, "Cleo")
	babepedia := fixture.candidate(t, ctx, cleo, "babepedia", nil, 400, 600, "")
	stashdb := fixture.candidate(t, ctx, cleo, "stashdb", nil, 400, 600, "")
	if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`UPDATE catalog_artwork_bindings
		SET asset_id=? WHERE target_id=?`), babepedia, cleo.TargetID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{performerPortraitGalleryRepair, mainImageRankingRepair} {
		if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`UPDATE catalog_data_repairs
			SET cursor_value='', completed_at='' WHERE id=?`), id); err != nil {
			t.Fatal(err)
		}
	}
	if changed, err := fixture.database.RunMainImageRanking(ctx); err != nil || changed != 0 {
		t.Fatalf("ranking before the cleanup changed %d, %v; want nothing", changed, err)
	}
	if got := fixture.bound(t, ctx, cleo); got != babepedia {
		t.Fatalf("the ranking ran before the cleanup: %s", got)
	}
	if changed := runMainImageRanking(t, ctx, fixture.database); changed != 1 {
		t.Fatalf("ranking after the cleanup changed %d; want 1", changed)
	}
	if got := fixture.bound(t, ctx, cleo); got != stashdb {
		t.Fatalf("portrait = %s, want StashDB's %s", got, stashdb)
	}
}

// A batch holds each target's lock while it reads and ranks it, so a person's
// selection made then waits for the batch and is applied after it, rather
// than being overwritten by the batch's automatic pick. The seam runs inside
// the batch with the target locked; the test sees the selection blocked on
// that transaction (pg_blocking_pids), then sees it land once the batch
// commits. One database, about a second.
func TestMainImageRankingLocksEachTargetItRanks(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fixture := newRankingFixture(t, ctx)
	target := fixture.performer(t, ctx, "Locked")
	chosen := fixture.candidate(t, ctx, target, "babepedia", at(0), 400, 600, "")
	fixture.candidate(t, ctx, target, "stashdb", at(0), 4000, 6000, "")
	selected := make(chan error, 1)
	blocked := false
	mainImageRankingLockedTarget = func(tx *sql.Tx, locked ArtworkRecipe) {
		if locked.TargetID != target.TargetID {
			return
		}
		var pid int
		if err := tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			t.Error(err)
			return
		}
		go func() {
			_, err := fixture.database.SelectArtwork(ctx, fixture.library.ID, target.TargetKind, target.TargetID,
				target.Role, chosen, "admin")
			selected <- err
		}()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case err := <-selected:
				selected <- err
				return
			case <-ticker.C:
				var waiting bool
				if err := fixture.database.sql.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity
					WHERE datname=current_database() AND wait_event_type='Lock' AND $1=ANY(pg_blocking_pids(pid)))`,
					pid).Scan(&waiting); err != nil {
					t.Error(err)
					return
				}
				if waiting {
					blocked = true
					return
				}
			case <-ctx.Done():
				t.Error("the selection neither completed nor waited for the batch")
				return
			}
		}
	}
	t.Cleanup(func() { mainImageRankingLockedTarget = nil })
	runMainImageRanking(t, ctx, fixture.database)
	if !blocked {
		t.Fatal("a person's selection did not wait for the batch holding its target")
	}
	if err := <-selected; err != nil {
		t.Fatal(err)
	}
	if got := fixture.bound(t, ctx, target); got != chosen {
		t.Fatalf("portrait = %s, want the person's choice %s applied after the batch", got, chosen)
	}
}
