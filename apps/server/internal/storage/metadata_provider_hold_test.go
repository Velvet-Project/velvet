package storage_test

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestMetadataProviderHoldSurvivesRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := storage.Config{DSN: storagetest.DSN(t)}
	database, err := storage.Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	provider := createHoldProvider(t, database)
	until := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Microsecond)
	if held, err := database.ExtendMetadataProviderHold(ctx, provider.ID, until); err != nil || !held.Equal(until) {
		t.Fatalf("extend hold = %v, %v", held, err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := storage.Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if held, err := reopened.MetadataProviderHold(ctx, provider.ID); err != nil || !held.Equal(until) {
		t.Fatalf("hold after restart = %v, %v; want %v", held, err, until)
	}
}

func TestMetadataProviderHoldOnlyExtends(t *testing.T) {
	t.Parallel()
	assertMetadataProviderHoldOnlyExtends(t, openReconciliationDatabase(t))
}

func TestPostgresMetadataProviderHoldOnlyExtends(t *testing.T) {
	t.Parallel()
	assertMetadataProviderHoldOnlyExtends(t, openPostgresTestDatabase(t))
}

func assertMetadataProviderHoldOnlyExtends(t *testing.T, database *storage.Database) {
	t.Helper()
	ctx := context.Background()
	provider := createHoldProvider(t, database)
	if held, err := database.MetadataProviderHold(ctx, provider.ID); err != nil || !held.IsZero() {
		t.Fatalf("a new provider has no hold: %v, %v", held, err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	longer, shorter := now.Add(3*time.Hour), now.Add(time.Hour)
	if _, err := database.ExtendMetadataProviderHold(ctx, provider.ID, longer); err != nil {
		t.Fatal(err)
	}
	if held, err := database.ExtendMetadataProviderHold(ctx, provider.ID, shorter); err != nil || !held.Equal(longer) {
		t.Fatalf("a shorter hold must not shorten the hold in force: %v, %v", held, err)
	}

	// Many concurrent writers with interleaved shorter and longer holds
	// leave the longest one.
	other := createHoldProviderKey(t, database, "hold-race")
	var group sync.WaitGroup
	errs := make(chan error, 40)
	for index := range 40 {
		group.Add(1)
		go func() {
			defer group.Done()
			offset := time.Duration((index*7)%40+1) * time.Minute
			_, err := database.ExtendMetadataProviderHold(ctx, other.ID, now.Add(offset))
			errs <- err
		}()
	}
	group.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent extend: %v", err)
		}
	}
	if held, err := database.MetadataProviderHold(ctx, other.ID); err != nil || !held.Equal(now.Add(40*time.Minute)) {
		t.Fatalf("concurrent holds must leave the longest: %v, %v", held, err)
	}
	if _, err := database.ExtendMetadataProviderHold(ctx, "00000000-0000-4000-8000-00000000dead", longer); err == nil {
		t.Fatal("holding an unknown provider must fail")
	}
}

func TestHeldRefreshTargetMovesToTheHoldEnd(t *testing.T) {
	t.Parallel()
	assertHeldRefreshTargetMovesToTheHoldEnd(t, openReconciliationDatabase(t))
}

func TestPostgresHeldRefreshTargetMovesToTheHoldEnd(t *testing.T) {
	t.Parallel()
	assertHeldRefreshTargetMovesToTheHoldEnd(t, openPostgresTestDatabase(t))
}

func assertHeldRefreshTargetMovesToTheHoldEnd(t *testing.T, database *storage.Database) {
	t.Helper()
	ctx := context.Background()
	provider := createHoldProvider(t, database)
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: provider.LibraryID, Kind: storage.CatalogEntityPerformer, Name: "Held performer"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	due := now.Add(-time.Minute)
	target := storage.MetadataProviderRefreshTarget{ProviderID: provider.ID, LibraryID: provider.LibraryID,
		EntityID: performer.ID, Purpose: "recurring", DueAt: due}
	if err := database.DeferMetadataProviderRefresh(ctx, target); err != nil {
		t.Fatal(err)
	}
	// The scheduler acts on the target as listed; enabling the provider
	// backfilled it too, so take it from the due listing.
	listed, err := database.ListDueMetadataProviderRefreshTargetsFor(ctx, now, 100, true)
	if err != nil || len(listed) != 1 {
		t.Fatalf("due target: %#v, %v", listed, err)
	}
	target = listed[0]
	if until, held, err := database.DeferHeldMetadataProviderRefresh(ctx, target, now); err != nil || held || !until.IsZero() {
		t.Fatalf("an unheld provider's target stays due: %v %t %v", until, held, err)
	}
	holdEnd := now.Add(2 * time.Hour)
	if _, err := database.ExtendMetadataProviderHold(ctx, provider.ID, holdEnd); err != nil {
		t.Fatal(err)
	}
	until, held, err := database.DeferHeldMetadataProviderRefresh(ctx, target, now)
	if err != nil || !held || !until.Equal(holdEnd) {
		t.Fatalf("held target = %v %t %v; want %v", until, held, err, holdEnd)
	}
	if targets, err := database.ListDueMetadataProviderRefreshTargetsFor(ctx, now, 100, true); err != nil || len(targets) != 0 {
		t.Fatalf("a held target is not due before the hold ends: %#v, %v", targets, err)
	}
	targets, err := database.ListDueMetadataProviderRefreshTargetsFor(ctx, holdEnd.Add(time.Second), 100, true)
	if err != nil || len(targets) != 1 || !targets[0].DueAt.Equal(holdEnd) || targets[0].Purpose != "recurring" {
		t.Fatalf("the held target is due when the hold ends: %#v, %v", targets, err)
	}
	// A target another pass already moved is left alone.
	if _, held, err := database.DeferHeldMetadataProviderRefresh(ctx, target, now); err != storage.ErrJobConflict || held {
		t.Fatalf("a stale target must conflict: %t %v", held, err)
	}
}

func createHoldProvider(t *testing.T, database *storage.Database) storage.MetadataProvider {
	t.Helper()
	return createHoldProviderKey(t, database, "hold-test")
}

func createHoldProviderKey(t *testing.T, database *storage.Database, key string) storage.MetadataProvider {
	t.Helper()
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Hold " + key})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: key, Name: "Hold test", Version: "stash-box-v1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://metadata.invalid/graphql", AllowedFields: []string{"external_alias", "title"},
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, RefreshIntervalHours: 24, ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator"); err != nil {
		t.Fatalf("enable provider: %v", err)
	}
	return provider
}

// The hold column is additive: an upgraded provider starts unheld and can
// be held afterwards.
func TestMetadataProviderHoldUpgrade(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dsn := storagetest.DSN(t)
	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	provider := createHoldProvider(t, database)
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	// Reconstruct the prior schema with the additive migration's inverse.
	if _, err := raw.ExecContext(ctx, `ALTER TABLE metadata_providers DROP COLUMN hold_until`); err != nil {
		t.Fatal(err)
	}
	// 20261106005000 is the hold migration; the idempotent migrations
	// after it simply replay.
	if _, err := raw.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version>=20261106005000`); err != nil {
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
	if held, err := database.MetadataProviderHold(ctx, provider.ID); err != nil || !held.IsZero() {
		t.Fatalf("an upgraded provider starts unheld: %v %v", held, err)
	}
	until := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	if held, err := database.ExtendMetadataProviderHold(ctx, provider.ID, until); err != nil || !held.Equal(until) {
		t.Fatalf("hold an upgraded provider: %v %v", held, err)
	}
}
