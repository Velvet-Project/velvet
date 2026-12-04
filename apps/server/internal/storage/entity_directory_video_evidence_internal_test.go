package storage

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
)

// TestEntityDirectoryVideoEvidence measures the video-filtered directory at scale: 26k
// performers and 140k scenes, a third of them VR, with gender claims, as DeoVR reads it
// (sceneCount desc, video=vr, limit 60), with and without category=straight. Evidence, not a
// contract: it runs only with VELVET_ENTITY_DIRECTORY_EVIDENCE set, and logs timings and EXPLAIN ANALYZE.
func TestEntityDirectoryVideoEvidence(t *testing.T) {
	t.Parallel()
	if os.Getenv("VELVET_ENTITY_DIRECTORY_EVIDENCE") == "" {
		t.Skip("set VELVET_ENTITY_DIRECTORY_EVIDENCE to measure the video-filtered directory")
	}
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	provider, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{
		LibraryID: defaultLibraryID, Key: "profiles", Name: "Profiles", Version: "1", AllowedFields: []string{"gender"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = provider
	for _, statement := range []string{
		`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,description,created_at,updated_at)
		 SELECT 'p-'||i, ?, 'performer', 'Performer '||i, 'performer '||i, '', '2025-01-01T00:00:00Z', '2025-01-01T00:00:00Z'
		 FROM generate_series(1, 26000) i`,
		`INSERT INTO scenes (id,library_id,title,created_at,updated_at)
		 SELECT 'sc-'||i, ?, 'Scene '||i, '2025-01-01T00:00:00Z', '2025-01-01T00:00:00Z' FROM generate_series(1, 140000) i`,
		`INSERT INTO editions (id,scene_id,position,name,created_at)
		 SELECT 'e-'||i, 'sc-'||i, 0, '', '2025-01-01T00:00:00Z' FROM generate_series(1, 140000) i`,
		`INSERT INTO presentations (id,edition_id,position,kind,projection,horizontal_fov,vertical_fov,stereo_layout,eye_order,lens_profile,flat_view_mode,created_at)
		 SELECT 'q-'||i, 'e-'||i, 0, 'video', CASE WHEN i % 3 = 0 THEN 'equirectangular_180' ELSE 'rectilinear' END,
		   0, 0, CASE WHEN i % 3 = 0 THEN 'side_by_side' ELSE 'mono' END, '', '', '', '2025-01-01T00:00:00Z'
		 FROM generate_series(1, 140000) i`,
		`INSERT INTO scene_entity_relationships (scene_id,entity_id,position)
		 SELECT DISTINCT ON (scene_id, entity_id) scene_id, entity_id, 0 FROM (
		   SELECT 'sc-'||i AS scene_id, 'p-'||(1 + (i*7) % 26000) AS entity_id FROM generate_series(1, 140000) i
		   UNION ALL SELECT 'sc-'||i, 'p-'||(1 + (i*13+5) % 26000) FROM generate_series(1, 140000) i) links`,
		`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
		 SELECT 'c-'||i, 'p-'||i, 'gender', (ARRAY['"FEMALE"','"MALE"','"TRANSGENDER_FEMALE"','"FEMALE"','"NON_BINARY"'])[1 + i % 5],
		   'profiles', '1', '{}', 1, 100, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z'
		 FROM generate_series(1, 26000) i WHERE i % 5 <> 0`,
	} {
		args := []any{}
		if contains(statement, "?") {
			args = append(args, defaultLibraryID)
		}
		if _, err := database.sql.ExecContext(ctx, database.bind(statement), args...); err != nil {
			t.Fatalf("%.60s: %v", statement, err)
		}
	}
	if _, err := database.sql.ExecContext(ctx, `ANALYZE`); err != nil {
		t.Fatal(err)
	}
	for _, category := range []contentcategory.Category{contentcategory.All, contentcategory.Straight} {
		filters := EntityDirectoryFilters{Sort: "sceneCount", Direction: "desc", Video: "vr", Limit: 60, Category: category}
		var page CatalogEntityDirectoryPage
		median := medianDuration(t, 7, func() (err error) {
			page, err = database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, CatalogEntityPerformer, filters)
			return err
		})
		t.Logf("video=vr sceneCount desc limit=60 category=%q: median %s, %d items of %d", category, median, len(page.Items), page.Total)
		query, _, arguments, _, err := database.entityDirectorySQL(defaultLibraryID, CatalogEntityPerformer, filters.withDefaults())
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("directory query plan (category=%q):\n%s", category, explainDirectoryRead(t, ctx, database, query, arguments...))
		countsQuery, countsArgs := database.directoryVideoSceneCountsSQL(defaultLibraryID, CatalogEntityPerformer, filters)
		t.Logf("video counts query plan (category=%q):\n%s", category, explainQuery(t, ctx, database, countsQuery, countsArgs...))
	}
}

// explainDirectoryRead explains a directory query the way the directory runs it (in
// directoryRead), with costs on so a JIT section would show.
func explainDirectoryRead(t *testing.T, ctx context.Context, database *Database, query string, args ...any) string {
	t.Helper()
	lines := []string{}
	if err := database.directoryRead(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, database.bind(`EXPLAIN (ANALYZE, BUFFERS, TIMING ON) `+query), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				return err
			}
			lines = append(lines, line)
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("explain: %v", err)
	}
	return strings.Join(lines, "\n")
}

func contains(text, part string) bool {
	for index := 0; index+len(part) <= len(text); index++ {
		if text[index:index+len(part)] == part {
			return true
		}
	}
	return false
}
