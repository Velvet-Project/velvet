package storage_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestProviderImagePullsKeepTheNewestListWhileOneRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, provider := imagePullDatabase(t)
	pull := storage.ProviderImagePull{ProviderID: provider.ID, EntityID: "entity-1", EntityKind: "performer",
		Actor: "system:metadata-refresh", ImageSetJSON: json.RawMessage(`{"images":[{"url":"https://a/1.jpg"}]}`)}
	if err := database.EnqueueProviderImagePull(ctx, pull); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(time.Second)
	claimed, err := database.ClaimDueProviderImagePulls(ctx, now, 10, time.Minute)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim = %#v, %v", claimed, err)
	}
	if again, err := database.ClaimDueProviderImagePulls(ctx, now, 10, time.Minute); err != nil || len(again) != 0 {
		t.Fatalf("a claimed pull was claimed twice: %#v, %v", again, err)
	}
	// A refresh replaces the list while the first one downloads.
	pull.ImageSetJSON = json.RawMessage(`{"images":[{"url":"https://a/2.jpg"}]}`)
	if err := database.EnqueueProviderImagePull(ctx, pull); err != nil {
		t.Fatal(err)
	}
	if err := database.CompleteProviderImagePull(ctx, provider.ID, "entity-1", claimed[0].Revision); err != nil {
		t.Fatal(err)
	}
	later, err := database.ClaimDueProviderImagePulls(ctx, now.Add(2*time.Minute), 10, time.Minute)
	if err != nil || len(later) != 1 || string(later[0].ImageSetJSON) != string(pull.ImageSetJSON) {
		t.Fatalf("the newer list was lost when the older one finished: %#v, %v", later, err)
	}
	if err := database.CompleteProviderImagePull(ctx, provider.ID, "entity-1", later[0].Revision); err != nil {
		t.Fatal(err)
	}
	if rest, err := database.ClaimDueProviderImagePulls(ctx, now.Add(time.Hour), 10, time.Minute); err != nil || len(rest) != 0 {
		t.Fatalf("a completed pull remained: %#v, %v", rest, err)
	}
}

func TestProviderImagePullRetryWaitsUntilItIsDue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, provider := imagePullDatabase(t)
	if err := database.EnqueueProviderImagePull(ctx, storage.ProviderImagePull{ProviderID: provider.ID, EntityID: "entity-1",
		EntityKind: "scene", Actor: "system:metadata-refresh", ImageSetJSON: json.RawMessage(`{"images":[]}`)}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(time.Second)
	claimed, err := database.ClaimDueProviderImagePulls(ctx, now, 10, time.Minute)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim = %#v, %v", claimed, err)
	}
	if err := database.RetryProviderImagePull(ctx, provider.ID, "entity-1", claimed[0].Revision,
		now.Add(30*time.Minute), "image_download_failed"); err != nil {
		t.Fatal(err)
	}
	if early, err := database.ClaimDueProviderImagePulls(ctx, now.Add(time.Minute), 10, time.Minute); err != nil || len(early) != 0 {
		t.Fatalf("a retry ran before it was due: %#v, %v", early, err)
	}
	due, err := database.ClaimDueProviderImagePulls(ctx, now.Add(31*time.Minute), 10, time.Minute)
	if err != nil || len(due) != 1 || due[0].Attempts != 1 || due[0].LastError != "image_download_failed" {
		t.Fatalf("retry = %#v, %v", due, err)
	}
}

func imagePullDatabase(t *testing.T) (*storage.Database, storage.MetadataProvider) {
	t.Helper()
	database, library, _ := createEntityTestCatalog(t, 0)
	provider, err := database.CreateMetadataProvider(context.Background(), storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "image-pulls", Name: "Image pulls", Version: "1",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: "app.velvetproject.metadata.images",
		AllowedFields: []string{"performer_image_set"}})
	if err != nil {
		t.Fatal(err)
	}
	return database, provider
}
