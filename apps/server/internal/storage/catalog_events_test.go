package storage

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestCatalogEventOutboxCommitsAndRollsBackWithOwningTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	rolledBack, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin rollback transaction: %v", err)
	}
	if err := database.enqueueCatalogChangedTx(ctx, rolledBack, "catalog.test", json.RawMessage(`{"case":"rollback"}`)); err != nil {
		t.Fatalf("enqueue rollback event: %v", err)
	}
	if err := rolledBack.Rollback(); err != nil {
		t.Fatalf("rollback transaction: %v", err)
	}
	events, err := database.ListPendingCatalogEvents(ctx, 10)
	if err != nil || len(events) != 0 {
		t.Fatalf("rolled-back event escaped transaction: %#v %v", events, err)
	}

	committed, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin committed transaction: %v", err)
	}
	if err := database.enqueueCatalogChangedTx(ctx, committed, "catalog.test", json.RawMessage(`{"case":"commit"}`)); err != nil {
		t.Fatalf("enqueue committed event: %v", err)
	}
	if err := committed.Commit(); err != nil {
		t.Fatalf("commit transaction: %v", err)
	}
	events, err = database.ListPendingCatalogEvents(ctx, 10)
	if err != nil || len(events) != 1 || events[0].Sequence != 1 || events[0].OrderingKey != "catalog.test" {
		t.Fatalf("committed event was not durable: %#v %v", events, err)
	}
	if err := database.MarkCatalogEventDispatched(ctx, events[0].ID); err != nil {
		t.Fatalf("mark dispatched: %v", err)
	}
	events, err = database.ListPendingCatalogEvents(ctx, 10)
	if err != nil || len(events) != 0 {
		t.Fatalf("dispatched event remained pending: %#v %v", events, err)
	}
}

func TestCatalogMutationEnqueuesTransactionalEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Event library"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	if _, err := database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: CatalogEntityTag, Name: "Transactional event",
	}); err != nil {
		t.Fatalf("create catalog entity: %v", err)
	}
	events, err := database.ListPendingCatalogEvents(ctx, 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("catalog mutation did not atomically enqueue one event: %#v %v", events, err)
	}
	if events[0].Type != "catalog.changed" || events[0].Origin != "core" || events[0].OrderingKey != "catalog.entities" {
		t.Fatalf("catalog event identity is wrong: %#v", events[0])
	}
}

func TestCatalogMutationRollsBackWhenTransactionalOutboxIsFull(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	_, err = database.sql.ExecContext(ctx, `WITH RECURSIVE numbers(value) AS (
		SELECT 1 UNION ALL SELECT value + 1 FROM numbers WHERE value < 10000
	) INSERT INTO catalog_event_outbox
		(id,event_type,origin,transaction_id,ordering_key,sequence,payload_json,occurred_at,attempts,last_error)
		SELECT 'event-'||LPAD(CAST(value AS TEXT),5,'0'),'catalog.changed','core','tx-'||LPAD(CAST(value AS TEXT),5,'0'),'catalog.test',value,'{}',
		'2026-08-12T00:00:00Z',0,'' FROM numbers`)
	if err != nil {
		t.Fatalf("fill catalog outbox: %v", err)
	}
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Bounded library"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	_, err = database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: CatalogEntityTag, Name: "Must roll back",
	})
	if err == nil || !strings.Contains(err.Error(), "safe bound") {
		t.Fatalf("expected bounded outbox rejection, got %v", err)
	}
	entities, err := database.ListCatalogEntities(ctx, library.ID, CatalogEntityTag)
	if err != nil || len(entities) != 0 {
		t.Fatalf("catalog mutation escaped failed outbox transaction: %#v %v", entities, err)
	}
}
