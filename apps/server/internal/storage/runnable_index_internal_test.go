package storage

import (
	"context"
	"strings"
	"testing"
)

func TestRunnableIndexMigrationAcceptsExistingMaintenanceIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := Config{DSN: testDSN(t)}
	db, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	var definition string
	err = db.sql.QueryRowContext(ctx, `SELECT indexdef FROM pg_indexes
		WHERE schemaname=current_schema() AND indexname='operational_jobs_runnable_order_idx'`).Scan(&definition)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if !strings.Contains(strings.ReplaceAll(definition, " ", ""), "(job_type,status,created_at,id)") {
		db.Close()
		t.Fatalf("wrong index ordering: %s", definition)
	}
	// Simulate the index installed by production maintenance before the release migration.
	dropGalleryImportPolicyColumns(t, db)
	removeCatalogEventAncestryForUpgrade(t, db)
	_, err = db.sql.ExecContext(ctx, db.bind(`DELETE FROM schema_migrations WHERE version>=?`), migrationRunnableJobOrder)
	if err == nil {
		_, err = db.sql.ExecContext(ctx, `ALTER TABLE scan_jobs DROP COLUMN source_id`)
	}
	if err == nil {
		_, err = db.sql.ExecContext(ctx, `ALTER TABLE scan_jobs DROP COLUMN new_files`)
	}
	if err == nil {
		_, err = db.sql.ExecContext(ctx, `ALTER TABLE scan_jobs DROP COLUMN changed_files`)
	}
	if err == nil {
		_, err = db.sql.ExecContext(ctx, `ALTER TABLE catalog_artwork_candidates DROP COLUMN requested_at`)
	}
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, config)
	if err != nil {
		t.Fatalf("existing maintenance index must not break upgrades: %v", err)
	}
	defer db.Close()
	version, err := db.SchemaVersion(ctx)
	if err != nil || version != currentSchemaVersion {
		t.Fatalf("version=%d err=%v", version, err)
	}
}
