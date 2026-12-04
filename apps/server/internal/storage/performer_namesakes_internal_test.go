package storage

import (
	"encoding/json"
	"slices"
	"testing"
)

// performerStashDBSceneHoldersEarlierSQL is the holders read as it was before the rewrite,
// kept as the oracle the rewrite must agree with. Its arguments are the library, castScenes, the
// record and the library.
const performerStashDBSceneHoldersEarlierSQL = `SELECT DISTINCT alias.entity_id
	FROM scene_entity_relationships link JOIN catalog_entity_aliases alias ON alias.entity_id = link.entity_id
	WHERE alias.library_id = ? AND (alias.namespace = 'stashdb' OR alias.namespace LIKE 'stash-box:stashdb.org:%')
	AND (link.scene_id = ANY(?::varchar[]) OR link.scene_id IN (
		SELECT own.scene_id FROM scene_entity_relationships own JOIN scenes scene ON scene.id = own.scene_id
		WHERE own.entity_id = ? AND scene.library_id = ?))`

// The StashDB holders a record's namesake check starts from are the same as before the rewrite:
// the library's StashDB holders on a cast scene or on a scene of the library linked to the
// record, never through a scene of another library linked to it, an alias of another library, or
// an ID of another provider.
func TestPerformerStashDBSceneHoldersMatchTheEarlierRead(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	at := fixture.now()
	fixture.sql(`INSERT INTO libraries (id,name,name_key,created_at,updated_at) VALUES (?,?,?,?,?)`, "lib-other", "Other",
		"other", at, at)
	record := fixture.entity // holds no ID; fixture.performer adds one ID each
	fixture.performer("p-own", "Own", "stashdb", "s-own")
	fixture.performer("p-box", "Box", stashDBImportNamespacePrefix+"performer", "s-box")
	fixture.performer("p-cast", "Cast", "stashdb", "s-cast")
	fixture.performer("p-both", "Both", "stashdb", "s-both")
	fixture.performer("p-away", "Away", "stashdb", "s-away")
	fixture.performer("p-tpdb", "Tpdb", "theporndb", "t-tpdb")
	fixture.performer("p-tpdb-box", "TpdbBox", "stash-box:theporndb.net:performer", "t-box")
	fixture.performer("p-unlinked", "Unlinked", "theporndb", "t-unlinked")
	// A record of the other library holding a StashDB ID there, linked to the library's scene.
	fixture.sql(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,match_key,description,created_at,updated_at)
		VALUES (?,?,'performer','Foreign','foreign','foreign','',?,?)`, "p-foreign", "lib-other", at, at)
	fixture.sql(`INSERT INTO catalog_entity_aliases (library_id,namespace,external_id,entity_id,created_at) VALUES (?,?,?,?,?)`,
		"lib-other", "stashdb", "s-foreign", "p-foreign", at)

	fixture.linked("sc-own", record, "p-own", "p-both", "p-tpdb", "p-tpdb-box", "p-foreign")
	fixture.linked("sc-own-2", record, "p-box")
	fixture.linked("sc-cast", "p-cast", "p-both") // the record is credited only by a cast
	fixture.linked("sc-quiet", "p-away")          // no one's scene in these examples
	fixture.sql(`INSERT INTO scenes (id,library_id,title,created_at,updated_at) VALUES (?,?,?,?,?)`, "sc-away", "lib-other",
		"sc-away", at, at)
	for position, performer := range []string{record, "p-away"} {
		fixture.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,?)`, "sc-away", performer,
			position)
	}

	own := []string{"p-both", "p-box", "p-own"}
	for _, test := range []struct {
		name, entity string
		cast         []string
		want         []string
	}{
		{"own scenes, no cast (nil)", record, nil, own},
		{"own scenes, an empty cast", record, []string{}, own},
		{"own scenes and a cast scene", record, []string{"sc-cast"}, []string{"p-both", "p-box", "p-cast", "p-own"}},
		{"a cast scene that is also linked", record, []string{"sc-cast", "sc-own"}, []string{"p-both", "p-box", "p-cast", "p-own"}},
		{"a cast scene that does not exist", record, []string{"sc-missing"}, own},
		{"cast scenes only", "p-unlinked", []string{"sc-cast"}, []string{"p-both", "p-cast"}},
		{"neither", "p-unlinked", nil, nil},
		// The cast list is already the library's; a scene in it counts as it did before.
		{"a cast scene the caller passed from elsewhere", "p-unlinked", []string{"sc-away"}, []string{"p-away"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx := fixture.readTx()
			got, err := fixture.database.performerStashDBSceneHoldersTx(fixture.ctx, tx, defaultLibraryID, test.entity, test.cast)
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(got)
			if !slices.Equal(got, test.want) {
				t.Fatalf("holders %v, want %v", got, test.want)
			}
			rows, err := tx.QueryContext(fixture.ctx, fixture.database.bind(performerStashDBSceneHoldersEarlierSQL),
				defaultLibraryID, test.cast, test.entity, defaultLibraryID)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var before []string
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					t.Fatal(err)
				}
				before = append(before, id)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			slices.Sort(before)
			if !slices.Equal(got, before) {
				t.Fatalf("holders %v, the earlier read found %v", got, before)
			}
		})
	}
}

// The holders read probes scene links by scene; it never scans every scene link, as the
// disjunction it replaced did on a large catalog. The plan is read from EXPLAIN on a
// seeded, analyzed catalog; no timing is measured.
func TestPerformerStashDBSceneHoldersUseTheSceneLinkIndexes(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	at := fixture.now()
	record := fixture.entity
	fixture.sql(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,match_key,description,created_at,updated_at)
		SELECT 'seed-p-' || n, ?, 'performer', 'Seed ' || n, 'seed ' || n, 'seed ' || n, '', ?, ? FROM generate_series(1, 2000) n`,
		defaultLibraryID, at, at)
	fixture.sql(`INSERT INTO catalog_entity_aliases (library_id,namespace,external_id,entity_id,created_at)
		SELECT ?, 'stashdb', 'seed-s-' || n, 'seed-p-' || n, ? FROM generate_series(1, 2000) n`, defaultLibraryID, at)
	fixture.sql(`INSERT INTO scenes (id,library_id,title,created_at,updated_at)
		SELECT 'seed-sc-' || n, ?, 'Seed ' || n, ?, ? FROM generate_series(1, 6000) n`, defaultLibraryID, at, at)
	fixture.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position)
		SELECT 'seed-sc-' || n, 'seed-p-' || (1 + (n * 7 + k * 613) % 2000), k
		FROM generate_series(1, 6000) n CROSS JOIN generate_series(0, 2) k ON CONFLICT DO NOTHING`)
	fixture.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position)
		SELECT 'seed-sc-' || n, ?, 9 FROM generate_series(1, 6) n`, record)
	fixture.sql(`ANALYZE scenes, scene_entity_relationships, catalog_entity_aliases, catalog_entities`)

	tx := fixture.readTx()
	cast := []string{"seed-sc-100", "seed-sc-200"}
	plan := func(query string, args ...any) []map[string]any {
		t.Helper()
		var text string
		if err := tx.QueryRowContext(fixture.ctx, fixture.database.bind(`EXPLAIN (FORMAT JSON) `+query), args...).Scan(&text); err != nil {
			t.Fatal(err)
		}
		var root []struct {
			Plan map[string]any
		}
		if err := json.Unmarshal([]byte(text), &root); err != nil || len(root) != 1 {
			t.Fatalf("plan %s: %v", text, err)
		}
		var nodes []map[string]any
		var walk func(map[string]any)
		walk = func(node map[string]any) {
			nodes = append(nodes, node)
			children, _ := node["Plans"].([]any)
			for _, child := range children {
				if child, ok := child.(map[string]any); ok {
					walk(child)
				}
			}
		}
		walk(root[0].Plan)
		return nodes
	}
	scansLinks := func(nodes []map[string]any) bool {
		return slices.ContainsFunc(nodes, func(node map[string]any) bool {
			return node["Relation Name"] == "scene_entity_relationships" &&
				(node["Node Type"] == "Seq Scan" || node["Node Type"] == "Parallel Seq Scan")
		})
	}
	if nodes := plan(performerStashDBSceneHoldersSQL, cast, record, defaultLibraryID, defaultLibraryID); scansLinks(nodes) {
		t.Fatalf("the holders read scans every scene link: %v", nodes)
	}
	// For the record only: the read it replaced, on the same data.
	before := plan(performerStashDBSceneHoldersEarlierSQL, defaultLibraryID, cast, record, defaultLibraryID)
	t.Logf("the earlier read scans every scene link: %v", scansLinks(before))

	holders, err := fixture.database.performerStashDBSceneHoldersTx(fixture.ctx, tx, defaultLibraryID, record, cast)
	if err != nil || len(holders) == 0 {
		t.Fatalf("holders %v %v", holders, err)
	}
}
