package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestCatalogSearchPerformanceEvidence loads a synthetic library, upgrades it through the search
// documents migration, and prints typeahead and full-search latency (p50/p95), with and without
// trigram matching. Evidence tooling, not a gate: it runs only with VELVET_PERF_SEARCH=1.
// VELVET_PERF_SCENES scales the fixture (default 50000).
func TestCatalogSearchPerformanceEvidence(t *testing.T) {
	if os.Getenv("VELVET_PERF_SEARCH") != "1" {
		t.Skip("set VELVET_PERF_SEARCH=1 to print search latency evidence")
	}
	scenes := 50000
	if value, err := strconv.Atoi(os.Getenv("VELVET_PERF_SCENES")); err == nil && value > 0 {
		scenes = value
	}
	ctx := context.Background()
	config := upgradeTestConfig(t)
	if dsn := os.Getenv("VELVET_PERF_SEARCH_DSN"); dsn != "" {
		config = Config{DSN: dsn}
	}
	database, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	loadSearchFixture(t, ctx, database, scenes)
	t.Logf("fixture: %d scenes loaded in %s", scenes, time.Since(started).Round(time.Millisecond))
	removeSceneSearchForUpgrade(t, ctx, database)
	_ = database.Close()

	raw, err := openDatabase(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	started = time.Now()
	if err := migrate(ctx, raw); err != nil {
		t.Fatal(err)
	}
	t.Logf("migrations %d to %d on %d scenes: %s", migrationSceneSearchDocuments, currentSchemaVersion, scenes,
		time.Since(started).Round(time.Millisecond))
	started = time.Now()
	if err := raw.prepareSearchMatching(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("trigram indexes built at startup: %s", time.Since(started).Round(time.Millisecond))
	// The descriptions migration alone, as an existing install runs it: trigram indexes in place.
	revertSceneSearchDescriptions(t, ctx, raw)
	started = time.Now()
	if err := migrate(ctx, raw); err != nil {
		t.Fatal(err)
	}
	t.Logf("migration %d alone (from %d, indexes present) on %d scenes: %s", migrationSceneSearchDescriptions,
		migrationSearchDocumentQueues, scenes, time.Since(started).Round(time.Millisecond))
	started = time.Now()
	if err := raw.prepareSearchMatching(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("description trigram index built at the next startup: %s", time.Since(started).Round(time.Millisecond))
	_ = raw.Close()

	database, err = Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := database.AwaitSearchMatching(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(ctx, `ANALYZE`); err != nil {
		t.Fatal(err)
	}
	var documents int
	if err := database.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM scene_search_documents`).Scan(&documents); err != nil {
		t.Fatal(err)
	}
	t.Logf("scene documents: %d, trigram: %v", documents, database.searchTrigram.Load())

	queries := []string{"al", "ch", "ve", "alpha", "charlie", "Velvet Ridge", "Ana Lopez", "ana lopez velvet",
		"Chloé", "chloe", "Zoë", "zoe", "charlei", "foxtrott", "abc-1234", "ABC1234", "scene_00421", "golf hotel",
		"tag 0042", "Kai", "nobody matches this", "Sienna Marlowe alpha", "harbor midnight garden", "th", "the", "with",
		"evening", "lighthouse"}
	for _, trigram := range []bool{true, false} {
		database.searchTrigram.Store(trigram)
		for _, shape := range []struct {
			name   string
			params SearchCatalogParams
		}{
			{"typeahead", SearchCatalogParams{Kinds: []DiscoveryKind{DiscoveryScene, DiscoveryPerformer, DiscoveryStudio,
				DiscoveryTag}, Limit: 24, PerKindLimit: 6}},
			{"full search (scenes)", SearchCatalogParams{Kinds: []DiscoveryKind{DiscoveryScene}, Limit: 50}},
			{"full search (4 kinds)", SearchCatalogParams{Kinds: []DiscoveryKind{DiscoveryScene, DiscoveryPerformer,
				DiscoveryStudio, DiscoveryTag}, Limit: 50}},
		} {
			durations := []time.Duration{}
			worst := ""
			var worstDuration time.Duration
			for range 5 {
				for _, query := range queries {
					params := shape.params
					params.LibraryID, params.Query = defaultLibraryID, query
					began := time.Now()
					if _, err := database.SearchCatalog(ctx, params); err != nil {
						t.Fatalf("%s %q: %v", shape.name, query, err)
					}
					elapsed := time.Since(began)
					durations = append(durations, elapsed)
					if elapsed > worstDuration {
						worst, worstDuration = query, elapsed
					}
				}
			}
			slices.Sort(durations)
			t.Logf("trigram=%v %s: p50 %s p95 %s max %s (%q), n=%d", trigram, shape.name,
				durations[len(durations)/2].Round(100*time.Microsecond),
				durations[len(durations)*95/100].Round(100*time.Microsecond),
				durations[len(durations)-1].Round(100*time.Microsecond), worst, len(durations))
		}
	}
	database.searchTrigram.Store(true)
	for _, query := range []string{"ana lopez velvet", "charlei", "Chloé", "abc-1234"} {
		page, err := database.SearchCatalog(ctx, SearchCatalogParams{LibraryID: defaultLibraryID, Query: query,
			Kinds: []DiscoveryKind{DiscoveryScene, DiscoveryPerformer, DiscoveryStudio, DiscoveryTag}, Limit: 5})
		if err != nil {
			t.Fatal(err)
		}
		titles := []string{}
		for _, item := range page.Items {
			titles = append(titles, fmt.Sprintf("%s:%s(%d)", item.Kind, item.Title, item.Score))
		}
		t.Logf("%q → %s", query, strings.Join(titles, " | "))
	}
}

// removeSceneSearchForUpgrade returns a database to the schema before the search documents.
func removeSceneSearchForUpgrade(t *testing.T, ctx context.Context, database *Database) {
	t.Helper()
	statements := []string{}
	for _, trigger := range append(append([]searchTrigger{}, sceneSearchTriggers...), searchQueueTriggers...) {
		statements = append(statements, `DROP TRIGGER IF EXISTS `+trigger.name+` ON `+trigger.table)
	}
	statements = append(statements, `DROP TABLE IF EXISTS scene_search_documents`, `DROP TABLE IF EXISTS entity_search_names`,
		`DROP TABLE IF EXISTS search_words`, `DROP TABLE IF EXISTS search_word_inbox`,
		`DROP TABLE IF EXISTS scene_search_dirty`, `DROP TABLE IF EXISTS entity_search_dirty`,
		`DROP FUNCTION IF EXISTS velvet_search_refresh_scenes(VARCHAR[])`, `DROP FUNCTION IF EXISTS velvet_search_refresh_entities(VARCHAR[])`,
		`DELETE FROM schema_migrations WHERE version >= `+fmt.Sprint(migrationSceneSearchDocuments))
	for _, statement := range statements {
		if _, err := database.sql.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// revertSceneSearchDescriptions returns a database to the schema before migrationSceneSearchDescriptions:
// the code triggers and refresh function of the two migrations before it, and documents without
// descriptions.
func revertSceneSearchDescriptions(t *testing.T, ctx context.Context, database *Database) {
	t.Helper()
	statementWith := func(statements []string, text string) string {
		for _, statement := range statements {
			if strings.Contains(statement, text) {
				return statement
			}
		}
		t.Fatalf("no statement holds %q", text)
		return ""
	}
	statements := []string{}
	names := map[string]bool{}
	for _, trigger := range searchDescriptionTriggers {
		names[trigger.name] = true
		statements = append(statements, `DROP TRIGGER IF EXISTS `+trigger.name+` ON `+trigger.table)
	}
	statements = append(statements, statementWith(searchQueueStatements(), "FUNCTION search_codes_changed()"))
	for _, trigger := range sceneSearchTriggers {
		if names[trigger.name] {
			statements = append(statements, `CREATE TRIGGER `+trigger.name+` `+trigger.definition)
		}
	}
	statements = append(statements, `DROP FUNCTION search_fields_changed()`,
		`ALTER TABLE scene_search_documents DROP COLUMN details`,
		statementWith(sceneSearchStatements(), "FUNCTION velvet_search_refresh_scenes("),
		`SET LOCAL velvet.search_backfill = 'on'`,
		`SELECT velvet_search_refresh_scenes(ARRAY(SELECT id FROM scenes))`,
		`DELETE FROM schema_migrations WHERE version = `+fmt.Sprint(migrationSceneSearchDescriptions))
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement[:min(len(statement), 80)], err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(ctx, `VACUUM ANALYZE scene_search_documents`); err != nil {
		t.Fatal(err)
	}
}

// loadSearchFixture writes, with triggers off, a library of sceneCount scenes: a quarter as many
// performers (a third with aliases, some accented), 300 studios, 1,000 tags (five per scene), a
// code on every other scene, and one file per scene.
func loadSearchFixture(t *testing.T, ctx context.Context, database *Database, sceneCount int) {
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
	created := "2026-01-01T00:00:00Z"
	first := []string{"Ana", "Chloé", "Zoë", "Sienna", "Kai", "Mila", "Ines", "Noor", "Lena", "Remy", "Talia", "Bjørn",
		"Ivy", "Nadia", "Oskar", "Priya", "Quinn", "Rosa", "Saoirse", "Yuki"}
	last := []string{"Lopez", "Marlowe", "Dubois", "Núñez", "Strand", "Okafor", "Kowalski", "Haddad", "Ferreira",
		"Lindqvist", "Moreau", "O'Neill", "Sato", "Varga", "Weiß", "Young", "Zeller", "Åberg", "Bennett", "Castillo"}
	words := []string{"alpha", "bravo", "charlie", "delta", "echo", "foxtrot", "golf", "hotel", "india", "juliet",
		"velvet", "ridge", "harbor", "summer", "midnight", "garden", "city", "lights", "river", "coast"}
	entity := func(id, kind, name string) {
		put(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,description,created_at,updated_at)
			VALUES (?,?,?,?,?,'',?,?)`, id, defaultLibraryID, kind, name, strings.ToLower(name), created, created)
	}
	performers := max(sceneCount/4, 20)
	for index := range performers {
		name := fmt.Sprintf("%s %s", first[index%len(first)], last[(index/len(first))%len(last)])
		if index >= len(first)*len(last) {
			name += fmt.Sprintf(" %d", index/(len(first)*len(last)))
		}
		entity(fmt.Sprintf("p%07d", index), "performer", name)
		if index%3 == 0 {
			aliases, _ := json.Marshal([]string{fmt.Sprintf("%s %s", first[(index+7)%len(first)], words[index%len(words)]),
				first[(index+3)%len(first)]})
			put(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,
				evidence_json,confidence,authority,observed_at,created_at) VALUES (?,?,'aliases',?,'perf','1','{}',1,100,?,?)`,
				fmt.Sprintf("a%07d", index), fmt.Sprintf("p%07d", index), string(aliases), created, created)
		}
	}
	for index := range 300 {
		entity(fmt.Sprintf("st%05d", index), "studio", fmt.Sprintf("%s %s Studios", capitalized(words[index%len(words)]),
			capitalized(words[(index/len(words))%len(words)])))
	}
	for index := range 1000 {
		entity(fmt.Sprintf("t%06d", index), "tag", fmt.Sprintf("tag %04d %s", index, words[index%len(words)]))
	}
	put(`INSERT INTO library_sources (id,name,name_key,kind,locator,locator_hash,enabled,created_at,updated_at)
		VALUES ('perf-source','Perf','perf','filesystem','/perf','perf',TRUE,?,?)`, created, created)
	put(`INSERT INTO metadata_providers (id,library_id,provider_key,name,provider_version,endpoint,secret_reference,
		allowed_fields_json,enabled,outbound_enabled,include_drafts,include_fingerprints,timeout_ms,max_retries,max_result_bytes,
		created_at,updated_at) VALUES ('perf-provider',?,'perf','Perf','1','','','["details"]',TRUE,FALSE,FALSE,FALSE,1000,0,1000,?,?)`,
		defaultLibraryID, created, created)
	// A description of about 60 words of prose on every scene, one word in ten from the titles' words:
	// three in four from a provider, one in four an override.
	prose := strings.Fields(`the a and of with in on at by after before during through over under near from into
		two three friends couple lovers neighbors strangers meet spend long slow quiet warm evening morning afternoon
		weekend holiday trip apartment house hotel room kitchen pool beach garden balcony studio office car boat
		talk laugh dance swim cook drink share explore discover decide finally again together alone softly gently
		playful intimate passionate sensual romantic curious bold shy confident tender eager first last new old
		story moment day night summer winter city country lake forest mountain window light candle music wine`)
	description := func(index int) string {
		parts := make([]string, 0, 60)
		for word := range 60 {
			if word%10 == 9 {
				parts = append(parts, words[(index*17+word)%len(words)])
				continue
			}
			parts = append(parts, prose[(index*31+word*word*7+word*3)%len(prose)])
		}
		return strings.Join(parts, " ") + "."
	}
	for index := range sceneCount {
		id := fmt.Sprintf("s%07d", index)
		title := fmt.Sprintf("%s %s %s", capitalized(words[(index*7)%len(words)]), words[(index*3)%len(words)],
			words[(index*11)%len(words)])
		put(`INSERT INTO scenes (id,library_id,title,created_at,updated_at) VALUES (?,?,?,?,?)`, id, defaultLibraryID,
			title, created, created)
		put(`INSERT INTO media_blobs (id,sha256,size_bytes,created_at) VALUES (?,?,1000,?)`, "b"+id, fmt.Sprintf("%064d", index), created)
		put(`INSERT INTO editions (id,scene_id,position,name,created_at) VALUES (?,?,0,'',?)`, "e"+id, id, created)
		put(`INSERT INTO presentations (id,edition_id,position,kind,projection,horizontal_fov,vertical_fov,stereo_layout,
			eye_order,lens_profile,flat_view_mode,created_at) VALUES (?,?,0,'video','flat',0,0,'mono','','','',?)`, "q"+id, "e"+id, created)
		put(`INSERT INTO renditions (id,presentation_id,blob_id,position,label,container,video_codec,audio_codec,width,height,
			bitrate,duration_ms,created_at) VALUES (?,?,?,0,'','mp4','h264','aac',1920,1080,1,60000,?)`, "r"+id, "q"+id, "b"+id, created)
		put(`INSERT INTO file_locations (id,library_id,source_id,blob_id,relative_path,path_hash,size_bytes,modified_at,
			observed_at,created_at,updated_at) VALUES (?,?,'perf-source',?,?,?,1000,?,?,?,?)`, "l"+id, defaultLibraryID, "b"+id,
			fmt.Sprintf("incoming/%s/scene_%05d.mp4", words[index%len(words)], index), id, created, created, created, created)
		for position, entityID := range []string{fmt.Sprintf("p%07d", (index*13)%performers), fmt.Sprintf("p%07d", (index*29+5)%performers),
			fmt.Sprintf("st%05d", index%300)} {
			put(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,?) ON CONFLICT DO NOTHING`,
				id, entityID, position)
		}
		for offset := range 5 {
			put(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,?) ON CONFLICT DO NOTHING`,
				id, fmt.Sprintf("t%06d", (index*7+offset*131)%1000), 10+offset)
		}
		encoded, _ := json.Marshal(description(index))
		if index%4 == 3 {
			put(`INSERT INTO scene_metadata_overrides (scene_id,field_name,value_json,updated_at) VALUES (?,'description',?,?)`,
				id, string(encoded), created)
		} else {
			put(`INSERT INTO scene_provider_metadata_claims (id,scene_id,provider_id,field_name,value_json,evidence_json,
				evidence_digest,confidence,authority,observed_at,created_at) VALUES (?,?,'perf-provider','details',?,'{}','perf',1,100,?,?)`,
				"d"+id, id, string(encoded), created, created)
		}
		if index%2 == 0 {
			put(`INSERT INTO scene_metadata_overrides (scene_id,field_name,value_json,updated_at) VALUES (?,'studioCode',?,?)`,
				id, fmt.Sprintf(`"ABC-%04d"`, index%10000), created)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func capitalized(word string) string { return strings.ToUpper(word[:1]) + word[1:] }

// rebuildSearchDocuments writes every search document again, for fixtures loaded with triggers off.
func rebuildSearchDocuments(t *testing.T, ctx context.Context, database *Database) {
	t.Helper()
	for _, statement := range []string{`SELECT velvet_search_refresh_entities(ARRAY(SELECT id FROM catalog_entities))`,
		`SELECT velvet_search_refresh_scenes(ARRAY(SELECT id FROM scenes))`} {
		if _, err := database.sql.ExecContext(ctx, statement); err != nil {
			t.Fatalf("rebuild search documents: %v", err)
		}
	}
}
