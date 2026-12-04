package storage_test

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

func TestPostgresUpgradesPreviousReleaseFixtureWithoutDataLoss(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	dsn := storagetest.EmptyDSN(t)
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open previous fixture: %v", err)
	}
	payload, err := os.ReadFile("testdata/deployment/previous-schema.sql")
	if err != nil {
		t.Fatalf("read previous schema fixture: %v", err)
	}
	for _, statement := range strings.Split(string(payload), "\n-- statement\n") {
		if _, err = raw.ExecContext(ctx, strings.TrimSpace(statement)); err != nil {
			_ = raw.Close()
			t.Fatalf("apply previous fixture: %v", err)
		}
	}
	if err = raw.Close(); err != nil {
		t.Fatalf("close previous fixture: %v", err)
	}

	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatalf("upgrade previous fixture: %v", err)
	}
	defer database.Close()
	if version, versionErr := database.SchemaVersion(ctx); versionErr != nil || version != expectedSchemaVersion {
		t.Fatalf("upgrade schema: version=%d error=%v", version, versionErr)
	}
	source, err := database.GetLibrarySource(ctx, "10000000-0000-4000-8000-000000000001")
	if err != nil || source.Name != "Previous Media" || source.Locator != "/media/previous" {
		t.Fatalf("upgrade lost previous source: %#v %v", source, err)
	}
}

// Replicas starting together against an empty PostgreSQL database must
// serialize on the migration advisory lock instead of racing DDL.
func TestPostgresConcurrentReplicasMigrateWithoutRacing(t *testing.T) {
	t.Parallel()
	dsn := storagetest.EmptyDSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	const replicas = 4
	opened := make(chan *storage.Database, replicas)
	failures := make(chan error, replicas)
	for range replicas {
		go func() {
			database, err := storage.Open(ctx, storage.Config{DSN: dsn})
			if err != nil {
				failures <- err
				return
			}
			opened <- database
		}()
	}
	for range replicas {
		select {
		case err := <-failures:
			t.Fatalf("concurrent replica migration failed: %v", err)
		case database := <-opened:
			defer database.Close()
			if version, err := database.SchemaVersion(ctx); err != nil || version != expectedSchemaVersion {
				t.Fatalf("replica schema version=%d error=%v", version, err)
			}
		}
	}
}
