package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestCatalogTextSearchLimitsSharedMemoryOnlyDuringThePageRead(t *testing.T) {
	t.Parallel()
	f := newSearchInternalFixture(t)
	f.scene("scene-a", "Harbor dawn")
	f.entity("studio-a", "studio", "Riverside")
	f.run(`INSERT INTO metadata_overrides (id,entity_id,field_name,value_json,actor,active_key,created_at,cleared_by)
		VALUES ('override-a','studio-a','aliases','"Harbor"','admin','active',?,'')`, formatTime(time.Now().UTC()))
	f.documents()

	// Restrict the pool to catch alias reads that try to borrow a second connection.
	f.database.sql.SetMaxOpenConns(1)
	f.run("SET enable_parallel_hash = on")
	// Observe the setting inside the actual page query without depending on a particular
	// PostgreSQL plan or forcing a shared-memory failure on the test server.
	f.run(`CREATE TEMP VIEW scenes AS SELECT * FROM public.scenes
		WHERE 'off' = current_setting('enable_parallel_hash') OR '0' = current_setting('max_parallel_workers_per_gather')`)
	f.run(`CREATE TEMP VIEW entity_search_names AS SELECT * FROM public.entity_search_names
		WHERE 'off' = current_setting('enable_parallel_hash') OR '0' = current_setting('max_parallel_workers_per_gather')`)
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	checkRestored := func() {
		t.Helper()
		var setting string
		if err := f.database.sql.QueryRowContext(ctx, "SHOW enable_parallel_hash").Scan(&setting); err != nil || setting != "on" {
			t.Fatalf("after search: enable_parallel_hash=%q, err=%v", setting, err)
		}
	}
	for _, tc := range []struct {
		kinds   []DiscoveryKind
		perKind int
	}{
		{[]DiscoveryKind{DiscoveryScene}, 0},
		{[]DiscoveryKind{DiscoveryStudio}, 0},
		{[]DiscoveryKind{DiscoveryPerformer, DiscoveryStudio}, 6},
		{[]DiscoveryKind{DiscoveryScene, DiscoveryStudio}, 0},
		{[]DiscoveryKind{DiscoveryScene, DiscoveryStudio}, 6},
		{nil, 0},
	} {
		page, err := f.database.SearchCatalog(ctx, SearchCatalogParams{
			LibraryID: defaultLibraryID, Kinds: tc.kinds, Query: "harbor", Limit: 10,
			PerKindLimit: tc.perKind, Category: contentcategory.All,
		})
		if err != nil {
			t.Fatal(err)
		}
		foundScene, foundAlias := false, false
		for _, item := range page.Items {
			foundScene = foundScene || item.ID == "scene-a"
			foundAlias = foundAlias || (item.ID == "studio-a" && item.MatchedAlias == "Harbor")
		}
		wantScene := tc.kinds == nil || slices.Contains(tc.kinds, DiscoveryScene)
		wantAlias := tc.kinds == nil || slices.Contains(tc.kinds, DiscoveryStudio)
		if foundScene != wantScene || foundAlias != wantAlias {
			t.Fatalf("search %+v: unexpected scene or matched alias: %+v", tc, page.Items)
		}
		checkRestored()
	}

	// Simulate a server-side cancellation without a timing-sensitive timeout.
	f.run(`CREATE FUNCTION pg_temp.cancel_search() RETURNS boolean LANGUAGE plpgsql AS $$
		BEGIN RAISE query_canceled USING MESSAGE = 'test search canceled'; END $$`)
	f.run(`CREATE OR REPLACE TEMP VIEW scenes AS SELECT * FROM public.scenes WHERE pg_temp.cancel_search()`)
	f.run(`CREATE OR REPLACE TEMP VIEW entity_search_names AS SELECT * FROM public.entity_search_names WHERE pg_temp.cancel_search()`)
	for _, kind := range []DiscoveryKind{DiscoveryScene, DiscoveryStudio} {
		_, err := f.database.SearchCatalog(ctx, SearchCatalogParams{
			LibraryID: defaultLibraryID, Kinds: []DiscoveryKind{kind}, Query: "harbor",
			Limit: 10, Category: contentcategory.All,
		})
		if err == nil || !strings.Contains(err.Error(), "test search canceled") {
			t.Fatalf("%s: expected canceled search, got %v", kind, err)
		}
		checkRestored()
	}
}

func TestSortedPrefixSearchKeepsTheGuardAcrossPages(t *testing.T) {
	t.Parallel()
	f := newSearchInternalFixture(t)
	f.scene("a", "Harbor dawn")
	f.scene("b", "Harbor dusk")
	f.documents()
	f.database.sql.SetMaxOpenConns(1)
	f.run("SET enable_parallel_hash = on")
	f.run(`CREATE TEMP VIEW scenes AS SELECT * FROM public.scenes
		WHERE 'off' = current_setting('enable_parallel_hash') OR '0' = current_setting('max_parallel_workers_per_gather')`)
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	params := SearchCatalogParams{
		LibraryID: defaultLibraryID, Kinds: []DiscoveryKind{DiscoveryScene}, Query: "harbor",
		QueryMode: "prefix", Sort: "name", Limit: 1, Category: contentcategory.All,
	}
	for _, id := range []string{"a", "b"} {
		page, err := f.database.SearchCatalog(ctx, params)
		if err != nil || len(page.Items) != 1 || page.Items[0].ID != id {
			t.Fatalf("page for %q: %+v, err=%v", id, page.Items, err)
		}
		item := page.Items[0]
		params.HasCursor, params.AfterKind, params.AfterValue, params.AfterID = true, item.Kind, item.SortValue, item.ID
	}
}

func TestSceneListTextSearchRetriesTheCountAndPageTogether(t *testing.T) {
	t.Parallel()
	t.Run("all", func(t *testing.T) { checkSceneListSearchRetry(t, "") })
	t.Run("stored scenes", func(t *testing.T) { checkSceneListSearchRetry(t, "scene") })
}

func checkSceneListSearchRetry(t *testing.T, contentType string) {
	t.Helper()
	f := newSearchInternalFixture(t)
	f.scene("scene-a", "Harbor dawn")
	if contentType != "" {
		// The same search matches a film. Only the stored scene should survive.
		f.scene("film-b", "Harbor dusk")
		f.run(`UPDATE scenes SET content_type_override = 'scene' WHERE id = 'scene-a'`)
		f.run(`UPDATE scenes SET content_type_override = 'film' WHERE id = 'film-b'`)
		if err := f.database.MaintainBrowsePages(f.ctx); err != nil {
			t.Fatal(err)
		}
		var stored bool
		if err := f.database.sql.QueryRowContext(f.ctx, `SELECT EXISTS (
			SELECT 1 FROM browse_page_members WHERE kind='scene' AND id='scene-a')`).Scan(&stored); err != nil || !stored {
			t.Fatalf("scene membership missing before search: %v", err)
		}
	}
	f.documents()
	f.database.sql.SetMaxOpenConns(1)
	f.run("SET enable_parallel_hash = on")
	f.run("SET max_parallel_workers_per_gather = 2")
	f.run("SET plan_cache_mode = force_generic_plan")
	f.run("CREATE TEMP SEQUENCE attempts")
	f.run(`CREATE FUNCTION pg_temp.check_search() RETURNS boolean LANGUAGE plpgsql AS $$
		BEGIN
			IF nextval('pg_temp.attempts') = 1 THEN
				IF current_setting('enable_parallel_hash') <> 'off' THEN
					RAISE EXCEPTION 'unguarded count';
				END IF;
				RAISE EXCEPTION USING ERRCODE = '53100', MESSAGE = 'could not resize shared memory segment';
			END IF;
			RETURN current_setting('max_parallel_workers_per_gather') = '0'
				AND current_setting('plan_cache_mode') = 'force_custom_plan';
		END $$`)
	f.run(`CREATE TEMP VIEW scene_search_documents AS SELECT * FROM public.scene_search_documents WHERE pg_temp.check_search()`)
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	page, err := f.database.ListScenesPage(ctx, ListScenesPageParams{
		LibraryID: defaultLibraryID, Query: "harbor", ContentType: contentType, Limit: 10, Category: contentcategory.All,
	})
	if err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != "scene-a" {
		t.Fatalf("scene list: %+v, err=%v", page, err)
	}
	var workers, mode, hash string
	if err := f.database.sql.QueryRowContext(ctx, `SELECT current_setting('max_parallel_workers_per_gather'),
		current_setting('plan_cache_mode'), current_setting('enable_parallel_hash')`).Scan(&workers, &mode, &hash); err != nil {
		t.Fatal(err)
	}
	if workers != "2" || mode != "force_generic_plan" || hash != "on" {
		t.Fatalf("settings after scene list: workers=%s, mode=%s, hash=%s", workers, mode, hash)
	}
}

func TestSceneListTextWithPerformerKeepsSerialFilter(t *testing.T) {
	t.Parallel()
	f := newSearchInternalFixture(t)
	f.scene("scene-a", "Harbor dawn")
	f.entity("performer-a", "performer", "Avery")
	f.link("scene-a", "performer-a")
	f.documents()
	f.database.sql.SetMaxOpenConns(1)
	f.run("SET max_parallel_workers_per_gather = 2")
	f.run(`CREATE TEMP VIEW scene_search_documents AS SELECT * FROM public.scene_search_documents
		WHERE current_setting('max_parallel_workers_per_gather') = '0'`)
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	page, err := f.database.ListScenesPage(ctx, ListScenesPageParams{
		LibraryID: defaultLibraryID, Query: "harbor", PerformerIDs: []string{"performer-a"},
		Limit: 10, Category: contentcategory.All,
	})
	if err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != "scene-a" {
		t.Fatalf("filtered search: %+v, err=%v", page, err)
	}
}

func TestCatalogTextSearchGuardsIndividualMediaKinds(t *testing.T) {
	t.Parallel()
	f := newSearchInternalFixture(t)
	db, trace := tracedDatabase(t, f.database)
	for _, kind := range []DiscoveryKind{DiscoveryMarker, DiscoveryFile, DiscoveryFolder, DiscoveryImage, DiscoveryGallery} {
		trace.statements = nil
		_, err := db.SearchCatalog(f.ctx, SearchCatalogParams{
			LibraryID: defaultLibraryID, Query: "harbor", Kinds: []DiscoveryKind{kind}, Limit: 10,
		})
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		guarded := false
		for _, statement := range trace.statements {
			if statement.SQL == "SET LOCAL enable_parallel_hash = off" {
				guarded = true
			}
		}
		if !guarded {
			t.Errorf("%s search did not disable parallel hash", kind)
		}
	}
}

func TestCatalogSearchReplansWithoutWorkersAfterSharedMemoryExhaustion(t *testing.T) {
	t.Parallel()
	for _, kind := range []DiscoveryKind{DiscoveryPerformer, DiscoveryStudio} {
		t.Run(string(kind), func(t *testing.T) {
			checkCatalogSearchRetry(t, kind)
		})
	}
}

func checkCatalogSearchRetry(t *testing.T, kind DiscoveryKind) {
	t.Helper()
	f := newSearchInternalFixture(t)
	f.scene("scene-a", "Harbor dawn")
	f.entity(string(kind)+"-a", string(kind), "Harbor Studios")
	f.documents()
	f.database.sql.SetMaxOpenConns(1)
	f.run("SET max_parallel_workers_per_gather = 2")
	f.run("SET plan_cache_mode = force_generic_plan")
	// Require a new plan on the retry, and fail the first attempt on every
	// search. A sequence records attempts even if the transaction aborts.
	f.run("CREATE TEMP SEQUENCE attempts")
	f.run(`CREATE FUNCTION pg_temp.check_workers() RETURNS boolean LANGUAGE plpgsql AS $$
		BEGIN
			PERFORM nextval('pg_temp.attempts');
			IF current_setting('max_parallel_workers_per_gather') <> '0' THEN
				RAISE EXCEPTION USING ERRCODE = '53100', MESSAGE = 'could not resize shared memory segment';
			END IF;
			RETURN current_setting('plan_cache_mode') = 'force_custom_plan';
		END $$`)
	f.run(`CREATE TEMP VIEW scenes AS SELECT * FROM public.scenes WHERE pg_temp.check_workers()`)
	f.run(`CREATE TEMP VIEW entity_search_names AS SELECT * FROM public.entity_search_names WHERE pg_temp.check_workers()`)
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	params := SearchCatalogParams{
		LibraryID: defaultLibraryID, Kinds: []DiscoveryKind{kind}, Query: "harbor",
		Limit: 10, Category: contentcategory.All,
	}
	for range 2 {
		page, err := f.database.SearchCatalog(ctx, params)
		if err != nil || len(page.Items) != 1 || page.Items[0].ID != string(kind)+"-a" {
			t.Fatalf("serial retry: %+v, err=%v", page.Items, err)
		}
	}
	// A second failure must reach the caller, even if it has the same SQLSTATE.
	f.run(`CREATE OR REPLACE FUNCTION pg_temp.check_workers() RETURNS boolean LANGUAGE plpgsql AS $$
		BEGIN
			PERFORM nextval('pg_temp.attempts');
			RAISE EXCEPTION USING ERRCODE = '53100', MESSAGE = 'shared memory segment still unavailable';
		END $$`)
	if _, err := f.database.SearchCatalog(ctx, params); err == nil || !strings.Contains(err.Error(), "still unavailable") {
		t.Fatalf("expected the second failure to be returned, got %v", err)
	}
	var attempts int
	var mode, workers string
	if err := f.database.sql.QueryRowContext(ctx, `SELECT last_value, current_setting('plan_cache_mode'),
		current_setting('max_parallel_workers_per_gather') FROM pg_temp.attempts`).Scan(&attempts, &mode, &workers); err != nil {
		t.Fatal(err)
	}
	if attempts != 6 || mode != "force_generic_plan" || workers != "2" {
		t.Fatalf("attempts=%d, plan=%s, workers=%s", attempts, mode, workers)
	}
}

func TestSearchSharedMemoryExhausted(t *testing.T) {
	for _, code := range []string{"53100", "53200"} {
		if !searchSharedMemoryExhausted(fmt.Errorf("query: %w", &pgconn.PgError{Code: code, File: "dsm_impl.c"})) {
			t.Fatalf("missed a localized shared memory error %s", code)
		}
	}
	if searchSharedMemoryExhausted(&pgconn.PgError{Code: "53100", Message: "could not extend file"}) ||
		searchSharedMemoryExhausted(&pgconn.PgError{Code: "53200", File: "mcxt.c"}) ||
		searchSharedMemoryExhausted(&pgconn.PgError{Code: "57014", Message: "shared memory segment"}) {
		t.Fatal("unexpected retry for full disk or canceled query")
	}
}

// searchInternalFixture writes rows directly, with the triggers on.
type searchInternalFixture struct {
	t        *testing.T
	ctx      context.Context
	database *Database
}

func newSearchInternalFixture(t *testing.T) *searchInternalFixture {
	t.Helper()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := database.AwaitSearchMatching(ctx); err != nil {
		t.Fatal(err)
	}
	// A search on a busy machine still reads its own writes; the tests of the limit set their own.
	database.searchReads.total = time.Hour
	return &searchInternalFixture{t: t, ctx: ctx, database: database}
}

func (fixture *searchInternalFixture) run(query string, args ...any) {
	fixture.t.Helper()
	if _, err := fixture.database.sql.ExecContext(fixture.ctx, fixture.database.bind(query), args...); err != nil {
		fixture.t.Fatalf("%s: %v", query, err)
	}
}

func (fixture *searchInternalFixture) scene(id, title string) {
	fixture.t.Helper()
	now := formatTime(time.Now().UTC())
	fixture.run(`INSERT INTO scenes (id,library_id,title,created_at,updated_at) VALUES (?,?,?,?,?)`, id, defaultLibraryID, title, now, now)
}

func (fixture *searchInternalFixture) entity(id, kind, name string) {
	fixture.t.Helper()
	now := formatTime(time.Now().UTC())
	fixture.run(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,description,created_at,updated_at)
		VALUES (?,?,?,?,?,'',?,?)`, id, defaultLibraryID, kind, name, strings.ToLower(name), now, now)
}

func (fixture *searchInternalFixture) link(sceneID, entityID string) {
	fixture.t.Helper()
	fixture.run(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,0)`, sceneID, entityID)
}

func (fixture *searchInternalFixture) search(params SearchCatalogParams) []string {
	fixture.t.Helper()
	params.LibraryID, params.Limit = defaultLibraryID, 50
	if len(params.Kinds) == 0 {
		params.Kinds = []DiscoveryKind{DiscoveryScene}
	}
	page, err := fixture.database.SearchCatalog(fixture.ctx, params)
	if err != nil {
		fixture.t.Fatalf("search %q: %v", params.Query, err)
	}
	ids := []string{}
	for _, item := range page.Items {
		ids = append(ids, item.ID)
	}
	return ids
}

func (fixture *searchInternalFixture) documents() map[string]string {
	fixture.t.Helper()
	if _, err := fixture.database.RefreshSearchDocuments(fixture.ctx, 10); err != nil {
		fixture.t.Fatal(err)
	}
	rows, err := fixture.database.sql.QueryContext(fixture.ctx, `SELECT scene_id, concat_ws('|', title, people, studio, tags,
		code, files, details, document) FROM scene_search_documents UNION ALL SELECT entity_id, concat_ws('|', name, aliases, document)
		FROM entity_search_names`)
	if err != nil {
		fixture.t.Fatal(err)
	}
	defer rows.Close()
	documents := map[string]string{}
	for rows.Next() {
		var id, document string
		if err := rows.Scan(&id, &document); err != nil {
			fixture.t.Fatal(err)
		}
		documents[id] = document
	}
	return documents
}

// Go's fold is the database's, so the alias a result shows is the one the database matched.
func TestSearchFoldMatchesTheDatabaseFold(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	for _, value := range []string{"Chloé  Lamour", "ÉMILIE O'Brien", "Don’t Stop!", "Scene_Name.2024-[1080p]",
		"Straße & Mädchen", "ABC-123", "Ангелина Иванова", "東京 ホット", "A.J. Applegate", " Rock\\Roll/Path ",
		"Søren Þór Œuvre", "Ｆｕｌｌ ﬁne", "Nguyễn Dương", "Łódź “quoted” — dash…", "tab\tnew\nline", ""} {
		var folded string
		if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT velvet_search_fold($1)`, value).Scan(&folded); err != nil {
			t.Fatal(err)
		}
		if got := searchFold(value); got != folded {
			t.Errorf("searchFold(%q) = %q, the database folds %q", value, got, folded)
		}
	}
}

// A content category keeps the scenes it lists and the performers and studios with such a scene;
// tags are not filtered by category.
func TestCatalogSearchKeepsTheContentCategory(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.scene("scene-straight", "Coast Lights")
	fixture.scene("scene-gay", "Coast Lights")
	fixture.entity("performer-straight", "performer", "Coast Performer")
	fixture.entity("performer-gay", "performer", "Coast Performer")
	fixture.entity("tag-any", "tag", "coast")
	straight, gay := int64(contentcategory.Straight.Bit()), int64(contentcategory.Gay.Bit())
	fixture.run(`UPDATE scenes SET content_categories=? WHERE id='scene-straight'`, straight)
	fixture.run(`UPDATE scenes SET content_categories=? WHERE id='scene-gay'`, gay)
	fixture.run(`UPDATE catalog_entities SET content_choices=? WHERE id='performer-straight'`, contentChoiceBit(straight, 0))
	fixture.run(`UPDATE catalog_entities SET content_choices=? WHERE id='performer-gay'`, contentChoiceBit(gay, 0))
	got := fixture.search(SearchCatalogParams{Query: "coast", Category: contentcategory.Straight,
		Kinds: []DiscoveryKind{DiscoveryScene, DiscoveryPerformer, DiscoveryTag}})
	slices.Sort(got)
	if want := []string{"performer-straight", "scene-straight", "tag-any"}; !slices.Equal(got, want) {
		t.Fatalf("straight: %v, want %v", got, want)
	}
	if got := fixture.search(SearchCatalogParams{Query: "coast"}); len(got) != 2 {
		t.Fatalf("all categories: %v", got)
	}
}

// A merged-away scene is not a result; its media and links move to the canonical scene's document.
func TestCatalogSearchFollowsSceneMerges(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.scene("scene-canonical", "Harbor")
	fixture.scene("scene-source", "Harbor Duplicate")
	fixture.entity("performer-source", "performer", "Talia Moreau")
	fixture.link("scene-source", "performer-source")
	now := formatTime(time.Now().UTC())
	fixture.run(`INSERT INTO media_blobs (id,sha256,size_bytes,created_at) VALUES ('blob-source',?,1,?)`, strings.Repeat("f", 64), now)
	fixture.run(`INSERT INTO library_sources (id,name,name_key,kind,locator,locator_hash,enabled,created_at,updated_at)
		VALUES ('source','Source','source','filesystem','/media','media',TRUE,?,?)`, now, now)
	fixture.run(`INSERT INTO file_locations (id,library_id,source_id,blob_id,relative_path,path_hash,size_bytes,modified_at,
		observed_at,created_at,updated_at) VALUES ('location-source',?,'source','blob-source','incoming/Harbor.Remaster.mkv','h',1,?,?,?,?)`,
		defaultLibraryID, now, now, now, now)
	fixture.run(`INSERT INTO editions (id,scene_id,position,name,created_at) VALUES ('edition-source','scene-source',0,'',?)`, now)
	fixture.run(`INSERT INTO presentations (id,edition_id,position,kind,projection,horizontal_fov,vertical_fov,stereo_layout,
		eye_order,lens_profile,flat_view_mode,created_at) VALUES ('presentation-source','edition-source',0,'video','flat',0,0,'mono','','','',?)`, now)
	fixture.run(`INSERT INTO renditions (id,presentation_id,blob_id,position,label,container,video_codec,audio_codec,width,height,
		bitrate,duration_ms,created_at) VALUES ('rendition-source','presentation-source','blob-source',0,'','mkv','h264','aac',1,1,1,1,?)`, now)
	if got := fixture.search(SearchCatalogParams{Query: "remaster moreau"}); !slices.Equal(got, []string{"scene-source"}) {
		t.Fatalf("before the merge: %v", got)
	}
	tx, err := fixture.database.sql.BeginTx(fixture.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.mergeSceneIdentityTx(fixture.ctx, tx, "scene-source", "scene-canonical", "stashdb", "id"); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := fixture.search(SearchCatalogParams{Query: "remaster moreau"}); !slices.Equal(got, []string{"scene-canonical"}) {
		t.Fatalf("after the merge: %v", got)
	}
	fixture.run(`UPDATE file_locations SET relative_path='incoming/Harbor.Final.mkv' WHERE id='location-source'`)
	if got := fixture.search(SearchCatalogParams{Query: "final"}); !slices.Equal(got, []string{"scene-canonical"}) {
		t.Fatalf("a renamed file: %v", got)
	}
	fixture.run(`DELETE FROM renditions WHERE id='rendition-source'`)
	if got := fixture.search(SearchCatalogParams{Query: "final"}); len(got) != 0 {
		t.Fatalf("a removed rendition's file: %v", got)
	}
}

// The migration fills the documents of a populated database exactly as the triggers keep them.
func TestSceneSearchMigrationFillsAPopulatedDatabase(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	for index := range 40 {
		fixture.scene(fmt.Sprintf("scene-%02d", index), fmt.Sprintf("Scene %02d Café", index))
	}
	fixture.entity("performer-a", "performer", "Noor Haddad")
	fixture.entity("studio-a", "studio", "Riverside")
	fixture.entity("tag-a", "tag", "outdoor")
	now := formatTime(time.Now().UTC())
	fixture.run(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,
		evidence_json,confidence,authority,observed_at,created_at) VALUES ('claim-a','performer-a','aliases','["Nora H","Nunu"]',
		'test','1','{}',1,100,?,?)`, now, now)
	fixture.run(`INSERT INTO metadata_overrides (id,entity_id,field_name,value_json,actor,active_key,created_at,cleared_by)
		VALUES ('override-a','studio-a','aliases','"River Side\nRS"','admin','active',?,'')`, now)
	fixture.run(`INSERT INTO scene_metadata_overrides (scene_id,field_name,value_json,updated_at) VALUES ('scene-03','studioCode','"RS-77"',?)`, now)
	fixture.run(`INSERT INTO scene_metadata_overrides (scene_id,field_name,value_json,updated_at)
		VALUES ('scene-05','description','"Dawn over the Lighthouse"',?)`, now)
	for index := range 40 {
		for _, entity := range []string{"performer-a", "studio-a", "tag-a"}[:index%4] {
			fixture.link(fmt.Sprintf("scene-%02d", index), entity)
		}
	}
	before := fixture.documents()
	if len(before) != 43 || !strings.Contains(before["scene-03"], "noor haddad nora h nunu|riverside river side rs|outdoor|rs 77 rs77") ||
		!strings.Contains(before["scene-05"], "|dawn over the lighthouse|") {
		t.Fatalf("documents before the upgrade: %d %q %q", len(before), before["scene-03"], before["scene-05"])
	}
	removeSceneSearchForUpgrade(t, fixture.ctx, fixture.database)
	if err := migrate(fixture.ctx, fixture.database); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.prepareSearchMatching(fixture.ctx); err != nil {
		t.Fatal(err)
	}
	after := fixture.documents()
	if len(after) != len(before) {
		t.Fatalf("documents after the upgrade: %d, want %d", len(after), len(before))
	}
	for id, document := range before {
		if after[id] != document {
			t.Errorf("%s: migrated %q, triggers wrote %q", id, after[id], document)
		}
	}
	if got := fixture.search(SearchCatalogParams{Query: "nunu rs77"}); !slices.Equal(got, []string{"scene-03"}) {
		t.Fatalf("search after the upgrade: %v", got)
	}
	if got := fixture.search(SearchCatalogParams{Query: "lighthouse"}); !slices.Equal(got, []string{"scene-05"}) {
		t.Fatalf("description search after the upgrade: %v", got)
	}
}

// file gives a scene one file at relativePath, with the triggers on.
func (fixture *searchInternalFixture) file(sceneID, relativePath string) {
	fixture.t.Helper()
	now := formatTime(time.Now().UTC())
	fixture.run(`INSERT INTO library_sources (id,name,name_key,kind,locator,locator_hash,enabled,created_at,updated_at)
		VALUES ('search-source','Search','search','filesystem','/search','search',TRUE,?,?) ON CONFLICT DO NOTHING`, now, now)
	fixture.run(`INSERT INTO media_blobs (id,sha256,size_bytes,created_at) VALUES (?,?,1000,?)`, "b"+sceneID,
		fmt.Sprintf("%064x", len(sceneID)*7919+int(sceneID[len(sceneID)-1])), now)
	fixture.run(`INSERT INTO editions (id,scene_id,position,name,created_at) VALUES (?,?,0,'',?)`, "e"+sceneID, sceneID, now)
	fixture.run(`INSERT INTO presentations (id,edition_id,position,kind,projection,horizontal_fov,vertical_fov,stereo_layout,
		eye_order,lens_profile,flat_view_mode,created_at) VALUES (?,?,0,'video','flat',0,0,'mono','','','',?)`, "q"+sceneID, "e"+sceneID, now)
	fixture.run(`INSERT INTO renditions (id,presentation_id,blob_id,position,label,container,video_codec,audio_codec,width,height,
		bitrate,duration_ms,created_at) VALUES (?,?,?,0,'','mp4','h264','aac',1920,1080,1,60000,?)`, "r"+sceneID, "q"+sceneID,
		"b"+sceneID, now)
	fixture.run(`INSERT INTO file_locations (id,library_id,source_id,blob_id,relative_path,path_hash,size_bytes,modified_at,
		observed_at,created_at,updated_at) VALUES (?,?,'search-source',?,?,?,1000,?,?,?,?)`, "l"+sceneID, defaultLibraryID,
		"b"+sceneID, relativePath, sceneID, now, now, now, now)
}

// describe sets a scene's description override.
func (fixture *searchInternalFixture) describe(sceneID, description string) {
	fixture.t.Helper()
	encoded, _ := json.Marshal(description)
	fixture.run(`INSERT INTO scene_metadata_overrides (scene_id,field_name,value_json,updated_at) VALUES (?,'description',?,?)
		ON CONFLICT (scene_id,field_name) DO UPDATE SET value_json=EXCLUDED.value_json`, sceneID, string(encoded),
		formatTime(time.Now().UTC()))
}

// A description is searched at the lowest weight: a scene found only by its description ranks below
// a match in any other field, even the weakest file name match.
func TestCatalogSearchRanksDescriptionsLast(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	for _, id := range []string{"by-title", "by-people", "by-studio", "by-tag", "by-file", "by-description", "by-exact-description"} {
		fixture.scene(id, "Untitled "+strings.TrimPrefix(id, "by-"))
	}
	fixture.run(`UPDATE scenes SET title='Night harbor walk' WHERE id='by-title'`)
	fixture.entity("performer-h", "performer", "Ines harbor")
	fixture.entity("studio-h", "studio", "North harbor Films")
	fixture.entity("tag-h", "tag", "old harbor")
	fixture.link("by-people", "performer-h")
	fixture.link("by-studio", "studio-h")
	fixture.link("by-tag", "tag-h")
	// Only a substring of a file name: the weakest match a file gives.
	fixture.file("by-file", "incoming/myharbor_01.mp4")
	fixture.describe("by-description", "Two friends walk along the harbor at dusk.")
	fixture.describe("by-exact-description", "Harbor")
	if _, err := fixture.database.RefreshSearchDocuments(fixture.ctx, 10); err != nil {
		t.Fatal(err)
	}
	got := fixture.search(SearchCatalogParams{Query: "harbor", Sort: "relevance"})
	if len(got) != 7 {
		t.Fatalf("harbor matched %v, want 7 scenes", got)
	}
	if last := got[5:]; !slices.Contains(last, "by-description") || !slices.Contains(last, "by-exact-description") {
		t.Fatalf("description matches did not rank last: %v", got)
	}
}

// Description writes only queue their scene; the document changes when the queue drains, and a
// search drains it first, so it reads its own writes.
func TestCatalogSearchFindsAnEditedDescriptionAfterTheQueueDrains(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.scene("scene-a", "Coast")
	fixture.describe("scene-a", "A lighthouse at dawn")
	if got := fixture.search(SearchCatalogParams{Query: "lighthouse"}); !slices.Equal(got, []string{"scene-a"}) {
		t.Fatalf("description search: %v", got)
	}
	fixture.describe("scene-a", "A marina at noon")
	var details string
	var queued int
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT details, (SELECT COUNT(*) FROM scene_search_dirty
		WHERE scene_id='scene-a') FROM scene_search_documents WHERE scene_id='scene-a'`).Scan(&details, &queued); err != nil {
		t.Fatal(err)
	}
	if details != "a lighthouse at dawn" || queued == 0 {
		t.Fatalf("the write refreshed its document (%q) or queued nothing (%d)", details, queued)
	}
	if _, err := fixture.database.RefreshSearchDocuments(fixture.ctx, 10); err != nil {
		t.Fatal(err)
	}
	if got := fixture.search(SearchCatalogParams{Query: "marina"}); !slices.Equal(got, []string{"scene-a"}) {
		t.Fatalf("edited description: %v", got)
	}
	if got := fixture.search(SearchCatalogParams{Query: "lighthouse"}); len(got) != 0 {
		t.Fatalf("the replaced description still matches: %v", got)
	}
	// An empty override hides the description.
	fixture.describe("scene-a", "")
	if got := fixture.search(SearchCatalogParams{Query: "marina"}); len(got) != 0 {
		t.Fatalf("an emptied description still matches: %v", got)
	}
}

// A role that may not create pg_trgm still searches, by substring only, and says why once.
func TestCatalogSearchWorksWithoutTrigramSupport(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.scene("scene-a", "Kowalski Coast")
	fixture.run(`DROP EXTENSION pg_trgm CASCADE`)
	role := fmt.Sprintf("search_reader_%d", time.Now().UnixNano())
	var database string
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT current_database()`).Scan(&database); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE ROLE ` + role + ` LOGIN PASSWORD 'reader' NOSUPERUSER`,
		`REVOKE CREATE ON DATABASE "` + database + `" FROM PUBLIC`,
		`GRANT CONNECT ON DATABASE "` + database + `" TO ` + role,
		`GRANT USAGE ON SCHEMA public TO ` + role,
		`GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO ` + role,
	} {
		fixture.run(statement)
	}
	t.Cleanup(func() {
		_, _ = fixture.database.sql.ExecContext(context.Background(), `DROP OWNED BY `+role)
		_, _ = fixture.database.sql.ExecContext(context.Background(), `DROP ROLE `+role)
	})
	dsn, err := url.Parse(fixture.database.dsn)
	if err != nil {
		t.Fatal(err)
	}
	dsn.User = url.UserPassword(role, "reader")
	reader, err := openDatabase(fixture.ctx, Config{DSN: dsn.String()})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := reader.prepareSearchMatching(fixture.ctx); err != nil {
		t.Fatalf("a role without CREATE failed to start: %v", err)
	}
	if reader.searchTrigram.Load() || !reader.searchTrigramLogged.Load() {
		t.Fatalf("trigram %v, logged %v", reader.searchTrigram.Load(), reader.searchTrigramLogged.Load())
	}
	for query, want := range map[string]int{"kowalski coast": 1, "kowalsky": 0} {
		page, err := reader.SearchCatalog(fixture.ctx, SearchCatalogParams{LibraryID: defaultLibraryID, Query: query,
			Kinds: []DiscoveryKind{DiscoveryScene, DiscoveryPerformer}, Limit: 10})
		if err != nil || len(page.Items) != want {
			t.Fatalf("%q without trigrams: %+v %v", query, page.Items, err)
		}
	}
}

// A database owner that is not a superuser installs pg_trgm itself, as a trusted extension.
func TestANonSuperuserOwnerInstallsTrigramSupport(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	role, name := "search_owner_"+suffix, "search_owner_db_"+suffix
	fixture.run(`CREATE ROLE ` + role + ` LOGIN PASSWORD 'owner' NOSUPERUSER NOCREATEDB NOCREATEROLE`)
	fixture.run(`CREATE DATABASE ` + name + ` OWNER ` + role)
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = fixture.database.sql.ExecContext(ctx, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
		_, _ = fixture.database.sql.ExecContext(ctx, `DROP ROLE IF EXISTS `+role)
	})
	dsn, err := url.Parse(fixture.database.dsn)
	if err != nil {
		t.Fatal(err)
	}
	dsn.User, dsn.Path = url.UserPassword(role, "owner"), "/"+name
	owner, err := Open(fixture.ctx, Config{DSN: dsn.String()})
	if err != nil {
		t.Fatalf("open as the database owner: %v", err)
	}
	if err := owner.AwaitSearchMatching(fixture.ctx); err != nil {
		t.Fatal(err)
	}
	trigram := owner.searchTrigram.Load()
	_ = owner.Close()
	if !trigram {
		t.Fatal("a non-superuser database owner did not get trigram matching")
	}
}

// A kind change moves an entity's name to another field of its scenes' documents.
func TestSceneDocumentsFollowAnEntityKindChange(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.scene("scene-a", "Coast")
	fixture.entity("entity-a", "tag", "Marlowe")
	fixture.link("scene-a", "entity-a")
	fixture.run(`UPDATE catalog_entities SET kind='performer' WHERE id='entity-a'`)
	if _, err := fixture.database.RefreshSearchDocuments(fixture.ctx, 10); err != nil {
		t.Fatal(err)
	}
	var people, tags string
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT people, tags FROM scene_search_documents
		WHERE scene_id='scene-a'`).Scan(&people, &tags); err != nil {
		t.Fatal(err)
	}
	if people != "marlowe" || tags != "" {
		t.Fatalf("after the kind change: people %q, tags %q", people, tags)
	}
}

// A later page keeps the first page's corrections even when the known words change between them.
func TestCatalogSearchCursorKeepsItsCorrections(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	for index := range 3 {
		fixture.scene(fmt.Sprintf("scene-%d", index), "Foxtrot Harbor")
	}
	if _, err := fixture.database.RefreshSearchDocuments(fixture.ctx, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.RefreshSearchWords(fixture.ctx); err != nil {
		t.Fatal(err)
	}
	first, err := fixture.database.SearchCatalog(fixture.ctx, SearchCatalogParams{LibraryID: defaultLibraryID,
		Query: "foxtrott", Kinds: []DiscoveryKind{DiscoveryScene}, Limit: 1})
	if err != nil || len(first.Items) != 1 || len(first.Corrections["foxtrott"]) == 0 {
		t.Fatalf("first page: %+v %v", first, err)
	}
	// A new word that starts with the typed word would stop the correction on a fresh lookup.
	fixture.run(`INSERT INTO search_words (word) VALUES ('foxtrotter')`)
	fixture.run(`INSERT INTO search_words (word) VALUES ('foxtrottest')`)
	last := first.Items[0]
	second, err := fixture.database.SearchCatalog(fixture.ctx, SearchCatalogParams{LibraryID: defaultLibraryID,
		Query: "foxtrott", Kinds: []DiscoveryKind{DiscoveryScene}, Limit: 5, HasCursor: true, AfterScore: last.Score,
		AfterValue: last.SortValue, AfterKind: last.Kind, AfterID: last.ID, Corrections: first.Corrections})
	if err != nil || len(second.Items) != 2 {
		t.Fatalf("second page: %+v %v", second, err)
	}
}

// A database cloned from a prepared template needs no preparation: Open finds the indexes and
// every wait returns at once, with matching on.
func TestSearchMatchingIsReadyAtOnceOnAPreparedDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if database.stopSearchMatching != nil {
		t.Fatal("a prepared database started a preparation")
	}
	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := database.AwaitSearchMatching(waitCtx); err != nil || !database.searchTrigram.Load() {
		t.Fatalf("await %v, trigram %v", err, database.searchTrigram.Load())
	}
}

// A preparation on a new database builds the indexes on a connection of its own, never one of the
// request pool, so a request never waits for an index build.
func TestSearchMatchingPreparesOutsideTheRequestPool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: emptyTestDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := database.AwaitSearchMatching(ctx); err != nil || !database.searchTrigram.Load() {
		t.Fatalf("await %v, trigram %v", err, database.searchTrigram.Load())
	}
	if used := database.searchSetup.Stats().OpenConnections + int(database.searchSetup.Stats().MaxIdleClosed); used == 0 {
		t.Fatal("the preparation did not use its own connection")
	}
}

// The searched description is the one scene detail shows: an override, else the best assisted
// claim, else the best of each provider's latest non-empty description.
func TestCatalogSearchDescriptionFollowsResolution(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.scene("scene-a", "Coast")
	now := formatTime(time.Now().UTC())
	fixture.run(`INSERT INTO metadata_providers (id,library_id,provider_key,name,provider_version,endpoint,secret_reference,
		allowed_fields_json,enabled,outbound_enabled,include_drafts,include_fingerprints,timeout_ms,max_retries,max_result_bytes,
		created_at,updated_at) VALUES ('provider-a',?,'search-test','Search test','1','','','["details"]',TRUE,FALSE,FALSE,FALSE,
		1000,0,1000,?,?)`, defaultLibraryID, now, now)
	providerClaim := func(id, value, observed string) {
		encoded, _ := json.Marshal(value)
		fixture.run(`INSERT INTO scene_provider_metadata_claims (id,scene_id,provider_id,field_name,value_json,evidence_json,
			evidence_digest,confidence,authority,observed_at,created_at) VALUES (?,'scene-a','provider-a','details',?,'{}',?,1,100,?,?)`,
			id, string(encoded), id, observed, now)
	}
	expect := func(query string, found bool) {
		t.Helper()
		if got := fixture.search(SearchCatalogParams{Query: query}); (len(got) == 1) != found {
			t.Fatalf("%q matched %v, want found=%v", query, got, found)
		}
	}
	providerClaim("claim-old", "An orchard in spring", "2026-11-01T00:00:00Z")
	expect("orchard", true)
	// A provider clearing its description keeps the previous text in search, as scene detail does.
	providerClaim("claim-new", "  ", "2026-11-02T00:00:00Z")
	expect("orchard", true)
	// A later non-empty description replaces it in both search and scene detail.
	providerClaim("claim-newest", "A vineyard at harvest", "2026-11-03T00:00:00Z")
	expect("vineyard", true)
	expect("orchard", false)
	// The assisted claim's preview and job do not matter here, so foreign keys (and triggers) are
	// relaxed on one connection for its insert; the update that gives it its value runs normally.
	conn, err := fixture.database.sql.Conn(fixture.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{`SET session_replication_role = replica`, `INSERT INTO scene_metadata_claims (id,scene_id,
		field_name,value_json,provider,provider_version,evidence_json,evidence_digest,confidence,authority,preview_id,job_id,actor,
		created_at) VALUES ('assisted-a','scene-a','description','""','filename','1','{}','assisted-a',1,100,'preview','job','admin','` +
		now + `')`, `RESET session_replication_role`} {
		if _, err := conn.ExecContext(fixture.ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	_ = conn.Close()
	// An empty assisted description leaves the provider's.
	expect("vineyard", true)
	fixture.run(`UPDATE scene_metadata_claims SET value_json='"A meadow by the river"' WHERE id='assisted-a'`)
	expect("meadow", true)
	expect("vineyard", false)
	fixture.describe("scene-a", "A canyon at night")
	expect("canyon", true)
	expect("meadow", false)
	fixture.run(`DELETE FROM scene_metadata_overrides WHERE scene_id='scene-a' AND field_name='description'`)
	expect("meadow", true)
}

// A description holds long prose, so only full searches read it, and only for words of four letters
// or more; its words never become corrections, and each query word may match a different field.
func TestCatalogSearchKeepsDescriptionsToFullSearchWords(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.scene("scene-a", "Alpha Coast")
	fixture.scene("scene-b", "Bravo River")
	fixture.describe("scene-a", "Two friends find the lighthouse at dusk.")
	fixture.describe("scene-b", "Jenifer walks along the river.")
	fixture.entity("performer-j", "performer", "Jennifer Strand")
	fixture.link("scene-b", "performer-j")
	if got := fixture.search(SearchCatalogParams{Query: "lighthouse alpha"}); !slices.Equal(got, []string{"scene-a"}) {
		t.Fatalf("words in the description and the title: %v", got)
	}
	// "th" and "the" would match every description; they match names and titles only.
	for _, query := range []string{"th", "the", "two"} {
		if got := fixture.search(SearchCatalogParams{Query: query}); len(got) != 0 {
			t.Fatalf("%q matched descriptions: %v", query, got)
		}
	}
	typeahead := SearchCatalogParams{Query: "lighthouse", PerKindLimit: 6, Kinds: []DiscoveryKind{DiscoveryScene, DiscoveryPerformer}}
	if got := fixture.search(typeahead); len(got) != 0 {
		t.Fatalf("a typeahead matched a description: %v", got)
	}
	var known bool
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT EXISTS (SELECT 1 FROM search_words
		WHERE word IN ('lighthouse', 'jenifer'))`).Scan(&known); err != nil || known {
		t.Fatalf("description words became corrections: %v %v", known, err)
	}
	if _, err := fixture.database.RefreshSearchWords(fixture.ctx); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT EXISTS (SELECT 1 FROM search_words
		WHERE word IN ('lighthouse', 'jenifer'))`).Scan(&known); err != nil || known {
		t.Fatalf("description words reached the corrections after a drain: %v %v", known, err)
	}
}

// Deleting the description claim a scene's search used queues the scene again.
func TestCatalogSearchForgetsADeletedDescriptionClaim(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.scene("scene-a", "Coast")
	now := formatTime(time.Now().UTC())
	fixture.run(`INSERT INTO metadata_providers (id,library_id,provider_key,name,provider_version,endpoint,secret_reference,
		allowed_fields_json,enabled,outbound_enabled,include_drafts,include_fingerprints,timeout_ms,max_retries,max_result_bytes,
		created_at,updated_at) VALUES ('provider-a',?,'search-test','Search test','1','','','["details"]',TRUE,FALSE,FALSE,FALSE,
		1000,0,1000,?,?)`, defaultLibraryID, now, now)
	fixture.run(`INSERT INTO scene_provider_metadata_claims (id,scene_id,provider_id,field_name,value_json,evidence_json,
		evidence_digest,confidence,authority,observed_at,created_at) VALUES ('claim-a','scene-a','provider-a','description',
		'"An orchard in spring"','{}','claim-a',1,100,?,?)`, now, now)
	if got := fixture.search(SearchCatalogParams{Query: "orchard"}); !slices.Equal(got, []string{"scene-a"}) {
		t.Fatalf("provider description: %v", got)
	}
	fixture.run(`DELETE FROM scene_provider_metadata_claims WHERE id='claim-a'`)
	if got := fixture.search(SearchCatalogParams{Query: "orchard"}); len(got) != 0 {
		t.Fatalf("a deleted claim still matches: %v", got)
	}
}

// The description filter reads a scene's resolved description, with and without a query: present keeps
// the described scenes and missing the others.
func TestCatalogSearchFiltersScenesByDescription(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.scene("described", "Harbor walk")
	fixture.scene("emptied", "Harbor night")
	fixture.scene("plain", "Harbor day")
	fixture.describe("described", "Two friends walk along the water.")
	fixture.describe("emptied", "")
	if _, err := fixture.database.RefreshSearchDocuments(fixture.ctx, 10); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"", "harbor"} {
		if got := fixture.search(SearchCatalogParams{Query: query, DescriptionState: "present"}); !slices.Equal(got, []string{"described"}) {
			t.Errorf("query %q, present: %v", query, got)
		}
		got := fixture.search(SearchCatalogParams{Query: query, DescriptionState: "missing"})
		slices.Sort(got)
		if !slices.Equal(got, []string{"emptied", "plain"}) {
			t.Errorf("query %q, missing: %v", query, got)
		}
		if got := fixture.search(SearchCatalogParams{Query: query}); len(got) != 3 {
			t.Errorf("query %q, any: %v", query, got)
		}
	}
}

// A field without the term has no tier, so a score may skip it: with every tier, no term, and characters LIKE would read
// as wildcards, which a fold leaves in neither.
func TestSearchTierNeedsTheTermInTheField(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	var compared, different int
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, `WITH texts AS (SELECT DISTINCT COALESCE(velvet_search_fold(value), '') AS value FROM unnest(ARRAY[
			'', 'Harbor', 'harbor lane', 'The old harbor', 'Harborside', 'old harborside', 'Unharbored', 'har', '100% harbor', 'har_bor', 'a\b', 'Café Straße',
			'CAFE', '東京 harbor', '東京', 'İstanbul', 'istanbul', 'ΣΊΣΥΦΟΣ', 'o''harbor', 'x', '%', '_']) value)
		SELECT COUNT(*), COUNT(*) FILTER (WHERE velvet_search_tier(field.value, term.value)
			<> CASE WHEN strpos(field.value, term.value) > 0 THEN velvet_search_tier(field.value, term.value) ELSE 0 END)
		FROM texts field CROSS JOIN texts term`).Scan(&compared, &different); err != nil {
		t.Fatal(err)
	}
	if compared < 200 || different != 0 {
		t.Errorf("%d of %d tiers differ", different, compared)
	}
}

// A word scores by the best field that holds it, whichever that is. No field's score may be lost.
func TestCatalogSearchScoresEveryField(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	want := map[string]int64{"title": 1000, "people": 950, "code": 900, "studio": 700, "tags": 500, "files": 400, "details": 40,
		"name": 1000, "aliases": 900}
	sceneFields, performerFields := []string{"title", "people", "code", "studio", "tags", "files", "details"}, []string{"name", "aliases"}
	for _, field := range sceneFields {
		fixture.scene(field, "Evening")
	}
	for _, field := range performerFields {
		fixture.entity(field, "performer", "Evening "+field)
	}
	fixture.documents()
	// The documents are written as they are stored, so that one field holds the word and nothing else.
	for _, field := range sceneFields {
		document := "harbor"
		if field == "details" { // Descriptions are searched apart from the document.
			document = ""
		}
		fixture.run(`UPDATE scene_search_documents SET title='',people='',code='',studio='',tags='',files='',details='',document=? WHERE scene_id=?`, document, field)
		fixture.run(`UPDATE scene_search_documents SET `+field+`='harbor' WHERE scene_id=?`, field)
	}
	for _, field := range performerFields {
		fixture.run(`UPDATE entity_search_names SET name='',aliases='',document='harbor' WHERE entity_id=?`, field)
		fixture.run(`UPDATE entity_search_names SET `+field+`='harbor' WHERE entity_id=?`, field)
	}
	page, err := fixture.database.SearchCatalog(fixture.ctx, SearchCatalogParams{LibraryID: defaultLibraryID, Query: "harbor",
		Kinds: []DiscoveryKind{DiscoveryScene, DiscoveryPerformer}, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, item := range page.Items {
		got[item.ID] = item.Score
	}
	if !maps.Equal(got, want) {
		t.Errorf("scores %v, want %v", got, want)
	}
}

// Each word scores by itself, the whole text on top, and a mistyped word by the known word it stands for, at a share.
func TestCatalogSearchScoresSeveralAndCorrectedWords(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	stored := map[string]map[string]string{
		"apart":   {"title": "harbor", "tags": "old"},
		"phrase":  {"title": "old harbor"},
		"swapped": {"people": "harbor old"},
		"code":    {"code": "harbor"},
	}
	for id := range stored {
		fixture.scene(id, "Evening")
	}
	fixture.documents()
	for id, fields := range stored {
		fixture.run(`UPDATE scene_search_documents SET title=?,people=?,code=?,tags=?,studio='',files='',details='',document=? WHERE scene_id=?`,
			fields["title"], fields["people"], fields["code"], fields["tags"],
			strings.TrimSpace(fields["title"]+" "+fields["people"]+" "+fields["code"]+" "+fields["tags"]), id)
	}
	fixture.run(`INSERT INTO search_words (word) VALUES ('harbor') ON CONFLICT DO NOTHING`)
	for query, want := range map[string]map[string]int64{
		// apart: 1000 for the title, 500 for the tag. phrase: 950 and 900, and twice 1000. swapped: 902 and 855.
		"old harbor": {"apart": 1500, "phrase": 3850, "swapped": 1757},
		// 26 % of the score for "harbor".
		"harbr": {"apart": 260, "phrase": 234, "swapped": 234, "code": 234},
	} {
		page, err := fixture.database.SearchCatalog(fixture.ctx, SearchCatalogParams{LibraryID: defaultLibraryID, Query: query,
			Kinds: []DiscoveryKind{DiscoveryScene}, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]int64{}
		for _, item := range page.Items {
			got[item.ID] = item.Score
		}
		if !maps.Equal(got, want) {
			t.Errorf("%q: scores %v, want %v", query, got, want)
		}
	}
}
