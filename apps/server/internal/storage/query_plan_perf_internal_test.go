package storage

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestQueryPlanEvidence loads a skewed synthetic catalog and prints query plans
// and timings for the browse, entity-directory and artwork-fallback paths.
// It is evidence tooling, not a regression gate: it runs only when
// VELVET_PERF_PLANS=1 and asserts nothing beyond successful execution.
// VELVET_PERF_SCENES scales the fixture (default 20000).
func TestQueryPlanEvidence(t *testing.T) {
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
	loadQueryPlanFixture(t, ctx, database, scenes, false)
	t.Logf("fixture: %d scenes loaded in %s", scenes, time.Since(started).Round(time.Millisecond))
	reportQueryPlanEvidence(t, ctx, database)
}

// legacySceneBrowsePageQuery is the browse query before page keys were chosen
// first: it summarizes every scene in the library, then sorts and limits.
var legacySceneBrowsePageQuery = `SELECT ` + sceneSummaryColumns + ` FROM ` + sceneSummarySource("") + ` WHERE scene.library_id = ?
		AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=scene.id)`

const perfSmallLibraryID = "00000000-0000-4000-8000-0000000000a2"

func loadQueryPlanFixture(t *testing.T, ctx context.Context, database *Database, sceneCount int, ties bool) {
	t.Helper()
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	put := func(query string, args ...any) {
		if _, err := tx.ExecContext(ctx, database.bind(query), args...); err != nil {
			t.Fatalf("%s: %v", query[:min(len(query), 60)], err)
		}
	}
	put(`INSERT INTO libraries (id,name,name_key,created_at,updated_at) VALUES (?,?,?,?,?)`,
		perfSmallLibraryID, "Small", "small", "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z")
	base := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	words := []string{"alpha", "bravo", "charlie", "delta", "echo", "foxtrot", "golf", "hotel", "india", "juliet"}
	performers := max(sceneCount/4, 10)
	for index := range performers {
		library := defaultLibraryID
		if index%10 == 9 {
			library = perfSmallLibraryID
		}
		created := formatTime(base.Add(time.Duration(index*7919%performers) * time.Minute))
		name := fmt.Sprintf("%s %s %05d", words[index%10], words[(index/10)%10], index)
		put(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,description,created_at,updated_at)
			VALUES (?,?,'performer',?,?,'',?,?)`, fmt.Sprintf("p%07d", index), library, name, strings.ToLower(name), created, created)
	}
	for index := range sceneCount {
		library := defaultLibraryID
		if index%10 == 9 {
			library = perfSmallLibraryID
		}
		id := fmt.Sprintf("s%07d", index)
		created := formatTime(base.Add(time.Duration(index) * time.Minute))
		updated := formatTime(base.Add(time.Duration(index*104729%sceneCount) * time.Minute))
		title := fmt.Sprintf("%s %s scene %06d", words[(index*7)%10], words[(index*3)%10], index)
		if ties {
			// Collide sort keys so the ID tie-break decides order and page edges.
			updated = formatTime(base.Add(time.Duration(index%17) * time.Minute))
			title = []string{"Same Title", "same title", "SAME title", title}[index%4]
		}
		put(`INSERT INTO scenes (id,library_id,title,created_at,updated_at) VALUES (?,?,?,?,?)`, id, library, title, created, updated)
		put(`INSERT INTO media_blobs (id,sha256,size_bytes,created_at) VALUES (?,?,?,?)`, "b"+id, fmt.Sprintf("%064d", index), 1000, created)
		put(`INSERT INTO editions (id,scene_id,position,name,created_at) VALUES (?,?,0,'',?)`, "e"+id, id, created)
		put(`INSERT INTO presentations (id,edition_id,position,kind,projection,horizontal_fov,vertical_fov,stereo_layout,eye_order,lens_profile,flat_view_mode,created_at)
			VALUES (?,?,0,'video','flat',0,0,'mono','','','',?)`, "q"+id, "e"+id, created)
		put(`INSERT INTO renditions (id,presentation_id,blob_id,position,label,container,video_codec,audio_codec,width,height,bitrate,duration_ms,created_at)
			VALUES (?,?,?,0,'','mp4','h264','aac',1920,1080,1,?,?)`, "r"+id, "q"+id, "b"+id, (index*7919%7200)*1000, created)
		put(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,0)`, id, fmt.Sprintf("p%07d", index%performers))
	}
	// Galleries: each of the first 2000 performers gets two galleries of 40
	// items; the second gallery's positions start one later, so winners mix.
	galleryPerformers := min(performers, 2000)
	for index := range galleryPerformers {
		for gallery := range 2 {
			galleryID := fmt.Sprintf("g%07d-%d", index, gallery)
			put(`INSERT INTO gallery_catalog_entities (gallery_id,entity_id) VALUES (?,?)`, galleryID, fmt.Sprintf("p%07d", index))
			for item := range 40 {
				put(`INSERT INTO gallery_items (gallery_id,image_id,position) VALUES (?,?,?)`, galleryID,
					fmt.Sprintf("i%07d-%d-%02d", index, 1-gallery, item), item+gallery)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	rebuildSearchDocuments(t, ctx, database)
	if _, err := database.sql.ExecContext(ctx, `ANALYZE`); err != nil {
		t.Fatal(err)
	}
}

func explainQuery(t *testing.T, ctx context.Context, database *Database, query string, args ...any) string {
	t.Helper()
	prefix := `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF, TIMING OFF) `
	rows, err := database.sql.QueryContext(ctx, database.bind(prefix+query), args...)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer rows.Close()
	columns, _ := rows.Columns()
	lines := []string{}
	for rows.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for index := range values {
			pointers[index] = &values[index]
		}
		if err := rows.Scan(pointers...); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, fmt.Sprint(values[len(values)-1]))
	}
	return strings.Join(lines, "\n")
}

func medianDuration(t *testing.T, samples int, run func() error) time.Duration {
	t.Helper()
	durations := make([]time.Duration, 0, samples)
	for range samples {
		started := time.Now()
		if err := run(); err != nil {
			t.Fatal(err)
		}
		durations = append(durations, time.Since(started))
	}
	slices.Sort(durations)
	return durations[len(durations)/2]
}

func reportQueryPlanEvidence(t *testing.T, ctx context.Context, database *Database) {
	t.Helper()
	const samples = 7
	for _, sort := range []string{"created_at", "updated_at", "title", "duration"} {
		for _, direction := range []string{"desc", "asc"} {
			params := ListScenesPageParams{LibraryID: defaultLibraryID, Sort: sort, Direction: direction, Limit: 50}
			var first ScenePage
			firstPage := medianDuration(t, samples, func() (err error) { first, err = database.ListScenesPage(ctx, params); return err })
			last := first.Items[len(first.Items)-1]
			params.AfterID = last.ID
			params.AfterValue = map[string]string{"created_at": formatTime(last.CreatedAt), "updated_at": formatTime(last.UpdatedAt),
				"title": strings.ToLower(last.Title), "duration": strconv.FormatInt(last.DurationMS, 10)}[sort]
			secondPage := medianDuration(t, samples, func() error { _, err := database.ListScenesPage(ctx, params); return err })
			t.Logf("scenes sort=%s %s: page1 %s page2 %s total=%d", sort, direction, firstPage, secondPage, first.Total)
		}
	}
	minimum := int64(3_600_000)
	for name, params := range map[string]ListScenesPageParams{
		"query":        {LibraryID: defaultLibraryID, Query: "bravo", Limit: 50},
		"performer":    {LibraryID: defaultLibraryID, PerformerIDs: []string{"p0000004"}, Limit: 50},
		"durationMin":  {LibraryID: defaultLibraryID, DurationMinMS: &minimum, Limit: 50},
		"smallLibrary": {LibraryID: perfSmallLibraryID, Sort: "updated_at", Limit: 50},
	} {
		var page ScenePage
		elapsed := medianDuration(t, samples, func() (err error) { page, err = database.ListScenesPage(ctx, params); return err })
		t.Logf("scenes filter=%s: %s total=%d", name, elapsed, page.Total)
	}
	countQuery := `SELECT COUNT(*) FROM scenes scene WHERE scene.library_id=?
		AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=scene.id)`
	countElapsed := medianDuration(t, samples, func() error {
		var total int64
		return database.sql.QueryRowContext(ctx, database.bind(countQuery), defaultLibraryID).Scan(&total)
	})
	t.Logf("scene count alone: %s\n%s", countElapsed, explainQuery(t, ctx, database, countQuery, defaultLibraryID))
	for _, sort := range []string{"scene.created_at", "scene.updated_at", "LOWER(scene.title)", "scene.duration_ms"} {
		query := legacySceneBrowsePageQuery + ` ORDER BY ` + sort + ` DESC, scene.id DESC LIMIT ?`
		t.Logf("scene page plan ORDER BY %s:\n%s", sort, explainQuery(t, ctx, database, query, defaultLibraryID, 51))
	}

	var firstEntities CatalogEntityPage
	entityParams := ListCatalogEntitiesPageParams{LibraryID: defaultLibraryID, Kind: CatalogEntityPerformer, Limit: 50}
	entityFirst := medianDuration(t, samples, func() (err error) {
		firstEntities, err = database.ListCatalogEntitiesPage(ctx, entityParams)
		return err
	})
	lastEntity := firstEntities.Items[len(firstEntities.Items)-1]
	entityParams.AfterID, entityParams.AfterCreatedAt = lastEntity.ID, lastEntity.CreatedAt
	entitySecond := medianDuration(t, samples, func() error { _, err := database.ListCatalogEntitiesPage(ctx, entityParams); return err })
	queryParams := ListCatalogEntitiesPageParams{LibraryID: defaultLibraryID, Kind: CatalogEntityPerformer, Query: "lta ech", Limit: 50}
	entityQuery := medianDuration(t, samples, func() error { _, err := database.ListCatalogEntitiesPage(ctx, queryParams); return err })
	t.Logf("entities page1 %s page2 %s query %s total=%d", entityFirst, entitySecond, entityQuery, firstEntities.Total)
	entityPageQuery := `SELECT id, library_id, kind, name, description, parent_id, created_at, updated_at
		FROM catalog_entities WHERE library_id = ? AND kind = ? ORDER BY created_at, id LIMIT ?`
	t.Logf("entity page plan:\n%s", explainQuery(t, ctx, database, entityPageQuery, defaultLibraryID, CatalogEntityPerformer, 51))

	entities := make([]CatalogEntity, 200)
	for index := range entities {
		entities[index] = CatalogEntity{ID: fmt.Sprintf("p%07d", index*7)}
	}
	fill := medianDuration(t, samples, func() error { return database.fillCatalogEntitySourceImages(ctx, database.sql, entities) })
	filled := 0
	for _, entity := range entities {
		if entity.SourceImageID != "" {
			filled++
		}
	}
	t.Logf("entity source images (200 entities, %d with galleries): %s; p0000007 -> %s", filled, fill, entities[1].SourceImageID)
}

// TestScenePageKeysMatchFullSummaryOrdering walks every sort and direction
// with tied keys and filters, and compares the concatenated pages with the
// full-summary ordering the browse query used before page keys were selected
// first.
func TestScenePageKeysMatchFullSummaryOrdering(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	loadQueryPlanFixture(t, ctx, database, 300, true)
	if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO scene_identity_merges
		(source_scene_id,canonical_scene_id,namespace,external_id,merged_at) VALUES (?,?,?,?,?)`),
		"s0000010", "s0000020", "test", "merged", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatalf("merge fixture: %v", err)
	}
	filters := map[string]struct {
		params    ListScenesPageParams
		condition string
		arguments []any
	}{
		"none":      {},
		"query":     {params: ListScenesPageParams{Query: "SAME"}, condition: ` AND LOWER(scene.title) LIKE ? ESCAPE '!'`, arguments: []any{"%same%"}},
		"performer": {params: ListScenesPageParams{PerformerIDs: []string{"p0000004"}}, condition: ` AND EXISTS (SELECT 1 FROM scene_entity_relationships rel JOIN catalog_entities ent ON ent.id=rel.entity_id WHERE rel.scene_id=scene.id AND ent.kind=? AND ent.id=?)`, arguments: []any{"performer", "p0000004"}},
	}
	for _, sort := range []string{"created_at", "updated_at", "title", "duration"} {
		expression := map[string]string{"created_at": "scene.created_at", "updated_at": "scene.updated_at",
			"title": "LOWER(scene.title)", "duration": "scene.duration_ms"}[sort]
		for _, direction := range []string{"asc", "desc"} {
			for name, filter := range filters {
				legacy := legacySceneBrowsePageQuery + filter.condition + ` ORDER BY ` + expression + ` ` + direction + `, scene.id ` + direction
				rows, err := database.sql.QueryContext(ctx, database.bind(legacy), append([]any{defaultLibraryID}, filter.arguments...)...)
				if err != nil {
					t.Fatal(err)
				}
				want := []Scene{}
				for rows.Next() {
					scene, err := scanSceneSummary(rows.Scan)
					if err != nil {
						t.Fatal(err)
					}
					want = append(want, scene)
				}
				_ = rows.Close()
				params := filter.params
				params.LibraryID, params.Sort, params.Direction, params.Limit = defaultLibraryID, sort, direction, 7
				got := []Scene{}
				for {
					page, err := database.ListScenesPage(ctx, params)
					if err != nil {
						t.Fatalf("%s %s %s: %v", sort, direction, name, err)
					}
					if page.Total != int64(len(want)) {
						t.Fatalf("%s %s %s: total %d, want %d", sort, direction, name, page.Total, len(want))
					}
					got = append(got, page.Items...)
					if !page.HasMore {
						break
					}
					last := page.Items[len(page.Items)-1]
					params.AfterID = last.ID
					params.AfterValue = map[string]string{"created_at": formatTime(last.CreatedAt), "updated_at": formatTime(last.UpdatedAt),
						"title": strings.ToLower(last.Title), "duration": strconv.FormatInt(last.DurationMS, 10)}[sort]
				}
				if len(got) != len(want) {
					t.Fatalf("%s %s %s: walked %d scenes, want %d", sort, direction, name, len(got), len(want))
				}
				for index := range want {
					if got[index].ID != want[index].ID || got[index].DurationMS != want[index].DurationMS ||
						got[index].IsVR != want[index].IsVR || got[index].ArtworkState != want[index].ArtworkState ||
						got[index].Width != want[index].Width {
						t.Fatalf("%s %s %s: item %d = %s, want %s", sort, direction, name, index, got[index].ID, want[index].ID)
					}
				}
			}
		}
	}
}

// TestEntitySourceImageWinnerMatchesEveryItemScan compares the first-item
// source-artwork query with the earlier scan of every gallery item, including
// multi-gallery ties, empty galleries and entities without galleries.
func TestEntitySourceImageWinnerMatchesEveryItemScan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	loadQueryPlanFixture(t, ctx, database, 400, true)
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	for _, statement := range [][]any{
		// p0000001 gains an empty gallery; p0000002 gains a gallery whose
		// first position ties gallery 0 and has a smaller image ID.
		{`INSERT INTO gallery_catalog_entities (gallery_id,entity_id) VALUES (?,?)`, "g-empty", "p0000001"},
		{`INSERT INTO gallery_catalog_entities (gallery_id,entity_id) VALUES (?,?)`, "g-tie", "p0000002"},
		{`INSERT INTO gallery_items (gallery_id,image_id,position) VALUES (?,?,?)`, "g-tie", "a-tie-winner", 0},
		{`INSERT INTO gallery_items (gallery_id,image_id,position) VALUES (?,?,?)`, "g-tie", "a-later", 5},
		// p0000003 gains a gallery whose later item has a lower position
		// than every item of its other galleries except the first.
		{`INSERT INTO gallery_catalog_entities (gallery_id,entity_id) VALUES (?,?)`, "g-late", "p0000003"},
		{`INSERT INTO gallery_items (gallery_id,image_id,position) VALUES (?,?,?)`, "g-late", "z-late-start", 3},
		{`INSERT INTO gallery_items (gallery_id,image_id,position) VALUES (?,?,?)`, "g-late", "0-late-second", 4},
		// p0000005 has only an empty gallery.
		{`DELETE FROM gallery_catalog_entities WHERE entity_id=?`, "p0000005"},
		{`INSERT INTO gallery_catalog_entities (gallery_id,entity_id) VALUES (?,?)`, "g-empty", "p0000005"},
	} {
		if _, err := tx.ExecContext(ctx, database.bind(statement[0].(string)), statement[1:]...); err != nil {
			t.Fatalf("%v: %v", statement[0], err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	entities := make([]CatalogEntity, 100)
	arguments := make([]any, len(entities))
	for index := range entities {
		entities[index] = CatalogEntity{ID: fmt.Sprintf("p%07d", index)}
		arguments[index] = entities[index].ID
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT gce.entity_id, gi.image_id
		FROM gallery_catalog_entities gce JOIN gallery_items gi ON gi.gallery_id=gce.gallery_id
		WHERE gce.entity_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(entities)), ",")+`)
		ORDER BY gi.position, gi.image_id`), arguments...)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for rows.Next() {
		var entityID, imageID string
		if err := rows.Scan(&entityID, &imageID); err != nil {
			t.Fatal(err)
		}
		if _, exists := want[entityID]; !exists && imageID != "" {
			want[entityID] = imageID
		}
	}
	_ = rows.Close()
	if err := database.fillCatalogEntitySourceImages(ctx, database.sql, entities); err != nil {
		t.Fatal(err)
	}
	for _, entity := range entities {
		if entity.SourceImageID != want[entity.ID] {
			t.Fatalf("%s source image = %q, want %q", entity.ID, entity.SourceImageID, want[entity.ID])
		}
	}
	if want["p0000002"] != "a-tie-winner" || want["p0000005"] != "" || want["p0000001"] == "" {
		t.Fatalf("fixture did not exercise tie/empty cases: %v", want)
	}
}

// TestTerminalAssetRecoveryPlanEvidence compares bound and literal status
// predicates for the terminal generated-asset recovery scan on PostgreSQL with
// many settled historical failures. The bound form is explained as a generic
// plan, which is what a cached prepared statement settles on.
func TestTerminalAssetRecoveryPlanEvidence(t *testing.T) {
	t.Parallel()
	if os.Getenv("VELVET_PERF_PLANS") != "1" {
		t.Skip("set VELVET_PERF_PLANS=1 to print query-plan evidence")
	}
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	connection, err := database.sql.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	for _, statement := range []string{
		`SET session_replication_role = replica`,
		`INSERT INTO operational_jobs (id,library_id,job_type,status,progress_current,progress_total,progress_unit,attempt,max_attempts,lease_owner,result_json,error_code,error_message,next_event_sequence,updated_unix_nano,created_at,updated_at)
		 SELECT 'j'||i,'` + defaultLibraryID + `','generated_asset',CASE WHEN i%2=1 THEN 'failed' WHEN i%1000=0 THEN 'failed' ELSE 'succeeded' END,0,0,'',1,3,'','{}','','',0,0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM generate_series(0,199999) i`,
		`INSERT INTO generated_assets (id,library_id,blob_id,asset_type,generator_version,parameters_json,identity_digest,status,attempt_count,job_id,created_at,updated_at)
		 SELECT 'a'||i,'` + defaultLibraryID + `','b','thumbnail','v1','{}','d'||i,CASE WHEN i%1000=0 THEN 'pending' WHEN i%2=1 THEN 'failed' ELSE 'ready' END,1,'j'||i,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM generate_series(0,199999) i`,
		`SET session_replication_role = origin`,
		`ANALYZE`,
		`SET plan_cache_mode = force_generic_plan`,
		`PREPARE bound_recovery(text,text,text,text,text,bigint) AS SELECT DISTINCT j.id FROM generated_assets a
		 JOIN operational_jobs j ON j.id=a.job_id WHERE a.status IN ($1,$2) AND j.job_type=$3 AND j.status IN ($4,$5) ORDER BY j.id LIMIT $6`,
		`PREPARE literal_recovery(text,text,text,bigint) AS SELECT DISTINCT j.id FROM generated_assets a
		 JOIN operational_jobs j ON j.id=a.job_id WHERE a.status IN ('pending','running') AND j.job_type=$1 AND j.status IN ($2,$3) ORDER BY j.id LIMIT $4`,
	} {
		if _, err := connection.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement[:min(len(statement), 50)], err)
		}
	}
	for name, statement := range map[string]string{
		"bound":   `EXPLAIN (ANALYZE, BUFFERS) EXECUTE bound_recovery('pending','running','generated_asset','failed','cancelled',500)`,
		"literal": `EXPLAIN (ANALYZE, BUFFERS) EXECUTE literal_recovery('generated_asset','failed','cancelled',500)`,
	} {
		rows, err := connection.QueryContext(ctx, statement)
		if err != nil {
			t.Fatal(err)
		}
		lines := []string{}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, line)
		}
		_ = rows.Close()
		t.Logf("%s generic plan:\n%s", name, strings.Join(lines, "\n"))
	}
}
