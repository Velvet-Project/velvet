package storage

import (
	"context"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"
)

func TestSceneLinkInferenceV2ResumesAfterReopen(t *testing.T) {
	t.Parallel()
	config := upgradeTestConfig(t)
	fixture := newProvenanceFixture(t, config)
	ctx, database := fixture.ctx, fixture.database
	scenes := []string{fixture.scene(t), fixture.scene(t)}
	slices.Sort(scenes)
	first, second := scenes[0], scenes[1]
	shared := fixture.performer(t, "Shared", "shared")
	late := fixture.performer(t, "Late", "late")
	held := fixture.performer(t, "Held", "held")
	manual := fixture.performer(t, "Manual", "manual")
	now := time.Now().UTC()
	apply := func(sceneID, value string, at time.Time) {
		t.Helper()
		if err := database.AccumulateSceneMetadataClaims(ctx, fixture.provider.ID, sceneID,
			[]ProviderMetadataClaim{provenanceClaim("performers", value, at)}); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.sql.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	apply(first, `[{"performer":{"id":"shared","name":"Shared"}},{"performer":{"id":"late","name":"Late"}}]`, now)
	apply(second, `[{"performer":{"id":"shared","name":"Shared"}},{"performer":{"id":"held","name":"Held"}}]`, now)
	if err := database.SetSceneCatalogEntities(ctx, second, CatalogEntityPerformer, []string{shared.ID, held.ID, manual.ID}); err != nil {
		t.Fatal(err)
	}
	apply(second, `[{"performer":{"id":"shared","name":"Shared"}},{"performer":{"id":"manual","name":"Manual"}}]`, now.Add(time.Minute))

	// Simulate the data left after the first repair completed on the old schema.
	exec(`DELETE FROM metadata_provider_relationship_ownership WHERE target_kind='scene' AND (target_id=$1 OR entity_id=$2)`,
		first, shared.ID)
	exec(`DELETE FROM scene_entity_relationships WHERE scene_id=$1 AND entity_id=$2`, first, late.ID)
	exec(`UPDATE scene_link_source_inference SET completed_at=$1,after_scene_id=$2 WHERE id='scene_links'`,
		formatTime(now), second)
	exec(`DELETE FROM scene_link_source_inference WHERE id=$1`, sceneLinkInferenceID)
	exec(`DELETE FROM schema_migrations WHERE version >= $1`, migrationSceneLinkSourceInferenceV2)
	reopen := func() {
		t.Helper()
		if err := database.Close(); err != nil {
			t.Fatal(err)
		}
		opened, err := Open(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		database = opened
		t.Cleanup(func() { _ = opened.Close() })
	}
	reopen()

	if complete, err := database.SceneLinkSourceInferenceComplete(ctx); err != nil || complete {
		t.Fatalf("old completion suppressed the new repair: done=%v, err=%v", complete, err)
	}
	// An active writer can take its time. The repair yields and retries the
	// same batch instead of queuing behind it.
	writer, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if err := database.lockLibraryIdentitiesTx(ctx, writer, fixture.library.ID); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(ctx, time.Second)
	if done, err := database.InferSceneLinkSourcesBatch(bounded, 1); err != nil || done {
		cancel()
		t.Fatalf("repair did not yield to the busy library: done=%v, err=%v", done, err)
	}
	cancel()
	if err := writer.Rollback(); err != nil {
		t.Fatal(err)
	}

	if done, err := database.InferSceneLinkSourcesBatch(ctx, 1); err != nil || done {
		t.Fatalf("first batch: done=%v, err=%v", done, err)
	}
	expect := func(sceneID, entityID, kind string, inactive bool) {
		t.Helper()
		sources, err := database.ListSceneLinkSources(ctx, sceneID, CatalogEntityPerformer)
		if err != nil {
			t.Fatal(err)
		}
		if got := sources[entityID]; got.Kind != kind || got.NoLongerReturned != inactive {
			t.Fatalf("scene %s entity %s: source=%+v, want kind=%s, inactive=%v", sceneID, entityID, got, kind, inactive)
		}
	}
	expect(first, shared.ID, SceneLinkSourceProvider, false)
	expect(second, shared.ID, SceneLinkSourceImported, false)
	if err := AddSceneRelationshipForTest(database, first, late.ID); err != nil {
		t.Fatal(err)
	}

	reopen()
	if err := database.RunSceneLinkSourceInference(ctx); err != nil {
		t.Fatal(err)
	}
	expect(first, late.ID, SceneLinkSourceImported, false)
	expect(second, shared.ID, SceneLinkSourceProvider, false)
	expect(second, held.ID, SceneLinkSourceProvider, true)
	expect(second, manual.ID, SceneLinkSourceManual, false)
}

// TestSceneLinkSourceInferenceTiming measures the versioned repair on a
// synthetic catalog with 23 links per scene, existing ownership, overlapping
// provider claims and observation history. Set VELVET_LINK_INFERENCE_SCENES to
// 159000 for 3.66 million links.
func TestSceneLinkSourceInferenceTiming(t *testing.T) {
	t.Parallel()
	count, _ := strconv.Atoi(os.Getenv("VELVET_LINK_INFERENCE_SCENES"))
	if count <= 0 {
		t.Skip("VELVET_LINK_INFERENCE_SCENES is not set")
	}
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Inference timing"})
	if err != nil {
		t.Fatal(err)
	}
	providers := map[string]string{}
	for key, endpoint := range map[string]string{"stashdb": "https://stashdb.org/graphql",
		"theporndb": "https://theporndb.net/graphql"} {
		provider, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: library.ID,
			Key: key, Name: key, Version: "1", Adapter: MetadataProviderAdapterStashBox,
			ContentProfile: MetadataContentProfileAdult, Endpoint: endpoint,
			AllowedFields: []string{"external_alias", "studio", "performers", "tags"}})
		if err != nil {
			t.Fatal(err)
		}
		providers[key] = provider.ID
	}

	started := time.Now()
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	now := formatTime(time.Now().UTC())
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, database.bind(query), args...); err != nil {
			t.Fatal(err)
		}
	}
	run(`CREATE TEMP TABLE fixture_entities ON COMMIT DROP AS
		SELECT kind, n, prefix || lpad(n::text,12,'0') AS id
		FROM (VALUES ('studio','10000000-0000-4000-8000-',2000),
			('performer','20000000-0000-4000-8000-',20000),
			('tag','30000000-0000-4000-8000-',3000)) spec(kind,prefix,pool)
		CROSS JOIN LATERAL generate_series(0, pool-1) AS n`)
	run(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,description,created_at,updated_at)
		SELECT id,?,kind,id,id,'',?,? FROM fixture_entities`, library.ID, now, now)
	run(`INSERT INTO catalog_entity_aliases (library_id,namespace,external_id,entity_id,created_at)
		SELECT ?, namespace, namespace || kind || n, id, ? FROM fixture_entities
		CROSS JOIN (VALUES ('stashdb'),('theporndb')) providers(namespace)`, library.ID, now)
	run(`CREATE TEMP TABLE fixture_scenes ON COMMIT DROP AS
		SELECT n, '40000000-0000-4000-8000-' || lpad(n::text,12,'0') AS id
		FROM generate_series(0, CAST(? AS INTEGER)-1) AS n`, count)
	run(`INSERT INTO scenes (id,library_id,title,created_at,updated_at)
		SELECT id,?,id,?,? FROM fixture_scenes`, library.ID, now, now)
	run(`CREATE TEMP TABLE fixture_links ON COMMIT DROP AS
		SELECT s.n, s.id AS scene_id, e.id AS entity_id, e.kind, e.n AS entity_no, position
		FROM fixture_scenes s CROSS JOIN generate_series(0,22) AS position
		JOIN fixture_entities e ON (e.kind,e.n) =
			(CASE WHEN position=0 THEN 'studio' WHEN position<3 THEN 'performer' ELSE 'tag' END,
			 CASE WHEN position=0 THEN s.n%2000 WHEN position<3 THEN (s.n*2+position)%20000
				ELSE (s.n*7+position*131)%3000 END)`)
	run(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position)
		SELECT scene_id,entity_id,position FROM fixture_links ORDER BY scene_id,position`)
	run(`INSERT INTO metadata_provider_relationship_ownership
		(provider_id,target_kind,target_id,entity_id,active,created_at)
		SELECT ?,'scene',scene_id,entity_id,TRUE,? FROM fixture_links
		WHERE (kind='studio' AND n%5=0) OR (kind='performer' AND (n+position)%7<2)
			OR (kind='tag' AND (n+position)%3<>0)`, providers["stashdb"], now)
	run(`INSERT INTO catalog_manual_relationship_authority (target_kind,target_id,entity_id,updated_at)
		SELECT 'scene',scene_id,entity_id,? FROM fixture_links WHERE n=1 AND position=2`, now)
	// Two observed values per field, with substantial agreement across the
	// providers. The latest value omits one earlier tag.
	run(`WITH claims AS (
		SELECT scene_id, kind, provider, observation,
			json_agg(CASE WHEN kind='performer' THEN json_build_object('performer',
				json_build_object('id',provider || kind || entity_no,'name',entity_id))
			ELSE json_build_object('id',provider || kind || entity_no,'name',entity_id) END ORDER BY position) AS value
		FROM fixture_links CROSS JOIN (VALUES ('stashdb'),('theporndb')) providers(provider)
		CROSS JOIN generate_series(0,1) AS observation
		WHERE (CASE WHEN provider='stashdb' THEN n%5<3 ELSE n%7<3 END)
			AND (observation=0 OR position<>22)
		GROUP BY scene_id,kind,provider,observation)
		INSERT INTO scene_provider_metadata_claims (id,scene_id,provider_id,field_name,value_json,evidence_json,
			evidence_digest,confidence,authority,observed_at,created_at)
		SELECT gen_random_uuid(),scene_id,CASE provider WHEN 'stashdb' THEN ? ELSE ? END,
			CASE kind WHEN 'performer' THEN 'performers' WHEN 'tag' THEN 'tags' ELSE 'studio' END,
			CASE kind WHEN 'studio' THEN (value->0)::text ELSE value::text END,
			'{}',observation::text,1,50,CASE observation WHEN 0 THEN ? ELSE ? END,?
		FROM claims`, providers["stashdb"], providers["theporndb"],
		formatTime(time.Now().UTC().Add(-time.Hour)), now, now)
	var expected, existing int
	if err := tx.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE NOT COALESCE(owner.active,FALSE) AND manual.entity_id IS NULL AND (n%5<3 OR n%7<3)),
		count(*) FILTER (WHERE owner.active)
		FROM fixture_links link
		LEFT JOIN metadata_provider_relationship_ownership owner ON owner.target_kind='scene'
			AND owner.target_id=link.scene_id AND owner.entity_id=link.entity_id
		LEFT JOIN catalog_manual_relationship_authority manual ON manual.target_kind='scene'
			AND manual.target_id=link.scene_id AND manual.entity_id=link.entity_id`).Scan(&expected, &existing); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"scenes", "scene_entity_relationships", "catalog_entity_aliases",
		"metadata_provider_relationship_ownership", "scene_provider_metadata_claims"} {
		if _, err := database.sql.ExecContext(ctx, "ANALYZE "+table); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("seeded %d scenes, %d links and %d existing sources in %s", count, count*23, existing, time.Since(started))

	started = time.Now()
	if err := database.RunSceneLinkSourceInference(ctx); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(started)
	var attributed int
	if err := database.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM metadata_provider_relationship_ownership
		WHERE target_kind='scene'`).Scan(&attributed); err != nil {
		t.Fatal(err)
	}
	if got := attributed - existing; got != expected {
		t.Fatalf("attributed %d links, want %d", got, expected)
	}
	t.Logf("inferred %d sources in %s (%.0f scenes/s), including pauses between batches", expected, elapsed,
		float64(count)/elapsed.Seconds())
}
