// Package storagetest opens Core storage on a PostgreSQL database of the
// test's own (see pgtest). Tests in package storage itself use the
// equivalent unexported helpers there, since this package imports storage.
package storagetest

import (
	"context"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/pgtest"
)

// DSN returns a new, fully migrated database of the test's own, dropped
// when the test ends. Open it as often as the test needs, for example to
// restart the server against the same data.
func DSN(t testing.TB) string {
	t.Helper()
	return pgtest.Clone(t, TemplateKey(), BuildTemplate)
}

// EmptyDSN returns a new database without any schema, dropped when the test
// ends, for tests of migration and upgrade.
func EmptyDSN(t testing.TB) string {
	t.Helper()
	return pgtest.Empty(t)
}

// Config is the storage configuration for a new migrated database.
func Config(t testing.TB) storage.Config {
	t.Helper()
	return storage.Config{DSN: DSN(t)}
}

// Open opens storage on a new migrated database and closes it when the test
// ends.
func Open(t testing.TB) *storage.Database {
	t.Helper()
	database, _ := OpenDSN(t)
	return database
}

// OpenDSN is Open that also returns the database's DSN.
func OpenDSN(t testing.TB) (*storage.Database, string) {
	t.Helper()
	dsn := DSN(t)
	database, err := storage.Open(context.Background(), storage.Config{DSN: dsn})
	if err != nil {
		t.Fatalf("open test storage: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database, dsn
}

// TemplateKey names the template every migrated test database is cloned
// from.
func TemplateKey() string {
	return "storage:" + storage.MigrationDigest()
}

// BuildTemplate migrates the empty database dsn as Core startup does.
func BuildTemplate(ctx context.Context, dsn string) error {
	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		return err
	}
	// The template keeps the trigram indexes, so no test database builds them.
	if err := database.AwaitSearchMatching(ctx); err != nil {
		_ = database.Close()
		return err
	}
	return database.Close()
}
