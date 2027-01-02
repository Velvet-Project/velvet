package storage

import "testing"

// The number once came from the scenes themselves. It must stay the same without reading them.
func TestTagSceneCountFromLinksMatchesTheScenes(t *testing.T) {
	t.Parallel()
	fixture := newConcurrencyFixture(t)
	at := fixture.now()
	fixture.sql(`INSERT INTO libraries (id,name,name_key,created_at,updated_at) VALUES ('elsewhere','Elsewhere','elsewhere',?,?)`, at, at)
	for _, id := range []string{"tag", "unused"} {
		fixture.sql(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,description,created_at,updated_at)
			VALUES (?,?,'tag',?,?,'',?,?)`, id, defaultLibraryID, id, id, at, at)
	}
	link := func(scene string) {
		fixture.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,'tag',0)`, scene)
	}
	mark := func(marker, scene string) {
		fixture.sql(`INSERT INTO scene_markers (id,scene_id,title,start_ms,created_at,updated_at) VALUES (?,?,'',0,?,?)`, marker, scene, at, at)
		fixture.sql(`INSERT INTO marker_tags (marker_id,tag_id) VALUES (?,'tag')`, marker)
	}
	for _, scene := range []struct{ id, library string }{
		{"linked", defaultLibraryID}, {"marked", defaultLibraryID}, {"both", defaultLibraryID}, {"marked-twice", defaultLibraryID},
		{"deleted", defaultLibraryID}, {"merged", defaultLibraryID}, {"foreign", "elsewhere"}, {"untagged", defaultLibraryID},
	} {
		fixture.sql(`INSERT INTO scenes (id,library_id,title,created_at,updated_at) VALUES (?,?,?,?,?)`, scene.id, scene.library, scene.id, at, at)
	}
	for _, scene := range []string{"linked", "both", "deleted", "merged", "foreign"} {
		link(scene)
	}
	mark("m1", "marked")
	mark("m2", "both")
	mark("m3", "marked-twice")
	mark("m4", "marked-twice")
	mark("m5", "deleted")
	count := func(step string, want int64) {
		t.Helper()
		var scenes int64
		if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT COUNT(*) FROM scenes s WHERE s.id IN (
			SELECT scene_id FROM scene_entity_relationships WHERE entity_id='tag'
			UNION SELECT marker.scene_id FROM scene_markers marker JOIN marker_tags tag ON tag.marker_id=marker.id WHERE tag.tag_id='tag')`).Scan(&scenes); err != nil {
			t.Fatal(err)
		}
		graph, err := fixture.database.GetCatalogEntityGraph(fixture.ctx, "tag")
		if err != nil || graph.SceneCount != scenes || scenes != want || int64(len(graph.Scenes)) != want {
			t.Fatalf("%s: counted %d, listed %d, in the scenes %d, want %d (%v)", step, graph.SceneCount, len(graph.Scenes), scenes, want, err)
		}
	}
	count("all", 7)
	fixture.sql(`DELETE FROM scenes WHERE id='deleted'`)
	count("after a scene was deleted", 6)
	tx, err := fixture.database.sql.BeginTx(fixture.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fixture.database.mergeSceneIdentityTx(fixture.ctx, tx, "merged", "linked", "test", "id"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var after int64
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT COUNT(*) FROM scenes s WHERE EXISTS (SELECT 1 FROM scene_entity_relationships r WHERE r.scene_id=s.id AND r.entity_id='tag')
		OR EXISTS (SELECT 1 FROM scene_markers m JOIN marker_tags g ON g.marker_id=m.id WHERE m.scene_id=s.id AND g.tag_id='tag')`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	count("after a scene was merged", after)
	unused, err := fixture.database.GetCatalogEntityGraphWithoutScenes(fixture.ctx, "unused")
	if err != nil || unused.SceneCount != 0 {
		t.Fatalf("an unused tag counts %d scenes (%v)", unused.SceneCount, err)
	}
}
