package storage_test

import (
	"context"
	"database/sql"
	"reflect"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Exercise an actual pre-column database upgrade with a pending committed
// event. A NULL legacy trace must not obstruct dispatch or newer traced rows.
func TestCatalogEventAncestryUpgradePreservesPendingRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dsn := storagetest.DSN(t)
	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Legacy ancestry"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "Before upgrade"}); err != nil {
		t.Fatal(err)
	}
	before, err := database.ListPendingCatalogEvents(ctx, 10)
	if err != nil || len(before) != 1 {
		t.Fatalf("pending event: %+v %v", before, err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	// Reconstruct the prior schema using the additive migration's inverse;
	// the real migration runner must restore it without rewriting old rows.
	if _, err := raw.ExecContext(ctx, `ALTER TABLE catalog_event_outbox DROP COLUMN trace_json`); err != nil {
		t.Fatal(err)
	}
	// The later hold migration is rolled back with it; the scan presence
	// migration after it is idempotent and simply replays.
	if _, err := raw.ExecContext(ctx, `ALTER TABLE metadata_providers DROP COLUMN hold_until`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version>=20261106003000`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	after, err := database.ListPendingCatalogEvents(ctx, 10)
	if err != nil || !reflect.DeepEqual(before, after) || len(after[0].Trace) != 0 {
		t.Fatalf("legacy event changed: %+v %v", after, err)
	}
	traced, err := extensions.WithEventTrace(context.Background(), []string{"app.velvetproject.author"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.CreateCatalogEntity(traced, storage.CreateCatalogEntityParams{LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "After upgrade"}); err != nil {
		t.Fatal(err)
	}
	after, err = database.ListPendingCatalogEvents(ctx, 10)
	if err != nil || len(after) != 2 || !reflect.DeepEqual(after[1].Trace, []string{"app.velvetproject.author"}) {
		t.Fatalf("new ancestry not persisted: %+v %v", after, err)
	}
	// Corrupt/overlong durable metadata must return an error and retain the
	// committed event, rather than being dispatched as an empty/new ancestry.
	raw, err = sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for _, trace := range []string{`{}`, `[null]`, `["a","b","c","d","e","f","g","h","i","j","k","l","m","n","o","p","q"]`} {
		query := `UPDATE catalog_event_outbox SET trace_json=$1 WHERE id=$2`
		if _, err := raw.ExecContext(ctx, query, trace, after[1].ID); err != nil {
			t.Fatal(err)
		}
		if _, err := database.ListPendingCatalogEvents(ctx, 10); err == nil {
			t.Fatalf("invalid durable ancestry accepted: %s", trace)
		}
		var count int
		if err := raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM catalog_event_outbox`).Scan(&count); err != nil || count != 2 {
			t.Fatalf("invalid ancestry dropped a committed event: %d %v", count, err)
		}
	}
}
