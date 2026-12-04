package storage_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestProviderRefreshPolicyDefaultsToFullAndPersistsOnInterest(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 0)
	full, err := database.CreateMetadataProvider(context.Background(), storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "custom", Name: "Custom", Version: "1", Endpoint: "https://example.com/feed",
		AllowedFields: []string{"name"}})
	if err != nil {
		t.Fatal(err)
	}
	if full.RefreshPolicy != storage.MetadataRefreshPolicyFull {
		t.Fatalf("default policy %q", full.RefreshPolicy)
	}
	interest, err := database.CreateMetadataProvider(context.Background(), storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "site", Name: "Site", Version: "1", Endpoint: "https://example.com/site",
		AllowedFields: []string{"name"}, RefreshPolicy: storage.MetadataRefreshPolicyOnInterest})
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := database.GetMetadataProvider(context.Background(), interest.ID)
	if err != nil || loaded.RefreshPolicy != storage.MetadataRefreshPolicyOnInterest {
		t.Fatalf("loaded %q %v", loaded.RefreshPolicy, err)
	}
	if _, err := database.CreateMetadataProvider(context.Background(), storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "bad", Name: "Bad", Version: "1", Endpoint: "https://example.com/bad",
		AllowedFields: []string{"name"}, RefreshPolicy: "sometimes"}); !errors.Is(err, storage.ErrMetadataProviderInvalid) {
		t.Fatalf("invalid policy accepted: %v", err)
	}
}
