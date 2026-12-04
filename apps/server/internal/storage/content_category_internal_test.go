package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
)

// Rule v2's migration stores what the rule derives for a
// database that predates it. Its tags' categories are written, and every
// performer and scene is queued, so the refresh computes every performer's
// gender, every scene's categories and formats and every membership.
func TestContentCategoryV2MigrationBackfillsAnUpgradedDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := upgradeTestConfig(t)
	database, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Upgrade"})
	if err != nil {
		t.Fatal(err)
	}
	entity := func(kind CatalogEntityKind, name string) string {
		t.Helper()
		created, err := database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{LibraryID: library.ID, Kind: kind, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return created.ID
	}
	gayTag, plainTag := entity(CatalogEntityTag, "Gay"), entity(CatalogEntityTag, "Big Tits")
	gayPerformer := entity(CatalogEntityPerformer, "Gay")
	woman, man := entity(CatalogEntityPerformer, "Woman"), entity(CatalogEntityPerformer, "Man")
	observed := formatTime(time.Now().UTC())
	// A person's override is a resolved gender with no provider to join.
	for index, item := range []struct{ id, gender string }{{woman, `"FEMALE"`}, {man, `"MALE"`}} {
		if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO metadata_overrides (id,entity_id,field_name,
			value_json,actor,active_key,created_at,cleared_by) VALUES (?,?,'gender',?,'admin','active',?,'')`),
			fmt.Sprintf("cat-override-%d", index), item.id, item.gender, observed); err != nil {
			t.Fatal(err)
		}
	}
	scene := func(id string, entities ...string) {
		t.Helper()
		if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO scenes (id,library_id,title,created_at,updated_at)
			VALUES (?,?,?,?,?)`), id, library.ID, id, observed, observed); err != nil {
			t.Fatal(err)
		}
		for position, entityID := range entities {
			if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO scene_entity_relationships
				(scene_id,entity_id,position) VALUES (?,?,?)`), id, entityID, position); err != nil {
				t.Fatal(err)
			}
		}
	}
	scene("cat-straight", woman, man, gayTag)
	scene("cat-tagged", gayTag, plainTag)
	scene("cat-plain", plainTag)
	if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO editions (id,scene_id,position,name,created_at)
		VALUES ('cat-edition','cat-straight',0,'',?)`), observed); err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO presentations (id,edition_id,position,kind,
		projection,horizontal_fov,vertical_fov,stereo_layout,eye_order,lens_profile,flat_view_mode,created_at)
		VALUES ('cat-presentation','cat-edition',0,'video','equirectangular',0,0,'side_by_side','','','',?)`), observed); err != nil {
		t.Fatal(err)
	}
	// The database as it was before the migration: every stored value at its
	// default, nothing queued, and the migration not yet recorded.
	for _, statement := range []string{
		`UPDATE catalog_entities SET content_category_tags=0,content_gender='',content_gender_group=0`,
		`UPDATE scenes SET content_categories=0,content_category_flags=0,video_formats=0`,
		`DELETE FROM performer_content_memberships`,
		`DELETE FROM content_category_dirty_genders`,
		`DELETE FROM content_category_dirty_scenes`,
		`DELETE FROM content_category_dirty_performers`,
	} {
		if _, err := database.sql.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.sql.ExecContext(ctx, database.bind(`DELETE FROM schema_migrations WHERE version>=?`),
		migrationContentCategoryV2); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if version, err := database.SchemaVersion(ctx); err != nil || version != currentSchemaVersion {
		t.Fatalf("schema version %d, %v", version, err)
	}
	// The migration itself fills the video formats (round 2), so VR and flat lists never lose a
	// scene while the backfill runs.
	var formats int64
	if err := database.sql.QueryRowContext(ctx, `SELECT video_formats FROM scenes WHERE id='cat-straight'`).
		Scan(&formats); err != nil || formats != videoFormatVR {
		t.Fatalf("formats right after the migration = %d, %v; want VR", formats, err)
	}
	if err := database.RefreshContentCategoriesNow(ctx); err != nil {
		t.Fatal(err)
	}
	read := func(query string, args ...any) string {
		t.Helper()
		var value string
		if err := database.sql.QueryRowContext(ctx, database.bind(query), args...).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	for _, check := range []struct{ query, id, want string }{
		{`SELECT CAST(content_category_tags AS TEXT) FROM catalog_entities WHERE id=?`, gayTag,
			fmt.Sprint(int64(contentcategory.Gay.Bit()))},
		{`SELECT CAST(content_category_tags AS TEXT) FROM catalog_entities WHERE id=?`, plainTag, "0"},
		{`SELECT CAST(content_category_tags AS TEXT) FROM catalog_entities WHERE id=?`, gayPerformer, "0"},
		{`SELECT content_gender FROM catalog_entities WHERE id=?`, woman, "female"},
		{`SELECT CAST(content_gender_group AS TEXT) FROM catalog_entities WHERE id=?`, man, fmt.Sprint(contentGenderMan)},
		{`SELECT CAST(content_categories AS TEXT) FROM scenes WHERE id=?`, "cat-straight",
			fmt.Sprint(int64(contentcategory.Straight.Bit()))},
		{`SELECT CAST(video_formats AS TEXT) FROM scenes WHERE id=?`, "cat-straight", fmt.Sprint(videoFormatVR)},
		{`SELECT CAST(content_categories AS TEXT) FROM scenes WHERE id=?`, "cat-tagged",
			fmt.Sprint(int64(contentcategory.Gay.Bit()))},
		{`SELECT CAST(content_categories AS TEXT) FROM scenes WHERE id=?`, "cat-plain", "0"},
		{`SELECT CAST(COALESCE(SUM(scenes),0) AS TEXT) FROM performer_content_memberships WHERE performer_id=? AND category=1 AND video=2`,
			woman, "1"},
	} {
		if got := read(check.query, check.id); got != check.want {
			t.Errorf("%s for %s = %s, want %s", check.query, check.id, got, check.want)
		}
	}
}

// TestContentCategoryPlanEvidence prints query plans and timings for the
// content category filter on a skewed synthetic catalog. Like
// TestQueryPlanEvidence it is evidence tooling, not a regression gate: it runs
// only when VELVET_PERF_PLANS=1, and VELVET_PERF_SCENES scales the fixture.
func TestContentCategoryPlanEvidence(t *testing.T) {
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
	loadQueryPlanFixture(t, ctx, database, scenes, false)
	loadContentCategoryFixture(t, ctx, database, scenes)
	reportContentCategoryEvidence(t, ctx, database)
}

// loadContentCategoryFixture adds 300 tags (Gay on 5% of scenes, Straight on
// 10%, Trans on 3%, plus five ordinary tags per scene) and a gender claim for
// every performer (5% TRANSGENDER_FEMALE).
func loadContentCategoryFixture(t *testing.T, ctx context.Context, database *Database, sceneCount int) {
	t.Helper()
	provider, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{
		LibraryID: defaultLibraryID, Key: "plan-profiles", Name: "Plan profiles", Version: "1", AllowedFields: []string{"gender"},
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
		if _, err := tx.ExecContext(ctx, database.bind(query), args...); err != nil {
			t.Fatalf("%s: %v", query[:min(len(query), 60)], err)
		}
	}
	created := "2026-01-01T00:00:00Z"
	names := map[int]string{0: "Gay", 1: "Straight", 2: "Trans"}
	for index := range 300 {
		name := names[index]
		if name == "" {
			name = fmt.Sprintf("Ordinary tag %03d", index)
		}
		put(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,content_category_tags,description,created_at,updated_at)
			VALUES (?,?,'tag',?,?,?,'',?,?)`, fmt.Sprintf("t%07d", index), defaultLibraryID, name, name,
			contentCategoryTags(CatalogEntityTag, name), created, created)
	}
	for index := range sceneCount {
		if index%10 == 9 {
			continue // the small library's scenes
		}
		id := fmt.Sprintf("s%07d", index)
		tags := map[string]bool{}
		for offset := range 5 {
			tags[fmt.Sprintf("t%07d", 3+(index*7+offset*31)%297)] = true
		}
		if index%20 == 0 {
			tags["t0000000"] = true
		}
		if index%10 == 1 {
			tags["t0000001"] = true
		}
		if index%33 == 2 {
			tags["t0000002"] = true
		}
		position := 1
		for tag := range tags {
			put(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,?)`, id, tag, position)
			position++
		}
	}
	performers := max(sceneCount/4, 10)
	observed := formatTime(time.Now().UTC())
	for index := range performers {
		if index%10 == 9 {
			continue
		}
		gender := []string{"FEMALE", "MALE"}[index%2]
		if index%20 == 4 {
			gender = "TRANSGENDER_FEMALE"
		}
		encoded, _ := json.Marshal(gender)
		put(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,
			confidence,authority,observed_at,created_at) VALUES (?,?,'gender',?,?,'1','{}',1,100,?,?)`,
			fmt.Sprintf("c%07d", index), fmt.Sprintf("p%07d", index), string(encoded), provider.Key, observed, observed)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(ctx, `ANALYZE`); err != nil {
		t.Fatal(err)
	}
}

func reportContentCategoryEvidence(t *testing.T, ctx context.Context, database *Database) {
	t.Helper()
	const samples = 7
	for _, category := range []contentcategory.Category{contentcategory.All, contentcategory.Straight, contentcategory.Gay, contentcategory.Trans} {
		params := ListScenesPageParams{LibraryID: defaultLibraryID, Sort: "created_at", Direction: "desc", Limit: 50, Category: category}
		var first ScenePage
		elapsed := medianDuration(t, samples, func() (err error) { first, err = database.ListScenesPage(ctx, params); return err })
		candidates := medianDuration(t, samples, func() error {
			_, err := database.RecommendationCandidates(ctx, RecommendationQuery{LibraryID: defaultLibraryID, Seed: "plan", Category: category})
			return err
		})
		directory := medianDuration(t, samples, func() error {
			_, err := database.ListCatalogEntityDirectoryFiltered(ctx, defaultLibraryID, CatalogEntityPerformer,
				EntityDirectoryFilters{Category: category})
			return err
		})
		t.Logf("category=%q: browse page1 %s (total %d), candidates %s, performer directory %s", category, elapsed, first.Total,
			candidates, directory)
	}
	if err := database.RefreshContentCategoriesNow(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(ctx, `ANALYZE`); err != nil {
		t.Fatal(err)
	}
	for _, category := range []contentcategory.Category{contentcategory.Straight, contentcategory.Trans} {
		condition := sceneContentCategorySQL(category, "scene")
		count := `SELECT COUNT(*) FROM scenes scene WHERE scene.library_id=?
		AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=scene.id)` + condition
		t.Logf("category=%s browse count plan:\n%s", category,
			explainQuery(t, ctx, database, count, defaultLibraryID))
		page := `SELECT scene.id FROM scenes scene WHERE scene.library_id=?
		AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=scene.id)` + condition +
			` ORDER BY scene.created_at DESC, scene.id DESC LIMIT ?`
		t.Logf("category=%s browse page keys plan:\n%s", category,
			explainQuery(t, ctx, database, page, defaultLibraryID, 51))
	}
	condition, arguments := entityChoiceSQL(contentcategory.Straight, "vr", "catalog_entities")
	directory := `SELECT id FROM catalog_entities WHERE library_id=? AND kind=?` + condition + ` ORDER BY name_key, id`
	t.Logf("category=straight video=vr performer directory plan:\n%s", explainQuery(t, ctx, database, directory,
		append([]any{defaultLibraryID, CatalogEntityPerformer}, arguments...)...))
}
