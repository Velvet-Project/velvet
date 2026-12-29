package storage

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"testing"
)

// A popular performer's scenes must not all be checked to find the newest few, and scenes that
// cannot be shown must not take their places.
func TestPerformerCandidatesWalkFromTheNewestLink(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	loadQueryPlanFixture(t, ctx, db, 3000, false)
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, statement := range []string{
		`SET LOCAL session_replication_role = replica`,
		`INSERT INTO library_sources (id,name,name_key,kind,locator,locator_hash,enabled,created_at,updated_at)
			VALUES ('source','Source','source','filesystem','/source','source',TRUE,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
		`INSERT INTO file_locations (id,library_id,source_id,blob_id,relative_path,path_hash,size_bytes,modified_at,observed_at,created_at,updated_at,available)
			SELECT 'f'||id,library_id,'source','b'||id,id,id,1,created_at,created_at,created_at,created_at,id<'s0002800' FROM scenes WHERE library_id='` + defaultLibraryID + `'`,
		// The focus shares its scenes with a costar who is in every scene.
		`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,description,created_at,updated_at)
			SELECT id,'` + defaultLibraryID + `','performer',id,id,'','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM unnest(ARRAY['focus','costar']) id`,
		`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) SELECT id,'costar',1 FROM scenes`,
		`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES ('s0000010','focus',2),('s0002798','focus',2)`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.ExecContext(ctx, `ANALYZE`); err != nil {
		t.Fatal(err)
	}
	snapshot, err := db.RecommendationCandidates(ctx, RecommendationQuery{RankingOnly: true, LibraryID: defaultLibraryID, PerformerID: "focus", Seed: "stable"})
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, scene := range snapshot.Scenes {
		found[scene.ID] = true
	}
	// Every tenth scene is in another library, 200 newer ones have no file, and the focus's own scene never counts.
	want := 0
	for index := 2799; want < performerRelatedPerEntity; index-- {
		if index%10 == 9 || index == 2798 {
			continue
		}
		want++
		if id := fmt.Sprintf("s%07d", index); !found[id] {
			t.Fatalf("scene %s of the costar is missing among %d candidates", id, len(found))
		}
	}
	if found["s0002798"] || found["s0000010"] {
		t.Fatal("the performer's own scenes were returned")
	}
	plan := explainQuery(t, ctx, db, newestEntityScenesSQL("s.id", ` FROM scenes s WHERE s.library_id=?`, 24), "costar", defaultLibraryID)
	for _, scan := range regexp.MustCompile(`Scan .*rows=([0-9]+) loops=1\)`).FindAllStringSubmatch(plan, -1) {
		if rows, _ := strconv.Atoi(scan[1]); rows > 40 {
			t.Fatalf("a scan read %d rows for 24 scenes:\n%s", rows, plan)
		}
	}
}
