package storage

import (
	"context"
	"testing"
)

func TestLocationContentTypesUpgrade(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := Config{DSN: testDSN(t)}
	open := func() *Database {
		t.Helper()
		db, err := Open(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	db := open()
	library, err := db.CreateLibrary(ctx, CreateLibraryParams{Name: "Legacy library"})
	if err != nil {
		t.Fatal(err)
	}
	sceneID := createCoverFixtureScene(t, ctx, db, library.ID)
	files, err := db.ListFileLocations(ctx, library.ID)
	if err != nil || len(files) != 1 {
		t.Fatalf("fixture files: %v, %v", files, err)
	}
	sourceID := files[0].SourceID

	// Recreate the previous schema with an existing title and linked file.
	for _, stmt := range []string{
		"ALTER TABLE library_sources DROP COLUMN content_type",
		"ALTER TABLE scenes DROP COLUMN content_type_override",
	} {
		if _, err := db.sql.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.sql.ExecContext(ctx, db.bind("DELETE FROM schema_migrations WHERE version >= ?"), migrationLocationContentTypes); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db = open()
	source, err := db.GetLibrarySource(ctx, sourceID)
	if err != nil || source.ContentType != "mixed" {
		t.Fatalf("upgraded location: %+v, %v", source, err)
	}
	checkTitle := func(want string) {
		t.Helper()
		graph, err := db.GetCanonicalSceneGraph(ctx, sceneID)
		if err != nil || graph.Scene.ID != sceneID || graph.Scene.ContentType != want || graph.Scene.ContentTypeOverride != "" {
			t.Fatalf("expected existing title to inherit %q, got %+v, %v", want, graph.Scene, err)
		}
	}
	checkTitle("unclassified")
	_, err = db.UpdateLibrarySource(ctx, sourceID, CreateLibrarySourceParams{
		LibraryID: library.ID, Name: source.Name, Kind: source.Kind, Locator: source.Locator,
		Enabled: source.Enabled, ContentType: "film",
	})
	if err != nil {
		t.Fatal(err)
	}
	checkTitle("film")
}
