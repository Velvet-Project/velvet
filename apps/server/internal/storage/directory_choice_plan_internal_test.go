package storage

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
)

// TestDirectoryChoicePlanEvidence prints the timings and plans of the entity directory under
// a video choice, alone and with a content category, on a large library: the
// performer page, its scene-count order, its A-Z starts, and the tag directory, which Core
// also filters by video. Run with VELVET_PERF_PLANS=1 (VELVET_PERF_SCENES sets the size).
func TestDirectoryChoicePlanEvidence(t *testing.T) {
	t.Parallel()
	if os.Getenv("VELVET_PERF_PLANS") != "1" {
		t.Skip("set VELVET_PERF_PLANS=1 to print query-plan evidence")
	}
	scenes := 20000
	if value, err := strconv.Atoi(os.Getenv("VELVET_PERF_SCENES")); err == nil && value > 0 {
		scenes = value
	}
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	started := time.Now()
	loadDirectoryChoiceLibrary(t, ctx, database, scenes)
	t.Logf("fixture: %d scenes in %s", scenes, time.Since(started).Round(time.Millisecond))
	started = time.Now()
	if err := database.RefreshContentCategoriesNow(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("content category refresh: %s", time.Since(started).Round(time.Millisecond))
	// The upgrade's studio membership count, from nothing, as after the migration.
	if _, err := database.sql.ExecContext(ctx, `DELETE FROM studio_content_memberships`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE catalog_data_repairs SET cursor_value='',
		completed_at='' WHERE id=?`), studioContentMembershipRepair); err != nil {
		t.Fatal(err)
	}
	database.studioMembershipsReady.Store(false)
	started = time.Now()
	counted, err := database.RunStudioContentMembershipRepair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("studio membership repair: %d studios in %s", counted, time.Since(started).Round(time.Millisecond))
	if _, err := database.sql.ExecContext(ctx, `ANALYZE`); err != nil {
		t.Fatal(err)
	}
	reportDirectoryChoiceEvidence(t, ctx, database)
}

// loadDirectoryChoiceLibrary loads, set-based and with the triggers off, a library of scenes
// scenes: one performer each (scenes/4 of them, alternately female and male, one in twenty trans),
// a second performer of the same gender on one scene in ten (so Gay or two women), one in ten VR,
// five of 300 ordinary tags each (the Gay, Straight and Trans tags on some), and 2000 studios, one
// in ten a child of another, one per scene. Every scene and performer is then
// queued, as the rule's backfill queues them.
func loadDirectoryChoiceLibrary(t *testing.T, ctx context.Context, database *Database, scenes int) {
	t.Helper()
	provider, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{
		LibraryID: defaultLibraryID, Key: "plan-genders", Name: "Plan genders", Version: "1", AllowedFields: []string{"gender"},
	})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	put := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, database.bind(query), args...); err != nil {
			t.Fatalf("%s: %v", query[:min(len(query), 70)], err)
		}
	}
	put(`SET LOCAL session_replication_role = replica`)
	created := "2026-01-01T00:00:00Z"
	performers := max(scenes/4, 10)
	const studios = 2000
	put(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,description,created_at,updated_at)
		SELECT 'p' || lpad(CAST(i AS TEXT), 7, '0'), ?, 'performer', 'Performer ' || i, 'performer ' || i, '', ?, ?
		FROM generate_series(0, ?) i`, defaultLibraryID, created, created, performers-1)
	put(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,
			evidence_json,confidence,authority,observed_at,created_at)
		SELECT 'c' || lpad(CAST(i AS TEXT), 7, '0'), 'p' || lpad(CAST(i AS TEXT), 7, '0'), 'gender',
			CASE WHEN i % 20 = 4 THEN '"TRANSGENDER_FEMALE"' WHEN i % 2 = 0 THEN '"FEMALE"' ELSE '"MALE"' END,
			?, '1', '{}', 1, 100, ?, ?
		FROM generate_series(0, ?) i`, provider.Key, created, created, performers-1)
	put(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,description,parent_id,created_at,updated_at)
		SELECT 'st' || lpad(CAST(i AS TEXT), 6, '0'), ?, 'studio', 'Studio ' || chr(65 + i % 26) || ' ' || i,
			lower('Studio ' || chr(65 + i % 26) || ' ' || i), '',
			CASE WHEN i % 10 = 5 THEN 'st' || lpad(CAST(i - 5 AS TEXT), 6, '0') END, ?, ?
		FROM generate_series(0, ?) i`, defaultLibraryID, created, created, studios-1)
	names := map[int]string{0: "Gay", 1: "Straight", 2: "Trans"}
	for index := range 300 {
		name := names[index]
		if name == "" {
			name = fmt.Sprintf("Ordinary tag %03d", index)
		}
		put(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,content_category_tags,description,created_at,updated_at)
			VALUES (?,?,'tag',?,?,?,'',?,?)`, fmt.Sprintf("t%07d", index), defaultLibraryID, name, strings.ToLower(name),
			contentCategoryTags(CatalogEntityTag, name), created, created)
	}
	put(`INSERT INTO scenes (id,library_id,title,created_at,updated_at)
		SELECT 's' || lpad(CAST(i AS TEXT), 7, '0'), ?, 'Scene ' || i, ?, ? FROM generate_series(0, ?) i`,
		defaultLibraryID, created, created, scenes-1)
	put(`INSERT INTO media_blobs (id,sha256,size_bytes,created_at)
		SELECT 'bs' || lpad(CAST(i AS TEXT), 7, '0'), lpad(CAST(i AS TEXT), 64, '0'), 1000, ?
		FROM generate_series(0, ?) i`, created, scenes-1)
	put(`INSERT INTO editions (id,scene_id,position,name,created_at)
		SELECT 'es' || lpad(CAST(i AS TEXT), 7, '0'), 's' || lpad(CAST(i AS TEXT), 7, '0'), 0, '', ?
		FROM generate_series(0, ?) i`, created, scenes-1)
	put(`INSERT INTO presentations (id,edition_id,position,kind,projection,horizontal_fov,vertical_fov,stereo_layout,
			eye_order,lens_profile,flat_view_mode,created_at)
		SELECT 'qs' || lpad(CAST(i AS TEXT), 7, '0'), 'es' || lpad(CAST(i AS TEXT), 7, '0'), 0, 'video',
			CASE WHEN i % 10 = 3 THEN 'equirectangular' ELSE 'flat' END, 0, 0,
			CASE WHEN i % 10 = 3 THEN 'side_by_side' ELSE 'mono' END, '', '', '', ?
		FROM generate_series(0, ?) i`, created, scenes-1)
	put(`INSERT INTO renditions (id,presentation_id,blob_id,position,label,container,video_codec,audio_codec,width,
			height,bitrate,duration_ms,created_at)
		SELECT 'rs' || lpad(CAST(i AS TEXT), 7, '0'), 'qs' || lpad(CAST(i AS TEXT), 7, '0'),
			'bs' || lpad(CAST(i AS TEXT), 7, '0'), 0, '', 'mp4', 'h264', 'aac', 1920, 1080, 1, 600000, ?
		FROM generate_series(0, ?) i`, created, scenes-1)
	put(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position)
		SELECT 's' || lpad(CAST(i AS TEXT), 7, '0'), 'p' || lpad(CAST(i % ? AS TEXT), 7, '0'), 0
		FROM generate_series(0, ?) i`, performers, scenes-1)
	put(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position)
		SELECT 's' || lpad(CAST(i AS TEXT), 7, '0'), 'p' || lpad(CAST((i % ? + 2) % ? AS TEXT), 7, '0'), 1
		FROM generate_series(0, ?) i WHERE i % 10 = 7 ON CONFLICT DO NOTHING`, performers, performers, scenes-1)
	put(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position)
		SELECT 's' || lpad(CAST(i AS TEXT), 7, '0'), 'st' || lpad(CAST(i % ? AS TEXT), 6, '0'), 2
		FROM generate_series(0, ?) i`, studios, scenes-1)
	put(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position)
		SELECT DISTINCT 's' || lpad(CAST(i AS TEXT), 7, '0'), 't' || lpad(CAST(3 + (i * 7 + o * 31) % 297 AS TEXT), 7, '0'), 3 + o
		FROM generate_series(0, ?) i CROSS JOIN generate_series(0, 4) o ON CONFLICT DO NOTHING`, scenes-1)
	for _, tag := range []struct{ id, every, remainder int }{{0, 20, 0}, {1, 10, 1}, {2, 33, 2}} {
		put(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position)
			SELECT 's' || lpad(CAST(i AS TEXT), 7, '0'), ?, 9 FROM generate_series(0, ?) i WHERE i % ? = ?
			ON CONFLICT DO NOTHING`, fmt.Sprintf("t%07d", tag.id), scenes-1, tag.every, tag.remainder)
	}
	if err := database.enqueueContentCategoryBackfillTx(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(ctx, `ANALYZE`); err != nil {
		t.Fatal(err)
	}
}

// directoryChoiceKinds are the kinds whose directory the evidence reads under each choice.
var directoryChoiceKinds = []CatalogEntityKind{CatalogEntityPerformer, CatalogEntityStudio}

func reportDirectoryChoiceEvidence(t *testing.T, ctx context.Context, database *Database) {
	t.Helper()
	const samples = 7
	choices := []EntityDirectoryFilters{
		{Video: "vr"},
		{Video: "flat"},
		{Video: "vr", Category: contentcategory.Straight},
		{Video: "vr", Category: contentcategory.Gay},
		{Category: contentcategory.Gay},
	}
	for _, kind := range directoryChoiceKinds {
		for _, choice := range choices {
			for _, sort := range []string{"name", "sceneCount"} {
				filters := choice
				filters.Sort, filters.Limit = sort, 60
				if sort == "sceneCount" {
					filters.Direction = "desc"
				}
				var page CatalogEntityDirectoryPage
				elapsed := medianDuration(t, samples, func() (err error) {
					page, err = database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, kind, filters)
					return err
				})
				t.Logf("%s video=%q category=%q sort=%s: page of %d (total %d) %s", kind, choice.Video,
					choice.Category, sort, len(page.Items), page.Total, elapsed)
			}
			order := medianDuration(t, samples, func() error {
				_, err := database.ListCatalogEntityDirectoryOrder(ctx, defaultLibraryID, kind, choice)
				return err
			})
			t.Logf("%s video=%q category=%q whole order (snapshot) %s", kind, choice.Video, choice.Category, order)
			letters := medianDuration(t, samples, func() error {
				_, err := database.ListCatalogEntityDirectoryLetters(ctx, defaultLibraryID, kind, choice)
				return err
			})
			t.Logf("%s video=%q category=%q letters %s", kind, choice.Video, choice.Category, letters)
		}
		for _, sort := range []string{"name", "sceneCount"} {
			filters := EntityDirectoryFilters{Video: "vr", Category: contentcategory.Straight, Sort: sort,
				Direction: "desc", Limit: 60}.withDefaults()
			query, countQuery, arguments, countArguments, err := database.entityDirectorySQL(defaultLibraryID, kind, filters)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%s video=vr category=straight sort=%s page plan:\n%s", kind, sort,
				explainQuery(t, ctx, database, query, arguments...))
			t.Logf("%s video=vr category=straight count plan:\n%s", kind,
				explainQuery(t, ctx, database, countQuery, countArguments...))
		}
	}
	tags := medianDuration(t, samples, func() error {
		_, err := database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, CatalogEntityTag,
			EntityDirectoryFilters{Video: "vr", Limit: 60})
		return err
	})
	t.Logf("tag video=vr page of 60: %s", tags)
}
