package storage

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
)

func TestRestoreAfterServerStartupIntoMigratedDatabase(t *testing.T) {
	ctx := context.Background()
	open := func() *Database {
		db, err := Open(ctx, Config{DSN: testDSN(t)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	source, target := open(), open()
	exec := func(db *Database, query string) {
		if _, err := db.sql.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	if err := source.EnsureOfficialPluginSource(ctx, pluginsources.DefaultOfficialURL); err != nil {
		t.Fatal(err)
	}
	const stamp = "'2026-01-01T00:00:00Z'"
	exec(source, "UPDATE catalog_data_repairs SET completed_at="+stamp+",updated_at="+stamp)
	exec(source, "UPDATE scene_link_source_inference SET completed_at="+stamp+",updated_at="+stamp)
	exec(source, "UPDATE content_category_reconcile SET due_at="+stamp+",last_checked=10")
	export := func(db *Database) InstallationDatabaseSnapshot {
		snapshot, err := db.ExportInstallationDatabase(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	snapshot, before := export(source), export(target)
	plan, err := target.PlanInstallationDatabase(ctx, snapshot)
	if err != nil || len(plan.Conflicts) != 0 || plan.UpdateRows != 7 {
		t.Fatalf("fresh target: %+v, %v", plan, err)
	}
	if export(target).Checksum != before.Checksum {
		t.Fatal("dry run wrote to target")
	}
	if _, err := target.ApplyInstallationDatabase(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	if export(target).Checksum != snapshot.Checksum {
		t.Fatal("restored state differs from source")
	}
	again, err := target.ApplyInstallationDatabase(ctx, snapshot)
	if err != nil || again.UpdateRows != 0 || again.InsertRows != 0 {
		t.Fatalf("repeated apply: %+v, %v", again, err)
	}

	other := open()
	exec(other, "UPDATE catalog_data_repairs SET cursor_value='local'")
	exec(other, "UPDATE scene_link_source_inference SET after_scene_id='local'")
	exec(other, "UPDATE content_category_reconcile SET checked=1")
	exec(other, "UPDATE plugin_sources SET enabled=false WHERE id='official'")
	prior := export(other)
	plan, err = other.ApplyInstallationDatabase(ctx, snapshot)
	want := []string{"catalog_data_repairs", "content_category_reconcile", "plugin_sources", "scene_link_source_inference"}
	if !errors.Is(err, ErrPortableCatalogConflict) || !reflect.DeepEqual(plan.Conflicts, want) || export(other).Checksum != prior.Checksum {
		t.Fatalf("changed target: %+v, %v", plan, err)
	}

	if err := source.EnsureOfficialPluginSource(ctx, "https://plugins.example.org/index.json"); err != nil {
		t.Fatal(err)
	}
	plan, err = open().PlanInstallationDatabase(ctx, export(source))
	if err != nil || !reflect.DeepEqual(plan.Conflicts, []string{"plugin_sources"}) {
		t.Fatalf("custom URL replaced built-in source: %+v, %v", plan, err)
	}
}

func TestRestoreSeedUpdateRejectsConcurrentProgress(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	target, err := db.readInstallationTable(ctx, db.sql, "content_category_reconcile")
	if err != nil {
		t.Fatal(err)
	}
	before := target.Rows[0]
	after := append([]InstallationDatabaseValue(nil), before...)
	after[1].Value = "restored"
	if _, err = db.sql.ExecContext(ctx, "UPDATE content_category_reconcile SET checked=1 WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = db.updateInstallationSeed(ctx, tx, target, before, after); !errors.Is(err, ErrPortableCatalogConflict) {
		t.Fatalf("stale update: %v", err)
	}
}
