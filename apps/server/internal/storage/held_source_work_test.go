package storage_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// hasColumn reports a column of a table.
func hasColumn(t *testing.T, raw *sql.DB, table, column string) bool {
	t.Helper()
	query := `SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = current_schema()
		AND table_name = $1 AND column_name = $2`
	var count int
	if err := raw.QueryRowContext(context.Background(), query, table, column).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count == 1
}

// 20261113110400 (now 20261113150500) was published once with round
// 19's contents (locator_resolved, source_unresolved and a partial index, no
// disabled_reason). A database that ran that one upgrades through
// 20261113150600 (was 20261113110500) to the schema a fresh one has, and can list, get and update
// its sources; a fresh database has that schema too.
func TestADatabaseThatRanRoundNineteensMigrationUpgrades(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	raw, _ := rawSQL(t, fixture)
	schemaIsCurrent := func(when string) {
		t.Helper()
		if !hasColumn(t, raw, "library_sources", "disabled_reason") ||
			hasColumn(t, raw, "library_sources", "locator_resolved") ||
			hasColumn(t, raw, "media_inspections", "source_unresolved") {
			t.Fatalf("%s: the source columns are not the current schema's", when)
		}
	}
	schemaIsCurrent("a fresh database")
	if err := fixture.database.Close(); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`ALTER TABLE library_sources DROP COLUMN disabled_reason`,
		`ALTER TABLE library_sources ADD COLUMN locator_resolved BOOLEAN NOT NULL DEFAULT TRUE`,
		`ALTER TABLE media_inspections ADD COLUMN source_unresolved BOOLEAN NOT NULL DEFAULT FALSE`,
		`CREATE INDEX media_inspections_runnable ON media_inspections (created_at, blob_id)
			WHERE status = 'pending' AND source_unresolved = FALSE`,
		`UPDATE schema_migrations SET name = 'Resolved library source locators' WHERE version = 20261113150500`,
		`ALTER TABLE generated_assets DROP COLUMN reopen_count`,
		`DELETE FROM schema_migrations WHERE version >= 20261113150600`,
	} {
		if _, err := raw.ExecContext(ctx, statement); err != nil {
			t.Fatalf("make round 19's schema: %s: %v", statement, err)
		}
	}
	database, err := storage.Open(ctx, fixture.config)
	if err != nil {
		t.Fatalf("open a database that ran round 19's migration: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	schemaIsCurrent("upgraded")
	sources, err := database.ListLibrarySources(ctx)
	if err != nil || len(sources) == 0 {
		t.Fatalf("list sources = %d, %v", len(sources), err)
	}
	source, err := database.GetLibrarySource(ctx, fixture.source.ID)
	if err != nil {
		t.Fatalf("get source: %v", err)
	}
	updated, err := database.UpdateLibrarySource(ctx, source.ID, storage.CreateLibrarySourceParams{
		Name: "Renamed", Kind: source.Kind, Locator: source.Locator, Enabled: false})
	if err != nil || updated.Name != "Renamed" || updated.Enabled {
		t.Fatalf("update source = %+v, %v", updated, err)
	}
	if _, err := database.ClaimPendingInspection(ctx); err != nil && !errors.Is(err, storage.ErrInspectionNotFound) {
		t.Fatalf("claim an inspection after the upgrade: %v", err)
	}
}

// A generated asset claimed while its only source
// is disabled is not run and spends no attempt: the claim says the source is
// disabled, the job records source_disabled, and enabling the source queues
// the asset again.
func TestAClaimOnADisabledSourceIsAWait(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	raw, bind := rawSQL(t, fixture)
	legacy := newLegacySource(t, fixture, "8")
	asset, job, _, err := fixture.database.RequestSeekAsset(ctx, fixture.library.ID, legacy.blob, "waits",
		storage.SeekAssetParameters{Kind: storage.SeekAssetVideo, RenditionID: legacy.rendition})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.DisableUnresolvedSources(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); !errors.Is(err,
		storage.ErrGeneratedAssetSourceDisabled) {
		t.Fatalf("claim on a disabled source = %v; want ErrGeneratedAssetSourceDisabled", err)
	}
	// The claim records the wait itself:
	// failed as source_disabled, no attempt spent.
	var status, code string
	var attempts int
	if err := raw.QueryRowContext(ctx, bind(`SELECT status, COALESCE(error_code, ''), attempt_count
		FROM generated_assets WHERE id = ?`), asset.ID).Scan(&status, &code, &attempts); err != nil ||
		status != "failed" || code != "source_disabled" || attempts != 0 {
		t.Fatalf("asset after the refused claim = %s (%s) with %d attempts, %v; want a recorded wait", status,
			code, attempts, err)
	}
	// The job layer records the same code later; that changes nothing.
	recordSourceDisabled(t, fixture, asset.ID, job.ID)
	if storage.GeneratedAssetFailureMessage("source_disabled") == storage.GeneratedAssetFailureMessage("") {
		t.Fatal("source_disabled has no message of its own")
	}
	if _, err := fixture.database.UpdateLibrarySource(ctx, legacy.source.ID, storage.CreateLibrarySourceParams{
		Name: legacy.source.Name, Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(),
		Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if queued, attempts := assetQueued(t, fixture, asset.ID); !queued || attempts != 0 {
		t.Fatalf("asset that waited queued %v with %d attempts; want it queued again", queued, attempts)
	}
}

// Enabling a source Velvet disabled for its
// locator queues a repair for every kind of generated asset that failed for
// it, at once: fingerprints, clips, heatmaps, thumbnails and transcodes.
func TestEnablingASourceQueuesEveryKindOfHeldAsset(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	raw, bind := rawSQL(t, fixture)
	legacy := newLegacySource(t, fixture, "9")
	assets := map[string]string{}
	plant := func(kind string, asset storage.GeneratedAsset, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("request %s: %v", kind, err)
		}
		if _, err := raw.ExecContext(ctx, bind(`UPDATE generated_assets SET status = 'failed', attempt_count = 3,
			error_code = 'software_generation_failed' WHERE id = ?`), asset.ID); err != nil {
			t.Fatal(err)
		}
		assets[kind] = asset.ID
	}
	fingerprint, _, _, err := fixture.database.RequestSeekAsset(ctx, fixture.library.ID, legacy.blob, "fingerprint",
		storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint, RenditionID: legacy.rendition,
			IntervalMS: 10_000})
	plant("fingerprint", fingerprint, err)
	heatmap, _, _, err := fixture.database.RequestSeekAsset(ctx, fixture.library.ID, legacy.blob, "heatmap",
		storage.SeekAssetParameters{Kind: storage.SeekAssetHeatmap, RenditionID: legacy.rendition})
	plant("heatmap", heatmap, err)
	thumbnail, _, _, err := fixture.database.RequestThumbnail(ctx, fixture.library.ID, legacy.blob, "thumbnail",
		storage.ThumbnailParameters{Width: 640, Height: 360, RecipeVersion: "reopen-v1"})
	plant("thumbnail", thumbnail, err)
	clip, _, _, err := fixture.database.RequestClip(ctx, fixture.library.ID, legacy.blob, "clip",
		storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000})
	plant("clip", clip, err)
	transcoded, _, _, err := fixture.database.RequestTranscodedRendition(ctx, fixture.library.ID, "transcode",
		storage.TranscodedRenditionParameters{RenditionID: legacy.rendition, Client: transcode.Client{
			Containers: []string{"mp4"}, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"},
			SubtitleFormats: []string{"webvtt"}, MaxWidth: 320, MaxHeight: 180, MaxBitrate: 500_000,
			AllowTranscode: true}})
	plant("transcode", transcoded, err)
	if _, err := fixture.database.DisableUnresolvedSources(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.UpdateLibrarySource(ctx, legacy.source.ID, storage.CreateLibrarySourceParams{
		Name: legacy.source.Name, Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(),
		Enabled: true}); err != nil {
		t.Fatal(err)
	}
	for kind, asset := range assets {
		if queued, attempts := assetQueued(t, fixture, asset); !queued || attempts != 0 {
			t.Errorf("%s asset queued %v with %d attempts; want a repair job queued, attempts reset", kind,
				queued, attempts)
		}
		// Its reopen is counted, so attempt-derived repair keys are new.
		if reopened, err := fixture.database.GetGeneratedAsset(ctx, fixture.library.ID, asset); err != nil ||
			reopened.ReopenCount != 1 {
			t.Errorf("%s asset reopen count = %d, %v; want 1", kind, reopened.ReopenCount, err)
		}
	}
}

// VELVET_LEGACY_SOURCE_BASE converts only a source
// Velvet disabled for its locator. A relative source an administrator disabled
// keeps its locator, stays disabled, and its failed work stays as it is.
func TestConversionLeavesAManuallyDisabledSourceAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	raw, bind := rawSQL(t, fixture)
	legacy := newLegacySource(t, fixture, "4")
	video := failedAsset(t, fixture, legacy.blob, legacy.rendition, "software_generation_failed")
	if _, err := raw.ExecContext(ctx, bind(`UPDATE library_sources SET enabled = FALSE, disabled_reason = NULL
		WHERE id = ?`), legacy.source.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.DisableUnresolvedSources(ctx); err != nil {
		t.Fatal(err)
	}
	changes, err := fixture.database.AbsolutizeRelativeSourceLocators(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range changes {
		if change.SourceID == legacy.source.ID {
			t.Fatalf("a manually disabled source was converted: %+v", change)
		}
	}
	after, err := fixture.database.GetLibrarySource(ctx, legacy.source.ID)
	if err != nil || after.Enabled || after.DisabledReason != "" || after.Locator != "legacy/media-4" {
		t.Fatalf("manually disabled source = %+v, %v; want it as the administrator left it", after, err)
	}
	var inspection, asset string
	if err := raw.QueryRowContext(ctx, bind(`SELECT status FROM media_inspections WHERE blob_id = ?`),
		legacy.failed).Scan(&inspection); err != nil || inspection != "failed" {
		t.Fatalf("its failed inspection = %s, %v; want it left failed", inspection, err)
	}
	if err := raw.QueryRowContext(ctx, bind(`SELECT status FROM generated_assets WHERE id = ?`),
		video).Scan(&asset); err != nil || asset != "failed" {
		t.Fatalf("its failed asset = %s, %v; want it left failed", asset, err)
	}
}
