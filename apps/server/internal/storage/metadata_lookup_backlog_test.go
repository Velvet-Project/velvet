package storage_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// The backlog read counts each provider's targets, overdue targets and
// oldest due time, distinct entities fetched in 24 hours and 7 days, the
// newest success and failure, and an active hold with its reason and the
// lookups it deferred.
func TestMetadataLookupBacklogCountsOnPostgres(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: isolatedPostgresDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Backlog"})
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
	quiet, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "custom", Name: "Custom", Version: "1",
		Adapter: storage.MetadataProviderAdapterCustomJSON, Endpoint: "https://metadata.example/claims",
		AllowedFields: []string{"name"}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	place := func(entity string, due time.Time) {
		t.Helper()
		if err := database.DeferMetadataProviderRefresh(ctx, storage.MetadataProviderRefreshTarget{
			ProviderID: provider.ID, LibraryID: library.ID, EntityID: entity, Purpose: "recurring", DueAt: due}); err != nil {
			t.Fatal(err)
		}
	}
	oldest := now.Add(-21 * 24 * time.Hour)
	place("overdue-oldest", oldest)
	place("overdue-recent", now.Add(-time.Hour))
	place("future", now.Add(48*time.Hour))
	record := func(action, entity, code string, at time.Time) {
		t.Helper()
		detail, _ := json.Marshal(map[string]any{"code": code})
		if err := database.RecordMetadataProviderEvent(ctx, storage.MetadataProviderEvent{ProviderID: provider.ID,
			LibraryID: library.ID, Action: action, Actor: "system:metadata-refresh", EntityID: entity,
			DetailJSON: detail, OccurredAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	record(storage.MetadataProviderRunCompleted, "scene-a", "", now.Add(-time.Hour))
	record(storage.MetadataProviderRunCompleted, "scene-a", "", now.Add(-2*time.Hour))
	record(storage.MetadataProviderRunCompleted, "scene-b", "", now.Add(-3*24*time.Hour))
	record(storage.MetadataProviderRunCompleted, "scene-c", "", now.Add(-10*24*time.Hour))
	record(storage.MetadataProviderRunFailed, "scene-d", "rate_limited", now.Add(-30*time.Minute))
	record(storage.MetadataProviderRunFailed, "scene-e", "timeout", now.Add(-10*time.Minute))
	until := now.Add(3 * time.Hour)
	if _, err := database.ExtendMetadataProviderHold(ctx, provider.ID, until); err != nil {
		t.Fatal(err)
	}
	place("held", until)
	if err := database.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "standard", MetadataLookupsPaused: true}); err != nil {
		t.Fatal(err)
	}

	backlog, err := database.GetMetadataLookupBacklog(ctx, library.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if !backlog.MetadataLookupsPaused || len(backlog.Providers) != 2 {
		t.Fatalf("backlog = %+v", backlog)
	}
	var got, other storage.MetadataProviderBacklog
	for _, item := range backlog.Providers {
		if item.ProviderID == provider.ID {
			got = item
		} else if item.ProviderID == quiet.ID {
			other = item
		}
	}
	if got.Targets != 4 || got.Overdue != 2 || !got.OldestDueAt.Equal(oldest) {
		t.Fatalf("targets = %d overdue = %d oldest = %v; want 4, 2, %v", got.Targets, got.Overdue, got.OldestDueAt, oldest)
	}
	if got.Fetched24h != 1 || got.Fetched7d != 2 {
		t.Fatalf("fetched 24h = %d 7d = %d; want 1 and 2", got.Fetched24h, got.Fetched7d)
	}
	if !got.LastSuccessAt.Equal(now.Add(-time.Hour)) || !got.LastErrorAt.Equal(now.Add(-10*time.Minute)) ||
		got.LastErrorCode != "timeout" {
		t.Fatalf("last success %v, last error %v %q", got.LastSuccessAt, got.LastErrorAt, got.LastErrorCode)
	}
	if !got.Held || !got.HoldUntil.Equal(until) || got.HoldReason != "rate_limited" ||
		!got.HoldReasonAt.Equal(now.Add(-30*time.Minute)) || got.HoldDeferred != 1 {
		t.Fatalf("hold = %+v", got)
	}
	if other.Targets != 0 || other.Overdue != 0 || !other.OldestDueAt.IsZero() || other.Held || !other.HoldUntil.IsZero() {
		t.Fatalf("a provider without work = %+v", other)
	}
	// After the hold ends it is reported, but no longer in force.
	later, err := database.GetMetadataLookupBacklog(ctx, library.ID, until.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range later.Providers {
		if item.ProviderID == provider.ID && (item.Held || !item.HoldUntil.Equal(until) || item.HoldReason != "") {
			t.Fatalf("a past hold = %+v", item)
		}
	}
}
