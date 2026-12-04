package storage

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

func TestUpgradePreservesLegacyHomeRailsWithoutEnablingPersonalization(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testDSN(t)
	database, err := Open(ctx, Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	// Reproduce the deployed branch: the shared core history through September 4,
	// plus its additive home-rails tables. Do not rewrite or remove that history.
	dropGalleryImportPolicyColumns(t, database)
	for _, statement := range []string{
		`ALTER TABLE catalog_event_outbox DROP COLUMN trace_json`,
		`ALTER TABLE metadata_providers DROP COLUMN hold_until`,
		`DELETE FROM schema_migrations WHERE version > 20260904221000`,
		`ALTER TABLE scan_jobs DROP COLUMN source_id`,
		`ALTER TABLE catalog_artwork_candidates DROP COLUMN requested_at`,
		`CREATE TABLE scene_resume (scene_id TEXT PRIMARY KEY, position_ms BIGINT NOT NULL)`,
		`CREATE TABLE scene_favorites (scene_id TEXT PRIMARY KEY)`,
		`INSERT INTO scene_resume VALUES ('preserved-scene', 12345)`,
		`INSERT INTO scene_favorites VALUES ('preserved-scene')`,
		`INSERT INTO schema_migrations VALUES (20260911001000, 'core home rails', '2026-09-11T00:10:00Z')`,
	} {
		if _, err := database.sql.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, Config{DSN: dsn})
	if err != nil {
		t.Fatalf("upgrade deployed additive schema: %v", err)
	}
	defer reopened.Close()
	var position int64
	if err := reopened.sql.QueryRowContext(ctx, `SELECT position_ms FROM scene_resume WHERE scene_id='preserved-scene'`).Scan(&position); err != nil || position != 12345 {
		t.Fatalf("legacy data changed: position=%d err=%v", position, err)
	}
	var favorites, history int
	if err := reopened.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM scene_favorites`).Scan(&favorites); err != nil || favorites != 1 {
		t.Fatalf("legacy favorites changed: count=%d err=%v", favorites, err)
	}
	if err := reopened.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version=20260911001000`).Scan(&history); err != nil || history != 1 {
		t.Fatalf("legacy history changed: count=%d err=%v", history, err)
	}
	if version, err := reopened.SchemaVersion(ctx); err != nil || version != currentSchemaVersion {
		t.Fatalf("checkpoint not applied: version=%d err=%v", version, err)
	}
}

func TestUpgradeStillRejectsUnknownFutureSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testDSN(t)
	database, err := Open(ctx, Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	_, err = database.sql.ExecContext(ctx, `INSERT INTO schema_migrations VALUES (20990101000000, 'future', '2099-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	_ = database.Close()
	reopened, err := Open(ctx, Config{DSN: dsn})
	if err == nil {
		_ = reopened.Close()
		t.Fatal("future schema accepted")
	}
	if !strings.Contains(err.Error(), "newer than server version") {
		t.Fatalf("unexpected error: %v", err)
	}
	// Opening a future database must not mutate its history.
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var version int64
	if err := raw.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != 20990101000000 {
		t.Fatalf("future history changed: version=%d err=%v", version, err)
	}
}

func TestUpgradeRejectsLegacySchemaMissingRequiredCoreMigrations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testDSN(t)
	database, err := Open(ctx, Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`ALTER TABLE catalog_event_outbox DROP COLUMN trace_json`,
		`ALTER TABLE metadata_providers DROP COLUMN hold_until`,
		`DELETE FROM schema_migrations WHERE version > 20260904221000 OR version = 20260827001000`,
		`ALTER TABLE library_sources DROP COLUMN system_managed`,
		`INSERT INTO schema_migrations VALUES (20260911001000, 'core home rails', '2026-09-11T00:10:00Z')`,
	} {
		if _, err := database.sql.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	_ = database.Close()
	reopened, err := Open(ctx, Config{DSN: dsn})
	if err == nil {
		_ = reopened.Close()
		t.Fatal("incomplete legacy schema was silently accepted")
	}
	if !strings.Contains(err.Error(), "missing required migration 20260827001000") {
		t.Fatalf("unexpected incomplete-history error: %v", err)
	}
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var version int64
	if err := raw.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != 20260911001000 {
		t.Fatalf("rejected schema was mutated: version=%d err=%v", version, err)
	}
}
