package storage

import (
	"context"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
)

// An automatic merge changes what a scene's performers say about its category, and content
// category rule v3 follows it: the merge only queues the work (the links and claims it moves fire
// the rule's triggers, in their key order), and the refresh, the only writer of a scene's stored
// categories, recomputes them. Two women who are one person across providers, both on one scene,
// make it Gay (two performers, all women); merged, the scene has one woman, Straight only. An
// unmerge puts it back (with the content category refresh).
func TestAnAutomaticMergeRecomputesTheScenesContentCategory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	for _, key := range []string{"stashdb", "theporndb"} {
		if _, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: defaultLibraryID,
			Key: key, Name: key, Version: "1", AllowedFields: []string{"name", "aliases", "gender", "external_alias"}}); err != nil {
			t.Fatal(err)
		}
	}
	now := formatTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,match_key,description,created_at,updated_at)
			VALUES ('p-stash',?,'performer','Hollis Halden','hollis halden','hollis halden','',?,?),
			('p-tpdb',?,'performer','Hollie Halden','hollie halden','hollie halden','',?,?)`,
			[]any{defaultLibraryID, now, now, defaultLibraryID, now, now}},
		{`INSERT INTO catalog_entity_aliases (library_id,namespace,external_id,entity_id,created_at)
			VALUES (?,'stashdb','s-1','p-stash',?), (?,'theporndb','t-1','p-tpdb',?)`,
			[]any{defaultLibraryID, now, defaultLibraryID, now}},
		{`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
			VALUES ('c-alias','p-stash','aliases','["Hollie Halden"]','stashdb','1','{}',1,100,?,?),
			('c-g1','p-stash','gender','"FEMALE"','stashdb','1','{}',1,100,?,?),
			('c-g2','p-tpdb','gender','"FEMALE"','theporndb','1','{}',1,100,?,?)`,
			[]any{now, now, now, now, now, now}},
		{`INSERT INTO metadata_claim_match_keys (claim_id, match_key) VALUES ('c-alias','hollie halden')`, nil},
		{`INSERT INTO scenes (id,library_id,title,created_at,updated_at) VALUES ('sc-1',?,'Scene',?,?)`,
			[]any{defaultLibraryID, now, now}},
		{`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES ('sc-1','p-stash',0), ('sc-1','p-tpdb',1)`, nil},
	} {
		if _, err := database.sql.ExecContext(ctx, database.bind(statement.query), statement.args...); err != nil {
			t.Fatalf("%.60s: %v", statement.query, err)
		}
	}
	categories := func() contentcategory.Mask {
		t.Helper()
		var mask contentcategory.Mask
		if err := database.sql.QueryRowContext(ctx, `SELECT content_categories FROM scenes WHERE id = 'sc-1'`).Scan(&mask); err != nil {
			t.Fatal(err)
		}
		return mask
	}
	refresh := func() {
		t.Helper()
		if err := database.RefreshContentCategoriesNow(ctx); err != nil {
			t.Fatal(err)
		}
	}
	twoWomen, soloWoman := contentcategory.Gay.Bit(), contentcategory.Straight.Bit()
	refresh()
	if got := categories(); got != twoWomen {
		t.Fatalf("two women: categories %b, want Gay %b", got, twoWomen)
	}

	outcome, err := database.ReconcilePerformerIdentity(ctx, "p-tpdb", true)
	if err != nil || len(outcome.Merged) != 1 {
		t.Fatalf("merge %+v %v", outcome, err)
	}
	// The merge itself wrote no stored category; it queued the scene for the refresh.
	var queued int
	if err := database.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM content_category_dirty_scenes WHERE scene_id = 'sc-1'`).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if got := categories(); got != twoWomen || queued != 1 {
		t.Fatalf("before the refresh: categories %b, queued %d; the merge must only queue the scene", got, queued)
	}
	refresh()
	if got := categories(); got != soloWoman {
		t.Fatalf("one woman after the merge: categories %b, want Straight only %b", got, soloWoman)
	}
	var sourceMemberships int
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM performer_content_memberships
		WHERE performer_id = ?`), outcome.Merged[0].SourceID).Scan(&sourceMemberships); err != nil {
		t.Fatal(err)
	}
	if sourceMemberships != 0 {
		t.Fatalf("the merged-away performer kept %d memberships", sourceMemberships)
	}

	if _, err := database.UnmergeCatalogEntity(ctx, outcome.Merged[0].SurvivorID); err != nil {
		t.Fatal(err)
	}
	refresh()
	if got := categories(); got != twoWomen {
		t.Fatalf("after the unmerge: categories %b, want Gay again %b", got, twoWomen)
	}
}
