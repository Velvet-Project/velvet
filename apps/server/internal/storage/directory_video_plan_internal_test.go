package storage

import (
	"context"
	"os"
	"testing"
)

// Opt-in evidence against library-sized data: reports the production query plan
// and the full directory's cost, including
// count hydration. No production database or media files are used.
func TestDirectoryVideoPlanEvidence(t *testing.T) {
	t.Parallel()
	if os.Getenv("VELVET_PERF_PLANS") != "1" {
		t.Skip("set VELVET_PERF_PLANS=1 for the 193,000-scene directory plan fixture")
	}
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, statement := range []string{
		`SET LOCAL session_replication_role=replica`,
		`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,description,created_at,updated_at)
		SELECT 'studio-'||n,'00000000-0000-4000-8000-000000000001','studio','Studio '||n,'studio '||n,'',
		'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM generate_series(0,1999) n`,
		`INSERT INTO scenes (id,library_id,title,created_at,updated_at)
		SELECT 'scene-'||n,'00000000-0000-4000-8000-000000000001','Scene '||n,
		'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM generate_series(0,192999) n`,
		`INSERT INTO editions (id,scene_id,position,name,created_at)
		SELECT 'edition-'||n,'scene-'||n,0,'Original','2026-01-01T00:00:00Z' FROM generate_series(0,192999) n`,
		`INSERT INTO presentations (id,edition_id,position,kind,projection,horizontal_fov,vertical_fov,stereo_layout,eye_order,lens_profile,flat_view_mode,created_at)
		SELECT 'presentation-'||n,'edition-'||n,0,'video',CASE WHEN n%100<4 THEN 'equirectangular_180' ELSE 'rectilinear' END,
		0,0,'mono','','','native','2026-01-01T00:00:00Z' FROM generate_series(0,192999) n`,
		`INSERT INTO scene_entity_relationships (scene_id,entity_id,position)
		SELECT 'scene-'||n,'studio-'||(n%2000),0 FROM generate_series(0,192999) n`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(ctx, `ANALYZE`); err != nil {
		t.Fatal(err)
	}
	for _, video := range []string{"vr", "flat"} {
		filters := EntityDirectoryFilters{Video: video}
		query, args := database.directoryVideoSceneCountsSQL(defaultLibraryID, CatalogEntityStudio, filters)
		plan := explainQuery(t, ctx, database, query, args...)
		var items []CatalogEntity
		elapsed := medianDuration(t, 5, func() (err error) {
			items, err = database.ListCatalogEntityDirectoryFiltered(ctx, defaultLibraryID, CatalogEntityStudio, filters)
			return err
		})
		var total int64
		for _, entity := range items {
			total += entity.SceneCount
		}
		wantStudios, wantScenes := 80, int64(7720)
		if video == "flat" {
			wantStudios, wantScenes = 1920, 185280
		}
		if len(items) != wantStudios || total != wantScenes {
			t.Fatalf("%s: studios=%d scenes=%d, want %d/%d", video, len(items), total, wantStudios, wantScenes)
		}
		t.Logf("%s: 193000 presentations / 2000 studios, full directory median=%s; matches=%d studios / %d scenes\n%s", video, elapsed, len(items), total, plan)
	}
}
