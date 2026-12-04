package storage

import (
	"context"
	"testing"
	"time"
)

func TestCreateSceneMarkerRollsBackWhenResponseHydrationFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatalf("open marker readback database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Marker readback"})
	if err != nil {
		t.Fatalf("create marker readback library: %v", err)
	}
	sceneID, err := newUUIDv7()
	if err != nil {
		t.Fatalf("create marker readback scene identifier: %v", err)
	}
	now := formatTime(time.Now().UTC())
	if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO scenes
		(id, library_id, title, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`),
		sceneID, library.ID, "Marker readback scene", now, now); err != nil {
		t.Fatalf("create marker readback scene: %v", err)
	}
	if _, err := database.sql.ExecContext(ctx, `DROP TABLE marker_tags`); err != nil {
		t.Fatalf("break marker response hydration seam: %v", err)
	}
	if _, err := database.CreateSceneMarker(ctx, CreateSceneMarkerParams{
		SceneID: sceneID, Title: "Must roll back", StartMS: 100,
	}); err == nil {
		t.Fatal("marker creation succeeded despite failed response hydration")
	}
	var count int
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM scene_markers WHERE scene_id = ?`), sceneID).Scan(&count); err != nil {
		t.Fatalf("count rolled-back markers: %v", err)
	}
	if count != 0 {
		t.Fatalf("marker committed before failed response hydration: %d", count)
	}
}
