package storage

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// coverWaitFixture is a library whose scenes each hold one state of an
// agent's cover, bound to the scene ("bound-") or only offered ("offered-").
// The rows are written past the triggers and foreign keys.
func coverWaitFixture(t *testing.T) *Database {
	t.Helper()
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
	defer func() { _ = tx.Rollback() }()
	for _, statement := range []string{
		`SET LOCAL session_replication_role = replica`,
		`CREATE TEMP TABLE state (name text, status text) ON COMMIT DROP`,
		`INSERT INTO state VALUES ('pending','pending'),('running','running'),('failed','failed'),('done','ready')`,
		`INSERT INTO scenes (id,library_id,title,created_at,updated_at)
			SELECT id,'` + defaultLibraryID + `',id,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'
			FROM (SELECT prefix||name AS id FROM state, (VALUES ('bound-'),('offered-')) AS p(prefix)
				UNION ALL VALUES ('missing'),('chosen')) AS ids`,
		`INSERT INTO generated_assets (id,library_id,blob_id,asset_type,generator_version,parameters_json,
			identity_digest,status,attempt_count,created_at,updated_at)
			SELECT 'asset-'||name,'` + defaultLibraryID + `','blob-'||name,'thumbnail','v1','{}','digest-'||name,status,0,
			'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM state`,
		`INSERT INTO catalog_artwork_bindings (library_id,target_kind,target_id,role,asset_id,recipe_version,
			selected_by,created_at,updated_at)
			SELECT '` + defaultLibraryID + `','scene','bound-'||name,'cover','asset-'||name,'provider-scene-cover-v1',
			'automatic','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM state
			UNION ALL VALUES ('` + defaultLibraryID + `','scene','chosen','cover','asset-pending','scene-cover-v1',
			'admin','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
		`INSERT INTO catalog_artwork_candidates (library_id,target_kind,target_id,role,priority_key,asset_id,
			recipe_version,selected_by)
			SELECT '` + defaultLibraryID + `','scene','offered-'||name,'cover','stashdb/1','asset-'||name,
			'provider-scene-cover-v1','automatic' FROM state
			UNION ALL VALUES ('` + defaultLibraryID + `','scene','chosen','cover','stashdb/1','asset-pending',
			'provider-scene-cover-v1','automatic')`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return database
}

// A scene waits exactly while an agent's cover is queued or being fetched,
// bound or only offered, however often and in whatever company it is asked.
func TestSceneCoverWaitsFollowTheAgentCoversState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := coverWaitFixture(t)
	waiting := map[string]bool{"bound-pending": true, "bound-running": true,
		"offered-pending": true, "offered-running": true}
	all := []string{"bound-pending", "bound-running", "bound-failed", "bound-done", "offered-pending",
		"offered-running", "offered-failed", "offered-done", "chosen", "missing", "no-such-scene"}
	many := append([]string{}, all...)
	for len(many) < 500 {
		many = append(many, all...)
	}
	requests := map[string][]string{"none": {}, "nil": nil, "all": all, "many with duplicates": many,
		"duplicate": {"bound-pending", "bound-pending", "missing", "missing"}}
	for _, id := range all {
		requests[id] = []string{id}
	}
	for name, ids := range requests {
		want := map[string]SceneCoverWait{}
		for _, id := range ids {
			if waiting[id] {
				want[id] = SceneCoverWait{}
			}
		}
		got, err := database.SceneCoverWaits(ctx, defaultLibraryID, ids)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(got) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got, want)) {
			t.Errorf("%s: waits = %v; want %v", name, got, want)
		}
		if got, err := database.SceneCoverWaits(ctx, perfSmallLibraryID, ids); err != nil || len(got) != 0 {
			t.Errorf("%s in another library: waits = %v, %v; want none", name, got, err)
		}
	}
}

// Statistics taken while no asset was queued make reading every queued asset
// look free. The cover-wait read and the presentation walk must look a scene's
// own rows up all the same: its covers or links first, then each asset by ID.
func TestCoverAndPreviewChecksNeverReadTheWholeAssetQueue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := coverWaitFixture(t)
	const fill = `INSERT INTO generated_assets (id,library_id,blob_id,asset_type,generator_version,parameters_json,
		identity_digest,status,attempt_count,created_at,updated_at)
		SELECT $1||g,'` + defaultLibraryID + `','blob-'||$1||g,'sprite','v1','{}',$1||g,$2,0,
		'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM generate_series(1,$3::int) g`
	connection, err := database.sql.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()
	for _, step := range []struct {
		statement string
		arguments []any
	}{
		{`SET session_replication_role = replica`, nil},
		{`UPDATE generated_assets SET status='failed'`, nil},
		{fill, []any{"ready-", "ready", 20_000}},
		{`VACUUM ANALYZE generated_assets`, nil},
		{fill, []any{"queued-", "pending", 1_500}},
	} {
		if _, err := connection.ExecContext(ctx, step.statement, step.arguments...); err != nil {
			t.Fatalf("%s: %v", step.statement, err)
		}
	}
	explain := func(query string, arguments ...any) map[string]planNode {
		t.Helper()
		var text string
		if err := connection.QueryRowContext(ctx, `EXPLAIN (FORMAT JSON) `+query, arguments...).Scan(&text); err != nil {
			t.Fatal(err)
		}
		var plans []struct{ Plan planNode }
		if err := json.Unmarshal([]byte(text), &plans); err != nil {
			t.Fatal(err)
		}
		nodes := map[string]planNode{}
		plans[0].Plan.collect(nodes)
		return nodes
	}
	statement := database.sceneCoverWaitsStatement()
	read := explain(statement.text, append([]any{[]string{"bound-failed"}, []string{defaultLibraryID}},
		statement.arguments...)...)
	query, arguments := presentationTargetPageQuery(`renditions.id>?`, []any{""}, 1000, "%", false)
	walk := explain(database.bind(query), arguments...)
	for _, lookup := range []struct {
		plan       map[string]planNode
		alias, key string
	}{
		{read, "fetching", "scenes.id"}, {read, "fetching_asset", "fetching.asset_id"},
		{read, "candidate", "scenes.id"}, {read, "candidate_asset", "candidate.asset_id"},
		{walk, "candidate", "scenes.id"}, {walk, "candidate_asset", "candidate.asset_id"},
		{walk, "generated_assets", "queued_link.asset_id"},
	} {
		node, found := lookup.plan[lookup.alias]
		if condition := node.IndexCondition + node.Recheck + node.Filter; !found || !strings.Contains(condition, lookup.key) {
			t.Errorf("%s is not looked up by %s: %q", lookup.alias, lookup.key, condition)
		}
	}
}

// planNode is the part of a node of EXPLAIN (FORMAT JSON) the plan test reads.
type planNode struct {
	Alias          string     `json:"Alias"`
	IndexCondition string     `json:"Index Cond"`
	Recheck        string     `json:"Recheck Cond"`
	Filter         string     `json:"Filter"`
	Plans          []planNode `json:"Plans"`
}

// collect adds the node and its children by the table alias each one reads.
func (node planNode) collect(nodes map[string]planNode) {
	if node.Alias != "" {
		nodes[node.Alias] = node
	}
	for _, child := range node.Plans {
		child.collect(nodes)
	}
}
