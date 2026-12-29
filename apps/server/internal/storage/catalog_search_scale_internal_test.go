package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
)

// searchScaleFixture fills a library at a tenth of a very large one: every kind has thousands of rows, and
// "lantern" is in few of each. Blob IDs are random, as real ones are, so reading images in their order visits
// a page per image. Rows are written past the triggers.
func searchScaleFixture(t *testing.T, database *Database) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	const at, library = `'2026-01-01T00:00:00Z'`, `'` + defaultLibraryID + `'`
	// A name of two words, "Lantern" in one of 401.
	const name = `CASE WHEN i%401=7 THEN 'Lantern ' ELSE '' END||initcap(substr(md5('a'||i),1,5)||'q '||substr(md5('b'||i),1,6)||'z')`
	for _, statement := range []string{
		`SET LOCAL session_replication_role = replica`,
		`INSERT INTO library_sources (id,name,name_key,kind,locator,locator_hash,enabled,system_managed,created_at,updated_at)
			SELECT 'source-'||i,'Source '||i,'source '||i,'filesystem','/'||i,'h'||i,TRUE,i=2,` + at + `,` + at + ` FROM generate_series(1,3) i`,
		`INSERT INTO scenes (id,library_id,title,created_at,updated_at) SELECT 's'||i,` + library + `,` + name + `,` + at + `,` + at + `
			FROM generate_series(1,20000) i`,
		`INSERT INTO scene_markers (id,scene_id,title,start_ms,created_at,updated_at)
			SELECT 'm'||i,'s'||1+i%20000,` + name + `,i,` + at + `,` + at + ` FROM generate_series(1,36000) i`,
		`INSERT INTO catalog_images (id,library_id,blob_id,blob_sha256,identity_namespace,identity_key,title,description,width,height,
			created_at,updated_at) SELECT 'i'||i,` + library + `,md5('b'||i),md5(i||'')||md5(i||'x'),CASE WHEN i%4=0 THEN 'provider' ELSE 'sha256' END,
			CASE WHEN i%4=0 THEN 'provider-'||i ELSE md5(i||'')||md5(i||'x') END,` + name + `,'',1,1,` + at + `,` + at + `
			FROM generate_series(1,160000) i`,
		// One image in four is provider artwork in the managed source.
		`INSERT INTO file_locations (id,library_id,source_id,blob_id,relative_path,path_hash,size_bytes,modified_at,observed_at,created_at,
			updated_at) SELECT 'f'||i,` + library + `,CASE WHEN i%4=0 THEN 'source-2' ELSE 'source-1' END,md5('b'||i),'folder '||i%97||'/'||` + name + `||'.jpg',
			'h'||i,1,` + at + `,` + at + `,` + at + `,` + at + ` FROM generate_series(1,110000) i`,
		`INSERT INTO catalog_galleries (id,library_id,identity_namespace,identity_key,name,description,gallery_kind,origin_digest,created_at,
			updated_at,provider_content_role) SELECT 'g'||i,` + library + `,'test','g'||i,` + name + `,'',CASE WHEN i%4=0 THEN 'folder' ELSE 'provider' END,'',
			` + at + `,` + at + `,CASE WHEN i%4=1 THEN 'artwork' ELSE '' END FROM generate_series(1,32000) i`,
		`INSERT INTO scanner_folder_galleries (gallery_id,source_id,directory_path) SELECT 'g'||i,'source-1','folder '||i
			FROM generate_series(4,32000,4) i`,
		`INSERT INTO gallery_items (gallery_id,image_id,position) SELECT 'g'||1+i%32000,'i'||i,i/32000 FROM generate_series(1,160000) i`,
		`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,description,created_at,updated_at)
			SELECT 'e'||i,` + library + `,(ARRAY['performer','performer','tag','studio','group'])[1+i%5],n,lower(n),'',` + at + `,` + at + `
			FROM (SELECT i,` + name + `||' '||i AS n FROM generate_series(1,6000) i) names`,
		`SELECT velvet_search_refresh_entities(ARRAY(SELECT id FROM catalog_entities))`,
		`SELECT velvet_search_refresh_scenes(ARRAY(SELECT id FROM scenes))`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement[:min(len(statement), 90)], err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := database.MaintainBrowsePages(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(ctx, `VACUUM ANALYZE`); err != nil {
		t.Fatal(err)
	}
}

// searchScan is what a statement read, from EXPLAIN (ANALYZE, BUFFERS): its shared buffers, and the rows it
// fetched of each table, kept or not. nested tells whether the scan of a table runs subqueries itself.
type searchScan struct {
	buffers float64
	rows    map[string]float64
	nested  map[string]bool
	matches float64
}

type searchScanNode struct {
	Relation string           `json:"Relation Name"`
	Filter   string           `json:"Filter"`
	Rows     float64          `json:"Actual Rows"`
	Loops    float64          `json:"Actual Loops"`
	Filtered float64          `json:"Rows Removed by Filter"`
	Recheck  float64          `json:"Rows Removed by Index Recheck"`
	Hit      float64          `json:"Shared Hit Blocks"`
	Read     float64          `json:"Shared Read Blocks"`
	Plans    []searchScanNode `json:"Plans"`
}

func (node searchScanNode) addTo(scan searchScan) {
	if node.Relation != "" {
		scan.rows[node.Relation] += (node.Rows + node.Filtered + node.Recheck) * node.Loops
		scan.nested[node.Relation] = scan.nested[node.Relation] || strings.Contains(node.Filter, "SubPlan")
	}
	for _, child := range node.Plans {
		child.addTo(scan)
	}
}

func explainSearch(t *testing.T, database *Database, query string, args []any) searchScan {
	t.Helper()
	return explainSearchAtPageCost(t, database, "", query, args)
}

// randomPageCosts are PostgreSQL's own default, which Velvet's setup keeps, and the usual value for an SSD. At the
// default it reads whole tables sooner.
var randomPageCosts = []string{"4", "1.1"}

// explainSearchAtPageCost is explainSearch with this random_page_cost. It undoes what the statement changes.
func explainSearchAtPageCost(t *testing.T, database *Database, pageCost, query string, args []any) searchScan {
	t.Helper()
	transaction, err := database.sql.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = transaction.Rollback() }()
	if pageCost != "" {
		if _, err := transaction.ExecContext(context.Background(), `SET LOCAL random_page_cost = `+pageCost); err != nil {
			t.Fatal(err)
		}
	}
	var text string
	if err := transaction.QueryRowContext(context.Background(), `EXPLAIN (ANALYZE, BUFFERS, TIMING OFF, FORMAT JSON) `+database.bind(query),
		args...).Scan(&text); err != nil {
		t.Fatal(err)
	}
	var plans []struct{ Plan searchScanNode }
	if err := json.Unmarshal([]byte(text), &plans); err != nil {
		t.Fatal(err)
	}
	scan := searchScan{buffers: plans[0].Plan.Hit + plans[0].Plan.Read, rows: map[string]float64{}, nested: map[string]bool{},
		matches: plans[0].Plan.Rows}
	plans[0].Plan.addTo(scan)
	return scan
}

// On a large library a search reads each kind's matches, or its table once: never an image or a marker per
// row of its table, and no table over and over. Rows and buffers, not times, so a slow machine passes.
func TestCatalogSearchReadsLittleOfALargeLibrary(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	searchScaleFixture(t, database)
	params := SearchCatalogParams{LibraryID: defaultLibraryID, Query: "lantern", QueryMode: "contains", DescriptionState: "any",
		Kinds: allDiscoveryKinds, Sort: DiscoverySortRelevance, Direction: "asc", Limit: 50}
	branches := func(params SearchCatalogParams) []discoveryBranch {
		match, err := database.discoveryMatchFor(ctx, params, true)
		if err != nil {
			t.Fatal(err)
		}
		return discoveryBranches(params, match, false)
	}
	pages := func(table string) (count float64) {
		if err := database.sql.QueryRowContext(ctx, `SELECT relpages FROM pg_class WHERE relname=$1`, table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	// The most rows of its own table each kind may fetch, by kind: a multiple of its matches, or the table once.
	limits := map[DiscoveryKind]struct {
		table         string
		rows, buffers float64
	}{
		DiscoveryScene:     {"scene_search_documents", 200, 1_000},
		DiscoveryImage:     {"catalog_images", 1_000, 12_000},
		DiscoveryMarker:    {"scene_markers", 1_000, 2_500},
		DiscoveryGallery:   {"catalog_galleries", 32_000, 1.2 * pages("catalog_galleries")},
		DiscoveryFolder:    {"catalog_galleries", 32_000, 3 * pages("catalog_galleries")},
		DiscoveryFile:      {"file_locations", 110_000, 1.2 * pages("file_locations")},
		DiscoveryPerformer: {"catalog_entities", 6_000, 1_000}, DiscoveryStudio: {"catalog_entities", 6_000, 1_000},
		DiscoveryTag: {"catalog_entities", 6_000, 1_000}, DiscoveryGroup: {"catalog_entities", 6_000, 1_000},
	}
	found, total := map[DiscoveryKind]float64{}, 0.0
	fetched := map[DiscoveryKind]float64{}
	for _, branch := range branches(params) {
		scan := explainSearch(t, database, branch.query, branch.args)
		limit := limits[branch.kind]
		found[branch.kind] += scan.matches
		fetched[branch.kind] += scan.rows[limit.table]
		total += limit.buffers
		if scan.buffers > limit.buffers {
			t.Errorf("%s read %.0f buffers, want at most %.0f", branch.kind, scan.buffers, limit.buffers)
		}
	}
	for _, kind := range allDiscoveryKinds {
		if found[kind] == 0 {
			t.Errorf("%s has no match", kind)
		}
		if fetched[kind] > limits[kind].rows {
			t.Errorf("%s fetched %.0f rows of %s, want at most %.0f", kind, fetched[kind], limits[kind].table, limits[kind].rows)
		}
	}
	base, args := discoveryUnion(branches(params), false)
	query, args := discoveryRelevancePage(params, base, "", args)
	if scan := explainSearch(t, database, query, args); scan.buffers > total {
		t.Errorf("all kinds read %.0f buffers, want at most %.0f", scan.buffers, total)
	}

	// A search within one item reads that item, whatever else the text matches.
	for _, target := range []struct {
		kind  DiscoveryKind
		table string
		id    string
	}{{DiscoveryImage, "catalog_images", "i7"}, {DiscoveryMarker, "scene_markers", "m7"}} {
		for _, text := range []string{"lantern", "la"} {
			one := params
			one.Query, one.TargetID, one.Kinds = text, target.id, []DiscoveryKind{target.kind}
			base, args := discoveryUnion(branches(one), false)
			query, args := discoveryRelevancePage(one, base, ` WHERE id=?`, append(args, one.TargetID))
			scan := explainSearch(t, database, query, args)
			if scan.matches != 1 || scan.rows[target.table] > 2 || scan.buffers > 60 {
				t.Errorf("%q in one %s: %.0f results, %.0f rows of %s, %.0f buffers", text, target.kind, scan.matches, scan.rows[target.table],
					target.table, scan.buffers)
			}
		}
	}

	// A cached plan does not know the text it runs for, so the statement decides: a text with a trigram uses the
	// indexes, and one without never reads a whole index.
	for text, indexed := range map[string]bool{"lantern": true, "la": false} {
		cached := params
		cached.Query, cached.Kinds = text, []DiscoveryKind{DiscoveryImage, DiscoveryMarker}
		plans := ""
		for _, branch := range branches(cached) {
			plans += genericPlan(t, database, branch.query)
		}
		for _, index := range catalogTrigramIndexes {
			if strings.Contains(plans, index.name) != indexed {
				t.Errorf("%q: the cached plans use %s: %v, want %v\n%s", text, index.name, !indexed, indexed, plans)
			}
		}
	}

	// Without an index, or for a word too short for one, images are read once. Their visibility is checked
	// after the scan: inside it, every scan costs about the same and PostgreSQL may read them in random order.
	params.Kinds = []DiscoveryKind{DiscoveryImage}
	params.Query = "la"
	short := branches(params)[0]
	if scan := explainSearch(t, database, short.query, short.args); scan.buffers > 3*pages("catalog_images") || scan.nested["catalog_images"] {
		t.Errorf("a short word read %.0f buffers of images, a table of %.0f pages, visibility in the scan: %v", scan.buffers,
			pages("catalog_images"), scan.nested["catalog_images"])
	}
	for _, index := range catalogTrigramIndexes {
		if _, err := database.sql.ExecContext(ctx, `DROP INDEX `+index.name); err != nil {
			t.Fatal(err)
		}
	}
	params.Query = "lantern"
	unindexed := branches(params)[0]
	scan := explainSearch(t, database, unindexed.query, unindexed.args)
	if scan.matches != found[DiscoveryImage] || scan.buffers > 2*pages("catalog_images")+limits[DiscoveryImage].buffers ||
		scan.nested["catalog_images"] {
		t.Errorf("without its index: %.0f images from %.0f buffers, a table of %.0f pages, visibility in the scan: %v", scan.matches,
			scan.buffers, pages("catalog_images"), scan.nested["catalog_images"])
	}
}

// searchReference is how images and markers were matched before their conditions were split for indexes:
// each row against every column, and visibility from the live rows.
func searchReference(kind DiscoveryKind, mode, query string) (string, []any) {
	pattern := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(strings.ToLower(query))
	switch mode {
	case "contains":
		pattern = "%" + pattern + "%"
	case "prefix":
		pattern += "%"
	}
	if kind == DiscoveryImage {
		return `SELECT ci.id` + visibleCatalogImages + ` AND (LOWER(ci.title) LIKE ? ESCAPE '!' OR LOWER(ci.description) LIKE ? ESCAPE '!'
			OR LOWER(ci.identity_key) LIKE ? ESCAPE '!') ORDER BY ci.id`, []any{defaultLibraryID, pattern, pattern, pattern}
	}
	return `SELECT marker.id FROM scene_markers marker JOIN scenes scene ON scene.id=marker.scene_id WHERE scene.library_id=?
		AND (LOWER(marker.title) LIKE ? ESCAPE '!' OR LOWER(scene.title) LIKE ? ESCAPE '!') ORDER BY marker.id`,
		[]any{defaultLibraryID, pattern, pattern}
}

// Images and markers match what they did as one condition, each once, in every mode, with the indexes in
// place, missing, invalid, and without pg_trgm.
func TestCatalogSearchMatchesTheUnsplitConditions(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	const at = `'2026-01-01T00:00:00Z'`
	names := []string{"Summer Lake", "summer", "SUMMER_01", "100% sum", "wow! summer", "a_b", `back\slash`, "Café Straße", "CAFÉ",
		"ΣΊΣΥΦΟΣ", "İstanbul", "東京 summer", "bad face 2023", "deadbeef", "ab", "IMG_2023", "don't", "x"}
	fixture.run(`INSERT INTO library_sources (id,name,name_key,kind,locator,locator_hash,enabled,system_managed,created_at,updated_at)
		SELECT id,id,id,'filesystem',id,id,TRUE,id='managed',` + at + `,` + at + ` FROM unnest(ARRAY['local','managed']) id`)
	fixture.run(`INSERT INTO media_blobs (id,sha256,size_bytes,created_at) SELECT 'b'||i,md5(i||'')||md5(i||'x'),1,`+at+` FROM generate_series(0,?::int) i`, 3*len(names))
	fixture.run(`INSERT INTO catalog_galleries (id,library_id,identity_namespace,identity_key,name,description,gallery_kind,origin_digest,created_at,
		updated_at,provider_content_role) SELECT role,?,'test',role,role,'','provider','',`+at+`,`+at+`,role FROM unnest(ARRAY['artwork','photo_set']) role`, defaultLibraryID)
	for index, name := range names {
		scene := fmt.Sprintf("scene-%02d", index)
		fixture.scene(scene, name)
		for offset, title := range []string{name, names[(index+5)%len(names)], "plain"} {
			fixture.run(`INSERT INTO scene_markers (id,scene_id,title,start_ms,created_at,updated_at) VALUES (?,?,?,?,`+at+`,`+at+`)`,
				fmt.Sprintf("marker-%02d-%d", index, offset), scene, title, offset)
			row := 3*index + offset
			id := fmt.Sprint(row)
			key := `md5(?::text)||md5(?::text||'x')`
			switch offset {
			case 1:
				key = `'Https://'||?::text||'/'||?::text||'/SUMMER'`
			case 2:
				key = `upper(md5(?::text)||md5(?::text||'x'))`
			}
			fixture.run(`INSERT INTO catalog_images (id,library_id,blob_id,blob_sha256,identity_namespace,identity_key,title,description,width,height,
				created_at,updated_at) SELECT 'i'||?::text,?,'b'||?::text,'','test',`+key+`,?,?,1,1,`+at+`,`+at, id, defaultLibraryID, id, id, id, title,
				[]string{"", "about " + name, ""}[offset])
			fixture.run(`INSERT INTO file_locations (id,library_id,source_id,blob_id,relative_path,path_hash,size_bytes,modified_at,observed_at,
				created_at,updated_at) SELECT 'f'||?::text,?,?,'b'||?::text,'p'||?::text,'h'||?::text,1,`+at+`,`+at+`,`+at+`,`+at, id, defaultLibraryID,
				[]string{"local", "managed", "managed"}[row%3], id, id, id)
			// Of the managed pictures, some belong to a photo set and some to artwork.
			if row%4 != 0 {
				fixture.run(`INSERT INTO gallery_items (gallery_id,image_id,position) SELECT ?,'i'||?::text,?`,
					[]string{"", "artwork", "photo_set", "artwork"}[row%4], id, row)
			}
		}
	}
	queries := append([]string{"s", "su", "sum", "mer", "summer lake", "Summer", "%", "_", "!", "0%", "a_b", `\`, "é", "STRASSE", "straße", "σίσυφος",
		"i̇stanbul", "istanbul", "東", "2023", "bad", "0", "f", "dead", "https://", "/summer", "about", "img_2", "zz"}, names...)
	var hash string
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT identity_key FROM catalog_images WHERE id='i0'`).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	queries = append(queries, hash, hash[:9], strings.ToUpper(hash[20:26]), hash+"0", "x"+hash[:4])
	compare := func(t *testing.T, state string) {
		t.Helper()
		matched := 0
		for _, query := range queries {
			for _, mode := range []string{"contains", "prefix", "equals"} {
				for _, kind := range []DiscoveryKind{DiscoveryImage, DiscoveryMarker} {
					statement, args := searchReference(kind, mode, query)
					rows, err := fixture.database.sql.QueryContext(fixture.ctx, fixture.database.bind(statement), args...)
					if err != nil {
						t.Fatal(err)
					}
					want := []string{}
					for rows.Next() {
						var id string
						if err := rows.Scan(&id); err != nil {
							t.Fatal(err)
						}
						want = append(want, id)
					}
					if err := rows.Close(); err != nil {
						t.Fatal(err)
					}
					page, err := fixture.database.SearchCatalog(fixture.ctx, SearchCatalogParams{LibraryID: defaultLibraryID, Query: query,
						QueryMode: mode, Kinds: []DiscoveryKind{kind}, Limit: 200})
					if err != nil {
						t.Fatal(err)
					}
					got := []string{}
					for _, item := range page.Items {
						got = append(got, item.ID)
					}
					slices.Sort(got)
					total := int64(0)
					for _, count := range page.Counts {
						total += count.Total
					}
					matched += len(want)
					if !slices.Equal(got, want) || total != int64(len(want)) {
						t.Errorf("%s: %s %s %q: got %v (count %d), want %v", state, mode, kind, query, got, total, want)
					}
				}
			}
		}
		if matched < 500 {
			t.Errorf("%s: only %d matches compared", state, matched)
		}
	}
	setting := func(value string) {
		if _, err := fixture.database.sql.ExecContext(fixture.ctx, `SET enable_seqscan = `+value); err != nil {
			t.Fatal(err)
		}
	}
	fixture.database.sql.SetMaxOpenConns(1)
	setting("off")
	compare(t, "indexes, pending membership")
	if err := fixture.database.MaintainBrowsePages(fixture.ctx); err != nil {
		t.Fatal(err)
	}
	compare(t, "indexes, stored membership")
	fixture.run(`UPDATE catalog_galleries SET provider_content_role=CASE id WHEN 'artwork' THEN 'photo_set' ELSE 'artwork' END`)
	compare(t, "indexes, changed membership")
	// As a migration leaves it: not ready, with no change pending and wrong rows still stored.
	fixture.run(`DELETE FROM browse_page_changes`)
	fixture.run(`DELETE FROM browse_page_ready`)
	compare(t, "indexes, membership not ready")
	setting("on")
	// What a failed concurrent build leaves behind.
	fixture.run(`UPDATE pg_index SET indisvalid=FALSE WHERE indexrelid IN ('catalog_images_text_trgm_idx'::regclass,'scenes_title_trgm_idx'::regclass)`)
	compare(t, "invalid indexes")
	fixture.run(`DROP EXTENSION pg_trgm CASCADE`)
	fixture.database.searchTrigram.Store(false)
	compare(t, "no pg_trgm")
}

// An upgrade that adds catalog indexes keeps typo tolerance while it builds them, replaces an invalid one,
// and gathers their statistics. The next start prepares nothing.
func TestCatalogTrigramIndexesAreAddedToAPreparedDatabase(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.scene("scene-a", "Harbor")
	fixture.scene("scene-b", "Marina")
	fixture.run(`DROP INDEX catalog_images_text_trgm_idx`)
	fixture.run(`UPDATE pg_index SET indisvalid=FALSE WHERE indexrelid='scenes_title_trgm_idx'::regclass`)
	// An open transaction holds a concurrent build back.
	blocker, err := fixture.database.sql.BeginTx(fixture.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback() }()
	if _, err := blocker.ExecContext(fixture.ctx, `INSERT INTO search_words (word) VALUES ('held')`); err != nil {
		t.Fatal(err)
	}
	if _, err := blocker.ExecContext(fixture.ctx, `UPDATE catalog_images SET title=title`); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(fixture.ctx, Config{DSN: fixture.database.dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	if !upgraded.searchTrigram.Load() {
		t.Error("typo tolerance waits for the catalog indexes")
	}
	select {
	case <-upgraded.searchMatchingPrepared:
		t.Error("the indexes were not being built")
	default:
	}
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := upgraded.AwaitSearchMatching(fixture.ctx); err != nil {
		t.Fatal(err)
	}
	var ready, complete, analyzed bool
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, searchTrigramReadySQL).Scan(&ready, &complete); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT EXISTS (SELECT 1 FROM pg_stats WHERE tablename='scenes_title_trgm_idx')`).
		Scan(&analyzed); err != nil {
		t.Fatal(err)
	}
	if !ready || !complete || !analyzed || !upgraded.searchTrigram.Load() {
		t.Fatalf("ready %v, complete %v, analyzed %v", ready, complete, analyzed)
	}
	again, err := Open(fixture.ctx, Config{DSN: fixture.database.dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if again.stopSearchMatching != nil {
		t.Fatal("a prepared database started a preparation")
	}
}

// Core can stop after the indexes are built and before they are analyzed: the next start analyzes them, and the
// one after that has nothing to do. An empty table has no statistics and is not analyzed again and again.
func TestCatalogTrigramIndexesGetTheirMissingStatistics(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.run(`ALTER TABLE scenes SET (autovacuum_enabled = off)`)
	fixture.scene("scene-a", "Harbor")
	fixture.run(`DROP INDEX scenes_title_trgm_idx`)
	for _, index := range catalogTrigramIndexes {
		if index.name == "scenes_title_trgm_idx" {
			fixture.run(index.statement)
		}
	}
	for _, prepares := range []bool{true, false} {
		database, err := Open(fixture.ctx, Config{DSN: fixture.database.dsn})
		if err != nil {
			t.Fatal(err)
		}
		if started := database.stopSearchMatching != nil; started != prepares {
			t.Errorf("a start prepared the indexes: %v, want %v", started, prepares)
		}
		if err := database.AwaitSearchMatching(fixture.ctx); err != nil {
			t.Fatal(err)
		}
		_ = database.Close()
		var analyzed bool
		if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT EXISTS (SELECT 1 FROM pg_stats
			WHERE tablename='scenes_title_trgm_idx')`).Scan(&analyzed); err != nil || !analyzed {
			t.Errorf("analyzed %v, %v", analyzed, err)
		}
	}
}

// A pattern is matched by index only when pg_trgm finds a trigram in it.
func TestSearchPatternsWithATrigram(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	const rows = 20000
	fixture.run(`INSERT INTO catalog_images (id,library_id,blob_sha256,identity_namespace,identity_key,title,description,width,height,
		created_at,updated_at) SELECT 'i'||i,?,'','test','key '||i,'picture '||i,'',1,1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'
		FROM generate_series(1,?::int) i`, defaultLibraryID, rows)
	fixture.run(`ANALYZE catalog_images`)
	for _, search := range []struct {
		query, mode string
		indexed     bool
	}{
		{"summer", "contains", true}, {"東京都", "contains", true}, {"at sea", "contains", true}, {"o z", "contains", true},
		{"ab", "contains", false}, {"é", "contains", false}, {"東京", "contains", false}, {"_a%", "contains", true}, {"-th", "contains", true}, {"!?", "contains", false},
		{"ab", "prefix", true}, {"a", "equals", true}, {"!", "equals", false},
	} {
		params := SearchCatalogParams{LibraryID: defaultLibraryID, Query: search.query, QueryMode: search.mode, DescriptionState: "any",
			Kinds: []DiscoveryKind{DiscoveryImage}, Sort: DiscoverySortRelevance, Limit: 50}
		match, err := fixture.database.discoveryMatchFor(fixture.ctx, params, true)
		if err != nil {
			t.Fatal(err)
		}
		if got := match.hasTrigram(); got != search.indexed {
			t.Errorf("%s %q: trigram %v, want %v", search.mode, search.query, got, search.indexed)
		}
		// Without a trigram in the pattern, pg_trgm itself reads the whole index.
		if whole := trigramIndexRows(t, fixture.database, match.pattern) == rows; search.indexed && whole {
			t.Errorf("%s %q: pg_trgm finds no trigram", search.mode, search.query)
		}
	}
}

// trigramIndexRows is how many rows the image title index returns for a pattern, before they are checked.
func trigramIndexRows(t *testing.T, database *Database, pattern string) float64 {
	t.Helper()
	ctx := context.Background()
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	var plans []struct{ Plan searchScanNode }
	if err := json.Unmarshal([]byte(explainJSON(t, ctx, tx, `SELECT 1 FROM catalog_images WHERE LOWER(title) LIKE '`+
		strings.ReplaceAll(pattern, "'", "''")+`' ESCAPE '!'`)), &plans); err != nil {
		t.Fatal(err)
	}
	node := plans[0].Plan
	for len(node.Plans) > 0 {
		node = node.Plans[0]
	}
	return node.Rows
}

// genericPlan is the plan PostgreSQL caches for a statement, whatever its arguments.
func genericPlan(t *testing.T, database *Database, query string) string {
	t.Helper()
	connection, err := database.sql.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	var plan strings.Builder
	if err := connection.Raw(func(driver any) error {
		results, err := driver.(*stdlib.Conn).Conn().PgConn().Exec(context.Background(), `EXPLAIN (GENERIC_PLAN) `+database.bind(query)).ReadAll()
		for _, result := range results {
			for _, row := range result.Rows {
				plan.Write(row[0])
				plan.WriteByte('\n')
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return plan.String()
}
