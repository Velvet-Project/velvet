package storage_test

import (
	"context"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// A Provider Hold records why and when it was set; the backlog shows that
// reason with no throttled run to infer it from, a hold that is not extended
// keeps its reason, and clearing the hold clears it.
func TestProviderHoldReasonIsStoredAndShownOnPostgres(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: isolatedPostgresDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Hold reason"})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "timestamp.trade", Name: "Timestamp Trade", Version: "1",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataTimestampTradePluginID,
		ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://timestamp.trade",
		AllowedFields: []string{"marker_set"}})
	if err != nil {
		t.Fatal(err)
	}
	before := time.Now().Add(-time.Second)
	until := time.Now().Add(6 * time.Hour).UTC().Truncate(time.Second)
	if _, err := database.ExtendMetadataProviderHoldBecause(ctx, provider.ID, until,
		storage.MetadataProviderHoldRetryAfter); err != nil {
		t.Fatal(err)
	}
	// A shorter throttle neither shortens the hold nor replaces its reason.
	if _, err := database.ExtendMetadataProviderHoldBecause(ctx, provider.ID, time.Now().Add(time.Minute),
		storage.MetadataProviderHoldRateLimited); err != nil {
		t.Fatal(err)
	}
	reason, setAt, err := database.MetadataProviderHoldReason(ctx, provider.ID)
	if err != nil || reason != storage.MetadataProviderHoldRetryAfter || setAt.Before(before) {
		t.Fatalf("stored reason = %q at %v, %v", reason, setAt, err)
	}
	backlog, err := database.GetMetadataLookupBacklog(ctx, library.ID, time.Now())
	if err != nil || len(backlog.Providers) != 1 {
		t.Fatalf("backlog = %+v, %v", backlog, err)
	}
	item := backlog.Providers[0]
	if !item.Held || !item.HoldUntil.Equal(until) || item.HoldReason != storage.MetadataProviderHoldRetryAfter ||
		!item.HoldReasonAt.Equal(setAt) {
		t.Fatalf("backlog hold = %+v", item)
	}
	if _, err := database.ClearMetadataProviderHold(ctx, provider.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	if reason, _, err := database.MetadataProviderHoldReason(ctx, provider.ID); err != nil || reason != "" {
		t.Fatalf("reason after clearing = %q, %v", reason, err)
	}
}
