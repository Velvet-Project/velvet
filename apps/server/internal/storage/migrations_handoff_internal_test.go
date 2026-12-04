package storage

import (
	"context"
	"strconv"
	"testing"
)

// An installation that already handed user data to the plugin has no
// home_rail_* tables. Upgrading it across the library-delete index migration
// must still succeed (production upgrade failure).
func TestLibraryDeleteIndexMigrationAfterUserDataHandoff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	for _, statement := range []string{
		`DROP TABLE IF EXISTS home_rail_resume`,
		`DROP TABLE IF EXISTS home_rail_favorites`,
		`DELETE FROM schema_migrations WHERE version >= ` + strconv.FormatInt(migrationLibraryDeleteIndexes, 10),
	} {
		if _, err := database.sql.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrate(ctx, database); err != nil {
		t.Fatalf("upgrade after user-data handoff: %v", err)
	}
	var latest int64
	if err := database.sql.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&latest); err != nil {
		t.Fatal(err)
	}
	if latest != currentSchemaVersion {
		t.Fatalf("schema version = %d, want %d", latest, currentSchemaVersion)
	}
}
