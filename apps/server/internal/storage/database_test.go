package storage_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// expectedSchemaVersion follows the migration registry so appending a
// migration does not require editing tests.
var expectedSchemaVersion = storage.CurrentSchemaVersion

// A fresh install: Open migrates an empty database.
func TestOpenMigratesAnEmptyDatabaseAndPersistsSchemaVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := storagetest.EmptyDSN(t)

	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatalf("open empty database: %v", err)
	}

	version, err := database.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("read schema version: %v", err)
	}
	if version != expectedSchemaVersion {
		t.Fatalf("expected schema version %d, got %d", expectedSchemaVersion, version)
	}
	if version < 10_000_000_000_000 {
		t.Fatalf("schema version must be a UTC timestamp migration ID, got %d", version)
	}
	if err := database.Ready(ctx); err != nil {
		t.Fatalf("newly migrated database should be ready: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatalf("close migrated database: %v", err)
	}

	reopened, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatalf("reopen migrated database: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })

	version, err = reopened.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("read persisted schema version: %v", err)
	}
	if version != expectedSchemaVersion {
		t.Fatalf("expected persisted schema version %d, got %d", expectedSchemaVersion, version)
	}
}

func TestPostgresIsRecognizedAndConnectionErrorsDoNotLeakCredentials(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	const secret = "do-not-log-this-password"

	_, err := storage.Open(ctx, storage.Config{
		DSN: "postgres://velvet:" + secret + "@127.0.0.1:1/velvet?sslmode=disable",
	})
	if err == nil {
		t.Fatal("expected unavailable PostgreSQL connection to fail")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("connection error leaked database credentials: %v", err)
	}
	if strings.Contains(err.Error(), "unsupported database driver") {
		t.Fatalf("PostgreSQL should be a supported driver: %v", err)
	}
}

// Core storage speaks only PostgreSQL. A DSN for another database,
// such as a former SQLite file or a MySQL address, fails to connect without
// echoing the DSN.
func TestOpenRefusesANonPostgresDSNWithoutLeakingIt(t *testing.T) {
	t.Parallel()
	for _, dsn := range []string{
		"/data/instance/secret-velvet.db",
		"operator:secret@tcp(127.0.0.1:1)/velvet",
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := storage.Open(ctx, storage.Config{DSN: dsn})
		cancel()
		if err == nil {
			t.Fatalf("Open accepted %q", dsn)
		}
		if strings.Contains(err.Error(), "secret") {
			t.Fatalf("Open error leaked the DSN: %v", err)
		}
	}
}
