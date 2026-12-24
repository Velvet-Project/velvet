package storage

import (
	"context"
	"errors"
	"testing"
)

func TestRestoreDoesNotReplayCatalogWork(t *testing.T) {
	ctx := context.Background()
	open := func() *Database {
		db, err := Open(ctx, Config{DSN: testDSN(t)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	exec := func(db *Database, statement string, args ...any) {
		if _, err := db.sql.ExecContext(ctx, db.bind(statement), args...); err != nil {
			t.Fatal(err)
		}
	}
	export := func(db *Database) InstallationDatabaseSnapshot {
		snapshot, err := db.ExportInstallationDatabase(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	source, target := open(), open()
	lib, err := source.CreateLibrary(ctx, CreateLibraryParams{Name: "Archive"})
	if err != nil {
		t.Fatal(err)
	}
	exec(source, `INSERT INTO scenes(id,library_id,title,created_at,updated_at)
        VALUES('first',?,'First','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, lib.ID)
	exec(source, `INSERT INTO editions(id,scene_id,position,name,created_at)
        VALUES('edition','first',0,'Original','2026-01-01T00:00:00Z')`)
	// Workers already consumed "first". Two pending notifications for another
	// scene must be preserved even though both contain the same identifier.
	exec(source, `INSERT INTO scenes(id,library_id,title,created_at,updated_at)
        VALUES('second',?,'Second','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, lib.ID)
	exec(source, "DELETE FROM content_category_dirty_scenes")
	exec(source, "DELETE FROM scene_search_dirty")
	exec(source, "INSERT INTO scene_search_dirty VALUES ('second'),('second')")
	snapshot := export(source)
	for i := 0; i < 2; i++ {
		if plan, err := target.ApplyInstallationDatabase(ctx, snapshot); err != nil {
			t.Fatalf("apply %d: %+v: %v", i, plan, err)
		}
		if export(target).Checksum != snapshot.Checksum {
			t.Fatal("restored work differs from the snapshot")
		}
	}
	// An extra notification on the target is real work, even for the same ID.
	exec(target, "INSERT INTO scene_search_dirty VALUES ('second')")
	prior := export(target)
	if _, err := target.ApplyInstallationDatabase(ctx, snapshot); !errors.Is(err, ErrPortableCatalogConflict) || export(target).Checksum != prior.Checksum {
		t.Fatalf("local pending work changed: %v", err)
	}
}
