package storage

import (
	"context"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/pgtest"
)

// testDSN is storagetest.DSN for this package's internal tests, which cannot
// import storagetest: a new, migrated database of the test's own, cloned
// from the same template storagetest uses.
func testDSN(t testing.TB) string {
	t.Helper()
	return pgtest.Clone(t, "storage:"+MigrationDigest(), func(ctx context.Context, dsn string) error {
		database, err := Open(ctx, Config{DSN: dsn})
		if err != nil {
			return err
		}
		// The template keeps the trigram indexes, so no test database builds them.
		if err := database.AwaitSearchMatching(ctx); err != nil {
			_ = database.Close()
			return err
		}
		return database.Close()
	})
}

// emptyTestDSN is a new database without schema, for migration tests.
func emptyTestDSN(t testing.TB) string {
	t.Helper()
	return pgtest.Empty(t)
}
