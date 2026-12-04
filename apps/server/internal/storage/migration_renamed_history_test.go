package storage_test

import (
	"context"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Migrations are keyed by version, so a database that recorded a migration
// under an earlier name still opens, and its history is left as recorded.
func TestADatabaseRecordedUnderAnEarlierMigrationNameUpgrades(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	raw, _ := rawSQL(t, fixture)
	const version = 20261113080100
	const earlierName = "Direct play first: converge schemas from earlier test builds"
	if err := fixture.database.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `UPDATE schema_migrations SET name = $1 WHERE version = $2`, earlierName, version); err != nil {
		t.Fatal(err)
	}
	database, err := storage.Open(ctx, fixture.config)
	if err != nil {
		t.Fatalf("open a database recorded under the earlier name: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	var name string
	if err := raw.QueryRowContext(ctx, `SELECT name FROM schema_migrations WHERE version = $1`, version).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != earlierName {
		t.Fatalf("recorded name = %q, want it left as %q", name, earlierName)
	}
}
